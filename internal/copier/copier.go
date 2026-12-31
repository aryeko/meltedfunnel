// Package copier copies events from Postgres to ClickHouse, and drops them from Postgres
// once they are old.
package copier

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	interval   = time.Second     // between two looks for new events
	retryAfter = 5 * time.Second // after an error
	dropEvery  = time.Hour
)

// Worker copies events. Any number of servers can run one: only one at a time works.
type Worker struct {
	From      *postgres.Store
	To        *clickhouse.Store
	Metrics   *metrics.Metrics
	KeepWeeks int // how many weeks Postgres keeps, counting the current one, or 0 for all
	// How many months both databases keep, without the current one, or 0 for all.
	KeepMonths int
	Deleted    func() // called after people were deleted, or nil

	nextDrop time.Time
	nextFill time.Time
	// Held while files are rewritten: a DELETE would wait for that, and the next batch with it.
	rewriting sync.Mutex
}

// Run copies until ctx ends. After any error it starts again where it was.
func (w *Worker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		err := w.work(ctx)
		if ctx.Err() != nil {
			return
		}
		if !errors.Is(err, postgres.ErrCopying) { // another server does it
			slog.Error("copying to ClickHouse stopped, trying again soon", "error", err)
		}
		wait(ctx, retryAfter)
	}
}

