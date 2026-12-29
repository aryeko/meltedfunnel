// Package clickhouse stores copies of events in ClickHouse and answers queries from them.
package clickhouse

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"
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

	nodes     []*node
	metrics   *metrics.Metrics
	stop      func()      // ends the checks, if there are any
	converted atomic.Bool // whether no events are left in the old table
	// Whether the table activity covers all events.
	activityFilled atomic.Bool
}

// Open prepares a pool. It does not wait for a connection, so a server can start and store
// events while ClickHouse is down. The URL can have several addresses, separated by commas,
// of servers that each hold a copy of everything.
func Open(url string, poolSize int, m *metrics.Metrics) (*Store, error) {
	options, err := clickhouse.ParseDSN(url)
	if err != nil {
		return nil, fmt.Errorf("parse ClickHouse URL: %w", err)
	}
	options.MaxOpenConns, options.MaxIdleConns = poolSize, poolSize
	options.DialTimeout = 5 * time.Second
	options.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	s := &Store{metrics: m, stop: func() {}}
	for _, addr := range options.Addr {
		one := *options
		one.Addr = []string{addr}
		conn, err := clickhouse.Open(&one)
		if err != nil {
			return nil, fmt.Errorf("open ClickHouse: %w", err)
		}
		n := &node{addr: addr, conn: conn}
		s.nodes = append(s.nodes, n)
		if len(options.Addr) > 1 {
			one.MaxOpenConns, one.MaxIdleConns = 2, 1 // one for watch, one for a writer
			if n.checks, err = clickhouse.Open(&one); err != nil {
				return nil, fmt.Errorf("open ClickHouse: %w", err)
			}
		}
	}
	if len(s.nodes) > 1 {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); s.watch(ctx) }()
		s.stop = func() { cancel(); <-done }
	}
	return s, nil
}

// Servers returns a URL for each server of a URL that can have several.
func Servers(all string) ([]string, error) {
	u, err := url.Parse(all)
	if err != nil {
		return nil, fmt.Errorf("parse ClickHouse URL: %w", err)
	}
	var urls []string
	for host := range strings.SplitSeq(u.Host, ",") {
		one := *u
		one.Host = host
		urls = append(urls, one.String())
	}
	return urls, nil
}

// Close closes the pool.
func (s *Store) Close() {
	s.stop()
	for _, n := range s.nodes {
		n.conn.Close()
		if n.checks != nil {
			n.checks.Close()
		}
	}
}

// Copied reports whether several servers hold copies.
func (s *Store) Copied() bool { return len(s.nodes) > 1 }

// exec runs a statement that changes a table. Other copies follow by themselves.
func (s *Store) exec(ctx context.Context, sql string) error {
	n, _, err := s.writer(ctx)
	if err != nil {
		return err
	}
	return n.conn.Exec(ctx, sql)
}

