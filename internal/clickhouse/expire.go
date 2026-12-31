package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	keptSQL    = `timestamp >= toDateTime64($1, 6, 'UTC') AND received_at >= toDateTime64($1, 6, 'UTC')`
	lateSQL    = `timestamp >= toDateTime64($1, 6, 'UTC') AND received_at < toDateTime64($1, 6, 'UTC')`
	expiredSQL = `NOT (` + keptSQL + `)`
)

// HasMonthsBefore reports whether there are events of months before the one that starts at a
// time. It reads no events.
func (s *Store) HasMonthsBefore(ctx context.Context, from time.Time) (bool, error) {
	months, err := s.monthsBefore(ctx, from)
	return len(months) > 0, err
}

func (s *Store) monthsBefore(ctx context.Context, from time.Time) ([]string, error) {
	return collectOn(ctx, s, func(rows driver.Rows) (id string, err error) { return id, rows.Scan(&id) },
		`SELECT DISTINCT partition_id FROM system.parts
		WHERE active AND database = currentDatabase() AND table = 'events_v2' AND partition_id < $1
		ORDER BY partition_id`, from.UTC().Format("200601"))
}

// CountExpired counts the events that Expire would delete.
func (s *Store) CountExpired(ctx context.Context, from time.Time) (n uint64, err error) {
	err = s.on(ctx, func(conn driver.Conn) error {
		return conn.QueryRow(ctx, "SELECT count() FROM events_v2 WHERE "+expiredSQL, day(from)).Scan(&n)
	})
	return n, err
}

// Expire deletes all events before a time, which must be the start of a month in UTC, and all
// that were received before it: a wrong clock can put those in the future. The table activity
// must be filled, and nothing else may write meanwhile. After an error, it can be repeated.
func (s *Store) Expire(ctx context.Context, from time.Time) error {
	late, err := collectOn(ctx, s, func(rows driver.Rows) (week time.Time, err error) { return week, rows.Scan(&week) },
		`SELECT DISTINCT `+weekSQL+` FROM events_v2 WHERE `+lateSQL, day(from))
	if err != nil {
		return err
	}
	// The events say which weeks lose some, so these weeks must be right before the events go.
	first := postgres.WeekOf(from)
	if !first.Equal(from) && !slices.ContainsFunc(late, first.Equal) {
		late = append(late, first) // it began in the month before
	}
	if err := s.change(ctx, "activity", "DELETE FROM activity WHERE week < toDate32($1)", day(from)); err != nil {
		return fmt.Errorf("delete old weeks: %w", err)
	}
	for _, week := range late {
		if err := s.recountWeek(ctx, week, from); err != nil {
			return fmt.Errorf("count the week of %s again: %w", day(week), err)
		}
	}
	months, err := s.monthsBefore(ctx, from)
	if err != nil {
		return err
	}
	for _, month := range months {
		if err := s.change(ctx, "events_v2", "ALTER TABLE events_v2 DROP PARTITION ID $1", month); err != nil {
			return fmt.Errorf("drop month %s: %w", month, err)
		}
	}
	left, err := s.CountExpired(ctx, from)
	if err != nil || left == 0 {
		return err
	}
	return s.change(ctx, "events_v2", "DELETE FROM events_v2 WHERE "+expiredSQL, day(from))
}

// recountWeek makes the rows of one week in the table activity again, from the events that are
// kept from a time on.
func (s *Store) recountWeek(ctx context.Context, week, from time.Time) error {
	if err := s.change(ctx, "activity", "DELETE FROM activity WHERE week = toDate32($1)", day(week)); err != nil {
		return err
	}
	n, settings, err := s.writer(ctx)
	if err != nil {
		return err
	}
	if s.Copied() {
		settings["insert_quorum_timeout"] = fillTimeout.Milliseconds()
	}
	return n.conn.Exec(clickhouse.Context(ctx, clickhouse.WithSettings(settings)), "INSERT INTO activity (project_id, week, distinct_id, days, names)"+activitySQL+`
		WHERE `+keptSQL+` AND timestamp >= toDateTime64($2, 6, 'UTC') AND timestamp < toDateTime64($3, 6, 'UTC')
		GROUP BY project_id, week, distinct_id`, day(from), day(week), day(week.AddDate(0, 0, 7)))
}

