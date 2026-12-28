package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ErrUpgrading means that events from before an upgrade are still being copied.
var ErrUpgrading = errors.New("events from before the upgrade are still being copied")

// Project owns events, keys and boards.
type Project struct {
	ID   int64
	Name string
	Demo bool // its events are made up, and it has no write key
}

// Projects returns all projects, the oldest first.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, is_demo FROM projects ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Project])
}

// Project returns one project.
func (s *Store) Project(ctx context.Context, id int64) (p Project, err error) {
	err = s.pool.QueryRow(ctx, `SELECT id, name, is_demo FROM projects WHERE id = $1`, id).Scan(&p.ID, &p.Name, &p.Demo)
	return p, found(err)
}

// CreateProject creates a project with one write key.
func (s *Store) CreateProject(ctx context.Context, name, writeKey string) (p Project, err error) {
	p.Name = name
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO projects (name) VALUES ($1) RETURNING id`, name).Scan(&p.ID); err != nil {
			return err
		}
		_, err := createKey(ctx, tx, p.ID, WriteKey, "First write key", writeKey)
		return err
	})
	return p, err
}

// CreateDemo creates a project and stores its events and a board, all or nothing. If a
// project has this read key, it adds no events and returns created as false. The project has
// no write key, so no more events can come. The events must be in time order.
func (s *Store) CreateDemo(ctx context.Context, name, readKey string, board Board, events func() []*Event) (id int64, created bool, err error) {
	keyHash := sha256.Sum256([]byte(readKey))
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Two servers can start together.
		if err := lockSchema(ctx, tx); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id FROM projects WHERE read_key_hash = $1`, keyHash[:]).Scan(&id)
		if err == nil {
			return upgradeDemo(ctx, tx, id, board)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if s.counting.Load() {
			return ErrUpgrading // or these events would be missing in the totals
		}
		if err := tx.QueryRow(ctx, `INSERT INTO projects (name, read_key_hash, is_demo) VALUES ($1, $2, true) RETURNING id`,
			name, keyHash[:]).Scan(&id); err != nil {
			return err
		}
		if _, err := createKey(ctx, tx, id, ReadKey, "First read key", readKey); err != nil {
			return err
		}
		if _, err := createBoard(ctx, tx, id, board); err != nil {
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

// upgradeDemo marks a demo project from before there were boards, and gives it its board.
func upgradeDemo(ctx context.Context, tx pgx.Tx, id int64, board Board) error {
	marked, err := tx.Exec(ctx, `UPDATE projects SET is_demo = true WHERE id = $1 AND NOT is_demo`, id)
	if err != nil || marked.RowsAffected() == 0 {
		return err
	}
	_, err = createBoard(ctx, tx, id, board)
	return err
}
