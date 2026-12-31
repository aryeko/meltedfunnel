package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aryeko/meltedfunnel/internal/people"
)

// An event counts as copied for as long as ClickHouse has it, so that the worker can compare
// both databases. A deletion therefore goes through the worker, between two batches:
// StartExpiring saves how many events will go, and FinishDeleting stops counting them. In
// between, ClickHouse can have any part of them, and the deletion is repeated after a crash.

// FirstKept returns the start of the oldest month that is kept: the current one and as many
// before it as months says. With 0, everything is kept, and it returns the zero time.
func FirstKept(now time.Time, months int) time.Time {
	if months == 0 {
		return time.Time{}
	}
	now = now.UTC()
	return time.Date(now.Year(), now.Month()-time.Month(months), 1, 0, 0, 0, 0, time.UTC)
}

// Expired reports whether an event is too old to be kept from a time on. One from the
// future, because a clock was wrong, is as old as its arrival.
func (e *Event) Expired(from time.Time) bool {
	return e.Timestamp.Before(from) || e.ReceivedAt.Before(from)
}

// Expiring returns from when on events are kept, and whether deleting older ones was started but
// not finished. Without a deletion so far, the time is in the year 1.
func (c *CopySource) Expiring(ctx context.Context) (from time.Time, unfinished bool, err error) {
	err = c.conn.QueryRow(ctx, `SELECT events_from, deleting IS NOT NULL AND NOT EXISTS (
		SELECT FROM deletions WHERE started_at IS NOT NULL AND hidden_at IS NULL) FROM copy_state`).Scan(&from, &unfinished)
	return from, unfinished, err
}

// EventsFrom returns the first day whose events are kept, or the year 1 if none were deleted.
func (s *Store) EventsFrom(ctx context.Context) (from time.Time, err error) {
	err = s.pool.QueryRow(ctx, `SELECT events_from FROM copy_state`).Scan(&from)
	return from, err
}

// StartExpiring records that ClickHouse is about to lose this many events, all those before a
// time. No batch may be unfinished.
func (c *CopySource) StartExpiring(ctx context.Context, from time.Time, events uint64) error {
	done, err := c.conn.Exec(ctx, `UPDATE copy_state SET events_from = $1::date, deleting = $2
		WHERE copying_below IS NULL AND deleting IS NULL`, from, events)
	if err == nil && done.RowsAffected() == 0 {
		err = errors.New("a batch or a deletion is unfinished")
	}
	return err
}

// DeleteExpired deletes the copied events before a time. A hash of a deleted ID has no use any
// more once all events from before its deletion are too old.
func (c *CopySource) DeleteExpired(ctx context.Context, from time.Time) error {
	if err := c.deleteCopied(ctx, `(timestamp < $1 OR received_at < $1)`, from); err != nil {
		return err
	}
	_, err := c.conn.Exec(ctx, `DELETE FROM deleted_ids WHERE deleted_at < $1`, from)
	return err
}

// deleteCopied deletes copied events from all partitions, one after another: nothing can be
// copied while a transaction is open that has deleted something.
func (c *CopySource) deleteCopied(ctx context.Context, where string, args ...any) error {
	rows, err := c.conn.Query(ctx, `SELECT relid::regclass::text FROM pg_partition_tree('events') WHERE isleaf`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := c.conn.Exec(ctx, `DELETE FROM `+name+` WHERE `+where+`
			AND stored_xid < (SELECT copied_below FROM copy_state)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// FinishDeleting records that ClickHouse has lost the events of the unfinished deletion.
func (c *CopySource) FinishDeleting(ctx context.Context) error {
	return finishDeleting(ctx, c.conn)
}

func finishDeleting(ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}) error {
	_, err := db.Exec(ctx, `UPDATE copy_state SET copied = copied - deleting, deleting = NULL WHERE deleting IS NOT NULL`)
	return err
}

// Deleting returns how many events the unfinished deletion removes, or 0 without one.
func (c *CopySource) Deleting(ctx context.Context) (events uint64, err error) {
	err = c.conn.QueryRow(ctx, `SELECT coalesce(deleting, 0) FROM copy_state`).Scan(&events)
	return events, err
}

// Person is someone with links, and all their IDs.
type Person struct {
	people.ID
	IDs []string
}

// People returns the persons with links that come after one, in a fixed order.
func (c *CopySource) People(ctx context.Context, after people.ID, limit int) ([]Person, error) {
	rows, err := c.conn.Query(ctx, `
		SELECT project_id, person_id, array_agg(distinct_id) FROM person_links
		WHERE (project_id, person_id) > ($1, $2)
		GROUP BY project_id, person_id ORDER BY project_id, person_id LIMIT $3`, after.ProjectID, after.DistinctID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (p Person, err error) {
		err = row.Scan(&p.ProjectID, &p.DistinctID, &p.IDs)
		p.IDs = append(p.IDs, p.DistinctID)
		return p, err
	})
}

// ForgetPeople deletes the links of persons, except of those with events that are not copied yet.
// It returns how many persons it forgot.
func (c *CopySource) ForgetPeople(ctx context.Context, persons []people.ID) (forgotten int, err error) {
	projects, ids := make([]int64, len(persons)), make([]string, len(persons))
	for i, p := range persons {
		projects[i], ids[i] = p.ProjectID, p.DistinctID
	}
	err = c.conn.QueryRow(ctx, `
		WITH waiting AS (
			SELECT e.project_id, coalesce(l.person_id, e.distinct_id) AS person_id
			FROM events e LEFT JOIN person_links l USING (project_id, distinct_id)
			WHERE e.stored_xid >= (SELECT copied_below FROM copy_state) AND e.stored_xid > '0'
		), deleted AS (
			DELETE FROM person_links
			WHERE (project_id, person_id) IN (SELECT * FROM unnest($1::bigint[], $2::text[]))
				AND (project_id, person_id) NOT IN (SELECT project_id, person_id FROM waiting)
			RETURNING project_id, person_id
		)
		SELECT count(DISTINCT (project_id, person_id)) FROM deleted`, projects, ids).Scan(&forgotten)
	return forgotten, err
}

// WipedAt returns when hidden rows were last removed from ClickHouse's files.
func (c *CopySource) WipedAt(ctx context.Context) (at time.Time, err error) {
	err = c.conn.QueryRow(ctx, `SELECT wiped_at FROM copy_state`).Scan(&at)
	return at, err
}
