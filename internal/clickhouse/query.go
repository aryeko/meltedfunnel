package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// EventsPerDayQuery asks what EventsPerDay returns.
func EventsPerDayQuery(projectID int64, event string, from, to time.Time, filters []Filter) Query {
	matching, args := where(filters, projectID, event, day(from), day(to))
	return Query{`
SELECT toDate32(timestamp) AS day, count()
FROM events
WHERE project_id = $1 AND event = $2 AND toDate32(timestamp) >= toDate32($3) AND toDate32(timestamp) < toDate32($4)` + matching + `
GROUP BY day ORDER BY day`, args}
}

// EventsPerDay counts events with one name that match all filters, from <= timestamp < to.
// Both must be midnight in UTC.
func (s *Store) EventsPerDay(ctx context.Context, projectID int64, event string, from, to time.Time, filters []Filter) ([]postgres.Bucket, error) {
	return ask(ctx, s, metrics.QueryTrend, scanBucket, EventsPerDayQuery(projectID, event, from, to, filters))
}

// UsersPerWeekQuery asks what UsersPerWeek returns.
func UsersPerWeekQuery(projectID int64, from, to time.Time, filters []Filter) Query {
	matching, args := where(filters, projectID, day(from), day(to))
	return Query{`
SELECT ` + weekSQL + ` AS week, uniqExact(` + personSQL + `)
FROM events` + linkSQL + `
WHERE project_id = $1 AND toDate32(timestamp) >= toDate32($2) AND toDate32(timestamp) < toDate32($3)` + matching + `
GROUP BY week ORDER BY week`, args}
}

// UsersPerWeek counts people with any event that matches all filters, from <= timestamp < to.
// Weeks start on Monday. Both must be midnight in UTC.
func (s *Store) UsersPerWeek(ctx context.Context, projectID int64, from, to time.Time, filters []Filter) ([]postgres.Bucket, error) {
	return ask(ctx, s, metrics.QueryUniqueUsers, scanBucket, UsersPerWeekQuery(projectID, from, to, filters))
}

// TopValuesQuery asks what TopValues returns.
func TopValuesQuery(projectID int64, event, property string, from, to time.Time, filters []Filter, limit int) Query {
	matching, args := where(filters, projectID, event, day(from), day(to), postgres.NoValue, property, limit)
	return Query{`
SELECT ` + valueSQL("raw", "$5") + ` AS value, sum(events) AS total
FROM (
    SELECT JSONExtractRaw(properties, $6) AS raw, count() AS events
    FROM events
    WHERE project_id = $1 AND event = $2 AND toDate32(timestamp) >= toDate32($3) AND toDate32(timestamp) < toDate32($4)` + matching + `
    GROUP BY raw
)
GROUP BY value ORDER BY total DESC, value LIMIT $7`, args}
}

// TopValues returns the most common values of a property among events with one name that
// match all filters, from <= timestamp < to. Both must be midnight in UTC.
func (s *Store) TopValues(ctx context.Context, projectID int64, event, property string, from, to time.Time, filters []Filter, limit int) ([]postgres.ValueCount, error) {
	return ask(ctx, s, metrics.QueryBreakdown, func(rows driver.Rows) (v postgres.ValueCount, err error) {
		var n uint64
		err = rows.Scan(&v.Value, &n)
		v.Count = int64(n)
		return v, err
	}, TopValuesQuery(projectID, event, property, from, to, filters, limit))
}

// UserTimelineQuery asks what UserTimeline returns.
func UserTimelineQuery(projectID int64, distinctID string, after, before time.Time, limit int) Query {
	return Query{timelineSelect + `distinct_id = $2` + timelineRange, timelineArgs(projectID, distinctID, after, before, limit)}
}

// PersonTimelineQuery asks what PersonTimeline returns. It finds all IDs of the person that
// $2 belongs to.
func PersonTimelineQuery(projectID int64, id string, after, before time.Time, limit int) Query {
	return Query{timelineSelect + `distinct_id IN (
        WITH coalesce((SELECT any(person_id) FROM person_links FINAL WHERE project_id = $1 AND distinct_id = $2
            HAVING count() > 0), $2) AS person
        SELECT distinct_id FROM person_links FINAL WHERE project_id = $1 AND person_id = person
        UNION ALL SELECT person)` + timelineRange, timelineArgs(projectID, id, after, before, limit)}
}

