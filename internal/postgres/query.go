package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/metrics"
)

// NoValue is the breakdown value for events where the property is missing, null
// or empty. PostHog uses the same one.
const NoValue = "$$_posthog_breakdown_null_$$"

// Bucket is one day or week of a trend. Buckets without events are left out.
type Bucket struct {
	Start time.Time
	Count int64
}

// ValueCount is the number of events with one property value.
type ValueCount struct {
	Value string
	Count int64
}

// EventsPerDaySQL and the other three are exported for the benchmark to explain.
const EventsPerDaySQL = `
SELECT date_trunc('day', timestamp, 'UTC') AS bucket, count(*)
FROM events
WHERE project_id = $1 AND event = $2 AND timestamp >= $3 AND timestamp < $4
GROUP BY bucket ORDER BY bucket`

// EventsPerDay counts events with one name, from <= timestamp < to.
func (s *Store) EventsPerDay(ctx context.Context, projectID int64, event string, from, to time.Time) ([]Bucket, error) {
	return collect(ctx, s, metrics.QueryTrend, pgx.RowToStructByPos[Bucket], EventsPerDaySQL,
		projectID, event, from, to)
}

const UsersPerWeekSQL = `
SELECT date_trunc('week', timestamp, 'UTC') AS bucket, count(DISTINCT distinct_id)
FROM events
WHERE project_id = $1 AND timestamp >= $2 AND timestamp < $3
GROUP BY bucket ORDER BY bucket`

// UsersPerWeek counts users with any event, from <= timestamp < to. Weeks start
// on Monday.
func (s *Store) UsersPerWeek(ctx context.Context, projectID int64, from, to time.Time) ([]Bucket, error) {
	return collect(ctx, s, metrics.QueryUniqueUsers, pgx.RowToStructByPos[Bucket], UsersPerWeekSQL,
		projectID, from, to)
}

// Ties are ordered by bytes, so the answer does not depend on the database's
// collation.
const TopValuesSQL = `
SELECT value, total FROM (
    SELECT coalesce(nullif(properties->>$5::text, ''), $6::text) AS value, count(*) AS total
    FROM events
    WHERE project_id = $1 AND event = $2 AND timestamp >= $3 AND timestamp < $4
    GROUP BY 1
) counts
ORDER BY total DESC, value COLLATE "C" LIMIT $7`

// TopValues returns the most common values of a property among events with one
// name, from <= timestamp < to.
func (s *Store) TopValues(ctx context.Context, projectID int64, event, property string, from, to time.Time, limit int) ([]ValueCount, error) {
	return collect(ctx, s, metrics.QueryBreakdown, pgx.RowToStructByPos[ValueCount], TopValuesSQL,
		projectID, event, from, to, property, NoValue, limit)
}

const UserTimelineSQL = `
SELECT uuid, event, timestamp, properties
FROM events
WHERE project_id = $1 AND distinct_id = $2 AND timestamp > $3 AND timestamp < $4
ORDER BY timestamp DESC, uuid DESC LIMIT $5`

// UserTimeline returns a user's latest events, after < timestamp < before.
func (s *Store) UserTimeline(ctx context.Context, projectID int64, distinctID string, after, before time.Time, limit int) ([]Event, error) {
	scan := func(row pgx.CollectableRow) (Event, error) {
		e := Event{ProjectID: projectID, DistinctID: distinctID}
		err := row.Scan((*[16]byte)(&e.UUID), &e.Name, &e.Timestamp, &e.Properties)
		return e, err
	}
	return collect(ctx, s, metrics.QueryTimeline, scan, UserTimelineSQL,
		projectID, distinctID, after, before, limit)
}

// collect runs a query and reads every row, timing the wait for a connection
// apart from the query itself.
func collect[T any](ctx context.Context, s *Store, name string, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	start := time.Now()
	conn, err := s.pool.Acquire(ctx)
	s.metrics.ObserveQuery(name, metrics.StageAcquire, start)
	if err != nil {
		return nil, err
	}
	defer conn.Release()

	start = time.Now()
	defer func() { s.metrics.ObserveQuery(name, metrics.StageExecute, start) }()
	// pgx's default keeps a prepared statement, and after five runs Postgres may switch
	// it to a plan made without the real values. That plan guesses a handful of rows
	// where there are millions, and picks the wrong index. This mode plans every time.
	rows, err := conn.Query(ctx, sql, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}
