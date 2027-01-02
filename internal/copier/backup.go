package copier

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// A backup needs both databases as they were at one moment. Between two batches they are in step,
// so the copy worker freezes them there: ClickHouse by cloning its tables, Postgres with a
// snapshot. Then it goes on, and the backup is written from what is frozen.

// backUpAgainAfter is how long a backup at night waits after one that failed.
const backUpAgainAfter = 10 * time.Minute

// ErrNotCopying means that this server can't make a backup now.
var ErrNotCopying = errors.New("only a server that copies events to ClickHouse can make a backup: another one does, or the log says what is wrong")

type backups struct {
	once    sync.Once
	asked   chan chan<- backupResult
	freezes chan chan<- frozen
	working atomic.Bool // whether someone listens to asked

	lastNight time.Time // of the newest backup that was made at night
	notBefore time.Time // after an error
	unsaved   atomic.Bool
}

type backupResult struct {
	name string
	err  error
}

type frozen struct {
	snapshot *postgres.Snapshot
	err      error
}

func (b *backups) init() {
	b.once.Do(func() {
		b.asked = make(chan chan<- backupResult)
		b.freezes = make(chan chan<- frozen)
	})
}

// BackUp makes a backup that stays until someone deletes it, and returns its name.
func (w *Worker) BackUp(ctx context.Context) (name string, err error) {
	if w.Backups == nil {
		return "", errors.New("BACKUP_DIR is not set")
	}
	w.backups.init()
	done := make(chan backupResult, 1)
	for { // until nothing else is being done at night
		if !w.backups.working.Load() {
			return "", ErrNotCopying
		}
		select {
		case w.backups.asked <- done:
			r := <-done
			return r.name, r.err
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (w *Worker) startBackups(ctx context.Context) {
	if w.Backups == nil {
		return
	}
	w.saveDeleted(ctx)
	all, err := w.Backups.List()
	if err != nil {
		slog.Error("reading the folder for backups failed", "error", err)
	}
	w.backups.lastNight = time.Time{}
	for _, b := range all {
		w.Metrics.SetLastBackup(b.MadeAt)
		if b.Nightly {
			w.backups.lastNight = b.MadeAt
		}
	}
	w.backups.working.Store(true)
}

func (w *Worker) stopBackups() { w.backups.working.Store(false) }

// backUpIfAsked makes the backup that someone asks for within a time.
func (w *Worker) backUpIfAsked(ctx context.Context, within time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(within):
		if w.backups.unsaved.Load() {
			w.saveDeleted(ctx)
		}
	case done := <-w.backups.asked:
		name, err := w.makeBackup(ctx, false)
		if err != nil {
			slog.Error("the backup failed", "error", err)
		}
		done <- backupResult{name, err}
	}
}

// backUpAtNight makes a backup if the last one is from before the hour for it.
func (w *Worker) backUpAtNight(ctx context.Context, now time.Time) {
	if w.Backups == nil || w.KeepBackups == 0 || !wipeDue(now, w.backups.lastNight) || now.Before(w.backups.notBefore) {
		return
	}
	if _, err := w.makeBackup(ctx, true); err != nil {
		if ctx.Err() == nil {
			slog.Error("the backup failed, trying again in a while", "error", err, "after", backUpAgainAfter)
			w.backups.notBefore = now.Add(backUpAgainAfter)
		}
		return
	}
	w.backups.lastNight = now
	if err := w.Backups.Prune(w.KeepBackups); err != nil {
		slog.Error("deleting old backups failed", "error", err)
	}
}

func (w *Worker) makeBackup(ctx context.Context, nightly bool) (name string, err error) {
	start := time.Now()
	draft, err := w.Backups.Create(start)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, draft.Discard())
		}
	}()
	defer func() {
		// Also after a cancel, or the clones would keep their files until the next backup.
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := w.To.Unfreeze(clean); err != nil {
			slog.Error("deleting the clones for a backup failed, the next backup tries again", "error", err)
		}
	}()
	snapshot, err := w.askForFreeze(ctx)
	if err != nil {
		return "", fmt.Errorf("freeze the databases: %w", err)
	}
	about := backup.About{Nightly: nightly, MadeAt: snapshot.At, Events: snapshot.Copied, LoginsFrom: snapshot.WaitingFrom}
	err = snapshot.Write(ctx, func(table string) (io.WriteCloser, error) {
		return createSynced(draft.Path(filepath.Join(backup.PostgresDir, table+".csv")))
	})
	snapshot.Close(ctx)
	if err != nil {
		return "", err
	}
	if about.Months, err = w.To.FrozenMonths(ctx); err != nil {
		return "", err
	}
	if about.Logins, err = w.To.FrozenLogins(ctx, about.LoginsFrom); err != nil {
		return "", err
	}
	var events uint64
	for _, m := range about.Months {
		events += m.Events
	}
	if events != about.Events {
		return "", fmt.Errorf("the clone has %d events, but %d were copied", events, about.Events)
	}
	bytes, err := w.To.BackUpFrozen(ctx, draft.OnDisk(backup.ClickHouseFile))
	if err != nil {
		return "", fmt.Errorf("back up ClickHouse: %w", err)
	}
	if err := draft.Finish(about); err != nil {
		return "", err
	}
	w.saveDeleted(ctx)
	w.Metrics.SetLastBackup(about.MadeAt)
	slog.Info("made a backup", "backup", draft.Name, "events", events, "clickhouse_bytes", bytes, "took", time.Since(start).Round(time.Millisecond))
	return draft.Name, nil
}

// askForFreeze waits until the copy worker has frozen both databases between two batches.
func (w *Worker) askForFreeze(ctx context.Context) (*postgres.Snapshot, error) {
	done := make(chan frozen, 1)
	select {
	case w.backups.freezes <- done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	f := <-done
	return f.snapshot, f.err
}

// freezeIfAsked is called between two batches.
func (w *Worker) freezeIfAsked(ctx context.Context, source *postgres.CopySource) {
	select {
	case done := <-w.backups.freezes:
		start := time.Now()
		var f frozen
		if f.err = w.To.Freeze(ctx); f.err == nil {
			f.snapshot, f.err = source.Snapshot(ctx)
		}
		slog.Info("froze the databases for a backup", "took", time.Since(start).Round(time.Millisecond))
		done <- f
	default:
	}
}

// saveDeleted writes the list of deleted people beside the backups. Without it, a deletion still
// goes on, and the list is tried again every minute.
func (w *Worker) saveDeleted(ctx context.Context) {
	if w.Backups == nil {
		return
	}
	now := time.Now()
	people, err := w.From.DeletedPeople(ctx)
	if err == nil {
		err = w.Backups.SaveDeleted(people, now)
	}
	w.backups.unsaved.Store(err != nil)
	if err != nil && ctx.Err() == nil {
		slog.Error("saving the list of deleted people beside the backups failed, trying again soon", "error", err)
	}
}

type syncedFile struct{ *os.File }

func createSynced(path string) (io.WriteCloser, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return syncedFile{file}, err
}

// Close returns once the file is on the disk.
func (f syncedFile) Close() error { return errors.Join(f.Sync(), f.File.Close()) }
