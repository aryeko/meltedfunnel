package bench

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Index is one index on the events table in Postgres, with its size in all partitions.
type Index struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Bytes      int64  `json:"bytes"`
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
