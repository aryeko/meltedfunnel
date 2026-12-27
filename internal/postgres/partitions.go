package postgres

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Weeks from firstWeek until maxAhead from now get their own partition. Events of any
// other week go to events_default, so clients with a wrong clock cannot create any number
// of partitions.
var firstWeek = time.Date(2020, 1, 6, 0, 0, 0, 0, time.UTC)

const maxAhead = 7 * 24 * time.Hour

func hasPartition(week, now time.Time) bool {
	return !week.Before(firstWeek) && !week.After(now.Add(maxAhead))
}

// partitions remembers which weeks have a partition, so that storing a batch asks
// Postgres only about new weeks.
type partitions struct {
	mu    sync.Mutex
	known map[time.Time]bool
}

// ensure creates the partitions that these events need. It must run outside the
// transaction that stores them: a new partition stays locked until its transaction ends.
func (p *partitions) ensure(ctx context.Context, conn *pgx.Conn, events []*Event) error {
	var missing []time.Time
	now := time.Now()
	p.mu.Lock()
	for _, e := range events {
		week := weekOf(e.Timestamp)
		if hasPartition(week, now) && !p.known[week] && !slices.Contains(missing, week) {
			missing = append(missing, week)
		}
	}
	p.mu.Unlock()
	for _, week := range missing {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return createWeek(ctx, tx, week) })
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.known[week] = true
		p.mu.Unlock()
	}
	return nil
}

// CreateWeeks creates a partition for every week that from <= timestamp < to touches.
func CreateWeeks(ctx context.Context, tx pgx.Tx, from, to time.Time) error {
	for week := weekOf(from); week.Before(to); week = week.AddDate(0, 0, 7) {
		if err := createWeek(ctx, tx, week); err != nil {
			return err
		}
	}
	return nil
}

// createWeek creates the partition of one week, unless it exists. Events of that week that
// came too early are in events_default. They move, because Postgres refuses a partition
// while the default one holds its rows.
func createWeek(ctx context.Context, tx pgx.Tx, week time.Time) error {
	if err := lockSchema(ctx, tx); err != nil {
		return err
	}
	name := "events_" + week.Format("2006_01_02")
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil || exists {
		return err
	}
	// CREATE TABLE ... PARTITION OF would wait for every running query on events, and
	// block new ones meanwhile. Attaching a finished table blocks only events_default. The
	// lock comes first, so that no early event is added between the move and the attaching.
	_, err := tx.Exec(ctx, fmt.Sprintf(`
		LOCK TABLE events_default;
		CREATE TABLE %[1]s (LIKE events INCLUDING ALL);
		WITH early AS (
			DELETE FROM events_default WHERE timestamp >= '%[2]s' AND timestamp < '%[3]s' RETURNING *
		) INSERT INTO %[1]s SELECT * FROM early;
		ALTER TABLE events ATTACH PARTITION %[1]s FOR VALUES FROM ('%[2]s') TO ('%[3]s')`,
		name, week.Format(time.RFC3339), week.AddDate(0, 0, 7).Format(time.RFC3339)))
	if err != nil {
		return fmt.Errorf("create partition %s: %w", name, err)
	}
	return nil
}

// partitionEvents moves the events of a database from before step 3 into partitions. It
// copies them, so it takes a while and needs as much free disk as they use.
func partitionEvents(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		ALTER TABLE events RENAME TO events_unpartitioned;
		DROP INDEX IF EXISTS events_trend, events_unique_users, events_project_uuid`)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, schema); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT date_trunc('week', timestamp, 'UTC') FROM events_unpartitioned`)
	if err != nil {
		return err
	}
	weeks, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return err
	}
	now := time.Now()
	for _, week := range weeks {
		if !hasPartition(week, now) {
			continue
		}
		if err := createWeek(ctx, tx, week.UTC()); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO events (project_id, timestamp, received_at, uuid, event, distinct_id, properties)
		SELECT project_id, timestamp, received_at, uuid, event, distinct_id, properties FROM events_unpartitioned;
		DROP TABLE events_unpartitioned`)
	return err
}

// weekOf returns the Monday, in UTC, of the week that a time is in.
func weekOf(t time.Time) time.Time { return monday(t.UTC().Truncate(24 * time.Hour)) }
