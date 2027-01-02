package clickhouse

import (
	"context"
	"errors"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/people"
)

// Queries that count people add linkSQL after the events, and use personSQL in place of
// distinct_id. The project must be their first argument.
const (
	linkSQL = `
LEFT ANY JOIN (SELECT distinct_id, person_id FROM person_links FINAL WHERE project_id = $1) AS link
    ON link.distinct_id = events.distinct_id`
	personSQL = `if(link.person_id = '', events.distinct_id, link.person_id)`
)

// CountLinks returns how many IDs belong to another ID's person.
func (s *Store) CountLinks(ctx context.Context) (n uint64, err error) {
	err = s.conn.QueryRow(ctx, "SELECT count() FROM person_links FINAL").Scan(&n)
	return n, err
}

// DeleteLinks deletes all links.
func (s *Store) DeleteLinks(ctx context.Context) error {
	return s.conn.Exec(ctx, "TRUNCATE TABLE person_links")
}

// InsertLinks stores the links that read passes to its argument. Storing one again, or an
// older version of it later, changes nothing.
func (s *Store) InsertLinks(ctx context.Context, read func(func(l people.Link, version int64) error) error) error {
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO person_links (project_id, distinct_id, person_id, version)")
	if err != nil {
		return err
	}
	defer batch.Close() // does nothing after Send
	err = read(func(l people.Link, version int64) error {
		if err := batch.Append(uint64(l.ProjectID), l.DistinctID, l.Person, version); err != nil {
			return err
		}
		if batch.Rows() < maxBlockEvents {
			return nil
		}
		return batch.Flush()
	})
	if err != nil {
		return errors.Join(err, batch.Abort())
	}
	return batch.Send()
}

// Links returns all links.
func (s *Store) Links(ctx context.Context) ([]people.Link, error) {
	return collect(ctx, s.conn, func(rows driver.Rows) (l people.Link, err error) {
		var project uint64
		err = rows.Scan(&project, &l.DistinctID, &l.Person)
		l.ProjectID = int64(project)
		return l, err
	}, "SELECT project_id, distinct_id, person_id FROM person_links FINAL")
}

// Logins returns the logins of all events, in time order.
func (s *Store) Logins(ctx context.Context) ([]people.Login, error) {
	return s.logins(ctx, "ORDER BY timestamp, toString(uuid)")
}

// LoginsSince returns the logins that were received from a time on, in the order they came.
func (s *Store) LoginsSince(ctx context.Context, from time.Time) ([]people.Login, error) {
	return s.logins(ctx, "AND received_at >= fromUnixTimestamp64Micro($3, 'UTC') ORDER BY received_at, timestamp, toString(uuid)", from.UnixMicro())
}

func (s *Store) logins(ctx context.Context, which string, args ...any) ([]people.Login, error) {
	rows, err := s.conn.Query(ctx, `SELECT project_id, event, distinct_id, properties FROM events_v2
		WHERE event IN ($1, $2) `+which, append([]any{people.Identify, people.Alias}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var logins []people.Login
	for rows.Next() {
		l, ok, err := scanLogin(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			logins = append(logins, l)
		}
	}
	return logins, rows.Err()
}

func scanLogin(rows driver.Rows) (l people.Login, ok bool, err error) {
	var project uint64
	var event, distinctID string
	var properties map[string]string
	if err := rows.Scan(&project, &event, &distinctID, &properties); err != nil {
		return l, false, err
	}
	l, ok = people.ParseLogin(int64(project), event, distinctID, joinProperties(properties))
	return l, ok, nil
}