func (w *Worker) work(ctx context.Context) error {
	source, err := w.From.OpenCopySource(ctx)
	if err != nil {
		return err
	}
	defer source.Close(context.WithoutCancel(ctx))
	// Everything below needs ClickHouse. The lag must grow also while it is down.
	oldest, err := source.OldestNew(ctx)
	if err != nil {
		return err
	}
	w.Metrics.SetOldestUncopied(oldest)
	if err := w.To.CreateTables(ctx); err != nil {
		return fmt.Errorf("create tables: %w", err)
	}
	if err := w.convert(ctx, source); err != nil {
		return fmt.Errorf("convert old events: %w", err)
	}
	if err := w.check(ctx, source); err != nil {
		return err
	}
	if err := w.checkLinks(ctx, source); err != nil {
		return err
	}
	if err := w.finishExpiring(ctx, source); err != nil {
		return err
	}
	if err := w.finishStarted(ctx, source); err != nil {
		return err
	}
	wiped, err := source.WipedAt(ctx)
	if err != nil {
		return err
	}
	background, stop := context.WithCancel(ctx)
	var running sync.WaitGroup
	running.Go(func() { w.fillActivity(background) })
	running.Go(func() { w.wipeAtNight(background, wiped) })
	defer running.Wait()
	defer stop()
	b, err := source.Unfinished(ctx)
	if err != nil {
		return err
	}
	if b != nil {
		if err := w.copy(ctx, source, b); err != nil {
			return err
		}
	}
	for {
		started := time.Now()
		if w.To.TablesMissing() && !started.Before(w.nextFill) {
			w.nextFill = started.Add(retryAfter)
			// Copying goes on without it, so this is not an error of the worker.
			if err := w.To.CreateTables(ctx); err != nil {
				slog.Warn("could not fill an empty ClickHouse server, trying again soon", "error", err)
			}
		}
		more, err := w.step(ctx, source)
		if err != nil {
			return err
		}
		if !more {
			wait(ctx, interval-time.Since(started))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// fillActivity adds older events to the table for weekly users and retention while new ones are
// copied. Until it is done, queries read the events instead.
func (w *Worker) fillActivity(ctx context.Context) {
	for ctx.Err() == nil {
		err := w.To.FillActivity(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		slog.Error("adding older events for weekly users and retention failed, trying again soon", "error", err)
		wait(ctx, retryAfter)
	}
}

// step copies one batch of new events and one of old ones, so neither holds up the other.
// It reports whether there is more to copy now.
func (w *Worker) step(ctx context.Context, source *postgres.CopySource) (more bool, err error) {
	b, oldest, err := source.NextNew(ctx)
	if err != nil {
		return false, err
	}
	w.Metrics.SetOldestUncopied(oldest)
	if b != nil {
		if err := w.copy(ctx, source, b); err != nil {
			return false, err
		}
		more = b.Full
	}
	b, err = source.NextOld(ctx)
	if err != nil {
		return false, err
	}
	if b != nil {
		return true, w.copy(ctx, source, b)
	}
	if linked, err := source.LoginsLinked(ctx); err != nil || !linked {
		if err == nil {
			err = w.linkOldLogins(ctx, source)
		}
		return true, err
	}
	if source.Upgrading() {
		return more, w.finishUpgrade(ctx, source)
	}
	if !w.rewriting.TryLock() {
		return more, nil
	}
	defer w.rewriting.Unlock()
	if deleted, err := w.deletePeople(ctx, source); err != nil || deleted {
		return true, err
	}
	if time.Now().Before(w.nextDrop) {
		return more, nil
	}
	if w.KeepWeeks > 0 {
		if done, err := w.dropOld(ctx, source); err != nil || !done {
			return more, err
		}
	}
	if err := w.expire(ctx, source); err != nil {
		return more, err
	}
	w.nextDrop = time.Now().Add(dropEvery)
	return more, nil
}

func (w *Worker) copy(ctx context.Context, source *postgres.CopySource, b *postgres.Batch) error {
	return w.copyTo(ctx, source, b, w.To.Insert, w.To.Count)
}

// copyTo copies a batch with insert into the table that count counts.
func (w *Worker) copyTo(ctx context.Context, source *postgres.CopySource, b *postgres.Batch,
	insert func(context.Context, string, func(func(*postgres.Event) error) error) (uint64, error),
	count func(context.Context) (uint64, error)) error {
	start := time.Now()
	var received []time.Time
	read := func(add func(*postgres.Event) error) error {
		received = nil
		return source.Read(ctx, b, func(e *postgres.Event) error {
			if !b.Old {
				received = append(received, e.ReceivedAt)
			}
			return add(e)
		})
	}
	n, err := insert(ctx, b.Token, read)
	if err != nil {
		return fmt.Errorf("copy batch %s: %w", b.Token, err)
	}
	// Before the batch counts as done, make sure that ClickHouse took all of it. It would
	// also skip a batch if it wrongly took its token for a repeated one.
	before, _, err := source.Copied(ctx)
	if err != nil {
		return err
	}
	stored, err := count(ctx)
	if err != nil {
		return err
	}
	if stored < before+n && w.To.Copied() {
		slog.Warn("ClickHouse skipped events that no copy has, storing them again", "batch", b.Token, "missing", before+n-stored)
		if err := w.To.InsertMissing(ctx, b.Token, read); err != nil {
			return fmt.Errorf("store the missing events of batch %s: %w", b.Token, err)
		}
		if stored, err = count(ctx); err != nil {
			return err
		}
	}
	if stored != before+n {
		return fmt.Errorf("ClickHouse has %d events after batch %s, want %d", stored, b.Token, before+n)
	}
	visible := time.Now()
	links, err := source.Finish(ctx, b, n)
	if err != nil {
		return err
	}
	w.Metrics.ObserveCopy(start, visible, int(n), received)
	w.observeLogins(links)
	return w.sendLinks(ctx, source)
}

// convert moves the events that an older version stored in ClickHouse to the table for this
// one. If that version stopped in the middle of a batch, it is completed in the old table
// first.
func (w *Worker) convert(ctx context.Context, source *postgres.CopySource) error {
	if old, err := w.To.HasOldEvents(ctx); err != nil || !old {
		return err
	}
	b, err := source.Unfinished(ctx)
	if err != nil {
		return err
	}
	if b != nil {
		if err := w.copyTo(ctx, source, b, w.To.InsertOld, w.To.CountOld); err != nil {
			return err
		}
	}
	return w.To.Convert(ctx)
}

// check stops a worker whose two databases do not belong together, such as after one of
// them was deleted. ClickHouse can have lost what an unfinished deletion was to remove.
func (w *Worker) check(ctx context.Context, source *postgres.CopySource) error {
	want, unfinished, err := source.Copied(ctx)
	if err != nil {
		return err
	}
	stored, err := w.To.Count(ctx)
	if err != nil {
		return err
	}
	deleting, err := source.Deleting(ctx)
	if err != nil {
		return err
	}
	if stored < want-deleting || stored > want && !unfinished {
		return fmt.Errorf("ClickHouse has %d events, but %d were copied to it", stored, want)
	}
	return nil
}

// checkLinks sends the links again if ClickHouse does not have what was sent. It can also have
// some that were sent just before a crash.
func (w *Worker) checkLinks(ctx context.Context, source *postgres.CopySource) error {
	links, err := source.Links(ctx)
	if err != nil {
		return err
	}
	n, err := w.To.CountLinks(ctx)
	if err != nil {
		return err
	}
	if n < links.AtSent || n > links.All {
		slog.Warn("sending all links to ClickHouse again", "clickhouse", n, "postgres", links.All)
		return w.resendLinks(ctx, source)
	}
	return w.sendLinks(ctx, source)
}

func (w *Worker) resendLinks(ctx context.Context, source *postgres.CopySource) error {
	if err := w.To.DeleteLinks(ctx); err != nil {
		return err
	}
	if err := source.LinksSent(ctx, 0); err != nil {
		return err
	}
	return w.sendLinks(ctx, source)
}

// sendLinks sends the links that changed. A crash in between repeats them, which is harmless.
func (w *Worker) sendLinks(ctx context.Context, source *postgres.CopySource) error {
	sent, version, err := source.LinkVersions(ctx)
	if err != nil || sent == version {
		return err
	}
	if err := w.To.InsertLinks(ctx, func(add func(people.Link, int64) error) error {
		return source.ReadLinks(ctx, sent, add)
	}); err != nil {
		return fmt.Errorf("send links: %w", err)
	}
	return source.LinksSent(ctx, version)
}

// linkOldLogins applies the logins from before links existed. It reads them from ClickHouse,
// because Postgres may have dropped some.
func (w *Worker) linkOldLogins(ctx context.Context, source *postgres.CopySource) error {
	logins, err := w.To.Logins(ctx)
	if err != nil {
		return fmt.Errorf("read old logins: %w", err)
	}
	results, err := source.LinkOldLogins(ctx, logins)
	if err != nil {
		return fmt.Errorf("apply old logins: %w", err)
	}
	w.observeLogins(results)
	return w.sendLinks(ctx, source)
}

func (w *Worker) observeLogins(results postgres.LinkResults) {
	for result, n := range results {
		w.Metrics.CountLogins(string(result), n)
	}
	if known, id := results[people.RefusedKnown], results[people.RefusedID]; known+id > 0 {
		slog.Warn("logins did not merge two IDs", "both_known", known, "placeholder_id", id)
	}
}

func (w *Worker) finishUpgrade(ctx context.Context, source *postgres.CopySource) error {
	want, err := source.WeekCounts(ctx)
	if err != nil {
		return err
	}
	got, err := w.To.WeekCounts(ctx)
	if err != nil {
		return err
	}
	if err := Compare(want, got); err != nil {
		return err
	}
	done, err := source.FinishUpgrade(ctx)
	if done {
		slog.Info("all events are in ClickHouse, which answers queries from now on")
	}
	return err
}

// Compare returns an error that names the first difference between the events in Postgres
// and in ClickHouse.
func Compare(postgresCounts, clickHouseCounts []postgres.WeekCount) error {
	same := func(a, b postgres.WeekCount) bool {
		return a.ProjectID == b.ProjectID && a.Week.Equal(b.Week) && a.Events == b.Events && a.UUIDs == b.UUIDs
	}
	if slices.EqualFunc(postgresCounts, clickHouseCounts, same) {
		return nil
	}
	i := 0
	for i < min(len(postgresCounts), len(clickHouseCounts)) && same(postgresCounts[i], clickHouseCounts[i]) {
		i++
	}
	at := func(all []postgres.WeekCount) string {
		if i == len(all) {
			return "nothing more"
		}
		return fmt.Sprintf("%d events of project %d in the week of %s", all[i].Events, all[i].ProjectID, all[i].Week.UTC().Format(time.DateOnly))
	}
	return fmt.Errorf("the databases differ: Postgres has %s, ClickHouse has %s", at(postgresCounts), at(clickHouseCounts))
}

// dropOld drops the weeks that Postgres no longer keeps, once ClickHouse has their events. It
// returns false if it must be tried again after the next batch.
func (w *Worker) dropOld(ctx context.Context, source *postgres.CopySource) (done bool, err error) {
	keepFrom := postgres.WeekOf(time.Now()).AddDate(0, 0, -7*(w.KeepWeeks-1))
	weeks, err := source.WeeksBefore(ctx, keepFrom)
	if err != nil {
		return false, err
	}
	for _, week := range weeks {
		want, err := source.CountWeek(ctx, week)
		if err != nil {
			return false, err
		}
		got, err := w.To.CountWeek(ctx, week)
		if err != nil {
			return false, err
		}
		// ClickHouse can have more: events that came early and were already deleted from
		// the catch-all partition when their week began.
		if got < want {
			return false, fmt.Errorf("the week of %s has %d events in Postgres, but only %d in ClickHouse", week.Format(time.DateOnly), want, got)
		}
		dropped, err := source.DropWeek(ctx, week)
		if err != nil || !dropped {
			return false, err
		}
		slog.Info("dropped a week from Postgres", "week", week.Format(time.DateOnly), "events", want)
	}
	return true, source.KeepFrom(ctx, keepFrom)
}

func wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
