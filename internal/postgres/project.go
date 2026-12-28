package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ErrUpgrading means that events from before an upgrade are still being copied.
var ErrUpgrading = errors.New("events from before the upgrade are still being copied")

// CreateProjectWith creates a project and stores its first events, both or neither. If a
// project has this read key, it does nothing and returns created as false. Nobody gets to
// know the write token, so no more events can come. The events must be in time order.
func (s *Store) CreateProjectWith(ctx context.Context, name, readKey string, events func() []*Event) (id int64, created bool, err error) {
	keyHash, tokenHash := sha256.Sum256([]byte(readKey)), sha256.Sum256([]byte(rand.Text()))
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Two servers can start together.
		if err := lockSchema(ctx, tx); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id FROM projects WHERE read_key_hash = $1`, keyHash[:]).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if s.counting.Load() {
			return ErrUpgrading // or these events would be missing in the totals
		}
		if err := tx.QueryRow(ctx, `INSERT INTO projects (name, token_hash, read_key_hash) VALUES ($1, $2, $3) RETURNING id`,
			name, tokenHash[:], keyHash[:]).Scan(&id); err != nil {
			return err
		}
		all := events()
		if len(all) > 0 {
			if err := CreateWeeks(ctx, tx, all[0].Timestamp, all[len(all)-1].Timestamp.Add(time.Microsecond)); err != nil {
				return err
			}
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"events"},
			[]string{"project_id", "timestamp", "received_at", "uuid", "event", "distinct_id", "properties"},
			pgx.CopyFromSlice(len(all), func(i int) ([]any, error) {
				e := all[i]
				return []any{id, e.Timestamp, e.ReceivedAt, pgtype.UUID{Bytes: e.UUID, Valid: true}, e.Name, e.DistinctID, e.Properties}, nil
			}))
		created = err == nil
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("create project %s: %w", name, err)
	}
	return id, created, nil
}
