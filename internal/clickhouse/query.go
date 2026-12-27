package clickhouse

import (
	"context"
	"time"
	"uuid"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// EventsPerDaySQL and the other three are exported for the benchmark to explain. Each
// takes the arguments of its Args function.
const EventsPerDaySQL = `
SELECT toDate32(timestamp) AS day, count()
FROM events
WHERE project_id = $1 AND event = $2 AND toDate32(timestamp) >= toDate32($3) AND toDate32(timestamp) < toDate32($4)
GROUP BY day ORDER BY day`

// EventsPerDayArgs are the arguments of EventsPerDaySQL.
func EventsPerDayArgs(projectID int64, event string, from, to time.Time) []any {
	return []any{projectID, event, day(from), day(to)}
}

// EventsPerDay counts events with one name, from <= timestamp < to. Both must be
// midnight in UTC.
func (s *Store) EventsPerDay(ctx context.Context, projectID int64, event string, from, to time.Time) ([]postgres.Bucket, error) {
	return ask(ctx, s, metrics.QueryTrend, scanBucket, EventsPerDaySQL, EventsPerDayArgs(projectID, event, from, to)...)
}

const UsersPerWeekSQL = `
SELECT ` + weekSQL + ` AS week, uniqExact(distinct_id)
FROM events
WHERE project_id = $1 AND toDate32(timestamp) >= toDate32($2) AND toDate32(timestamp) < toDate32($3)
GROUP BY week ORDER BY week`

// UsersPerWeekArgs are the arguments of UsersPerWeekSQL.
func UsersPerWeekArgs(projectID int64, from, to time.Time) []any {
	return []any{projectID, day(from), day(to)}
}

// UsersPerWeek counts users with any event, from <= timestamp < to. Weeks start
// on Monday. Both must be midnight in UTC.
func (s *Store) UsersPerWeek(ctx context.Context, projectID int64, from, to time.Time) ([]postgres.Bucket, error) {
	return ask(ctx, s, metrics.QueryUniqueUsers, scanBucket, UsersPerWeekSQL, UsersPerWeekArgs(projectID, from, to)...)
}

// TopValuesSQL reads each event's value as JSON text first, because only that tells the
// string "null" from null. Values that are not strings stay JSON text.
const TopValuesSQL = `
SELECT multiIf(raw IN ('', 'null', '""'), $5, startsWith(raw, '"'), JSONExtractString(raw), raw) AS value,
    sum(events) AS total
FROM (
    SELECT JSONExtractRaw(properties, $6) AS raw, count() AS events
    FROM events
    WHERE project_id = $1 AND event = $2 AND toDate32(timestamp) >= toDate32($3) AND toDate32(timestamp) < toDate32($4)
    GROUP BY raw
)
GROUP BY value ORDER BY total DESC, value LIMIT $7`

// TopValuesArgs are the arguments of TopValuesSQL.
func TopValuesArgs(projectID int64, event, property string, from, to time.Time, limit int) []any {
	return []any{projectID, event, day(from), day(to), postgres.NoValue, property, limit}
}

// TopValues returns the most common values of a property among events with one
// name, from <= timestamp < to. Both must be midnight in UTC.
func (s *Store) TopValues(ctx context.Context, projectID int64, event, property string, from, to time.Time, limit int) ([]postgres.ValueCount, error) {
	return ask(ctx, s, metrics.QueryBreakdown, func(rows driver.Rows) (v postgres.ValueCount, err error) {
		var n uint64
		err = rows.Scan(&v.Value, &n)
		v.Count = int64(n)
		return v, err
	}, TopValuesSQL, TopValuesArgs(projectID, event, property, from, to, limit)...)
}

// UserTimelineSQL orders by the text of uuid, because ClickHouse compares the second half
// of a UUID first.
const UserTimelineSQL = `
SELECT toString(uuid), event, timestamp, properties
FROM events
WHERE project_id = $1 AND distinct_id = $2
    AND timestamp >= fromUnixTimestamp64Micro($3, 'UTC') AND timestamp <= fromUnixTimestamp64Micro($4, 'UTC')
ORDER BY timestamp DESC, toString(uuid) DESC LIMIT $5`

// UserTimelineArgs are the arguments of UserTimelineSQL, for after < timestamp < before.
func UserTimelineArgs(projectID int64, distinctID string, after, before time.Time, limit int) []any {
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

// UserTimeline returns a user's latest events, after < timestamp < before.
func (s *Store) UserTimeline(ctx context.Context, projectID int64, distinctID string, after, before time.Time, limit int) ([]postgres.Event, error) {
	return ask(ctx, s, metrics.QueryTimeline, func(rows driver.Rows) (postgres.Event, error) {
		e := postgres.Event{ProjectID: projectID, DistinctID: distinctID}
		var id string
		if err := rows.Scan(&id, &e.Name, &e.Timestamp, &e.Properties); err != nil {
			return e, err
		}
		var err error
		e.UUID, err = uuid.Parse(id)
		return e, err
	}, UserTimelineSQL, UserTimelineArgs(projectID, distinctID, after, before, limit)...)
}

func scanBucket(rows driver.Rows) (b postgres.Bucket, err error) {
	var n uint64
	err = rows.Scan(&b.Start, &n)
	b.Count = int64(n)
	return b, err
}

// ask runs a query and reads every row, timing it.
func ask[T any](ctx context.Context, s *Store, name string, scan func(driver.Rows) (T, error), sql string, args ...any) ([]T, error) {
	defer s.metrics.ObserveQuery(name, metrics.StageExecute, time.Now())
	return collect(ctx, s.conn, scan, sql, args...)
}
