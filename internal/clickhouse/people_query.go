package clickhouse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/metrics"
)

// MaxFunnelSteps is how many steps a funnel can have. ClickHouse allows 32.
const MaxFunnelSteps = 10

// funnelTimeSQL is microseconds since 1900, the first time that an event can have.
// windowFunnel takes only whole numbers that are not negative.
const funnelTimeSQL = `toUInt64(toUnixTimestamp64Micro(timestamp) + 2208988800000000)`

// FunnelSQL counts people by the last step they reached. strict_once keeps one event from
// counting as two steps, if a step is there twice. It takes the arguments of FunnelArgs.
func FunnelSQL(steps []string, window time.Duration) string {
	conditions, names := make([]string, len(steps)), make([]string, len(steps))
	for i := range steps {
		names[i] = fmt.Sprintf("$%d", i+4)
		conditions[i] = "event = " + names[i]
	}
	return fmt.Sprintf(`
SELECT reached, count() FROM (
    SELECT windowFunnel(%d, 'strict_once')(%s, %s) AS reached
    FROM events%s
    WHERE project_id = $1 AND event IN (%s) AND toDate32(timestamp) >= toDate32($2) AND toDate32(timestamp) < toDate32($3)
    GROUP BY %s
) GROUP BY reached`, window.Microseconds(), funnelTimeSQL, strings.Join(conditions, ", "), linkSQL,
		strings.Join(names, ", "), personSQL)
}

// FunnelArgs are the arguments of FunnelSQL.
func FunnelArgs(projectID int64, steps []string, from, to time.Time) []any {
	args := []any{projectID, day(from), day(to)}
	for _, step := range steps {
		args = append(args, step)
	}
	return args
}

// Funnel returns how many people reached each step: they did all steps up to it in order,
// within a time that starts at the first one. Only events with from <= timestamp < to count,
// which must be midnight in UTC.
func (s *Store) Funnel(ctx context.Context, projectID int64, steps []string, window time.Duration, from, to time.Time) ([]int64, error) {
	type level struct {
		step   uint8
		people uint64
	}
	levels, err := ask(ctx, s, metrics.QueryFunnel, func(rows driver.Rows) (l level, err error) {
		return l, rows.Scan(&l.step, &l.people)
	}, FunnelSQL(steps, window), FunnelArgs(projectID, steps, from, to)...)
	reached := make([]int64, len(steps))
	for _, l := range levels {
		for i := range int(l.step) {
			reached[i] += int64(l.people)
		}
	}
	return reached, err
}

// RetentionSQL counts people by the week they first did an event, and by each later week
// with any event. A first time before the range must be known too, so it reads this event
// from all of history.
const RetentionSQL = `
SELECT first_week, week, count() FROM (
    SELECT minIf(` + weekSQL + `, event = $4) AS first_week, groupUniqArray(` + weekSQL + `) AS weeks
    FROM events` + linkSQL + `
    WHERE project_id = $1 AND toDate32(timestamp) < toDate32($3) AND (event = $4 OR toDate32(timestamp) >= toDate32($2))
    GROUP BY ` + personSQL + `
    HAVING countIf(event = $4) > 0 AND first_week >= toDate32($2)
) ARRAY JOIN weeks AS week
WHERE week >= first_week
GROUP BY first_week, week`

// RetentionArgs are the arguments of RetentionSQL.
func RetentionArgs(projectID int64, event string, from, to time.Time) []any {
	return []any{projectID, day(from), day(to), event}
}

// Retention returns a row for each week from <= week < to, with the people who did an event
// for the first time ever in that week. The first number of a row counts them, and the next
// ones those with any event one week later, two weeks later and so on, until to. Both must
// be Mondays, midnight in UTC.
func (s *Store) Retention(ctx context.Context, projectID int64, event string, from, to time.Time) ([][]int64, error) {
	type cell struct {
		first, week time.Time
		people      uint64
	}
	cells, err := ask(ctx, s, metrics.QueryRetention, func(rows driver.Rows) (c cell, err error) {
		return c, rows.Scan(&c.first, &c.week, &c.people)
	}, RetentionSQL, RetentionArgs(projectID, event, from, to)...)
	weeks := func(from, to time.Time) int { return int(to.Sub(from) / (7 * 24 * time.Hour)) }
	n := weeks(from, to)
	table := make([][]int64, n)
	for i := range table {
		table[i] = slices.Repeat([]int64{0}, n-i)
	}
	for _, c := range cells {
		table[weeks(from, c.first)][weeks(c.first, c.week)] = int64(c.people)
	}
	return table, err
}
