// Package restore fills lost databases from a backup. If only one of them is lost, the other
// supplies what came after the backup.
package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"time"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// latest is how long before the last event the links in ClickHouse may not be complete.
const latest = time.Minute

// Restore is one restore.
type Restore struct {
	Folder     *backup.Folder
	Postgres   *postgres.Store
	ClickHouse *clickhouse.Store
	Out        io.Writer // for the person who waits
}

// Run restores every database that is empty. If it stops halfway, it can be run again. No server
// may be running.
func (r *Restore) Run(ctx context.Context, name string) error {
	b, err := r.Folder.Open(name)
	if err != nil {
		return err
	}
	source, err := r.Postgres.OpenCopySource(ctx)
	if errors.Is(err, postgres.ErrCopying) {
		return errors.New("the server is running: stop it first")
	}
	if err != nil {
		return err
	}
	defer source.Close(context.WithoutCancel(ctx))
	noPostgres, err := source.Empty(ctx)
	if err != nil {
		return err
	}
	noClickHouse, err := r.ClickHouse.Empty(ctx)
	if err != nil {
		return err
	}
	if !noPostgres && !noClickHouse {
		return errors.New("both databases have events, and a restore never deletes any: to go back to the backup, delete the volumes of both first")
	}
	then, deleted, err := r.read(ctx, b)
	if err != nil {
		return err
	}
	if noClickHouse {
		if err := r.clickHouse(ctx, source, b, then, deleted, noPostgres); err != nil {
			return fmt.Errorf("restore ClickHouse: %w", err)
		}
	}
	if noPostgres {
		if err := r.postgres(ctx, source, b, then, deleted, noClickHouse); err != nil {
			return fmt.Errorf("restore Postgres: %w", err)
		}
	}
	r.say("Done. Start the server with: docker compose up -d")
	return nil
}

func (r *Restore) say(format string, args ...any) { fmt.Fprintf(r.Out, format+"\n", args...) }

// read returns how far copying was at the backup, and who was deleted since.
func (r *Restore) read(ctx context.Context, b backup.Backup) (then postgres.CopiedThen, deleted backup.DeletedPeople, err error) {
	table, err := r.Folder.Table(b.Name, "copy_state")
	if err != nil {
		return then, nil, err
	}
	defer table.Close()
	if then, err = postgres.ReadCopied(table); err != nil {
		return then, nil, err
	}
	deleted, current, err := r.Folder.Deleted()
	if err != nil {
		return then, nil, err
	}
	if current.IsZero() {
		r.say("WARNING: the file deleted-people is missing beside the backup. People who were deleted after the backup can come back.")
	} else {
		r.say("The list of deleted people is from %s. Whoever was deleted later can come back.", current.UTC().Format(time.DateTime+" UTC"))
	}
	// Postgres knows more if it is not lost.
	known, err := r.Postgres.DeletedPeople(ctx)
	if err != nil {
		return then, nil, err
	}
	for id, at := range known {
		if at.After(deleted[id]) {
			deleted[id] = at
		}
	}
	for id, at := range deleted {
		if !at.After(b.MadeAt) {
			delete(deleted, id) // the backup doesn't have them
		}
	}
	return then, deleted, nil
}

func (r *Restore) clickHouse(ctx context.Context, source *postgres.CopySource, b backup.Backup, then postgres.CopiedThen, deleted backup.DeletedPeople, noPostgres bool) error {
	r.say("ClickHouse is empty. Restoring %d events from %s.", b.Events, b.Name)
	restored, err := r.ClickHouse.Restore(ctx, path.Join(r.Folder.OnDisk, b.Name, backup.ClickHouseFile), b.Months)
	if err != nil {
		return err
	}
	defer restored.Close()
	if err := r.deleteAgain(ctx, restored, then, deleted); err != nil {
		return err
	}
	if !noPostgres {
		// Before the events are there: after a crash, ClickHouse must still be empty.
		events, err := restored.Count(ctx)
		if err != nil {
			return err
		}
		lost, err := source.CopyAgain(ctx, postgres.RestoredEvents{Events: events, Then: then, Expired: func(from time.Time) (uint64, error) {
			if from.Before(postgres.FirstTime) {
				return 0, nil
			}
			return restored.CountExpired(ctx, from)
		}})
		if err != nil {
			return err
		}
		if lost > 0 {
			r.say("WARNING: %d events are lost. They came after the backup, and Postgres no longer has them.", lost)
		} else {
			r.say("Postgres has all events since the backup. The server copies them when it starts.")
		}
	}
	return r.ClickHouse.Publish(ctx, restored)
}

func (r *Restore) deleteAgain(ctx context.Context, c *clickhouse.Store, then postgres.CopiedThen, deleted backup.DeletedPeople) error {
	events, err := c.DeleteAgain(ctx, then.Key, deleted)
	if events > 0 {
		r.say("Deleted %d events again, of people who were deleted after the backup.", events)
	}
	return err
}

func (r *Restore) postgres(ctx context.Context, source *postgres.CopySource, b backup.Backup, then postgres.CopiedThen, deleted backup.DeletedPeople, both bool) error {
	r.say("Postgres is empty. Restoring projects, keys, boards and people from %s.", b.Name)
	if err := r.ClickHouse.CreateTables(ctx); err != nil {
		return err
	}
	if !both {
		// A deletion can have stopped halfway.
		if err := r.deleteAgain(ctx, r.ClickHouse, then, deleted); err != nil {
			return err
		}
	}
	t := postgres.RestoredTables{Deleted: deleted, Open: func(table string) (io.ReadCloser, error) { return r.Folder.Table(b.Name, table) }}
	var err error
	if t.Events, err = r.ClickHouse.Count(ctx); err != nil {
		return err
	}
	if t.Projects, err = r.ClickHouse.ProjectIDs(ctx); err != nil {
		return err
	}
	last, err := r.ClickHouse.LastReceived(ctx)
	if err != nil {
		return err
	}
	if t.Links, err = r.ClickHouse.Links(ctx); err != nil {
		return err
	}
	if t.Logins, err = r.ClickHouse.LoginsSince(ctx, b.LoginsFrom); err != nil {
		return err
	}
	if !both {
		if t.Latest, err = r.ClickHouse.LoginsSince(ctx, last.Add(-latest)); err != nil {
			return err
		}
		// A login that was refused because its ID was someone else's must not get it now that this
		// person is deleted.
		t.Latest = slices.DeleteFunc(t.Latest, func(l people.Login) bool {
			_, gone := deleted[backup.DeletedID{ProjectID: l.ProjectID, Hash: then.Hash(l.ProjectID, l.Other)}]
			return gone
		})
	}
	unknown, err := source.Restore(ctx, t)
	if err != nil {
		return err
	}
	for _, id := range unknown {
		r.say("Project %d was created after the backup. It is called \"Restored project %d\" and needs new keys.", id, id)
	}
	if t.Events > 0 {
		r.say("There are %d events. The newest came at %s, and later ones are lost.", t.Events, last.UTC().Format(time.DateTime+" UTC"))
	}
	r.say("What was changed after the backup is lost: projects, keys, boards and the password.")
	return nil
}
