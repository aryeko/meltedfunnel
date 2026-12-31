package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A person is deleted by the copy worker, between two batches, like events that are too old: see
// expire.go. Queries ask ClickHouse, so the events leave that first. Finding them here takes
// seconds for each week, so they stay until the next night, see StartWiping. What stays for good is a hash of each ID and the time. An event of that ID from before then
// can still arrive, for example from a phone that was offline, and is deleted before it is copied.

// Deletion is a request to delete everyone who has one of some IDs.
type Deletion struct {
	ID          int64
	IDs         int   // how many IDs, once hidden with all other IDs of these people
	Events      int64 // how many events, or 0 until they are hidden
	RequestedAt time.Time
	HiddenAt    *time.Time // when nobody could query the events any more
	WipedAt     *time.Time // when they were wiped, see StartWiping
}

// deletedAtOnce is how many events one transaction deletes.
const deletedAtOnce = 1000

const deletionColumns = `id, ids, CASE WHEN hidden_at IS NULL THEN 0 ELSE events END, requested_at, hidden_at, wiped_at`

// RequestDeletion asks the copy worker to delete everyone who has one of these IDs in a project
// that exists.
func (s *Store) RequestDeletion(ctx context.Context, projectID int64, ids []string) (Deletion, error) {
	rows, err := s.pool.Query(ctx, `INSERT INTO deletions (project_id, distinct_ids, ids) VALUES ($1, $2, $3)
		RETURNING `+deletionColumns, projectID, ids, len(ids))
	if err != nil {
		return Deletion{}, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Deletion])
}

// Deletions returns the latest deletions of a project, the newest first.
func (s *Store) Deletions(ctx context.Context, projectID int64, limit int) ([]Deletion, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+deletionColumns+` FROM deletions
		WHERE project_id = $1 ORDER BY id DESC LIMIT $2`, projectID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Deletion])
}

// DueDeletion is a deletion that the copy worker works on.
type DueDeletion struct {
	ID        int64
	ProjectID int64
	IDs       []string // all IDs of these people
	Started   bool     // ClickHouse can have lost some of the events
}

// NextDeletion returns the deletion to do now, or nil if there is none.
func (c *CopySource) NextDeletion(ctx context.Context) (*DueDeletion, error) {
	var d DueDeletion
	err := c.conn.QueryRow(ctx, `SELECT id, project_id, distinct_ids, started_at IS NOT NULL FROM deletions
		WHERE hidden_at IS NULL ORDER BY started_at, id LIMIT 1`).Scan(&d.ID, &d.ProjectID, &d.IDs, &d.Started)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil || d.Started {
		return &d, err
	}
	// A person's first ID has a link to itself, unless it is the only one.
	err = c.conn.QueryRow(ctx, `
		WITH persons AS (
			SELECT person_id FROM person_links WHERE project_id = $1 AND distinct_id = ANY($2)
			UNION SELECT unnest($2::text[]))
		SELECT array_agg(id) FROM (
			SELECT person_id AS id FROM persons
			UNION SELECT distinct_id FROM person_links JOIN persons USING (person_id) WHERE project_id = $1) AS ids`,
		d.ProjectID, d.IDs).Scan(&d.IDs)
	return &d, err
}

// StartDeletion records that ClickHouse is about to lose this many events, all that were copied
// from these people. No batch may be unfinished.
func (c *CopySource) StartDeletion(ctx context.Context, d *DueDeletion, events uint64) error {
	return pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		done, err := tx.Exec(ctx, `UPDATE copy_state SET deleting = $1 WHERE copying_below IS NULL AND deleting IS NULL`, events)
		if err != nil {
			return err
		}
		if done.RowsAffected() == 0 {
			return errors.New("a batch or a deletion is unfinished")
		}
		if _, err := tx.Exec(ctx, `UPDATE deletions SET started_at = now(), distinct_ids = $2, ids = $3, events = $4,
			copied_below = (SELECT copied_below FROM copy_state) WHERE id = $1`,
			d.ID, d.IDs, len(d.IDs), events); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO deleted_ids (project_id, id_hash, deleted_at)
			SELECT $1, deleted_id_hash(deletion_key, $1, id), now() FROM copy_state, unnest($2::text[]) AS id
			ON CONFLICT (project_id, id_hash) DO UPDATE SET deleted_at = excluded.deleted_at`, d.ProjectID, d.IDs)
		return err
	})
}

// DeleteLinks deletes the links of a started deletion.
func (c *CopySource) DeleteLinks(ctx context.Context, d *DueDeletion) error {
	_, err := c.conn.Exec(ctx, `DELETE FROM person_links WHERE project_id = $1 AND distinct_id = ANY($2)`, d.ProjectID, d.IDs)
	return err
}

// FinishDeletion records that ClickHouse has lost the events of a started deletion.
func (c *CopySource) FinishDeletion(ctx context.Context, d *DueDeletion) error {
	return pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		if err := finishDeleting(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE deletions SET hidden_at = now() WHERE id = $1`, d.ID)
		return err
	})
}