// CreateTables creates the tables that are missing.
func (s *Store) CreateTables(ctx context.Context) error {
	if len(s.nodes) > 1 {
		return s.createCopies(ctx)
	}
	if err := s.nodes[0].conn.Exec(ctx, schema); err != nil {
		return err
	}
	for _, sql := range []string{linksSchema, activitySchema, activityFilledSQL, activityViewSQL} {
		if err := s.nodes[0].conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return s.markIfEmpty(ctx)
}

// Truncate deletes all events and links.
func (s *Store) Truncate(ctx context.Context) error {
	if !s.Copied() { // copies never have the old table
		if err := s.nodes[0].conn.Exec(ctx, "DROP TABLE IF EXISTS events"); err != nil {
			return err
		}
	}
	for _, sql := range []string{"TRUNCATE TABLE events_v2", "TRUNCATE TABLE activity"} {
		if err := s.exec(ctx, sql); err != nil {
			return err
		}
	}
	return s.DeleteLinks(ctx)
}

// Count returns the number of events. ClickHouse keeps it, so this reads no events.
func (s *Store) Count(ctx context.Context) (n uint64, err error) {
	err = s.on(ctx, func(conn driver.Conn) error { return conn.QueryRow(ctx, "SELECT count() FROM events_v2").Scan(&n) })
	return n, err
}

// Insert stores the events that read passes to its argument, and returns how many there
// were. If a batch with this token was stored before, completely or in part, only what is
// missing is stored. That needs read to give the same events in the same order. When it
// returns, every copy that is up has them.
func (s *Store) Insert(ctx context.Context, token string, read func(func(*postgres.Event) error) error) (events uint64, err error) {
	var split splitter
	return s.insert(ctx, "events_v2", clickhouse.Settings{"insert_deduplication_token": token}, read, split.column)
}

// insert stores events in a table, with what properties makes of the JSON text of each event.
func (s *Store) insert(ctx context.Context, table string, settings clickhouse.Settings, read func(func(*postgres.Event) error) error, properties func([]byte) (any, error)) (events uint64, err error) {
	n, copies, err := s.writer(ctx)
	if err != nil {
		return 0, err
	}
	maps.Copy(settings, copies)
	// Tokens belong to blocks, so blocks must not depend on timing or on settings that
	// someone changes between two attempts.
	settings["async_insert"], settings["max_insert_threads"] = 0, 1
	settings["min_insert_block_size_rows"], settings["min_insert_block_size_bytes"] = 1<<20, 256<<20
	// The table activity gets a repeated batch too, in case it does not have it yet.
	settings["deduplicate_blocks_in_dependent_materialized_views"] = 1
	// Wrong clocks can spread one batch over all 192 months.
	settings["max_partitions_per_insert_block"] = 0
	batch, err := n.conn.PrepareBatch(clickhouse.Context(ctx, clickhouse.WithSettings(settings)),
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

// InsertMissing stores the events of a batch that no copy has, although it was inserted
// before. That happens if the only server that had them was lost: Keeper still knows the
// batch's token, so ClickHouse skips it. While a server is not up, it returns
// ErrCopyMissing, because that server could bring them back. Only for more than one server.
func (s *Store) InsertMissing(ctx context.Context, token string, read func(func(*postgres.Event) error) error) error {
	writer, _, err := s.writer(ctx)
	if err != nil {
		return err
	}
	var stored uint64
	for i, n := range s.nodes {
		if n.state.Load() != ready {
			return fmt.Errorf("%w: %s", ErrCopyMissing, n.addr)
		}
		var waiting, has uint64
		if err := n.conn.QueryRow(ctx, `SELECT
				(SELECT toUInt64(sum(queue_size + total_replicas - active_replicas)) FROM system.replicas
					WHERE database = currentDatabase() AND table = 'events_v2'),
				(SELECT count() FROM events_v2)`).Scan(&waiting, &has); err != nil {
			return err
		}
		if waiting > 0 || i > 0 && has != stored {
			return ErrCopyMissing
		}
		stored = has
	}
	type key struct {
		project   int64
		uuid      uuid.UUID
		timestamp int64
	}
	var first, last time.Time
	if err := read(func(e *postgres.Event) error {
		if first.IsZero() || e.ReceivedAt.Before(first) {
			first = e.ReceivedAt
		}
		if e.ReceivedAt.After(last) {
			last = e.ReceivedAt
		}
		return nil
	}); err != nil {
		return err
	}
	keys, err := collect(ctx, writer.conn, func(rows driver.Rows) (k key, err error) {
		var project uint64
		var at time.Time
		err = rows.Scan(&project, &k.uuid, &at)
		k.project, k.timestamp = int64(project), at.UnixMicro()
		return k, err
	}, `SELECT project_id, uuid, timestamp FROM events_v2
		WHERE received_at >= fromUnixTimestamp64Micro($1, 'UTC') AND received_at <= fromUnixTimestamp64Micro($2, 'UTC')`,
		first.UnixMicro(), last.UnixMicro())
	if err != nil {
		return err
	}
	has := make(map[key]bool, len(keys))
	for _, k := range keys {
		has[k] = true
	}
	// The number of events tells this attempt from one that was lost in the same way.
	_, err = s.Insert(ctx, fmt.Sprintf("%s:missing:%d", token, stored), func(add func(*postgres.Event) error) error {
		return read(func(e *postgres.Event) error {
			if has[key{e.ProjectID, uuid.UUID(e.UUID), e.Timestamp.UnixMicro()}] {
				return nil
			}
			return add(e)
		})
	})
	return err
}

// weekSQL is the Monday of an event's week. ClickHouse's own functions for it only reach
// from 1970 to 2149.
const weekSQL = `toDate32(timestamp) - (toDayOfWeek(timestamp) - 1)`

// CountWeek counts the events of one week.
func (s *Store) CountWeek(ctx context.Context, week time.Time) (n uint64, err error) {
	err = s.on(ctx, func(conn driver.Conn) error {
		return conn.QueryRow(ctx, `SELECT count() FROM events_v2
			WHERE timestamp >= toDateTime64($1, 6, 'UTC') AND timestamp < toDateTime64($2, 6, 'UTC')`,
			day(week), day(week.AddDate(0, 0, 7))).Scan(&n)
	})
	return n, err
}

// WeekCounts describes all events, to compare them with those in Postgres.
func (s *Store) WeekCounts(ctx context.Context) ([]postgres.WeekCount, error) {
	return collectOn(ctx, s, func(rows driver.Rows) (w postgres.WeekCount, err error) {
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

// collectOn runs a query on one server, or on the next one if that server stops meanwhile.
func collectOn[T any](ctx context.Context, s *Store, scan func(driver.Rows) (T, error), sql string, args ...any) (all []T, err error) {
	err = s.on(ctx, func(conn driver.Conn) error {
		all, err = collect(ctx, conn, scan, sql, args...)
		return err
	})
	return all, err
}

func day(t time.Time) string { return t.UTC().Format(time.DateOnly) }
