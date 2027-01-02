package clickhouse

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

//go:embed activity.sql
var activitySchema string

// activitySQL makes the rows of the table activity from events.
const activitySQL = `
SELECT project_id, ` + weekSQL + ` AS week, distinct_id,
    groupBitOr(toUInt8(bitShiftLeft(1, toDayOfWeek(timestamp) - 1))) AS days, groupUniqArray(toString(event)) AS names
FROM events_v2`

// The view adds the events of each INSERT to the table activity. The table activity_filled
// lists the months whose older events were added too, and allMonths once none is left.
const (
	activityViewSQL = `CREATE MATERIALIZED VIEW IF NOT EXISTS activity_view TO activity AS` + activitySQL + `
GROUP BY project_id, week, distinct_id`
	activityFilledSQL = `CREATE TABLE IF NOT EXISTS activity_filled (month String) ENGINE = MergeTree ORDER BY month
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1`
	allMonths = "all"
	// How long to wait until other copies have a part of a month, which is large.
	fillTimeout = 5 * time.Minute
)

// markIfEmpty marks all months as filled if there are no events. The view, which must exist,
// sees everything from the first event on, so nothing is left to add.
func (s *Store) markIfEmpty(ctx context.Context) error {
	if events, err := s.Count(ctx); err != nil || events > 0 {
		return err
	}
	filled, err := s.filledMonths(ctx)
	if err != nil || filled[allMonths] {
		return err
	}
	return s.markFilled(ctx, allMonths)
}

// ActivityFilled reports whether the table activity covers all events. It asks ClickHouse
// until it does, because another server may fill it.
func (s *Store) ActivityFilled(ctx context.Context) (bool, error) {
	if s.activityFilled.Load() {
		return true, nil
	}
	// A server can answer queries before another one creates the tables of its version.
	var tables uint64
	if err := s.on(ctx, func(conn driver.Conn) error {
		return conn.QueryRow(ctx, `SELECT count() FROM system.tables
			WHERE database = currentDatabase() AND name = 'activity_filled'`).Scan(&tables)
	}); err != nil || tables == 0 {
		return false, err
	}
	filled, err := s.filledMonths(ctx)
	if err != nil || !filled[allMonths] {
		return false, err
	}
	s.activityFilled.Store(true)
	return true, nil
}

func (s *Store) filledMonths(ctx context.Context) (map[string]bool, error) {
	var months []string
	err := s.on(ctx, func(conn driver.Conn) (err error) {
		months, err = collect(ctx, conn, func(rows driver.Rows) (m string, err error) { return m, rows.Scan(&m) },
			"SELECT month FROM activity_filled")
		return err
	})
	filled := make(map[string]bool, len(months))
	for _, m := range months {
		filled[m] = true
	}
	return filled, err
}

func (s *Store) markFilled(ctx context.Context, month string) error {
	return s.fill(ctx, "INSERT INTO activity_filled VALUES ($1)", month)
}

// FillActivity adds the events that were stored before the view was there. Events can be
// inserted meanwhile. It goes month by month, so it can be stopped and called again.
func (s *Store) FillActivity(ctx context.Context) error {
	if done, err := s.ActivityFilled(ctx); err != nil || done {
		return err
	}
	filled, err := s.filledMonths(ctx)
	if err != nil {
		return err
	}
	var months []string
	err = s.on(ctx, func(conn driver.Conn) (err error) {
		months, err = collect(ctx, conn, func(rows driver.Rows) (id string, err error) { return id, rows.Scan(&id) },
			`SELECT DISTINCT partition_id FROM system.parts
			WHERE active AND database = currentDatabase() AND table = 'events_v2' ORDER BY partition_id`)
		return err
	})
	if err != nil {
		return err
	}
	for i, month := range months {
		if filled[month] {
			continue
		}
		slog.Info("adding events to the table for weekly users and retention", "month", month, "number", i+1, "of", len(months))
		if err := s.fill(ctx, "INSERT INTO activity (project_id, week, distinct_id, days, names)"+activitySQL+`
			WHERE _partition_id = $1 GROUP BY project_id, week, distinct_id`, month); err != nil {
			return fmt.Errorf("month %s: %w", month, err)
		}
		if err := s.markFilled(ctx, month); err != nil {
			return err
		}
	}
	if err := s.markFilled(ctx, allMonths); err != nil {
		return err
	}
	slog.Info("weekly users and retention are fast from now on")
	return nil
}

// fill runs an INSERT that every copy that is up must have before the next step.
func (s *Store) fill(ctx context.Context, sql, month string) error {
	n, settings, err := s.writer(ctx)
	if err != nil {
		return err
	}
	if s.Copied() {
		settings["insert_quorum_timeout"] = fillTimeout.Milliseconds()
	}
	// Leave most of the CPU and memory to copying and queries.
	settings["max_threads"], settings["max_insert_threads"] = 2, 1
	settings["max_bytes_before_external_group_by"] = 500 << 20
	return n.conn.Exec(clickhouse.Context(ctx, clickhouse.WithSettings(settings)), sql, month)
}

// usersPerWeekQuery is UsersPerWeekQuery without filters.
func usersPerWeekQuery(projectID int64, from, to time.Time) Query {
	// The first and the last week can count in part.
	first, last := postgres.WeekOf(from), postgres.WeekOf(to)
	const allDays = 1<<7 - 1
	fromFirst, untilLast := allDays&^daysBefore(from), daysBefore(to)
	return Query{`
SELECT events.week AS week, uniqExact(` + personSQL + `)
FROM activity AS events` + linkSQL + `
WHERE project_id = $1 AND events.week >= toDate32($2) AND events.week < toDate32($3)
    AND bitAnd(days, bitAnd(if(events.week = toDate32($2), $4, $5), if(events.week = toDate32($6), $7, $5))) != 0
GROUP BY week ORDER BY week`, []any{projectID, day(first), day(to), fromFirst, allDays, day(last), untilLast}}
}

// daysBefore has a bit for each day of a time's week that is before it.
func daysBefore(t time.Time) int {
	return 1<<int(t.Sub(postgres.WeekOf(t))/(24*time.Hour)) - 1
}

// retentionQuery is RetentionQuery without filters.
func retentionQuery(projectID int64, event string, from, to time.Time) Query {
	return Query{`
SELECT first_week, week, count() FROM (
    SELECT minIf(events.week, has(names, $4)) AS first_week, groupUniqArray(events.week) AS weeks
    FROM activity AS events` + linkSQL + `
    WHERE project_id = $1 AND events.week < toDate32($3) AND (has(names, $4) OR events.week >= toDate32($2))
    GROUP BY ` + personSQL + `
    HAVING countIf(has(names, $4)) > 0 AND first_week >= toDate32($2)
) ARRAY JOIN weeks AS week
WHERE week >= first_week
GROUP BY first_week, week`, []any{projectID, day(from), day(to), event}}
}
