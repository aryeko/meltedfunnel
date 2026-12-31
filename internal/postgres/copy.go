package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Batches of events to copy. Old events have no transaction number, so their batches are
// ranges of a partition's pages: 128 MB, which holds about 400,000 of the benchmark's
// events. The size of a batch limits what is copied again after a crash.
const (
	maxBatchEvents = 500_000
	maxBatchPages  = 16_384
)

// copyLock is held by the one worker that copies, whichever server it runs in.
const copyLock = `hashtext('meltedfunnel copying')`

// ErrCopying means that another worker is copying events from this database.
var ErrCopying = errors.New("a server is copying events from this database")

// ClickHouse stores times from 1900 on, and its Go client up to 2262. An event with a
// wrong clock outside of that gets the nearest time.
var (
	FirstTime = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	LastTime  = time.Date(2262, 4, 11, 0, 0, 0, 0, time.UTC)
)

const copiedTimeSQL = `greatest(least(timestamp, '2262-04-11Z'), '1900-01-01Z')`

// Batch is a range of events to copy. An unfinished batch is copied again with the same
// range and the same token, by which ClickHouse recognizes what it already has.
type Batch struct {
	Token string
	Old   bool // from before copying existed
	Full  bool // there is probably more to copy

	number   int64
	from, to uint64 // transactions, or pages of partition
	table    string
}

// CopySource reads the events to copy, over its own connection. One exists at a time.
type CopySource struct {
	store *Store
	conn  *pgx.Conn
}

// OpenCopySource returns ErrCopying if another worker has it open. Losing the connection
// gives the source up.
func (s *Store) OpenCopySource(ctx context.Context) (*CopySource, error) {
	cfg := s.pool.Config().ConnConfig.Copy()
	// A batch's range must survive a crash, or it could be copied again as another one.
	cfg.RuntimeParams["synchronous_commit"] = "on"
	// The blocks of a repeated batch must hold the same events, so their order must not
	// depend on which of several processes was faster.
	cfg.RuntimeParams["max_parallel_workers_per_gather"] = "0"
	// See collect for why no statement stays prepared.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	var free bool
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+copyLock+`)`).Scan(&free)
	if err == nil && !free {
		err = ErrCopying
	}
	if err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return &CopySource{store: s, conn: conn}, nil
}

// Close lets another worker copy.
func (c *CopySource) Close(ctx context.Context) { c.conn.Close(ctx) }

// Copied returns how many events ClickHouse must have, and whether a batch is unfinished,
// in which case it can have more.
func (c *CopySource) Copied(ctx context.Context) (events uint64, unfinished bool, err error) {
	err = c.conn.QueryRow(ctx, `SELECT copied, copying_below IS NOT NULL
		OR EXISTS (SELECT FROM copy_old_weeks WHERE to_page IS NOT NULL) FROM copy_state`).Scan(&events, &unfinished)
	return events, unfinished, err
}

// Unfinished returns the batch that was started but not finished, or nil.
func (c *CopySource) Unfinished(ctx context.Context) (*Batch, error) {
	b := &Batch{Full: true}
	err := c.conn.QueryRow(ctx, `
		SELECT copy_id || ':' || batch, batch, copied_below, copying_below
		FROM copy_state WHERE copying_below IS NOT NULL`).Scan(&b.Token, &b.number, &b.from, &b.to)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return b, err
	}
	b.Old = true
	err = c.conn.QueryRow(ctx, `
		SELECT copy_id || ':' || batch, batch, partition, next_page, to_page
		FROM copy_state, copy_old_weeks WHERE to_page IS NOT NULL`).Scan(&b.Token, &b.number, &b.table, &b.from, &b.to)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// OldestNew returns when the first event that has a transaction number and is not copied yet
// was received, or the zero time if there is none.
func (c *CopySource) OldestNew(ctx context.Context) (time.Time, error) {
	var from uint64
	if err := c.conn.QueryRow(ctx, `SELECT copied_below FROM copy_state`).Scan(&from); err != nil {
		return time.Time{}, err
	}
	return c.oldestFrom(ctx, from)
}

func (c *CopySource) oldestFrom(ctx context.Context, transaction uint64) (time.Time, error) {
	var received time.Time
	err := c.conn.QueryRow(ctx, `
		SELECT received_at FROM events WHERE stored_xid >= $1 AND stored_xid > '0'
		ORDER BY stored_xid LIMIT 1`, transaction).Scan(&received)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return received, err
}

