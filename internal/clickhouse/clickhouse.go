// Package clickhouse stores copies of events in ClickHouse and answers queries from them.
package clickhouse

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

//go:embed schema.sql
var schema string

//go:embed links.sql
var linksSchema string

// A batch goes to ClickHouse in blocks of at most this size, which limits the memory that
// both sides need. ClickHouse joins small blocks again before it writes them.
const (
	maxBlockEvents = 100_000
	maxBlockBytes  = 32 << 20
)

// Store is a pool of connections to one database.
type Store struct {
	// QueryMemory is the most memory, in bytes, that one query may use, or 0 for no limit.
	QueryMemory int64

	conn      driver.Conn
	options   *clickhouse.Options
	metrics   *metrics.Metrics
	converted atomic.Bool // whether no events are left in the old table
	// Whether the table activity covers all events.
	activityFilled atomic.Bool
}

// Open prepares a pool. It does not connect, so a server can start and store events while
// ClickHouse is down.
func Open(url string, poolSize int, m *metrics.Metrics) (*Store, error) {
	options, err := clickhouse.ParseDSN(url)
	if err != nil {
		return nil, fmt.Errorf("parse ClickHouse URL: %w", err)
	}
	options.MaxOpenConns, options.MaxIdleConns = poolSize, poolSize
	options.DialTimeout = 5 * time.Second
	options.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	conn, err := clickhouse.Open(options)
	if err != nil {
		return nil, fmt.Errorf("open ClickHouse: %w", err)
	}
	return &Store{conn: conn, options: options, metrics: m}, nil
}

// Close closes the pool.
func (s *Store) Close() { s.conn.Close() }

// CreateTables creates the tables that are missing.
func (s *Store) CreateTables(ctx context.Context) error {
	for _, sql := range []string{schema, linksSchema, deletingSchema} {
		if err := s.conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return s.createActivity(ctx)
}

// Truncate deletes all events and links.
func (s *Store) Truncate(ctx context.Context) error {
	for _, sql := range []string{"DROP TABLE IF EXISTS events", "TRUNCATE TABLE events_v2", "TRUNCATE TABLE activity"} {
		if err := s.conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return s.DeleteLinks(ctx)
}

// Count returns the number of events. ClickHouse keeps it, so this reads no events.
func (s *Store) Count(ctx context.Context) (n uint64, err error) {
	err = s.conn.QueryRow(ctx, "SELECT count() FROM events_v2").Scan(&n)
	return n, err
}

// Insert stores the events that read passes to its argument, and returns how many there
// were. If a batch with this token was stored before, completely or in part, only what is
// missing is stored. That needs read to give the same events in the same order.
func (s *Store) Insert(ctx context.Context, token string, read func(func(*postgres.Event) error) error) (events uint64, err error) {
	var split splitter
	return s.insert(ctx, "events_v2", clickhouse.Settings{"insert_deduplication_token": token}, read, split.column)
}

// insert stores events in a table, with what properties makes of the JSON text of each event.
func (s *Store) insert(ctx context.Context, table string, settings clickhouse.Settings, read func(func(*postgres.Event) error) error, properties func([]byte) (any, error)) (events uint64, err error) {
	// Tokens belong to blocks, so blocks must not depend on timing or on settings that
	// someone changes between two attempts.
	settings["async_insert"], settings["max_insert_threads"] = 0, 1
	settings["min_insert_block_size_rows"], settings["min_insert_block_size_bytes"] = 1<<20, 256<<20
	// The table activity gets a repeated batch too, in case it does not have it yet.
	settings["deduplicate_blocks_in_dependent_materialized_views"] = 1
	// Wrong clocks can spread one batch over all 192 months.
	settings["max_partitions_per_insert_block"] = 0
	batch, err := s.conn.PrepareBatch(clickhouse.Context(ctx, clickhouse.WithSettings(settings)),
		"INSERT INTO "+table+" (project_id, event, timestamp, received_at, uuid, distinct_id, properties)")
	if err != nil {
		return 0, err
	}
	defer batch.Close() // does nothing after Send
	bytes := 0
	err = read(func(e *postgres.Event) error {
		events++
		bytes += len(e.Properties)
		column, err := properties(e.Properties)
		if err != nil {
			return fmt.Errorf("properties of event %s: %w", e.UUID, err)
		}
		if err := batch.Append(uint64(e.ProjectID), e.Name, e.Timestamp, e.ReceivedAt, uuid.UUID(e.UUID), e.DistinctID, column); err != nil {
			return err
		}
		if batch.Rows() < maxBlockEvents && bytes < maxBlockBytes {
			return nil
		}
		bytes = 0
		return batch.Flush()
	})
	if err != nil {
		return 0, errors.Join(err, batch.Abort())
	}
	return events, batch.Send()
}

// weekSQL is the Monday of an event's week. ClickHouse's own functions for it only reach
// from 1970 to 2149.
const weekSQL = `toDate32(timestamp) - (toDayOfWeek(timestamp) - 1)`

// CountWeek counts the events of one week.
func (s *Store) CountWeek(ctx context.Context, week time.Time) (n uint64, err error) {
	err = s.conn.QueryRow(ctx, `SELECT count() FROM events_v2
		WHERE timestamp >= toDateTime64($1, 6, 'UTC') AND timestamp < toDateTime64($2, 6, 'UTC')`,
		day(week), day(week.AddDate(0, 0, 7))).Scan(&n)
	return n, err
}

// WeekCounts describes all events, to compare them with those in Postgres.
func (s *Store) WeekCounts(ctx context.Context) ([]postgres.WeekCount, error) {
	return collect(ctx, s.conn, func(rows driver.Rows) (w postgres.WeekCount, err error) {
		var project, events uint64
		err = rows.Scan(&project, &w.Week, &events, &w.UUIDs)
		w.ProjectID, w.Events = int64(project), int64(events)
		return w, err
	}, `SELECT project_id, `+weekSQL+` AS week, count(),
			groupBitXor(reinterpretAsInt64(reverse(substring(UUIDStringToNum(toString(uuid)), 9))))
		FROM events_v2 GROUP BY project_id, week ORDER BY project_id, week`)
}

func collect[T any](ctx context.Context, conn driver.Conn, scan func(driver.Rows) (T, error), sql string, args ...any) ([]T, error) {
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []T
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, row)
	}
	return all, rows.Err()
}

func day(t time.Time) string { return t.UTC().Format(time.DateOnly) }
