package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/backup"
)

// backupTables are the tables in a backup, in an order that foreign keys allow. Events are not
// among them, because ClickHouse has every event that counts as copied. Sessions are left out, so
// that nobody is logged in after a restore.
var backupTables = []string{
	"projects", "project_keys", "admin", "dashboards", "insights", "deletions", "deleted_ids", "person_links", "copy_state",
}

// Snapshot shows the database as it was at one moment, while others change it.
type Snapshot struct {
	Copied uint64 // how many events ClickHouse had then
	At     time.Time
	// Before the first event that ClickHouse did not have was received.
	WaitingFrom time.Time

	tx pgx.Tx
}

// Snapshot opens a snapshot of now, for a backup. Nothing may be on its way to ClickHouse: no
// batch, no links and no deletion. The transaction only reads, so new events are copied while
// it is open.
func (c *CopySource) Snapshot(ctx context.Context) (_ *Snapshot, err error) {
	tx, err := c.store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	s := &Snapshot{tx: tx}
	var quiet bool
	err = tx.QueryRow(ctx, `SELECT now(), copied, copying_below IS NULL AND deleting IS NULL AND logins_linked
			AND links_sent = links_version AND NOT upgrading AND NOT EXISTS (SELECT FROM copy_old_weeks)
		FROM copy_state`).Scan(&s.At, &s.Copied, &quiet)
	if err == nil && !quiet {
		err = errors.New("the two databases are not in step")
	}
	if err == nil {
		// An open transaction can hold an event that arrived a bit earlier.
		err = tx.QueryRow(ctx, `SELECT coalesce((SELECT received_at FROM events
				WHERE stored_xid >= (SELECT copied_below FROM copy_state) AND stored_xid > '0'
				ORDER BY stored_xid LIMIT 1), now()) - interval '1 minute'`).Scan(&s.WaitingFrom)
	}
	if err != nil {
		s.Close(ctx)
		return nil, err
	}
	return s, nil
}

// Close ends the snapshot.
func (s *Snapshot) Close(ctx context.Context) { s.tx.Rollback(context.WithoutCancel(ctx)) }

// Write writes each table as CSV, with the names of its columns first, to what create returns.
func (s *Snapshot) Write(ctx context.Context, create func(table string) (io.WriteCloser, error)) error {
	for _, table := range backupTables {
		w, err := create(table)
		if err != nil {
			return err
		}
		_, err = s.tx.Conn().PgConn().CopyTo(ctx, w, `COPY `+table+` TO STDOUT (FORMAT csv, HEADER)`)
		if err := errors.Join(err, w.Close()); err != nil {
			return fmt.Errorf("back up %s: %w", table, err)
		}
	}
	return nil
}

// DeletedPeople returns the hashes of all IDs that were deleted.
func (s *Store) DeletedPeople(ctx context.Context) (backup.DeletedPeople, error) {
	rows, err := s.pool.Query(ctx, `SELECT project_id, id_hash, deleted_at FROM deleted_ids`)
	if err != nil {
		return nil, err
	}
	people := backup.DeletedPeople{}
	var project int64
	var hash []byte
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&project, &hash, &at}, func() error {
		id := backup.DeletedID{ProjectID: project}
		if copy(id.Hash[:], hash) != len(hash) || len(hash) != len(id.Hash) {
			return errors.New("the hash of a deleted ID has the wrong length")
		}
		people[id] = at
		return nil
	})
	return people, err
}
