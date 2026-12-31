package clickhouse

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// The IDs of the people who are being deleted. They have a table because the text of a DELETE
// stays in ClickHouse's logs and can't be long. Each server has its own.
const deletingSchema = `CREATE TABLE IF NOT EXISTS deleting_ids (distinct_id String) ENGINE = Memory`

const deletingSQL = `project_id = $1 AND distinct_id IN (SELECT distinct_id FROM deleting_ids)`

// maxHashes is how many IDs one DELETE names if there are copies, about 35 KB of text.
const maxHashes = 1000

// CountOf counts the events of some IDs, for DeletePeople.
func (s *Store) CountOf(ctx context.Context, projectID int64, ids []string) (n uint64, err error) {
	writer, _, err := s.writer(ctx)
	if err != nil {
		return 0, err
	}
	if err := writer.setDeleting(ctx, ids); err != nil {
		return 0, err
	}
	err = writer.conn.QueryRow(ctx, "SELECT count() FROM events_v2 WHERE "+deletingSQL, projectID).Scan(&n)
	return n, err
}

// DeletePeople hides all that is stored about some IDs. The table activity must be filled, and
// nothing else may write meanwhile. After an error, it can be repeated.
func (s *Store) DeletePeople(ctx context.Context, projectID int64, ids []string) error {
	n, _, err := s.writer(ctx)
	if err != nil {
		return err
	}
	if err := n.setDeleting(ctx, ids); err != nil {
		return err
	}
	conditions := []string{deletingSQL}
	if s.Copied() {
		if conditions, err = n.hashedDeleting(ctx); err != nil {
			return err
		}
	}
	for _, table := range []string{"events_v2", "activity", "person_links"} {
		for _, condition := range conditions {
			if err := s.change(ctx, table, "DELETE FROM "+table+" WHERE "+condition, projectID); err != nil {
				return fmt.Errorf("delete from %s: %w", table, err)
			}
		}
	}
	return n.setDeleting(ctx, nil)
}

// hashedDeleting returns conditions that together match the IDs in deleting_ids. Every copy runs
// a DELETE by itself, and one that is down does so once it is back, when that table is empty or
// has other IDs. So the text has to say it all, and it has hashes because it stays in Keeper.
func (n *node) hashedDeleting(ctx context.Context) ([]string, error) {
	hashes, err := collect(ctx, n.conn, func(rows driver.Rows) (h string, err error) { return h, rows.Scan(&h) },
		"SELECT DISTINCT hex(sipHash128(distinct_id)) FROM deleting_ids")
	var conditions []string
	for chunk := range slices.Chunk(hashes, maxHashes) {
		conditions = append(conditions, "project_id = $1 AND hex(sipHash128(distinct_id)) IN ('"+strings.Join(chunk, "', '")+"')")
	}
	return conditions, err
}

func (n *node) setDeleting(ctx context.Context, ids []string) error {
	if err := n.conn.Exec(ctx, "TRUNCATE TABLE deleting_ids"); err != nil || len(ids) == 0 {
		return err
	}
	batch, err := n.conn.PrepareBatch(ctx, "INSERT INTO deleting_ids (distinct_id)")
	if err != nil {
		return err
	}
	defer batch.Close() // does nothing after Send
	for _, id := range ids {
		if err := batch.Append(id); err != nil {
			return err
		}
	}
	return batch.Send()
}

// change runs a statement that deletes from a table, and waits until every server that is up has
// done it. A server that is down does it before it answers queries again.
func (s *Store) change(ctx context.Context, table, sql string, args ...any) error {
	writer, _, err := s.writer(ctx)
	if err != nil {
		return err
	}
	settings := clickhouse.Settings{}
	if s.Copied() {
		settings["lightweight_deletes_sync"] = 1 // the default waits for servers that are down
	}
	if err := writer.conn.Exec(clickhouse.Context(ctx, clickhouse.WithSettings(settings)), sql, args...); err != nil {
		return err
	}
	// Also one that is up only since a moment ago.
	return waitForCopies(ctx, s.upWith(writer), table)
}

// upWith returns the servers that are up to date, with this one first.
func (s *Store) upWith(first *node) []*node {
	nodes := []*node{first}
	for _, n := range s.nodes {
		if n != first && n.state.Load() == ready {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

// waitForCopies waits until all servers have done the last change of a table, which was made on
// the first one. It does not wait for one that stops meanwhile.
func waitForCopies(ctx context.Context, nodes []*node, table string) error {
	last, err := collect(ctx, nodes[0].conn, func(rows driver.Rows) (id string, err error) { return id, rows.Scan(&id) },
		`SELECT mutation_id FROM system.mutations WHERE database = currentDatabase() AND table = $1
		ORDER BY length(mutation_id) DESC, mutation_id DESC LIMIT 1`, table)
	if err != nil {
		return err
	}
	for i, n := range nodes {
		if i > 0 { // months that were dropped are not mutations
			err = n.conn.Exec(ctx, "SYSTEM SYNC REPLICA "+table+" LIGHTWEIGHT")
		}
		if err == nil && len(last) > 0 {
			err = n.waitForMutation(ctx, table, last[0])
		}
		if i > 0 && err != nil && ctx.Err() == nil && unavailable(err) {
			n.become(down, err)
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}