// Active returns which of these IDs have events. The table activity must be filled.
func (s *Store) Active(ctx context.Context, ids []people.ID) (map[people.ID]bool, error) {
	table, err := ext.NewTable("ids", ext.Column("project_id", "UInt64"), ext.Column("distinct_id", "String"))
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := table.Append(uint64(id.ProjectID), id.DistinctID); err != nil {
			return nil, err
		}
	}
	found, err := collectOn(clickhouse.Context(ctx, clickhouse.WithExternalTable(table)), s, func(rows driver.Rows) (id people.ID, err error) {
		var project uint64
		err = rows.Scan(&project, &id.DistinctID)
		id.ProjectID = int64(project)
		return id, err
	}, `SELECT DISTINCT project_id, distinct_id FROM activity
		WHERE (project_id, distinct_id) IN (SELECT project_id, distinct_id FROM ids)`)
	active := make(map[people.ID]bool, len(found))
	for _, id := range found {
		active[id] = true
	}
	return active, err
}

// DELETE only hides rows: they stay in the files until ClickHouse merges these, which it may
// never do for large ones. Wipe rewrites every file that has hidden rows, one month at a time. It
// passes the work for each month to do, which must call it. Events can be inserted meanwhile, but
// a DELETE would wait for the month.
func (s *Store) Wipe(ctx context.Context, do func(rewrite func() error) error) error {
	type partition struct{ table, id string }
	partitions, err := collectOn(ctx, s, func(rows driver.Rows) (p partition, err error) { return p, rows.Scan(&p.table, &p.id) },
		`SELECT DISTINCT table, partition_id FROM system.parts
		WHERE active AND database = currentDatabase() AND has_lightweight_delete ORDER BY table, partition_id`)
	if err != nil {
		return err
	}
	for _, p := range partitions {
		if err := do(func() error { return s.wipePartition(ctx, p.table, p.id) }); err != nil {
			return fmt.Errorf("wipe %s of %s: %w", p.id, p.table, err)
		}
	}
	return nil
}

// wipePartition rewrites at most two files at once, or queries would have to share the CPUs with
// up to 13. The setting says how many of the places for merges must be free for the next file.
func (s *Store) wipePartition(ctx context.Context, table, id string) (err error) {
	writer, _, err := s.writer(ctx)
	if err != nil {
		return err
	}
	nodes := s.upWith(writer)
	for _, n := range nodes { // copies do not share this setting
		if err := n.limitWiping(ctx, table); err != nil {
			return err
		}
		defer func() {
			reset := n.conn.Exec(context.WithoutCancel(ctx), "ALTER TABLE "+table+" RESET SETTING "+wipeSetting)
			err = errors.Join(err, reset)
		}()
	}
	if err := nodes[0].conn.Exec(ctx, "ALTER TABLE "+table+" APPLY DELETED MASK IN PARTITION ID $1", id); err != nil {
		return err
	}
	return waitForCopies(ctx, nodes, table)
}

const wipeSetting = "number_of_free_entries_in_pool_to_execute_mutation"

func (n *node) limitWiping(ctx context.Context, table string) error {
	var places float64
	if err := n.conn.QueryRow(ctx, `SELECT arrayProduct(groupArray(toFloat64(value))) FROM system.server_settings
		WHERE name IN ('background_pool_size', 'background_merges_mutations_concurrency_ratio')`).Scan(&places); err != nil {
		return err
	}
	return n.conn.Exec(ctx, fmt.Sprintf("ALTER TABLE %s MODIFY SETTING %s = %d", table, wipeSetting, max(int(places)-1, 0)))
}

// Hidden returns how many files still have deleted rows.
func (s *Store) Hidden(ctx context.Context) (files uint64, err error) {
	err = s.on(ctx, func(conn driver.Conn) error {
		return conn.QueryRow(ctx, `SELECT count() FROM system.parts
			WHERE active AND database = currentDatabase() AND has_lightweight_delete`).Scan(&files)
	})
	return files, err
}

// waitForMutation waits until a server has rewritten a table's files for one change. ClickHouse
// can wait by itself, but the connection gives up after five minutes without an answer.
func (n *node) waitForMutation(ctx context.Context, table, id string) error {
	for {
		var done uint64
		var problem string
		// A copy can hear of the change a moment later.
		if err := n.conn.QueryRow(ctx, `SELECT countIf(is_done), max(latest_fail_reason) FROM system.mutations
			WHERE database = currentDatabase() AND table = $1 AND mutation_id = $2`, table, id).Scan(&done, &problem); err != nil {
			return err
		}
		if done > 0 {
			return nil
		}
		if problem != "" {
			return errors.New(problem)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
