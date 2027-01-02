package postgres

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/people"
)

// A login changes who the events of an ID belong to, including past ones. The events stay as
// they are: person_links holds the change, and queries look it up. The copy worker is the
// only one that writes it, so two logins can never collide.

// loginsAtOnce limits how many logins are applied with one read and one write.
const loginsAtOnce = 10_000

// LinkResults counts what a batch's logins did.
type LinkResults map[people.Result]int

// applyLogins updates person_links. The logins must be in the order in which they count.
func applyLogins(ctx context.Context, tx pgx.Tx, logins []people.Login) (LinkResults, error) {
	results := LinkResults{}
	return results, changeLinks(ctx, tx, logins, func(p *people.People, l people.Login) { results[p.Apply(l)]++ })
}

// changeLinks calls change for each login, with all links of the persons that it names, and
// stores what that changes.
func changeLinks(ctx context.Context, tx pgx.Tx, logins []people.Login, change func(*people.People, people.Login)) error {
	if len(logins) == 0 {
		return nil
	}
	var version int64
	if err := tx.QueryRow(ctx, `UPDATE copy_state SET links_version = links_version + 1 RETURNING links_version`).Scan(&version); err != nil {
		return err
	}
	for some := range slices.Chunk(logins, loginsAtOnce) {
		stored, err := storedLinks(ctx, tx, some)
		if err != nil {
			return err
		}
		p := people.New(stored)
		for _, l := range some {
			change(p, l)
		}
		if err := storeLinks(ctx, tx, p.Changed(), version); err != nil {
			return err
		}
	}
	return nil
}

// storedLinks returns all links of every person that the logins name.
func storedLinks(ctx context.Context, tx pgx.Tx, logins []people.Login) ([]people.Link, error) {
	var projects []int64
	var ids []string
	for _, l := range logins {
		projects, ids = append(projects, l.ProjectID, l.ProjectID), append(ids, l.Known, l.Other)
	}
	rows, err := tx.Query(ctx, `
		SELECT project_id, distinct_id, person_id, known FROM person_links
		WHERE (project_id, person_id) IN (
			SELECT project_id, person_id FROM person_links
			JOIN unnest($1::bigint[], $2::text[]) AS named (project_id, distinct_id) USING (project_id, distinct_id))`, projects, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (l people.Link, err error) {
		err = row.Scan(&l.ProjectID, &l.DistinctID, &l.Person, &l.Known)
		return l, err
	})
}

func storeLinks(ctx context.Context, tx pgx.Tx, links []people.Link, version int64) error {
	n := len(links)
	projects, ids, persons, known := make([]int64, n), make([]string, n), make([]string, n), make([]bool, n)
	for i, l := range links {
		projects[i], ids[i], persons[i], known[i] = l.ProjectID, l.DistinctID, l.Person, l.Known
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO person_links (project_id, distinct_id, person_id, known, version)
		SELECT *, $5::bigint FROM unnest($1::bigint[], $2::text[], $3::text[], $4::boolean[])
		ON CONFLICT (project_id, distinct_id) DO UPDATE
		SET person_id = excluded.person_id, known = excluded.known, version = excluded.version`,
		projects, ids, persons, known, version)
	return err
}

// batchLogins reads the logins of a batch of new events, in the order they were stored.
func batchLogins(ctx context.Context, tx pgx.Tx, b *Batch) ([]people.Login, error) {
	rows, err := tx.Query(ctx, `
		SELECT project_id, event, distinct_id, properties FROM events
		WHERE stored_xid >= $1 AND stored_xid < $2 AND stored_xid > '0' AND event IN ($3, $4)
		ORDER BY stored_xid, timestamp, uuid`, b.from, b.to, people.Identify, people.Alias)
	if err != nil {
		return nil, err
	}
	var logins []people.Login
	var e Event
	_, err = pgx.ForEachRow(rows, []any{&e.ProjectID, &e.Name, &e.DistinctID, &e.Properties}, func() error {
		if l, ok := people.ParseLogin(e.ProjectID, e.Name, e.DistinctID, e.Properties); ok {
			logins = append(logins, l)
		}
		return nil
	})
	return logins, err
}

// LoginsLinked reports whether the logins from before links existed are applied. Until then
// Finish leaves those of new events to LinkOldLogins too.
func (c *CopySource) LoginsLinked(ctx context.Context) (linked bool, err error) {
	err = c.conn.QueryRow(ctx, `SELECT logins_linked FROM copy_state`).Scan(&linked)
	return linked, err
}

// LinkOldLogins applies all logins that were copied so far. They must be in time order, and
// no batch may be unfinished.
func (c *CopySource) LinkOldLogins(ctx context.Context, logins []people.Login) (results LinkResults, err error) {
	err = pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		if results, err = applyLogins(ctx, tx, logins); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE copy_state SET logins_linked = true`)
		return err
	})
	return results, err
}

// LinkVersions returns up to which version ClickHouse has the links, and the last version.
func (c *CopySource) LinkVersions(ctx context.Context) (sent, last int64, err error) {
	err = c.conn.QueryRow(ctx, `SELECT links_sent, links_version FROM copy_state`).Scan(&sent, &last)
	return sent, last, err
}

// Links counts the links that ClickHouse needs. An ID that is its own person is not one.
type Links struct{ All, AtSent uint64 }

// Links returns how many links there are, and how many of them were sent.
func (c *CopySource) Links(ctx context.Context) (l Links, err error) {
	err = c.conn.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE version <= (SELECT links_sent FROM copy_state))
		FROM person_links WHERE person_id <> distinct_id`).Scan(&l.All, &l.AtSent)
	return l, err
}

// ReadLinks calls f with every link that changed after a version.
func (c *CopySource) ReadLinks(ctx context.Context, after int64, f func(l people.Link, version int64) error) error {
	rows, err := c.conn.Query(ctx, `SELECT project_id, distinct_id, person_id, version FROM person_links
		WHERE version > $1 AND person_id <> distinct_id`, after)
	if err != nil {
		return err
	}
	var l people.Link
	var version int64
	_, err = pgx.ForEachRow(rows, []any{&l.ProjectID, &l.DistinctID, &l.Person, &version}, func() error { return f(l, version) })
	return err
}

// LinksSent records that ClickHouse has the links up to a version.
func (c *CopySource) LinksSent(ctx context.Context, version int64) error {
	_, err := c.conn.Exec(ctx, `UPDATE copy_state SET links_sent = $1`, version)
	return err
}
