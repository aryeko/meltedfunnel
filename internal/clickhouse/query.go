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
FROM events_v2 AS events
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
	if len(filters) == 0 {
		return usersPerWeekQuery(projectID, from, to)
	}
	return usersPerWeekFromEvents(projectID, from, to, filters)
}

func usersPerWeekFromEvents(projectID int64, from, to time.Time, filters []Filter) Query {
	matching, args := where(filters, projectID, day(from), day(to))
	return Query{`
SELECT ` + weekSQL + ` AS week, uniqExact(` + personSQL + `)
FROM events_v2 AS events` + linkSQL + `
WHERE project_id = $1 AND toDate32(timestamp) >= toDate32($2) AND toDate32(timestamp) < toDate32($3)` + matching + `
GROUP BY week ORDER BY week`, args}
}

// UsersPerWeek counts people with any event that matches all filters, from <= timestamp < to.
// Weeks start on Monday. Both must be midnight in UTC.
func (s *Store) UsersPerWeek(ctx context.Context, projectID int64, from, to time.Time, filters []Filter) ([]postgres.Bucket, error) {
	q := UsersPerWeekQuery(projectID, from, to, filters)
	if filled, err := s.ActivityFilled(ctx); err != nil {
		return nil, err
	} else if !filled {
		q = usersPerWeekFromEvents(projectID, from, to, filters)
	}
	return ask(ctx, s, metrics.QueryUniqueUsers, scanBucket, q)
}

// TopValuesQuery asks what TopValues returns.
func TopValuesQuery(projectID int64, event, property string, from, to time.Time, filters []Filter, limit int) Query {
	matching, args := where(filters, projectID, event, day(from), day(to), postgres.NoValue, property, limit)
	return Query{`
SELECT ` + valueSQL("raw", "$5") + ` AS value, sum(events) AS total
FROM (
    SELECT properties[$6] AS raw, count() AS events
    FROM events_v2 AS events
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

// Timeline says which events of a project to list, with After < timestamp < Before.
type Timeline struct {
	ID            string // a distinct_id, or "" for everyone
	Person        bool   // also the events of the other IDs of the person that ID belongs to
	Event         string // a name, or "" for all
	After, Before time.Time
	OldestFirst   bool
	Limit         int
	Offset        int // how many to leave out before the first
}

// personIDsSQL returns all IDs of the person that $2 belongs to, and personNameSQL their first.
const (
	personNameSQL = `coalesce((SELECT any(person_id) FROM person_links FINAL WHERE project_id = $1 AND distinct_id = $2
            HAVING count() > 0), $2)`
	personIDsSQL = `
        WITH ` + personNameSQL + ` AS person
        SELECT distinct_id FROM person_links FINAL WHERE project_id = $1 AND person_id = person
        UNION ALL SELECT person`
)

// TimelineQuery asks what Timeline returns.
func TimelineQuery(projectID int64, t Timeline) Query {
	args := []any{projectID}
	arg := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	matching, order := "", "DESC"
	if t.ID != "" {
		id := arg(t.ID) // $2, as personIDsSQL needs it
		if t.Person {
			matching = " AND distinct_id IN (" + personIDsSQL + ")"
		} else {
			matching = " AND distinct_id = " + id
		}
	}
	if t.Event != "" {
		matching += " AND event = " + arg(t.Event)
	}
	if t.OldestFirst {
		order = "ASC"
	}
	first := t.After.Truncate(time.Microsecond).Add(time.Microsecond)
	last := t.Before.Add(-time.Nanosecond).Truncate(time.Microsecond)
	// It orders by the text of uuid, because ClickHouse compares the second half of a UUID first.
	return Query{`
SELECT toString(uuid), event, timestamp, properties, distinct_id
FROM events_v2 AS events
WHERE project_id = $1` + matching + `
    AND timestamp >= fromUnixTimestamp64Micro(` + arg(storable(first).UnixMicro()) + `, 'UTC')
    AND timestamp <= fromUnixTimestamp64Micro(` + arg(storable(last).UnixMicro()) + `, 'UTC')
ORDER BY timestamp ` + order + `, toString(uuid) ` + order + ` LIMIT ` + arg(t.Limit) + ` OFFSET ` + arg(t.Offset), args}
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

// Timeline lists events, the latest first unless asked otherwise.
func (s *Store) Timeline(ctx context.Context, projectID int64, t Timeline) ([]postgres.Event, error) {
	return ask(ctx, s, metrics.QueryTimeline, func(rows driver.Rows) (postgres.Event, error) {
		e := postgres.Event{ProjectID: projectID}
		var id string
		var properties map[string]string
		if err := rows.Scan(&id, &e.Name, &e.Timestamp, &properties, &e.DistinctID); err != nil {
			return e, err
		}
		e.Properties = joinProperties(properties)
		var err error
		e.UUID, err = uuid.Parse(id)
		return e, err
	}, TimelineQuery(projectID, t))
}

// PersonID is one ID of a person, with what its events say.
type PersonID struct {
	DistinctID          string
	Events              uint64
	FirstSeen, LastSeen time.Time
}

const maxPersonIDs = 1000

// PersonIDs returns the IDs of the person that an ID belongs to, their own ID first and then
// by when they were first seen. IDs without events are left out.
func (s *Store) PersonIDs(ctx context.Context, projectID int64, id string) ([]PersonID, error) {
	return ask(ctx, s, metrics.QueryPerson, func(rows driver.Rows) (p PersonID, err error) {
		return p, rows.Scan(&p.DistinctID, &p.Events, &p.FirstSeen, &p.LastSeen)
	}, Query{`
SELECT distinct_id, count(), min(timestamp) AS first_seen, max(timestamp)
FROM events_v2 AS events
WHERE project_id = $1 AND distinct_id IN (` + personIDsSQL + `)
GROUP BY distinct_id
ORDER BY distinct_id = ` + personNameSQL + ` DESC, first_seen, distinct_id LIMIT $3`, []any{projectID, id, maxPersonIDs}})
}

func scanBucket(rows driver.Rows) (b postgres.Bucket, err error) {
	var n uint64
	err = rows.Scan(&b.Start, &n)
	b.Count = int64(n)
	return b, err
}

// ask runs a query and reads every row, timing it.
func ask[T any](ctx context.Context, s *Store, name string, scan func(driver.Rows) (T, error), q Query) ([]T, error) {
	if err := s.checkConverted(ctx); err != nil {
		return nil, err
	}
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

// limited keeps one heavy query from taking the memory that all others need, and joins links
// the right way around. With a filter, ClickHouse expects very few events, so it would look up
// every link in a table of all matching events, instead of every event in a table of links.
func (s *Store) limited(ctx context.Context, options ...clickhouse.QueryOption) context.Context {
	settings := clickhouse.Settings{"query_plan_join_swap_table": "false"}
	if s.QueryMemory > 0 {
		settings["max_memory_usage"] = s.QueryMemory
	}
	return clickhouse.Context(ctx, append(options, clickhouse.WithSettings(settings))...)
}
