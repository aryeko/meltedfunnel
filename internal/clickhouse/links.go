package clickhouse

import (
	"context"
	"errors"

	"github.com/ClickHouse/clickhouse-go/v2"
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
	err = s.on(ctx, func(conn driver.Conn) error {
		return conn.QueryRow(ctx, "SELECT count() FROM person_links FINAL").Scan(&n)
	})
	return n, err
}

// DeleteLinks deletes all links.
func (s *Store) DeleteLinks(ctx context.Context) error {
	return s.exec(ctx, "TRUNCATE TABLE person_links")
}

// InsertLinks stores the links that read passes to its argument. Storing one again, or an
// older version of it later, changes nothing.
func (s *Store) InsertLinks(ctx context.Context, read func(func(l people.Link, version int64) error) error) error {
	n, settings, err := s.writer(ctx)
	if err != nil {
		return err
	}
	// Links that were sent before may have to be sent again, for example after DeleteLinks.
	settings["insert_deduplicate"] = 0
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(settings))
	batch, err := n.conn.PrepareBatch(ctx, "INSERT INTO person_links (project_id, distinct_id, person_id, version)")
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

// Logins returns the logins of all events, in time order.
func (s *Store) Logins(ctx context.Context) ([]people.Login, error) {
	type parsed struct {
		login people.Login
		ok    bool
	}
	all, err := collectOn(ctx, s, func(rows driver.Rows) (p parsed, err error) {
		p.login, p.ok, err = scanLogin(rows)
		return p, err
	}, `SELECT project_id, event, distinct_id, properties FROM events_v2
		WHERE event IN ($1, $2) ORDER BY timestamp, toString(uuid)`, people.Identify, people.Alias)
	if err != nil {
		return nil, err
	}
	var logins []people.Login
	for _, p := range all {
		if p.ok {
			logins = append(logins, p.login)
		}
	}
	return logins, nil
}

func scanLogin(rows driver.Rows) (people.Login, bool, error) {
	var project uint64
	var event, distinctID string
	var properties map[string]string
	if err := rows.Scan(&project, &event, &distinctID, &properties); err != nil {
		return people.Login{}, false, err
	}
	l, ok := people.ParseLogin(int64(project), event, distinctID, joinProperties(properties))
	return l, ok, nil
}
