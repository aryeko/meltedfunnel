package postgres

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/metrics"
)

// CountryProperty is the only property whose values are counted as events arrive. A
// breakdown by any other property reads the events.
const CountryProperty = "country"

// countrySQL is the country an event is counted under. A value is cut at 200 characters,
// because Postgres cannot index a very long one.
const countrySQL = `coalesce(nullif(left(properties->>'` + CountryProperty + `', 200), ''), '` + NoValue + `')`

const daySQL = `(timestamp AT TIME ZONE 'UTC')::date`

// storedEvent is what the rollups need to know about an event.
type storedEvent struct {
	ProjectID  int64
	Event      string
	DistinctID string
	Day        time.Time
	Country    string
}

type dailyCount struct {
	projectID int64
	event     string
	day       time.Time
	country   string
}

type weeklyUser struct {
	projectID  int64
	week       time.Time
	distinctID string
}

const addWeeklyUsers = `
INSERT INTO weekly_users (project_id, week, distinct_id)
SELECT * FROM unnest($1::bigint[], $2::date[], $3::text[])
ON CONFLICT DO NOTHING`

const addDailyCounts = `
INSERT INTO daily_counts (project_id, event, day, country, events)
SELECT * FROM unnest($1::bigint[], $2::text[], $3::date[], $4::text[], $5::bigint[])
ON CONFLICT (project_id, event, day, country) DO UPDATE SET events = daily_counts.events + excluded.events`

// addToRollups adds events that this transaction stored. A changed row stays locked until
// the commit, and other writers that need it wait. So both tables are written in a fixed
// order, which rules out deadlocks, and the counts that every batch needs come last.
func addToRollups(ctx context.Context, tx pgx.Tx, events []storedEvent, m *metrics.Metrics) error {
	counts := make(map[dailyCount]int64)
	users := make(map[weeklyUser]struct{})
	for _, e := range events {
		counts[dailyCount{e.ProjectID, e.Event, e.Day, e.Country}]++
		users[weeklyUser{e.ProjectID, monday(e.Day), e.DistinctID}] = struct{}{}
	}

	var projects []int64
	var weeks []time.Time
	var distinctIDs []string
	for _, u := range slices.SortedFunc(maps.Keys(users), func(a, b weeklyUser) int {
		return cmp.Or(cmp.Compare(a.projectID, b.projectID), a.week.Compare(b.week), cmp.Compare(a.distinctID, b.distinctID))
	}) {
		projects, weeks, distinctIDs = append(projects, u.projectID), append(weeks, u.week), append(distinctIDs, u.distinctID)
	}
	start := time.Now()
	_, err := tx.Exec(ctx, addWeeklyUsers, projects, weeks, distinctIDs)
	m.ObserveStage(metrics.StageRollupUsers, start)
	if err != nil {
		return fmt.Errorf("add weekly users: %w", err)
	}

	projects = nil
	var names, countries []string
	var days []time.Time
	var totals []int64
	for _, c := range slices.SortedFunc(maps.Keys(counts), func(a, b dailyCount) int {
		return cmp.Or(cmp.Compare(a.projectID, b.projectID), cmp.Compare(a.event, b.event),
			a.day.Compare(b.day), cmp.Compare(a.country, b.country))
	}) {
		projects, names, days = append(projects, c.projectID), append(names, c.event), append(days, c.day)
		countries, totals = append(countries, c.country), append(totals, counts[c])
	}
	start = time.Now()
	_, err = tx.Exec(ctx, addDailyCounts, projects, names, days, countries, totals)
	m.ObserveStage(metrics.StageRollupCounts, start)
	if err != nil {
		return fmt.Errorf("add daily counts: %w", err)
	}
	return nil
}

// RebuildRollups counts all stored events again. Only events that were stored without
// InsertBatch need it. Writers wait until the transaction ends.
func RebuildRollups(ctx context.Context, tx pgx.Tx) error {
	for _, sql := range []string{
		`LOCK TABLE events IN SHARE MODE`,
		`TRUNCATE daily_counts, weekly_users`,
		`INSERT INTO daily_counts (project_id, event, day, country, events)
		 SELECT project_id, event, ` + daySQL + `, ` + countrySQL + `, count(*)
		 FROM events GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 3, 4`,
		`INSERT INTO weekly_users (project_id, week, distinct_id)
		 SELECT DISTINCT project_id, (date_trunc('week', timestamp, 'UTC') AT TIME ZONE 'UTC')::date, distinct_id
		 FROM events ORDER BY 1, 2, 3`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("rebuild rollups: %w", err)
		}
	}
	return nil
}

// monday returns the start of a day's week. day must be midnight in UTC.
func monday(day time.Time) time.Time {
	return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
}