// NextNew starts a batch of events that have a transaction number, or returns nil if there
// are none. A transaction can commit after a later one, so the batch ends below the oldest
// one that still runs: nothing new can appear there.
//
// It also returns when the first event that is not copied yet was received.
func (c *CopySource) NextNew(ctx context.Context) (*Batch, time.Time, error) {
	b := &Batch{}
	if err := c.conn.QueryRow(ctx, `SELECT copied_below, pg_snapshot_xmin(pg_current_snapshot()) FROM copy_state`).
		Scan(&b.from, &b.to); err != nil {
		return nil, time.Time{}, err
	}
	if b.to < b.from {
		return nil, time.Time{}, fmt.Errorf("transaction %d is running, but %d is already copied: was this database restored? See docs/step-4", b.to, b.from)
	}
	oldest, err := c.oldestFrom(ctx, b.from)
	if err != nil || oldest.IsZero() {
		return nil, oldest, err
	}
	var end uint64
	err = c.conn.QueryRow(ctx, `
		SELECT stored_xid FROM events WHERE stored_xid >= $1 AND stored_xid < $2 AND stored_xid > '0'
		ORDER BY stored_xid OFFSET $3 LIMIT 1`, b.from, b.to, maxBatchEvents).Scan(&end)
	switch {
	case err == nil:
		b.to, b.Full = max(end, b.from+1), true // one transaction is never split
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, oldest, err
	}
	if b.to == b.from {
		return nil, oldest, nil
	}
	if err := c.deleteLate(ctx, b.from, b.to); err != nil {
		return nil, oldest, fmt.Errorf("delete late events of deleted people: %w", err)
	}
	err = c.conn.QueryRow(ctx, `UPDATE copy_state SET batch = batch + 1, copying_below = $1
		RETURNING copy_id || ':' || batch, batch`, b.to).Scan(&b.Token, &b.number)
	return b, oldest, err
}

// NextOld starts a batch of events from before copying existed, or returns nil if all are
// copied.
func (c *CopySource) NextOld(ctx context.Context) (*Batch, error) {
	b := &Batch{Old: true, Full: true}
	err := pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			UPDATE copy_old_weeks SET to_page = least(next_page + $1, pages)
			WHERE partition = (SELECT min(partition) FROM copy_old_weeks)
			RETURNING partition, next_page, to_page`, maxBatchPages).Scan(&b.table, &b.from, &b.to); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `UPDATE copy_state SET batch = batch + 1
			RETURNING copy_id || ':' || batch, batch`).Scan(&b.Token, &b.number)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// Read calls f with every event of a batch, in the same order each time. The event is
// reused.
func (c *CopySource) Read(ctx context.Context, b *Batch, f func(*Event) error) error {
	const columns = `SELECT project_id, event, ` + copiedTimeSQL + `, received_at, uuid, distinct_id, properties FROM `
	var rows pgx.Rows
	var err error
	if b.Old {
		// A range of pages is read from its start to its end.
		rows, err = c.conn.Query(ctx, columns+pgx.Identifier{b.table}.Sanitize()+
			` WHERE stored_xid = '0' AND ctid >= $1::text::tid AND ctid < $2::text::tid`,
			fmt.Sprintf("(%d,0)", b.from), fmt.Sprintf("(%d,0)", b.to))
	} else {
		rows, err = c.conn.Query(ctx, columns+`events
			WHERE stored_xid >= $1 AND stored_xid < $2 AND stored_xid > '0'
			ORDER BY stored_xid, project_id, uuid, timestamp`, b.from, b.to)
	}
	if err != nil {
		return err
	}
	var e Event
	_, err = pgx.ForEachRow(rows, []any{&e.ProjectID, &e.Name, &e.Timestamp, &e.ReceivedAt, (*[16]byte)(&e.UUID), &e.DistinctID, &e.Properties},
		func() error { return f(&e) })
	return err
}

// Finish records that ClickHouse has all events of a batch, and applies its logins.
func (c *CopySource) Finish(ctx context.Context, b *Batch, events uint64) (results LinkResults, err error) {
	err = pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		if b.Old {
			if _, err := tx.Exec(ctx, `UPDATE copy_old_weeks SET next_page = to_page, to_page = NULL WHERE partition = $1`, b.table); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM copy_old_weeks WHERE next_page >= pages`); err != nil {
				return err
			}
		}
		var linked bool
		err := tx.QueryRow(ctx, `UPDATE copy_state SET copied = copied + $1,
			copied_below = coalesce(copying_below, copied_below), copying_below = NULL
			WHERE batch = $2 RETURNING logins_linked`, events, b.number).Scan(&linked)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("batch %d is not the last one", b.number)
		}
		if err != nil || b.Old || !linked {
			return err
		}
		logins, err := batchLogins(ctx, tx, b)
		if err != nil {
			return err
		}
		results, err = applyLogins(ctx, tx, logins)
		return err
	})
	return results, err
}

// WeekCount describes the copied events of one project and week. Two databases that have
// the same ones have the same events.
type WeekCount struct {
	ProjectID int64
	Week      time.Time
	Events    int64
	UUIDs     int64 // the second halves of all uuids, combined with XOR
}

// WeekCounts describes all copied events. No batch may be unfinished.
func (c *CopySource) WeekCounts(ctx context.Context) ([]WeekCount, error) {
	return WeekCounts(ctx, c.conn)
}

