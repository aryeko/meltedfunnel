package clickhouse

import (
	"context"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/metrics"
)

// EventName is a name that events have, and when the last one was received.
type EventName struct {
	Name     string
	LastSeen time.Time
}

// EventNames returns the most common event names, the most common first.
func (s *Store) EventNames(ctx context.Context, projectID int64, limit int) ([]EventName, error) {
	return ask(ctx, s, metrics.QueryEventNames, func(rows driver.Rows) (n EventName, err error) {
		return n, rows.Scan(&n.Name, &n.LastSeen)
	}, Query{`
SELECT event, max(received_at)
FROM events_v2 AS events
WHERE project_id = $1
GROUP BY event ORDER BY count() DESC, event LIMIT $2`, []any{projectID, limit}})
}

// PropertyNames returns the most common names of properties, the most common first. With
// events, only those with one of these names count.
func (s *Store) PropertyNames(ctx context.Context, projectID int64, events []string, limit int) ([]string, error) {
	q := Query{Args: []any{projectID, limit}}
	only := ""
	if len(events) > 0 {
		only = " AND event IN ($3)"
		q.Args = append(q.Args, events)
	}
	q.SQL = `
SELECT arrayJoin(mapKeys(properties)) AS name
FROM events_v2 AS events
WHERE project_id = $1` + only + `
GROUP BY name ORDER BY count() DESC, name LIMIT $2`
	return ask(ctx, s, metrics.QueryPropertyNames, func(rows driver.Rows) (name string, err error) {
		return name, rows.Scan(&name)
	}, q)
}