const timelineSelect = `
SELECT toString(uuid), event, timestamp, properties, distinct_id
FROM events
WHERE project_id = $1 AND `

// timelineRange orders by the text of uuid, because ClickHouse compares the second half of a
// UUID first.
const timelineRange = `
    AND timestamp >= fromUnixTimestamp64Micro($3, 'UTC') AND timestamp <= fromUnixTimestamp64Micro($4, 'UTC')
ORDER BY timestamp DESC, toString(uuid) DESC LIMIT $5`

// timelineArgs are the arguments of both timelines, for after < timestamp < before.
func timelineArgs(projectID int64, distinctID string, after, before time.Time, limit int) []any {
	first := after.Truncate(time.Microsecond).Add(time.Microsecond)
	last := before.Add(-time.Nanosecond).Truncate(time.Microsecond)
	return []any{projectID, distinctID, storable(first).UnixMicro(), storable(last).UnixMicro(), limit}
}

// storable returns the nearest time that an event can have here.
func storable(t time.Time) time.Time {
	if t.Before(postgres.FirstTime) {
		return postgres.FirstTime
	}
	if t.After(postgres.LastTime) {
		return postgres.LastTime
	}
	return t
}

// UserTimeline returns the latest events of one ID, after < timestamp < before.
func (s *Store) UserTimeline(ctx context.Context, projectID int64, distinctID string, after, before time.Time, limit int) ([]postgres.Event, error) {
	return s.timeline(ctx, projectID, UserTimelineQuery(projectID, distinctID, after, before, limit))
}

// PersonTimeline returns the latest events of the person that an ID belongs to.
func (s *Store) PersonTimeline(ctx context.Context, projectID int64, id string, after, before time.Time, limit int) ([]postgres.Event, error) {
	return s.timeline(ctx, projectID, PersonTimelineQuery(projectID, id, after, before, limit))
}

func (s *Store) timeline(ctx context.Context, projectID int64, q Query) ([]postgres.Event, error) {
	return ask(ctx, s, metrics.QueryTimeline, func(rows driver.Rows) (postgres.Event, error) {
		e := postgres.Event{ProjectID: projectID}
		var id string
		if err := rows.Scan(&id, &e.Name, &e.Timestamp, &e.Properties, &e.DistinctID); err != nil {
			return e, err
		}
		var err error
		e.UUID, err = uuid.Parse(id)
		return e, err
	}, q)
}

func scanBucket(rows driver.Rows) (b postgres.Bucket, err error) {
	var n uint64
	err = rows.Scan(&b.Start, &n)
	b.Count = int64(n)
	return b, err
}

// ask runs a query and reads every row, timing it.
func ask[T any](ctx context.Context, s *Store, name string, scan func(driver.Rows) (T, error), q Query) ([]T, error) {
	defer s.metrics.ObserveQuery(name, metrics.StageExecute, time.Now())
	rows, err := collect(s.limited(ctx), s.conn, scan, q.SQL, q.Args...)
	if e, ok := errors.AsType[*clickhouse.Exception](err); ok && e.Code == codeMemoryLimit {
		err = fmt.Errorf("%w: %w", ErrTooMuchMemory, err)
	}
	return rows, err
}

// ErrTooMuchMemory means that a query was stopped because it reached its memory limit.
var ErrTooMuchMemory = errors.New("the query needs too much memory")

const codeMemoryLimit = 241

// limited keeps one heavy query from taking the memory that all others need.
func (s *Store) limited(ctx context.Context, options ...clickhouse.QueryOption) context.Context {
	if s.QueryMemory > 0 {
		options = append(options, clickhouse.WithSettings(clickhouse.Settings{"max_memory_usage": s.QueryMemory}))
	}
	return clickhouse.Context(ctx, options...)
}