// deleteLate deletes the events in a range of transactions that people sent before they were
// deleted. The range must not belong to a batch yet: a batch always has the same events.
func (c *CopySource) deleteLate(ctx context.Context, from, to uint64) error {
	var any bool
	if err := c.conn.QueryRow(ctx, `SELECT EXISTS (SELECT FROM deleted_ids)`).Scan(&any); err != nil || !any {
		return err
	}
	_, err := c.conn.Exec(ctx, `
		DELETE FROM events USING deleted_ids AS d
		WHERE stored_xid >= $1 AND stored_xid < $2 AND stored_xid > '0'
			AND d.project_id = events.project_id
			AND d.id_hash = deleted_id_hash((SELECT deletion_key FROM copy_state), events.project_id, events.distinct_id)
			AND (events.timestamp < d.deleted_at OR events.received_at < d.deleted_at)`, from, to)
	return err
}

// pendingSQL selects the IDs of hidden people whose events can still be in Postgres.
const pendingSQL = `SELECT project_id, unnest(distinct_ids) AS distinct_id, copied_below
	FROM deletions WHERE hidden_at IS NOT NULL AND wiped_at IS NULL`

// StartWiping returns the time of the database, deletes the events of everyone who was hidden
// before then, and frees their space. New rows overwrite it, and the files of a week go when
// Postgres no longer keeps that week. To rewrite them at once, VACUUM FULL would stop new events
// for as long as it takes.
func (s *Store) StartWiping(ctx context.Context) (at time.Time, err error) {
	var hidden bool
	err = s.pool.QueryRow(ctx, `SELECT now(), EXISTS (`+pendingSQL+`)`).Scan(&at, &hidden)
	if err != nil || !hidden {
		return at, err
	}
	if err := s.deleteHidden(ctx); err != nil {
		return at, fmt.Errorf("delete the events of deleted people: %w", err)
	}
	if err := s.waitForOlder(ctx); err != nil {
		return at, err
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return at, err
	}
	defer conn.Release()
	// As gentle as autovacuum, because it reads files that new events are written to.
	if _, err := conn.Exec(ctx, `SET vacuum_cost_delay = '2ms'`); err != nil {
		return at, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), `RESET vacuum_cost_delay`)
	for _, sql := range []string{"VACUUM events", "VACUUM person_links"} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return at, err
		}
	}
	return at, nil
}

// deleteHidden deletes the events of hidden people. No index finds them, so it reads every week.
// Nothing can be copied while a transaction is open that has deleted something, so it reads
// first, and then deletes a few at a time.
func (s *Store) deleteHidden(ctx context.Context) error {
	// An early event moves from the default partition to a new one when its week begins. So the
	// default one is read before the others are listed.
	if err := s.deleteHiddenFrom(ctx, "events_default"); err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT relid::regclass::text FROM pg_partition_tree('events')
		WHERE isleaf AND relid <> 'events_default'::regclass`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		err := s.deleteHiddenFrom(ctx, name)
		var gone *pgconn.PgError
		if errors.As(err, &gone) && gone.Code == "42P01" { // the week was dropped meanwhile
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) deleteHiddenFrom(ctx context.Context, partition string) error {
	type key struct {
		ProjectID int64
		UUID      [16]byte
		Timestamp time.Time
	}
	rows, err := s.pool.Query(ctx, `SELECT e.project_id, e.uuid, e.timestamp FROM `+partition+` AS e
		JOIN (`+pendingSQL+`) AS d USING (project_id, distinct_id) WHERE e.stored_xid < d.copied_below`)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[key])
	if err != nil {
		return err
	}
	for some := range slices.Chunk(keys, deletedAtOnce) {
		var batch pgx.Batch // one transaction
		for _, k := range some {
			batch.Queue(`DELETE FROM events WHERE project_id = $1 AND uuid = $2 AND timestamp = $3`, k.ProjectID, k.UUID, k.Timestamp)
		}
		if err := s.pool.SendBatch(ctx, &batch).Close(); err != nil {
			return err
		}
	}
	return nil
}

// waitForOlder waits until no transaction is left from before now. VACUUM keeps what such a
// transaction can still see.
func (s *Store) waitForOlder(ctx context.Context) error {
	var next string // every transaction so far has an earlier number
	if err := s.pool.QueryRow(ctx, `SELECT pg_snapshot_xmax(pg_current_snapshot())::text`).Scan(&next); err != nil {
		return err
	}
	for range 30 {
		var old bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE pid <> pg_backend_pid() AND age(backend_xmin) > age($1::text::xid8::xid))`, next).Scan(&old); err != nil || !old {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("a transaction in Postgres has been open since before a deletion")
}

// Wiped records that everything that was deleted before a time is wiped, and forgets the IDs of
// people who were deleted.
func (s *Store) Wiped(ctx context.Context, at time.Time) error {
	forgotten, err := s.pool.Exec(ctx, `UPDATE deletions SET wiped_at = now(), distinct_ids = '{}'
		WHERE hidden_at < $1 AND wiped_at IS NULL`, at)
	if err != nil {
		return err
	}
	if forgotten.RowsAffected() > 0 {
		// This table is small, so its file can be written again.
		if _, err := s.pool.Exec(ctx, `VACUUM FULL deletions`); err != nil {
			return err
		}
	}
	_, err = s.pool.Exec(ctx, `UPDATE copy_state SET wiped_at = $1`, at)
	return err
}
