package bench

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// candidates are indexes to compare with those the server creates. An index that earns
// its place moves to internal/postgres/schema.sql, as two did in step 1.
var candidates = map[string]string{
	// Rejected in step 1: weekly users got slower than without any index.
	"unique_users": "(project_id, timestamp) INCLUDE (distinct_id)",
	// Rejected in step 1: one user's events in under a millisecond, but at 10M events
	// ingest no longer holds 12,800 events per second.
	"timeline": "(project_id, distinct_id, timestamp, uuid)",
}

// IndexNames are the candidate indexes that Load accepts.
func IndexNames() []string { return slices.Sorted(maps.Keys(candidates)) }

// Index is one index on the events table, with its size in all partitions.
type Index struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Bytes      int64  `json:"bytes"`
}

func checkIndexNames(names []string) error {
	for _, name := range names {
		if _, ok := candidates[name]; !ok {
			return fmt.Errorf("no candidate index named %q; there are %s", name, strings.Join(IndexNames(), ", "))
		}
	}
	return nil
}

// setIndexes leaves the events table with these candidates and no others, next to the
// indexes that the server creates.
func setIndexes(ctx context.Context, tx pgx.Tx, names []string) error {
	rows, err := tx.Query(ctx, `
		SELECT indexrelid::regclass::text FROM pg_index
		WHERE indrelid = 'events'::regclass AND starts_with(indexrelid::regclass::text, 'candidate_')`)
	if err != nil {
		return err
	}
	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, index := range old {
		if _, err := tx.Exec(ctx, "DROP INDEX "+index); err != nil {
			return err
		}
	}
	for _, name := range names {
		index := "candidate_" + name
		if _, err := tx.Exec(ctx, "CREATE INDEX "+index+" ON events "+candidates[name]); err != nil {
			return fmt.Errorf("create index %s: %w", index, err)
		}
	}
	return nil
}

func readIndexes(ctx context.Context, conn *pgx.Conn) ([]Index, error) {
	rows, err := conn.Query(ctx, `
		SELECT indexrelid::regclass::text, pg_get_indexdef(indexrelid),
			(SELECT sum(pg_relation_size(relid))::bigint FROM pg_partition_tree(indexrelid))
		FROM pg_index WHERE indrelid = 'events'::regclass ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Index])
}
