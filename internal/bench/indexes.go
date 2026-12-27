package bench

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// candidates are the indexes that step 1 compares, each named after the query it is
// meant for. The server does not create them. An index that earns its place moves to
// internal/postgres/schema.sql.
var candidates = map[string]string{
	"trend":        "(project_id, event, timestamp)",
	"unique_users": "(project_id, timestamp) INCLUDE (distinct_id)",
	// Holds the rows in the order that counting distinct users per week needs, so
	// the query does not have to sort. The expression must match the query's.
	"unique_users_sorted": "(project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp)",
	"timeline":            "(project_id, distinct_id, timestamp, uuid)",
}

// IndexNames are the candidate indexes that Load accepts.
func IndexNames() []string { return slices.Sorted(maps.Keys(candidates)) }

// Index is one index on the events table.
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

// setIndexes leaves the events table with these candidate indexes and no others.
func setIndexes(ctx context.Context, tx pgx.Tx, names []string) error {
	for _, name := range IndexNames() {
		index := "candidate_" + name
		if _, err := tx.Exec(ctx, "DROP INDEX IF EXISTS "+index); err != nil {
			return err
		}
		if !slices.Contains(names, name) {
			continue
		}
		if _, err := tx.Exec(ctx, "CREATE INDEX "+index+" ON events "+candidates[name]); err != nil {
			return fmt.Errorf("create index %s: %w", index, err)
		}
	}
	return nil
}

func readIndexes(ctx context.Context, conn *pgx.Conn) ([]Index, error) {
	rows, err := conn.Query(ctx, `
		SELECT indexrelid::regclass::text, pg_get_indexdef(indexrelid), pg_relation_size(indexrelid)
		FROM pg_index WHERE indrelid = 'events'::regclass ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Index])
}
