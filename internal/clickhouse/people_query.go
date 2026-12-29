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

// FunnelQuery counts people by the last step they reached.
//
// By default, windowFunnel needs little memory, but counts one event as two steps if both
// have its name. Its mode strict_once does not, but it keeps every combination of a person's
// events, so a busy person can need gigabytes.
func FunnelQuery(projectID int64, steps []string, window time.Duration, from, to time.Time, filters []Filter) Query {
	args := []any{projectID, day(from), day(to)}
	conditions, names := make([]string, len(steps)), make([]string, len(steps))
	for i, step := range steps {
		args = append(args, step)
		names[i] = fmt.Sprintf("$%d", len(args))
		conditions[i] = "event = " + names[i]
	}
	list := strings.Join(names, ", ")
	matching, args := where(filters, args...)
	source := `
    FROM events_v2 AS events` + linkSQL + `
    WHERE project_id = $1 AND event IN (` + list + `) AND toDate32(timestamp) >= toDate32($2) AND toDate32(timestamp) < toDate32($3)` + matching
	micros, person := funnelTimeSQL, personSQL
	if len(slices.Compact(slices.Sorted(slices.Values(steps)))) < len(steps) {
		// Make one row for each step that an event can be, the last step first. An event can
		// then only follow others. A 16th of a microsecond keeps these rows in order, and is
		// too short to change which events are inside the window. Two events with the same
		// timestamp cannot follow each other here, unlike in a funnel without repeated steps.
		source = `
    FROM (
        SELECT ` + personSQL + ` AS person, ` + funnelTimeSQL + ` AS micros,
            arrayJoin(arrayFilter((i, name) -> name = event, range(` + fmt.Sprint(len(steps)) + `), [` + list + `])) AS step` + source + `
    )`
		micros, person = "toUInt64(micros * 16 + 15 - step)", "person"
		window *= 16
		for i := range steps {
			conditions[i] = fmt.Sprintf("step = %d", i)
		}
	}
	return Query{fmt.Sprintf(`
SELECT reached, count() FROM (
    SELECT windowFunnel(%d)(%s, %s) AS reached%s
    GROUP BY %s
) GROUP BY reached`, window.Microseconds(), micros, strings.Join(conditions, ", "), source, person), args}
}

// Funnel returns how many people reached each step: they did all steps up to it in order,
// within a time that starts at the first one. Only events that match all filters count, with
// from <= timestamp < to, which must be midnight in UTC.
func (s *Store) Funnel(ctx context.Context, projectID int64, steps []string, window time.Duration, from, to time.Time, filters []Filter) ([]int64, error) {
	type level struct {
		step   uint8
		people uint64
	}
	levels, err := ask(ctx, s, metrics.QueryFunnel, func(rows driver.Rows) (l level, err error) {
		return l, rows.Scan(&l.step, &l.people)
	}, FunnelQuery(projectID, steps, window, from, to, filters))
	reached := make([]int64, len(steps))
	for _, l := range levels {
		for i := range int(l.step) {
			reached[i] += int64(l.people)
		}
	}
	return reached, err
}

// RetentionQuery counts people by the week they first did an event, and by each later week
// with any event. A first time before the range must be known too, so it reads this event
// from all of history.
func RetentionQuery(projectID int64, event string, from, to time.Time, filters []Filter) Query {
	if len(filters) == 0 {
		return retentionQuery(projectID, event, from, to)
	}
	return retentionFromEvents(projectID, event, from, to, filters)
}

func retentionFromEvents(projectID int64, event string, from, to time.Time, filters []Filter) Query {
	matching, args := where(filters, projectID, day(from), day(to), event)
	return Query{`
SELECT first_week, week, count() FROM (
    SELECT minIf(` + weekSQL + `, event = $4) AS first_week, groupUniqArray(` + weekSQL + `) AS weeks
    FROM events_v2 AS events` + linkSQL + `
    WHERE project_id = $1 AND toDate32(timestamp) < toDate32($3) AND (event = $4 OR toDate32(timestamp) >= toDate32($2))` + matching + `
    GROUP BY ` + personSQL + `
    HAVING countIf(event = $4) > 0 AND first_week >= toDate32($2)
) ARRAY JOIN weeks AS week
WHERE week >= first_week
GROUP BY first_week, week`, args}
}

// Retention returns a row for each week from <= week < to, with the people who did an event
// for the first time ever in that week. The first number of a row counts them, and the next
// ones those with any event one week later, two weeks later and so on, until to. Both must
// be Mondays, midnight in UTC. Events that do not match all filters count for nothing, so a
// first time is the first one that matches.
func (s *Store) Retention(ctx context.Context, projectID int64, event string, from, to time.Time, filters []Filter) ([][]int64, error) {
	type cell struct {
		first, week time.Time
		people      uint64
	}
	q := RetentionQuery(projectID, event, from, to, filters)
	if filled, err := s.ActivityFilled(ctx); err != nil {
		return nil, err
	} else if !filled {
		q = retentionFromEvents(projectID, event, from, to, filters)
	}
	cells, err := ask(ctx, s, metrics.QueryRetention, func(rows driver.Rows) (c cell, err error) {
		return c, rows.Scan(&c.first, &c.week, &c.people)
	}, q)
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