// WeekCounts describes all copied events. No batch may be unfinished.
func WeekCounts(ctx context.Context, conn *pgx.Conn) ([]WeekCount, error) {
	rows, err := conn.Query(ctx, `
		SELECT project_id, date_trunc('week', `+copiedTimeSQL+`, 'UTC'), count(*),
			bit_xor(substring(uuid_send(uuid) FROM 9)::bigint)
		FROM events WHERE stored_xid < (SELECT copied_below FROM copy_state)
		GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[WeekCount])
}

// WaitUntilCopied returns once ClickHouse has every event that is stored now, and every link.
func WaitUntilCopied(ctx context.Context, conn *pgx.Conn) error {
	for {
		var done bool
		err := conn.QueryRow(ctx, `
			SELECT NOT EXISTS (SELECT FROM copy_old_weeks) AND copying_below IS NULL
				AND deleting IS NULL AND logins_linked AND links_sent = links_version AND NOT EXISTS (
				SELECT FROM events WHERE stored_xid >= copied_below AND stored_xid > '0')
			FROM copy_state`).Scan(&done)
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Upgrading reports whether the tables of counted.sql still exist.
func (c *CopySource) Upgrading() bool { return c.store.counting.Load() }

// FinishUpgrade sends queries to ClickHouse and drops what they needed here. It returns
// false if a running query was in the way.
func (c *CopySource) FinishUpgrade(ctx context.Context) (bool, error) {
	c.store.answering.Store(false)
	return c.locked(ctx, func(tx pgx.Tx) (bool, error) {
		if err := dropCounted(ctx, tx); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE copy_state SET upgrading = false`); err != nil {
			return false, err
		}
		// Writers wait for the lock until the commit, and look at this afterwards.
		c.store.counting.Store(false)
		return true, nil
	}, func() { c.store.counting.Store(true) })
}

// WeeksBefore returns the weeks that have a partition and start before a time, oldest
// first.
func (c *CopySource) WeeksBefore(ctx context.Context, before time.Time) ([]time.Time, error) {
	return weeksBefore(ctx, c.conn, before)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func weeksBefore(ctx context.Context, q querier, before time.Time) ([]time.Time, error) {
	rows, err := q.Query(ctx, `SELECT relid::text FROM pg_partition_tree('events') WHERE isleaf ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	var weeks []time.Time
	for _, name := range names {
		week, err := time.Parse("2006_01_02", strings.TrimPrefix(name, "events_"))
		if err == nil && week.Before(before) { // events_default has no date
			weeks = append(weeks, week)
		}
	}
	return weeks, err
}

// CountWeek counts the copied events in a week's partition, without those of deleted people.
func (c *CopySource) CountWeek(ctx context.Context, week time.Time) (n uint64, err error) {
	err = c.conn.QueryRow(ctx, `SELECT count(*) FROM `+partitionName(week)+` AS e
		WHERE stored_xid < (SELECT copied_below FROM copy_state) AND NOT EXISTS (
			SELECT FROM (`+pendingSQL+`) AS d
			WHERE d.project_id = e.project_id AND d.distinct_id = e.distinct_id AND e.stored_xid < d.copied_below)`).Scan(&n)
	return n, err
}

// DropWeek drops a week's partition. The caller must know that ClickHouse has its copied
// events, and that no old ones are left to copy. It returns false if new ones have arrived
// or a running query was in the way. Later events of that week go to events_default.
func (c *CopySource) DropWeek(ctx context.Context, week time.Time) (bool, error) {
	return c.locked(ctx, func(tx pgx.Tx) (bool, error) {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM `+partitionName(week)+`
			WHERE stored_xid >= (SELECT copied_below FROM copy_state) AND stored_xid > '0')`).Scan(&waiting); err != nil || waiting {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE copy_state SET dropped_before = greatest(dropped_before, $1::date)`, week.AddDate(0, 0, 7)); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, `DROP TABLE `+partitionName(week))
		return err == nil, err
	}, nil)
}

// KeepFrom stops partitions from being created for weeks before a time, unless one still
// exists, and deletes copied events that events_default received before then.
func (c *CopySource) KeepFrom(ctx context.Context, from time.Time) error {
	return pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		if err := lockSchema(ctx, tx); err != nil {
			return err
		}
		weeks, err := weeksBefore(ctx, tx, from)
		if err != nil {
			return err
		}
		if len(weeks) == 0 {
			if _, err := tx.Exec(ctx, `UPDATE copy_state SET dropped_before = $1::date WHERE dropped_before < $1::date`, from); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM events_default
			WHERE received_at < $1 AND stored_xid < (SELECT copied_below FROM copy_state)`, from)
		return err
	})
}

// locked runs f while nobody else can use the events table, and commits if f returns true.
// Everyone who needs the table waits behind this lock, so it gives up after two seconds.
func (c *CopySource) locked(ctx context.Context, f func(pgx.Tx) (bool, error), undo func()) (done bool, err error) {
	tx, err := c.conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() {
		if !done {
			if undo != nil {
				undo()
			}
			tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if err := lockSchema(ctx, tx); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE events`); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" { // lock_not_available
			return false, nil
		}
		return false, err
	}
	ok, err := f(tx)
	if err != nil || !ok {
		return false, err
	}
	return true, tx.Commit(ctx)
}
