// Package postgres stores projects and events in PostgreSQL.
package postgres

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryeko/meltedfunnel/internal/metrics"
)

//go:embed schema.sql
var schema string

//go:embed counted.sql
var counted string

// ErrUnstorable marks an event that Postgres can never store, so retrying it is
// pointless. A NUL character inside a property is one example.
var ErrUnstorable = errors.New("event cannot be stored")

// Event is one row of the events table.
type Event struct {
	ProjectID  int64
	UUID       uuid.UUID
	Name       string
	DistinctID string
	Timestamp  time.Time
	ReceivedAt time.Time
	Properties []byte // a JSON object
}

// Store is a pool of connections to one database.
type Store struct {
	pool       *pgxpool.Pool
	metrics    *metrics.Metrics
	partitions partitions
	// counting is true while the tables of counted.sql exist and must be kept up to date.
	counting atomic.Bool
	// answering is true while queries must be asked here and not in ClickHouse.
	answering atomic.Bool
}

// Open connects and creates any missing tables.
func Open(ctx context.Context, url string, poolSize int32, m *metrics.Metrics) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	// pgx sizes the pool from the CPU count, which would make benchmark results
	// depend on the machine.
	cfg.MaxConns = poolSize
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return createTables(ctx, tx) }); err != nil {
		pool.Close()
		return nil, fmt.Errorf("create tables: %w", err)
	}
	s := &Store{pool: pool, metrics: m, partitions: partitions{known: map[time.Time]bool{}}}
	var upgrading bool
	if err := pool.QueryRow(ctx, `SELECT upgrading FROM copy_state`).Scan(&upgrading); err != nil {
		pool.Close()
		return nil, fmt.Errorf("read copy state: %w", err)
	}
	s.counting.Store(upgrading)
	s.answering.Store(upgrading)
	m.WatchPool(func() (inUse, size int32) {
		s := pool.Stat()
		return s.AcquiredConns(), s.MaxConns()
	})
	return s, nil
}

// Answering reports whether queries must be asked here, because ClickHouse does not have
// all events yet.
func (s *Store) Answering() bool { return s.answering.Load() }

// lockSchema keeps others from changing tables until the transaction ends. The server and
// the benchmark can start together, and two writers can need the same new partition. IF
// NOT EXISTS alone does not keep them from creating the same thing twice.
func lockSchema(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('meltedfunnel schema'))`)
	return err
}

// Close waits for borrowed connections and closes the pool.
func (s *Store) Close() { s.pool.Close() }

// EnsureProject creates a project with this write token and read key unless one
// of them is already in use.
func (s *Store) EnsureProject(ctx context.Context, name, token, readKey string) error {
	tokenHash, keyHash := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(readKey))
	_, err := s.pool.Exec(ctx,
		`INSERT INTO projects (name, token_hash, read_key_hash) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		name, tokenHash[:], keyHash[:])
	return err
}

// ProjectsByToken returns every project ID, keyed by the SHA-256 of its write token.
func (s *Store) ProjectsByToken(ctx context.Context) (map[[sha256.Size]byte]int64, error) {
	return s.projects(ctx, `SELECT token_hash, id FROM projects`)
}

// ProjectsByReadKey returns every project ID, keyed by the SHA-256 of its read key.
func (s *Store) ProjectsByReadKey(ctx context.Context) (map[[sha256.Size]byte]int64, error) {
	return s.projects(ctx, `SELECT read_key_hash, id FROM projects`)
}

func (s *Store) projects(ctx context.Context, sql string) (map[[sha256.Size]byte]int64, error) {
	rows, err := s.pool.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	projects := make(map[[sha256.Size]byte]int64)
	var hash []byte
	var id int64
	_, err = pgx.ForEachRow(rows, []any{&hash, &id}, func() error {
		if len(hash) != sha256.Size {
			return fmt.Errorf("project %d has a key hash of %d bytes", id, len(hash))
		}
		projects[[sha256.Size]byte(hash)] = id
		return nil
	})
	return projects, err
}

