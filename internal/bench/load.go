package bench

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// maxEvents keeps each event's slice of time at least 1 ms wide.
const maxEvents = days * 24 * 60 * 60 * 1000

// Dataset describes what was loaded and holds the queries that check it.
type Dataset struct {
	Seed       uint64 `json:"seed"`
	Events     int    `json:"events"`
	Digest     string `json:"digest"`
	TableBytes int64  `json:"table_bytes"` // without indexes
	// RollupBytes is the size of both rollup tables with their indexes.
	RollupBytes int64   `json:"rollup_bytes"`
	Indexes     []Index `json:"indexes"`
	Checks      []Check `json:"checks"`
}

// ErrNotEmpty is returned when loading would delete events.
var ErrNotEmpty = errors.New("the events table is not empty")

// Load fills the events table with a dataset. It writes with COPY, not through the
// API, which would take hours for a large one. Existing events are deleted if
// replace is set. The table gets the named candidate indexes and loses the others.
func Load(ctx context.Context, databaseURL string, seed uint64, count int, indexes []string, replace bool, progress func(int)) (*Dataset, error) {
	if err := checkIndexNames(indexes); err != nil {
		return nil, err
	}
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

	g := NewGenerator(seed, count)
	a := newAnswers(g)
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM events)").Scan(&exists); err != nil {
			return err
		}
		if exists && !replace {
			return ErrNotEmpty
		}
		if err := postgres.CreateWeeks(ctx, tx, firstDay, firstDay.AddDate(0, 0, days)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "TRUNCATE events"); err != nil {
			return err
		}
		// Indexes are created before the rows, so they grow by inserts as they would
		// in use. Building them afterwards would pack them tighter.
		if err := setIndexes(ctx, tx, indexes); err != nil {
			return err
		}
		loaded := 0
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"events"},
			[]string{"project_id", "timestamp", "received_at", "uuid", "event", "distinct_id", "properties"},
			pgx.CopyFromFunc(func() ([]any, error) {
				e := g.Next()
				if e == nil {
					return nil, nil
				}
				a.add(e)
				if loaded++; loaded%1_000_000 == 0 {
					progress(loaded)
				}
				return []any{ids[e.Project], e.Timestamp, e.ReceivedAt, pgtype.UUID{Bytes: e.UUID, Valid: true},
					eventNames[e.Name], e.DistinctID(), e.Properties}, nil
			}))
		if err != nil {
			return err
		}
		return postgres.RebuildRollups(ctx, tx)
	})
	if err != nil {
		return nil, fmt.Errorf("load events: %w", err)
	}
	if err := vacuum(ctx, conn); err != nil {
		return nil, fmt.Errorf("vacuum: %w", err)
	}

	d := &Dataset{Seed: seed, Events: count, Digest: g.Digest()}
	if err := conn.QueryRow(ctx, `SELECT (SELECT sum(pg_table_size(relid))::bigint FROM pg_partition_tree('events')),
		pg_total_relation_size('daily_counts') + pg_total_relation_size('weekly_users')`).Scan(&d.TableBytes, &d.RollupBytes); err != nil {
		return nil, err
	}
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
		if _, err := conn.Exec(ctx, "VACUUM (ANALYZE) events, daily_counts, weekly_users"); err != nil {
			return err
		}
		err := conn.QueryRow(ctx, `SELECT coalesce(sum(relpages), 0)::bigint, coalesce(sum(relpages - relallvisible), 0)::bigint FROM pg_class
			WHERE relkind = 'r' AND (oid IN (SELECT relid FROM pg_partition_tree('events'))
				OR oid IN ('daily_counts'::regclass, 'weekly_users'::regclass))`).Scan(&pages, &unmarked)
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
	projects, err := store.ProjectsByReadKey(ctx)
	for p := range projectCount {
		ids[p] = projects[sha256.Sum256([]byte(keys[p]))]
	}
	return ids, keys, err
}
