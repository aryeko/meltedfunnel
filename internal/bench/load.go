package bench

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// maxEvents keeps each event's slice of time at least 1 ms wide.
const maxEvents = days * 24 * 60 * 60 * 1000

// Dataset describes what was loaded and holds the queries that check it.
type Dataset struct {
	Seed   uint64 `json:"seed"`
	Events int    `json:"events"`
	Digest string `json:"digest"`
	Logins bool   `json:"logins"` // whether three in ten IDs belong to another ID's person
	// ClickHouseOnly says that Postgres does not hold the events.
	ClickHouseOnly bool    `json:"clickhouse_only,omitzero"`
	TableBytes     int64   `json:"table_bytes"` // in Postgres, without indexes
	Indexes        []Index `json:"indexes"`     // in Postgres
	Checks         []Check `json:"checks"`
}

// ErrNotEmpty is returned when loading would delete events.
var ErrNotEmpty = errors.New("the events table is not empty")

// Load fills the events table with a dataset. It writes with COPY, not through the
// API, which would take hours for a large one. Existing events are deleted from both
// databases if replace is set. No server may be running. The next one copies the events
// to ClickHouse. logins says that AddLogins follows, which changes the answers. With direct,
// events go to ClickHouse only, for datasets that are too large for Postgres. That is enough
// to time queries.
func Load(ctx context.Context, databaseURL, clickHouseURL string, seed uint64, count int, logins, replace, direct bool, progress func(int)) (*Dataset, error) {
	if count < 1 || count > maxEvents {
		return nil, fmt.Errorf("events must be from 1 to %d", maxEvents)
	}
	ids, keys, err := ensureProjects(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("create projects: %w", err)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	columns, err := clickhouse.Open(clickHouseURL, 1, metrics.New())
	if err != nil {
		return nil, err
	}
	defer columns.Close()
	if err := columns.CreateTables(ctx); err != nil {
		return nil, fmt.Errorf("create ClickHouse tables: %w", err)
	}

	g := NewGenerator(seed, count)
	a := newAnswers(g, logins)
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM events)").Scan(&exists); err != nil {
			return err
		}
		copied, err := columns.Count(ctx)
		if err != nil {
			return err
		}
		if (exists || copied > 0) && !replace {
			return ErrNotEmpty
		}
		if err := postgres.StartLoad(ctx, tx, firstDay, firstDay.AddDate(0, 0, days)); err != nil {
			return err
		}
		if err := columns.Truncate(ctx); err != nil {
			return err
		}
		loaded := 0
		next := func() *Event {
			e := g.Next()
			if e == nil {
				return nil
			}
			a.add(e)
			if loaded++; loaded%1_000_000 == 0 {
				progress(loaded)
			}
			return e
		}
		if direct {
			if err := insertDirectly(ctx, columns, ids, next); err != nil {
				return err
			}
			return postgres.FinishDirectLoad(ctx, tx, count)
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"events"},
			[]string{"project_id", "timestamp", "received_at", "uuid", "event", "distinct_id", "properties", "stored_xid"},
			pgx.CopyFromFunc(func() ([]any, error) {
				e := next()
				if e == nil {
					return nil, nil
				}
				return []any{ids[e.Project], e.Timestamp, e.ReceivedAt, pgtype.UUID{Bytes: e.UUID, Valid: true},
					eventNames[e.Name], e.DistinctID(), e.Properties, uint64(0)}, nil
			}))
		if err != nil {
			return err
		}
		return postgres.FinishLoad(ctx, tx)
	})
	if err != nil {
		return nil, fmt.Errorf("load events: %w", err)
	}
	if err := vacuum(ctx, conn); err != nil {
		return nil, fmt.Errorf("vacuum: %w", err)
	}

	d, err := describe(ctx, conn, g, a, seed, count, logins, ids, keys)
	if err != nil {
		return nil, err
	}
	d.ClickHouseOnly = direct
	return d, nil
}

