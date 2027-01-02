package copier

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	// peopleAtOnce limits how many persons one query asks about.
	peopleAtOnce = 10_000
	// Hidden rows are wiped at this hour, in UTC, or later if no server ran then.
	wipeHour = 2
	// Between two months that are rewritten, so that waiting deletions get their turn.
	wipePause = 2 * interval
)

// expire deletes events that are older than the limit from both databases. It does nothing
// until the oldest month is over the limit.
func (w *Worker) expire(ctx context.Context, source *postgres.CopySource) error {
	from := postgres.FirstKept(time.Now(), w.KeepMonths)
	if from.IsZero() {
		return nil
	}
	if filled, err := w.To.ActivityFilled(ctx); err != nil || !filled {
		return err // or the older events that are being added could come back
	}
	// ClickHouse must never have fewer events of a week than Postgres.
	if weeks, err := source.WeeksBefore(ctx, from); err != nil || len(weeks) > 0 {
		return err
	}
	last, _, err := source.Expiring(ctx)
	if err != nil {
		return err
	}
	// Also when the month was done before: events can have been on their way then.
	old, err := w.To.HasMonthsBefore(ctx, from)
	if err != nil || !old && !from.After(last) {
		return err
	}
	n, err := w.To.CountExpired(ctx, from)
	if err != nil {
		return err
	}
	if err := source.StartExpiring(ctx, from, n); err != nil {
		return err
	}
	return w.finishExpiring(ctx, source)
}

// finishExpiring does what StartExpiring announced, or the rest of it.
func (w *Worker) finishExpiring(ctx context.Context, source *postgres.CopySource) error {
	from, unfinished, err := source.Expiring(ctx)
	if err != nil || !unfinished {
		return err
	}
	if err := source.DeleteExpired(ctx, from); err != nil {
		return fmt.Errorf("delete old events from Postgres: %w", err)
	}
	if err := w.To.Expire(ctx, from); err != nil {
		return fmt.Errorf("delete old events from ClickHouse: %w", err)
	}
	if err := w.forgetPeople(ctx, source); err != nil {
		return fmt.Errorf("delete the IDs of people without events: %w", err)
	}
	before, _, err := source.Copied(ctx)
	if err != nil {
		return err
	}
	if err := source.FinishDeleting(ctx); err != nil {
		return err
	}
	after, _, err := source.Copied(ctx)
	if err != nil {
		return err
	}
	slog.Info("deleted old events", "before", from.Format(time.DateOnly), "events", before-after)
	return w.check(ctx, source)
}

// forgetPeople deletes the links of everyone who has no events any more.
func (w *Worker) forgetPeople(ctx context.Context, source *postgres.CopySource) error {
	forgotten := 0
	for after := (people.ID{}); ; {
		persons, err := source.People(ctx, after, peopleAtOnce)
		if err != nil {
			return err
		}
		if len(persons) == 0 {
			break
		}
		after = persons[len(persons)-1].ID
		var ids []people.ID
		for _, p := range persons {
			for _, id := range p.IDs {
				ids = append(ids, people.ID{ProjectID: p.ProjectID, DistinctID: id})
			}
		}
		active, err := w.To.Active(ctx, ids)
		if err != nil {
			return err
		}
		var gone []people.ID
	persons:
		for _, p := range persons {
			for _, id := range p.IDs {
				if active[people.ID{ProjectID: p.ProjectID, DistinctID: id}] {
					continue persons
				}
			}
			gone = append(gone, p.ID)
		}
		n, err := source.ForgetPeople(ctx, gone)
		if err != nil {
			return err
		}
		forgotten += n
	}
	if forgotten == 0 {
		return nil
	}
	return w.resendLinks(ctx, source)
}

// atNight removes rows that were deleted during the day from ClickHouse's files, and then makes a
// backup, while events are copied. In between, it makes the backups that someone asks for.
func (w *Worker) atNight(ctx context.Context, wiped time.Time) {
	w.startBackups(ctx)
	defer w.stopBackups()
	for ctx.Err() == nil {
		now := time.Now()
		if wipeDue(now, wiped) {
			if err := w.wipe(ctx); err == nil {
				wiped = now
			} else if ctx.Err() == nil {
				slog.Error("removing deleted rows from the files failed, trying again soon", "error", err)
			}
		}
		// A backup would keep the rows that are only hidden, so it waits for that.
		if !wipeDue(now, wiped) {
			w.backUpAtNight(ctx, now)
		}
		w.backUpIfAsked(ctx, time.Minute)
	}
}

func (w *Worker) wipe(ctx context.Context) error {
	started, err := w.From.StartWiping(ctx)
	if err != nil {
		return err
	}
	if err := w.To.Wipe(ctx, func(rewrite func() error) error {
		wait(ctx, wipePause)
		w.rewriting.Lock()
		defer w.rewriting.Unlock()
		return rewrite()
	}); err != nil {
		return err
	}
	return w.From.Wiped(ctx, started)
}

// wipeDue reports whether wipeHour has passed since the last time.
func wipeDue(now, last time.Time) bool {
	now = now.UTC()
	due := time.Date(now.Year(), now.Month(), now.Day(), wipeHour, 0, 0, 0, time.UTC)
	if now.Before(due) {
		due = due.AddDate(0, 0, -1)
	}
	return last.Before(due)
}
