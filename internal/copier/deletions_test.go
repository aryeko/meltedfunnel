package copier

import (
	"context"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// waitUntilHidden returns the latest deletion of project 1 once nobody can query its events.
func (d *databases) waitUntilHidden(t *testing.T) postgres.Deletion {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		all, err := d.from.Deletions(t.Context(), 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 && all[0].HiddenAt != nil {
			return all[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the people were not deleted: %+v", all)
		}
	}
}

// The server can stop at any point. The person must then still go, and nobody else.
func TestDeletesPeople(t *testing.T) {
	type stop func(*testing.T, *databases, *postgres.CopySource, *postgres.DueDeletion) error
	links := func(t *testing.T, d *databases, source *postgres.CopySource, p *postgres.DueDeletion) error {
		return source.DeleteLinks(t.Context(), p)
	}
	for name, stopAfter := range map[string]stop{
		"at once":                            nil,
		"after a stop at the start":          func(*testing.T, *databases, *postgres.CopySource, *postgres.DueDeletion) error { return nil },
		"after a stop between the databases": links,
		"after a stop at the end": func(t *testing.T, d *databases, source *postgres.CopySource, p *postgres.DueDeletion) error {
			if err := links(t, d, source, p); err != nil {
				return err
			}
			return d.to.DeletePeople(t.Context(), p.ProjectID, p.IDs)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := open(t, postgrestest.NewDatabase(t))
			url := clickhousetest.NewDatabase(t)
			var err error
			if d.to, err = clickhouse.Open(url, 4, metrics.New()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.to.Close)
			d.worker.To = d.to
			forgotten := 0
			d.worker.Deleted = func() { forgotten++ }
			if err := d.from.EnsureProject(t.Context(), "Development", "token", "key"); err != nil {
				t.Fatal(err)
			}
			d.insertPeople(t) // 11 events; Dan is also anon-1 and anon-3
			finish := d.start(t)
			d.waitUntilCopied(t)
			finish()

			if _, err := d.from.RequestDeletion(t.Context(), 1, []string{"anon-3", "nobody"}); err != nil {
				t.Fatal(err)
			}
			if stopAfter != nil {
				source, err := d.from.OpenCopySource(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				p, err := source.NextDeletion(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				n, err := d.to.CountOf(t.Context(), p.ProjectID, p.IDs)
				if err == nil {
					err = source.StartDeletion(t.Context(), p, n)
				}
				if err == nil {
					err = stopAfter(t, d, source, p)
				}
				if err != nil {
					t.Fatal(err)
				}
				source.Close(t.Context())
			}
			finish = d.start(t)
			defer func() { finish() }()
			// Dan's three IDs and the unknown one; an event of each, and two logins.
			if done := d.waitUntilHidden(t); done.IDs != 4 || done.Events != 5 || done.WipedAt != nil {
				t.Errorf("deleted %+v, want 4 IDs and 5 events", done)
			}
			gone := `project_id = 1 AND distinct_id IN ('dan', 'anon-1', 'anon-3')`
			db := clickhousetest.Connect(t, url)
			nobody := func(when string) {
				t.Helper()
				if n := count(t, d.db, `SELECT count(*) FROM person_links WHERE `+gone); n > 0 {
					t.Errorf("%s: %d links are left in Postgres", when, n)
				}
				for _, table := range []string{"events_v2", "activity", "person_links"} {
					var n uint64
					if err := db.QueryRow(t.Context(), `SELECT count() FROM `+table+` WHERE `+gone).Scan(&n); err != nil || n > 0 {
						t.Errorf("%s: %d rows are left in %s in ClickHouse (%v)", when, n, table, err)
					}
				}
			}
			nobody("deleted")
			d.expectPeople(t, 2) // Eve and Fay
			if n := count(t, d.db, `SELECT count(*) FROM events WHERE project_id = 2`); n != 1 {
				t.Errorf("another project has %d events, want 1", n)
			}
			if forgotten != 1 {
				t.Errorf("kept answers were forgotten %d times, want once", forgotten)
			}

			// These were on their way: old ones, and one that a wrong clock put in the future.
			future := login(1, "anon-1", "", 0)
			future.Timestamp, future.ReceivedAt = time.Now().AddDate(1, 0, 0), time.Now().Add(-time.Hour)
			d.insert(t, []*postgres.Event{login(1, "dan", "", 40), login(1, "dan", "anon-1", 41), future})
			d.waitUntilCopied(t)
			nobody("after late events")

			again := login(1, "dan", "", 0)
			again.Timestamp, again.ReceivedAt = time.Now().Add(time.Second), time.Now().Add(time.Second)
			d.insert(t, []*postgres.Event{again, login(1, "fay", "", 50)})
			d.waitUntilCopied(t)
			finish()
			d.expectSameWeeks(t)
			if _, err := d.from.StartWiping(t.Context()); err != nil {
				t.Fatal(err)
			}
			d.expectSame(t, 8)
			if n := count(t, d.db, `SELECT count(*) FROM events WHERE `+gone); n != 1 {
				t.Errorf("Dan has %d events after coming back, want 1", n)
			}

			// The worker must also find nothing wrong when it starts again.
			finish = d.start(t)
			d.insert(t, []*postgres.Event{login(1, "fay", "", 51)})
			d.waitUntilCopied(t)
		})
	}
}

// expectSameWeeks compares what the worker counts before it drops a week from Postgres. Events of
// people who were deleted only from ClickHouse so far must not count.
func (d *databases) expectSameWeeks(t *testing.T) {
	t.Helper()
	source, err := d.from.OpenCopySource(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close(t.Context())
	weeks, err := source.WeeksBefore(t.Context(), time.Now().AddDate(1, 0, 0))
	if err != nil || len(weeks) == 0 {
		t.Fatalf("weeks %v (%v)", weeks, err)
	}
	for _, week := range weeks {
		want, err := d.to.CountWeek(t.Context(), week)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := source.CountWeek(t.Context(), week); err != nil || n != want {
			t.Errorf("the week of %s has %d events in Postgres (%v), want %d", week.Format(time.DateOnly), n, err, want)
		}
	}
}

// New events must not wait until a deletion can start.
func TestCopiesWhileFilesAreRewritten(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	if err := d.from.EnsureProject(t.Context(), "Development", "token", "key"); err != nil {
		t.Fatal(err)
	}
	d.insertPeople(t)
	d.worker.rewriting.Lock()
	stop := d.start(t)
	defer stop()
	d.waitUntilCopied(t)
	if _, err := d.from.RequestDeletion(t.Context(), 1, []string{"dan"}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		d.insert(t, []*postgres.Event{login(1, "fay", "", 50+i)})
		d.waitUntilCopied(t)
	}
	if all, err := d.from.Deletions(t.Context(), 1, 1); err != nil || all[0].HiddenAt != nil {
		t.Errorf("deleted %+v while files were rewritten (%v)", all, err)
	}
	d.worker.rewriting.Unlock()
	d.waitUntilHidden(t)
}

func TestForgetsWipedIDs(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	if err := d.from.EnsureProject(t.Context(), "Development", "token", "key"); err != nil {
		t.Fatal(err)
	}
	d.insertPeople(t)
	d.waitUntilReady(t) // or the deletion can come before the logins that name Dan's other IDs
	if _, err := d.from.RequestDeletion(t.Context(), 1, []string{"dan"}); err != nil {
		t.Fatal(err)
	}
	stop := d.start(t)
	d.waitUntilHidden(t)
	stop()
	if _, err := d.db.Exec(t.Context(), `UPDATE copy_state SET wiped_at = now() - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	// VACUUM can't free rows that an open transaction still sees.
	old, err := d.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(t.Context(), `SET TRANSACTION ISOLATION LEVEL REPEATABLE READ`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(t.Context(), `SELECT FROM events LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.from.RequestDeletion(t.Context(), 1, []string{"eve"}); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stop = d.start(t)
	d.waitUntilHidden(t)
	if _, err := d.from.StartWiping(short); err == nil {
		t.Error("wiping did not wait for an older transaction")
	}
	stop()
	if err := old.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	stop = d.start(t)
	defer stop()
	for deadline := time.Now().Add(20 * time.Second); count(t, d.db, `SELECT count(*) FROM deletions WHERE wiped_at IS NOT NULL AND distinct_ids = '{}'`) < 2; {
		if time.Now().After(deadline) {
			t.Fatal("the deletions were not wiped")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n, err := d.to.Hidden(t.Context()); err != nil || n > 0 {
		t.Errorf("%d files have hidden rows (%v)", n, err)
	}
	if n := count(t, d.db, `SELECT count(*) FROM events WHERE project_id = 1 AND distinct_id IN ('dan', 'anon-1', 'anon-3', 'eve')`); n > 0 {
		t.Errorf("%d events of deleted people are left in Postgres", n)
	}
	// Only hashes are left of the IDs.
	if n := count(t, d.db, `SELECT count(*) FROM deleted_ids WHERE id_hash <> sha256('dan')`); n != 5 {
		t.Errorf("%d hashes are left, want 5", n)
	}
}