// insertDirectly stores the events that next returns in ClickHouse, in batches of the size
// that ClickHouse writes at once.
func insertDirectly(ctx context.Context, columns *clickhouse.Store, ids [projectCount]int64, next func() *Event) error {
	const batch = 1 << 20
	load := time.Now().UnixNano() // tokens of an earlier load must not match
	for i := 0; ; i++ {
		n, err := columns.Insert(ctx, fmt.Sprintf("load:%d:%d", load, i), func(add func(*postgres.Event) error) error {
			for range batch {
				e := next()
				if e == nil {
					return nil
				}
				if err := add(&postgres.Event{ProjectID: ids[e.Project], Name: eventNames[e.Name], Timestamp: e.Timestamp,
					ReceivedAt: e.ReceivedAt, UUID: e.UUID, DistinctID: e.DistinctID(), Properties: e.Properties}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || n < batch {
			return err
		}
	}
}

// Loaded describes a dataset that both databases already hold, without writing any event.
// It generates all events again to work out the answers. The checks fail if the databases
// hold something else, or if logins does not say whether they have those of AddLogins.
func Loaded(ctx context.Context, databaseURL string, seed uint64, count int, logins bool, progress func(int)) (*Dataset, error) {
	if count < 1 || count > maxEvents {
		return nil, fmt.Errorf("events must be from 1 to %d", maxEvents)
	}
	ids, keys, err := ensureProjects(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("find projects: %w", err)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	g := NewGenerator(seed, count)
	a := newAnswers(g, logins)
	for done := 1; ; done++ {
		e := g.Next()
		if e == nil {
			break
		}
		a.add(e)
		if done%1_000_000 == 0 {
			progress(done)
		}
	}
	return describe(ctx, conn, g, a, seed, count, logins, ids, keys)
}

func describe(ctx context.Context, conn *pgx.Conn, g *Generator, a *answers, seed uint64, count int, logins bool, ids [projectCount]int64, keys [projectCount]string) (*Dataset, error) {
	d := &Dataset{Seed: seed, Events: count, Digest: g.Digest(), Logins: logins}
	if err := conn.QueryRow(ctx, `SELECT sum(pg_table_size(relid))::bigint FROM pg_partition_tree('events')`).Scan(&d.TableBytes); err != nil {
		return nil, err
	}
	var err error
	if d.Indexes, err = readIndexes(ctx, conn); err != nil {
		return nil, fmt.Errorf("read indexes: %w", err)
	}
	d.Checks, err = a.checks(ids, keys)
	return d, err
}

// vacuum makes every run start from the same state: visibility and statistics are set.
//
// VACUUM marks no page as visible to everyone while another session has a snapshot from
// before the load. A monitoring query that waited for the load to end is enough. Postgres
// then avoids answering from an index alone, and queries look far slower than they are.
// So this repeats until nearly all pages are marked. A few empty ones may never be.
func vacuum(ctx context.Context, conn *pgx.Conn) error {
	var pages, unmarked int64
	for attempt := range 10 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if _, err := conn.Exec(ctx, "VACUUM (ANALYZE) events"); err != nil {
			return err
		}
		err := conn.QueryRow(ctx, `SELECT coalesce(sum(relpages), 0)::bigint, coalesce(sum(relpages - relallvisible), 0)::bigint FROM pg_class
			WHERE relkind = 'r' AND oid IN (SELECT relid FROM pg_partition_tree('events'))`).Scan(&pages, &unmarked)
		if err != nil {
			return err
		}
		if unmarked*100 <= pages {
			return nil
		}
	}
	return fmt.Errorf("%d of %d pages are still not visible to everyone, so another session has an old snapshot", unmarked, pages)
}

func projectToken(project int) string { return fmt.Sprintf("bench_token_%d", project+1) }

func ensureProjects(ctx context.Context, databaseURL string) (ids [projectCount]int64, keys [projectCount]string, err error) {
	store, err := postgres.Open(ctx, databaseURL, 1, metrics.New())
	if err != nil {
		return ids, keys, err
	}
	defer store.Close()
	for p := range projectCount {
		keys[p] = fmt.Sprintf("bench_read_key_%d", p+1)
		if err := store.EnsureProject(ctx, fmt.Sprintf("Benchmark %d", p+1), projectToken(p), keys[p]); err != nil {
			return ids, keys, err
		}
	}
	active, err := store.ActiveKeys(ctx)
	for p := range projectCount {
		ids[p] = active[postgres.ReadKey][sha256.Sum256([]byte(keys[p]))]
	}
	return ids, keys, err
}
