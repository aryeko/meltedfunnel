package copier

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
	"github.com/aryeko/meltedfunnel/internal/restore"
)

// lose replaces databases by new, empty ones.
func (d *databases) lose(t *testing.T, db driver.Conn, lostPostgres, lostClickHouse bool) driver.Conn {
	t.Helper()
	if lostPostgres {
		d.url = postgrestest.NewDatabase(t)
		var err error
		if d.db, err = pgx.Connect(t.Context(), d.url); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.db.Close(t.Context()) })
	}
	if lostClickHouse {
		url := clickhousetest.NewDatabase(t)
		var err error
		if d.to, err = clickhouse.Open(url, 6, metrics.New()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.to.Close)
		db = clickhousetest.Connect(t, url)
	}
	folder := d.worker.Backups
	d.reopen(t)
	d.worker.Backups = folder
	return db
}

func (d *databases) restore(t *testing.T, name string) (said string, err error) {
	t.Helper()
	var out strings.Builder
	err = (&restore.Restore{Folder: d.worker.Backups, Postgres: d.from, ClickHouse: d.to, Out: &out}).Run(t.Context(), name)
	return out.String(), err
}

// contents describes all that charts are made from.
func contents(t *testing.T, db driver.Conn) []string {
	t.Helper()
	var all []string
	for _, sql := range []string{
		"SELECT concat('event ', toString(project_id), ' ', event, ' ', distinct_id, ' ', toString(uuid), ' ', toString(timestamp), ' ', toString(received_at), ' ', toString(properties)) AS row FROM events_v2 ORDER BY row",
		"SELECT concat('link ', toString(project_id), ' ', distinct_id, ' ', person_id) AS row FROM person_links FINAL ORDER BY row",
		`SELECT concat('week ', toString(project_id), ' ', toString(week), ' ', distinct_id, ' ', toString(groupBitOr(days)), ' ', toString(arraySort(groupUniqArrayArray(names)))) AS row
			FROM activity GROUP BY project_id, week, distinct_id ORDER BY row`,
	} {
		rows, err := db.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			all = append(all, row)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

func expectContents(t *testing.T, db driver.Conn, want []string) {
	t.Helper()
	got := contents(t, db)
	for _, row := range want {
		if !slices.Contains(got, row) {
			t.Errorf("lost: %s", row)
		}
	}
	for _, row := range got {
		if !slices.Contains(want, row) {
			t.Errorf("should not be there: %s", row)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d rows, want %d", len(got), len(want))
	}
}

func (d *databases) deletePerson(t *testing.T, id string) {
	t.Helper()
	if _, err := d.from.RequestDeletion(t.Context(), 1, []string{id}); err != nil {
		t.Fatal(err)
	}
	d.waitUntilHidden(t)
}

// now moves events to the present, as if they came in just now.
func now(all ...*postgres.Event) []*postgres.Event {
	for _, e := range all {
		e.Timestamp, e.ReceivedAt = time.Now(), time.Now()
	}
	return all
}

// Whichever database is lost, a restore must bring back everything that the other one has, and
// nobody who was deleted.
func TestRestores(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		postgres, clickHouse bool
	}{{"ClickHouse", false, true}, {"Postgres", true, false}, {"both", true, true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, db := openWithBackups(t)
			d.insertPeople(t)
			d.insert(t, []*postgres.Event{login(1, "old", "", 1), login(1, "hal", "", 2), login(1, "ida", "", 2)})
			stop := d.start(t)
			d.waitUntilCopied(t)
			d.deletePerson(t, "old")
			d.insert(t, now(login(1, "old", "", 0))) // came back before the backup
			d.waitUntilCopied(t)
			name := d.backUp(t)
			atBackup := contents(t, db)

			second, err := d.from.CreateProject(t.Context(), "Second", "second")
			if err != nil {
				t.Fatal(err)
			}
			for range 40 { // so that its ID is not the next one in the backup
				if second, err = d.from.CreateProject(t.Context(), "Second", fmt.Sprint(second.ID)); err != nil {
					t.Fatal(err)
				}
			}
			d.insert(t, now(login(second.ID, "zoe", "", 0), login(1, "fay", "anon-9", 0), login(1, "anon-9", "", 0)))
			// Received in another order than they are stored: Kim's came first, so Lee's is refused.
			kim, lee := now(login(1, "kim", "tablet", 0)), now(login(1, "lee", "tablet", 0))
			kim[0].ReceivedAt = kim[0].ReceivedAt.Add(time.Second)
			d.insert(t, kim)
			d.insert(t, lee)
			d.waitUntilCopied(t)
			d.deletePerson(t, "dan")
			d.deletePerson(t, "hal")
			d.insert(t, now(login(1, "hal", "", 0), login(1, "ida", "", 0))) // Hal came back after the backup
			d.waitUntilCopied(t)
			stop()
			want := contents(t, db)
			if tt.postgres && tt.clickHouse {
				want = nil // all from the backup, except who was deleted after it
				for _, row := range atBackup {
					if strings.Contains(row, " 2 ") || !strings.Contains(row, " dan") && !strings.Contains(row, " hal ") &&
						!strings.Contains(row, " anon-1 ") && !strings.Contains(row, " anon-3 ") {
						want = append(want, row)
					}
				}
			}

			db = d.lose(t, db, tt.postgres, tt.clickHouse)
			said, err := d.restore(t, name)
			if err != nil {
				t.Fatalf("%v, after: %s", err, said)
			}
			if strings.Contains(said, "WARNING") {
				t.Error(said)
			}
			stop = d.start(t)
			defer stop()
			d.waitUntilCopied(t)
			expectContents(t, db, want)

			// It goes on like before.
			next, err := d.from.CreateProject(t.Context(), "Next", "next")
			if err != nil {
				t.Fatal(err)
			}
			if !(tt.postgres && tt.clickHouse) && next.ID <= second.ID {
				t.Errorf("the next project has the number %d, but %d has events", next.ID, second.ID)
			}
			before, err := d.to.Count(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			d.insert(t, now(login(1, "hal", "anon-7", 0), login(next.ID, "ann", "", 0)))
			d.waitUntilCopied(t)
			if after, err := d.to.Count(t.Context()); err != nil || after != before+2 {
				t.Errorf("%d events after two more, want %d (%v)", after, before+2, err)
			}
			d.backUp(t)
			if _, err := d.restore(t, name); err == nil || !strings.Contains(err.Error(), "stop it first") && !strings.Contains(err.Error(), "both databases") {
				t.Errorf("restored over a running server (%v)", err)
			}
		})
	}
}

// A restore that stops anywhere must not leave something that looks complete, or that can't be
// restored again.
func TestRestoresAfterAStop(t *testing.T) {
	for _, lostPostgres := range []bool{false, true} {
		t.Run(fmt.Sprintf("Postgres lost=%t", lostPostgres), func(t *testing.T) {
			t.Parallel()
			d, db := openWithBackups(t)
			d.insertPeople(t)
			stop := d.start(t)
			d.waitUntilCopied(t)
			name := d.backUp(t)
			want := contents(t, db)
			stop()
			db = d.lose(t, db, lostPostgres, true)
			stopped := 0
			for after := 20 * time.Millisecond; ; after += 20 * time.Millisecond {
				ctx, cancel := context.WithTimeout(t.Context(), after)
				err := (&restore.Restore{Folder: d.worker.Backups, Postgres: d.from, ClickHouse: d.to, Out: io.Discard}).Run(ctx, name)
				cancel()
				if err == nil {
					break
				}
				if stopped++; after > 20*time.Second {
					t.Fatal(err)
				}
				if strings.Contains(err.Error(), "both databases") {
					break // the stop came right after the end
				}
			}
			if stopped < 3 {
				t.Errorf("stopped only %d times", stopped)
			}
			defer d.start(t)()
			d.waitUntilCopied(t)
			expectContents(t, db, want)
		})
	}
}

func TestRefusesToRestore(t *testing.T) {
	d, db := openWithBackups(t)
	d.insertPeople(t)
	stop := d.start(t)
	d.waitUntilCopied(t)
	name := d.backUp(t)
	d.insert(t, events(5, september.AddDate(0, 0, 7), time.Hour))
	d.waitUntilCopied(t)
	refused := func(name, why string) {
		t.Helper()
		if _, err := d.restore(t, name); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("want an error with %q, got %v", why, err)
		}
	}
	refused(name, "stop it first")
	stop()
	refused(name, "both databases have events")
	refused("../"+name, "there is no backup")

	// Postgres lost a week too.
	if _, err := d.db.Exec(t.Context(), "DROP TABLE events_2026_09_07"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(d.worker.Backups.Path, "deleted-people")); err != nil {
		t.Fatal(err)
	}
	db = d.lose(t, db, false, true)
	said, err := d.restore(t, name)
	if err != nil || !strings.Contains(said, "WARNING: 5 events are lost") || !strings.Contains(said, "deleted-people is missing") {
		t.Errorf("said %s (%v)", said, err)
	}

	// Another Postgres with events.
	d.lose(t, db, true, true)
	d.insert(t, events(5, september, time.Hour))
	refused(name, "not from this Postgres")
}