// One statement for any number of events, so Postgres prepares it only once.
const insertEvents = `
INSERT INTO events (project_id, timestamp, received_at, uuid, event, distinct_id, properties)
SELECT * FROM unnest($1::bigint[], $2::timestamptz[], $3::timestamptz[], $4::uuid[], $5::text[], $6::text[], $7::jsonb[])
ON CONFLICT (project_id, uuid, timestamp) DO NOTHING`

// returningCounted returns the events that were stored, for the rollups.
const returningCounted = `
RETURNING project_id, event, distinct_id, ` + daySQL + `, ` + countrySQL

// InsertBatch stores all of the events in one transaction, or none. An event that is
// already stored is skipped, which is not an error. It reorders the slice.
func (s *Store) InsertBatch(ctx context.Context, events []*Event) error {
	// Two batches can hold the same events. Inserting in one fixed order keeps them
	// from each waiting for an event that the other has inserted.
	slices.SortFunc(events, func(a, b *Event) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), bytes.Compare(a.UUID[:], b.UUID[:]),
			a.Timestamp.Compare(b.Timestamp))
	})
	n := len(events)
	projects, uuids := make([]int64, n), make([]pgtype.UUID, n)
	timestamps, received := make([]time.Time, n), make([]time.Time, n)
	names, distinctIDs, properties := make([]string, n), make([]string, n), make([][]byte, n)
	for i, e := range events {
		projects[i], uuids[i] = e.ProjectID, pgtype.UUID{Bytes: e.UUID, Valid: true}
		timestamps[i], received[i] = e.Timestamp, e.ReceivedAt
		names[i], distinctIDs[i], properties[i] = e.Name, e.DistinctID, e.Properties
	}

	start := time.Now()
	conn, err := s.pool.Acquire(ctx)
	s.metrics.ObserveStage(metrics.StageAcquire, start)
	if err != nil {
		return err
	}
	defer conn.Release()
	if err := s.partitions.ensure(ctx, conn.Conn(), events); err != nil {
		return err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) // does nothing after the commit

	stored, err := s.insert(ctx, tx, projects, timestamps, received, uuids, names, distinctIDs, properties)
	if err != nil {
		return err
	}

	start = time.Now()
	err = tx.Commit(ctx)
	s.metrics.ObserveStage(metrics.StageCommit, start)
	if err != nil {
		return err
	}
	s.metrics.CountDuplicates(n - stored)
	return nil
}

// insert stores the events of some columns, and counts them while that is still needed. It
// returns how many were not stored before.
func (s *Store) insert(ctx context.Context, tx pgx.Tx, columns ...any) (int, error) {
	start := time.Now()
	if !s.counting.Load() {
		done, err := tx.Exec(ctx, insertEvents, columns...)
		s.metrics.ObserveStage(metrics.StageInsert, start)
		if err == nil && s.counting.Load() {
			err = errors.New("dropping the rollups failed while this batch waited for it")
		}
		return int(done.RowsAffected()), classify(err)
	}
	rows, err := tx.Query(ctx, insertEvents+returningCounted, columns...)
	if err != nil {
		return 0, classify(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedEvent])
	s.metrics.ObserveStage(metrics.StageInsert, start)
	// The insert waited if the rollups were being dropped, so this must come after it.
	if err == nil && len(stored) > 0 && s.counting.Load() {
		return len(stored), addToRollups(ctx, tx, stored, s.metrics)
	}
	return len(stored), classify(err)
}

// classify marks errors caused by the event's own data: SQLSTATE class 22 (data
// exception) and class 54 (program limit exceeded).
func classify(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code[:2] == "22" || pgErr.Code[:2] == "54") {
		return fmt.Errorf("%w: %w", ErrUnstorable, err)
	}
	return err
}
