package clickhouse

import (
	"context"
	"fmt"
)

// The IDs of the people who are being deleted. They have a table because the text of a DELETE
// stays in ClickHouse's logs and can't be long.
const deletingSchema = `CREATE TABLE IF NOT EXISTS deleting_ids (distinct_id String) ENGINE = Memory`

const deletingSQL = `project_id = $1 AND distinct_id IN (SELECT distinct_id FROM deleting_ids)`

// CountOf counts the events of some IDs, for DeletePeople.
func (s *Store) CountOf(ctx context.Context, projectID int64, ids []string) (n uint64, err error) {
	if err := s.setDeleting(ctx, ids); err != nil {
		return 0, err
	}
	err = s.conn.QueryRow(ctx, "SELECT count() FROM events_v2 WHERE "+deletingSQL, projectID).Scan(&n)
	return n, err
}

// DeletePeople hides all that is stored about some IDs. The table activity must be filled, and
// nothing else may write meanwhile. After an error, it can be repeated.
func (s *Store) DeletePeople(ctx context.Context, projectID int64, ids []string) error {
	if err := s.setDeleting(ctx, ids); err != nil {
		return err
	}
	for _, table := range []string{"events_v2", "activity", "person_links"} {
		if err := s.conn.Exec(ctx, "DELETE FROM "+table+" WHERE "+deletingSQL, projectID); err != nil {
			return fmt.Errorf("delete from %s: %w", table, err)
		}
	}
	return s.setDeleting(ctx, nil)
}

func (s *Store) setDeleting(ctx context.Context, ids []string) error {
	if err := s.conn.Exec(ctx, "TRUNCATE TABLE deleting_ids"); err != nil || len(ids) == 0 {
		return err
	}
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO deleting_ids (distinct_id)")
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
