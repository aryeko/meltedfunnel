package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Board is a set of charts that share dates and filters.
type Board struct {
	ID      int64
	Name    string
	Filters []byte // JSON
	Charts  []Chart
}

// Chart is a question with a name.
type Chart struct {
	ID      int64
	BoardID int64
	Name    string
	Query   []byte // JSON
}

// Boards returns the boards of a project without their charts, the oldest first.
func (s *Store) Boards(ctx context.Context, projectID int64) ([]Board, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, filters FROM dashboards WHERE project_id = $1 ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (b Board, err error) {
		return b, row.Scan(&b.ID, &b.Name, &b.Filters)
	})
}

// Board returns a board with its charts, the oldest first.
func (s *Store) Board(ctx context.Context, projectID, id int64) (Board, error) {
	b := Board{ID: id}
	err := s.pool.QueryRow(ctx, `SELECT name, filters FROM dashboards WHERE id = $1 AND project_id = $2`, id, projectID).Scan(&b.Name, &b.Filters)
	if err != nil {
		return b, found(err)
	}
	rows, err := s.pool.Query(ctx, `SELECT id, dashboard_id, name, query FROM insights WHERE dashboard_id = $1 ORDER BY id`, id)
	if err != nil {
		return b, err
	}
	b.Charts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Chart])
	return b, err
}

// CreateBoard stores a board and its charts, and returns its ID.
func (s *Store) CreateBoard(ctx context.Context, projectID int64, b Board) (id int64, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, err = createBoard(ctx, tx, projectID, b)
		return err
	})
	return id, err
}

func createBoard(ctx context.Context, tx pgx.Tx, projectID int64, b Board) (id int64, err error) {
	if err := tx.QueryRow(ctx, `INSERT INTO dashboards (project_id, name, filters) VALUES ($1, $2, $3) RETURNING id`,
		projectID, b.Name, b.Filters).Scan(&id); err != nil {
		return 0, err
	}
	for _, c := range b.Charts {
		if _, err := tx.Exec(ctx, `INSERT INTO insights (dashboard_id, name, query) VALUES ($1, $2, $3)`, id, c.Name, c.Query); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// UpdateBoard changes the name of a board if it is not empty, and the filters if they are not nil.
func (s *Store) UpdateBoard(ctx context.Context, projectID int64, b Board) error {
	return one(s.pool.Exec(ctx, `UPDATE dashboards SET name = coalesce(nullif($3, ''), name), filters = coalesce($4, filters)
		WHERE id = $1 AND project_id = $2`, b.ID, projectID, b.Name, b.Filters))
}

// DeleteBoard deletes a board and its charts.
func (s *Store) DeleteBoard(ctx context.Context, projectID, id int64) error {
	return one(s.pool.Exec(ctx, `DELETE FROM dashboards WHERE id = $1 AND project_id = $2`, id, projectID))
}

// Chart returns a chart of a project.
func (s *Store) Chart(ctx context.Context, projectID, id int64) (c Chart, err error) {
	err = s.pool.QueryRow(ctx, `SELECT i.id, dashboard_id, i.name, query FROM insights i JOIN dashboards d ON d.id = dashboard_id
		WHERE i.id = $1 AND project_id = $2`, id, projectID).Scan(&c.ID, &c.BoardID, &c.Name, &c.Query)
	return c, found(err)
}

// CreateChart adds a chart to a board of a project, and returns its ID.
func (s *Store) CreateChart(ctx context.Context, projectID int64, c Chart) (id int64, err error) {
	err = s.pool.QueryRow(ctx, `INSERT INTO insights (dashboard_id, name, query)
		SELECT id, $3, $4 FROM dashboards WHERE id = $1 AND project_id = $2 RETURNING id`,
		c.BoardID, projectID, c.Name, c.Query).Scan(&id)
	return id, found(err)
}

// UpdateChart changes the name of a chart if it is not empty, and the query if it is not nil.
func (s *Store) UpdateChart(ctx context.Context, projectID int64, c Chart) error {
	return one(s.pool.Exec(ctx, `UPDATE insights i SET name = coalesce(nullif($3, ''), i.name), query = coalesce($4, query)
		FROM dashboards d WHERE d.id = dashboard_id AND i.id = $1 AND project_id = $2`, c.ID, projectID, c.Name, c.Query))
}

// DeleteChart deletes a chart.
func (s *Store) DeleteChart(ctx context.Context, projectID, id int64) error {
	return one(s.pool.Exec(ctx, `DELETE FROM insights i USING dashboards d
		WHERE d.id = dashboard_id AND i.id = $1 AND project_id = $2`, id, projectID))
}

// found turns the error for a missing row into ErrNotFound.
func found(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// one returns ErrNotFound if a statement changed no row.
func one(done pgconn.CommandTag, err error) error {
	if err == nil && done.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
