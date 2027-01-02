package copier

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// deletePeople does the next deletion that was requested. It returns false if there is none, or
// if older events are still being added somewhere, which could bring a person back.
func (w *Worker) deletePeople(ctx context.Context, source *postgres.CopySource) (deleted bool, err error) {
	d, err := source.NextDeletion(ctx)
	if err != nil || d == nil {
		return false, err
	}
	if !d.Started {
		if filled, err := w.To.ActivityFilled(ctx); err != nil || !filled {
			return false, err
		}
		n, err := w.To.CountOf(ctx, d.ProjectID, d.IDs)
		if err != nil {
			return false, err
		}
		if err := source.StartDeletion(ctx, d, n); err != nil {
			return false, err
		}
	}
	return true, w.finishDeletion(ctx, source, d)
}

// finishStarted does the rest of a deletion of people that an earlier worker started.
func (w *Worker) finishStarted(ctx context.Context, source *postgres.CopySource) error {
	d, err := source.NextDeletion(ctx)
	if err != nil || d == nil || !d.Started {
		return err
	}
	return w.finishDeletion(ctx, source, d)
}

func (w *Worker) finishDeletion(ctx context.Context, source *postgres.CopySource, d *postgres.DueDeletion) error {
	// First, so that nobody is told that a person is gone whom a restore would bring back.
	w.saveDeleted(ctx)
	if err := source.DeleteLinks(ctx, d); err != nil {
		return fmt.Errorf("delete links from Postgres: %w", err)
	}
	if err := w.To.DeletePeople(ctx, d.ProjectID, d.IDs); err != nil {
		return fmt.Errorf("delete people from ClickHouse: %w", err)
	}
	if err := source.FinishDeletion(ctx, d); err != nil {
		return err
	}
	if w.Deleted != nil {
		w.Deleted()
	}
	slog.Info("deleted people", "deletion", d.ID, "project", d.ProjectID, "ids", len(d.IDs))
	return w.check(ctx, source)
}
