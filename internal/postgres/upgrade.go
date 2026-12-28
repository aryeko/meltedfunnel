package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// createTables adds what is missing. Events from before step 4 have to be copied to
// ClickHouse, so they are listed for the copy worker. Events from before step 3 are also
// moved into partitions first, which can take a while.
func createTables(ctx context.Context, tx pgx.Tx) error {
	if err := lockSchema(ctx, tx); err != nil {
		return err
	}
	var unpartitioned, uncopied bool
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(bool_or(relkind = 'r'), false),
			coalesce(bool_or(relkind = 'p' AND NOT EXISTS (
				SELECT FROM pg_attribute WHERE attrelid = c.oid AND attname = 'stored_xid')), false)
		FROM pg_class c WHERE oid = to_regclass('events')`).Scan(&unpartitioned, &uncopied); err != nil {
		return err
	}
	switch {
	case unpartitioned:
		if err := partitionEvents(ctx, tx); err != nil {
			return fmt.Errorf("partition events: %w", err)
		}
	case uncopied:
		// A constant default is stored once, so this does not rewrite the table.
		if _, err := tx.Exec(ctx, `
			ALTER TABLE events ADD COLUMN stored_xid xid8 NOT NULL DEFAULT '0';
			ALTER TABLE events ALTER COLUMN stored_xid SET DEFAULT pg_current_xact_id()`); err != nil {
			return fmt.Errorf("add transaction numbers: %w", err)
		}
		if _, err := tx.Exec(ctx, schema); err != nil {
			return err
		}
	default:
		_, err := tx.Exec(ctx, schema)
		return err
	}
	if err := listOldWeeks(ctx, tx); err != nil {
		return fmt.Errorf("list old events: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE copy_state SET upgrading = EXISTS (SELECT FROM events)`); err != nil {
		return err
	}
	var upgrading bool
	if err := tx.QueryRow(ctx, `SELECT upgrading FROM copy_state`).Scan(&upgrading); err != nil || upgrading {
		return err
	}
	return dropCounted(ctx, tx)
}

// listOldWeeks lists every partition for the copy worker, with its size now. Events that
// are stored later have a transaction number, so they are not counted among the old ones
// even where they share a page.
func listOldWeeks(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		-- These can still move to another partition, so they are copied like new events.
		UPDATE events_default SET stored_xid = pg_current_xact_id() WHERE stored_xid = '0';
		INSERT INTO copy_old_weeks (partition, pages)
		SELECT relid::text, pg_relation_size(relid) / current_setting('block_size')::bigint
		FROM pg_partition_tree('events')
		WHERE isleaf AND relid <> 'events_default'::regclass AND pg_relation_size(relid) > 0`)
	return err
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
	if _, err := tx.Exec(ctx, schema+counted); err != nil {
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
		INSERT INTO events (project_id, timestamp, received_at, uuid, event, distinct_id, properties, stored_xid)
		SELECT project_id, timestamp, received_at, uuid, event, distinct_id, properties, '0' FROM events_unpartitioned;
		DROP TABLE events_unpartitioned`)
	if err != nil {
		return err
	}
	return rebuildRollups(ctx, tx)
}

// dropCounted removes everything that counted.sql creates.
func dropCounted(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		DROP INDEX IF EXISTS events_trend, events_unique_users, events_timeline;
		DROP TABLE IF EXISTS daily_counts, weekly_users`)
	return err
}

// StartLoad empties the events table for the benchmark's loader, which writes to it
// directly, and prepares partitions for from <= timestamp < to. No server may be running.
func StartLoad(ctx context.Context, tx pgx.Tx, from, to time.Time) error {
	if err := lockSchema(ctx, tx); err != nil {
		return err
	}
	var free bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+copyLock+`)`).Scan(&free); err != nil {
		return err
	}
	if !free {
		return ErrCopying
	}
	_, err := tx.Exec(ctx, `
		TRUNCATE events, person_links, copy_old_weeks, copy_state;
		INSERT INTO copy_state DEFAULT VALUES`)
	if err != nil {
		return err
	}
	if err := dropCounted(ctx, tx); err != nil {
		return err
	}
	return CreateWeeks(ctx, tx, from, to)
}

// FinishLoad lists the loaded events for the copy worker. They must have stored_xid 0,
// because the worker cannot split the events of one transaction.
func FinishLoad(ctx context.Context, tx pgx.Tx) error { return listOldWeeks(ctx, tx) }

// FinishDirectLoad records events that a load stored in ClickHouse only. Without that, the
// worker refuses to copy to a ClickHouse that has events it does not know.
func FinishDirectLoad(ctx context.Context, tx pgx.Tx, events int) error {
	_, err := tx.Exec(ctx, `UPDATE copy_state SET copied = $1`, events)
	return err
}
