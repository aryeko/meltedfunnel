package copier

import (
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// by returns events of one ID.
func by(id string, events []*postgres.Event) []*postgres.Event {
	for _, e := range events {
		e.DistinctID, e.ReceivedAt = id, e.Timestamp
	}
	return events
}

func loginAt(known, other string, at time.Time) *postgres.Event {
	e := by(known, events(1, at, time.Second))[0]
	e.Name, e.Properties = people.Identify, []byte(`{"$anon_distinct_id": "`+other+`"}`)
	return e
}

// The server can stop at any point of a deletion. Whatever is left must then be deleted, and
// nothing else.
func TestDeletesOldEvents(t *testing.T) {
	from := postgres.FirstKept(time.Now(), 2)
	for name, stopAfter := range map[string]func(*testing.T, *databases, *postgres.CopySource){
		"at once":                   nil,
		"after a stop at the start": func(t *testing.T, d *databases, source *postgres.CopySource) {},
		"after a stop between the databases": func(t *testing.T, d *databases, source *postgres.CopySource) {
			if err := source.DeleteExpired(t.Context(), from); err != nil {
				t.Fatal(err)
			}
		},
		"after a stop at the end": func(t *testing.T, d *databases, source *postgres.CopySource) {
			if err := source.DeleteExpired(t.Context(), from); err != nil {
				t.Fatal(err)
			}
			if err := d.to.Expire(t.Context(), from); err != nil {
				t.Fatal(err)
			}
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
			db := clickhousetest.Connect(t, url)

			d.insert(t, by("gone", events(300, from.AddDate(0, 0, -90), 90*24*time.Hour)))
			d.insert(t, by("stays", events(300, from.AddDate(0, 0, -30), 60*24*time.Hour))) // half of them
			d.insert(t, []*postgres.Event{loginAt("gone", "gone-anon", from.AddDate(0, 0, -20)), loginAt("stays", "stays-anon", from.AddDate(0, 0, -20))})
			// A wrong clock put two of these in later months: one that is over, and one to come.
			early := by("early", events(2, from.AddDate(0, 0, 10), 365*24*time.Hour))
			for _, e := range early {
				e.ReceivedAt = from.Add(-time.Hour)
			}
			d.insert(t, early)
			stop := d.start(t)
			d.waitUntilCopied(t)
			stop()

			d.worker.KeepWeeks, d.worker.KeepMonths, d.worker.nextDrop = 5, 2, time.Time{}
			if stopAfter != nil {
				source, err := d.from.OpenCopySource(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				n, err := d.to.CountExpired(t.Context(), from)
				if err != nil || n != 300+150+2+2 {
					t.Fatalf("%d events are too old, want 454 (%v)", n, err)
				}
				if err := source.StartExpiring(t.Context(), from, n); err != nil {
					t.Fatal(err)
				}
				stopAfter(t, d, source)
				source.Close(t.Context())
			}
			stop = d.start(t)
			defer stop()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				if n, err := d.to.Count(t.Context()); err != nil {
					t.Fatal(err)
				} else if n == 150 && count(t, d.db, `SELECT count(*) FROM copy_state WHERE deleting IS NULL AND events_from > '0001-01-01'`) == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the old events were not deleted")
				}
			}
			if n := count(t, d.db, `SELECT count(*) FROM events WHERE distinct_id <> 'stays'`); n > 0 {
				t.Errorf("%d old events are left in Postgres", n)
			}
			if n := count(t, d.db, `SELECT count(*) FROM person_links WHERE person_id = 'gone'`); n > 0 {
				t.Errorf("%d IDs of a person without events are left", n)
			}
			if first, err := d.from.EventsFrom(t.Context()); err != nil || !first.Equal(from) {
				t.Errorf("events are kept from %s on, want %s (%v)", first, from, err)
			}
			// New events are still copied, and the check of both databases holds.
			d.insert(t, by("stays-anon", events(10, time.Now().Add(-time.Hour), time.Hour)))
			d.waitUntilCopied(t)
			stop()
			if n, err := d.to.Count(t.Context()); err != nil || n != 160 {
				t.Errorf("ClickHouse has %d events, want 160 (%v)", n, err)
			}
			if n, err := d.to.CountLinks(t.Context()); err != nil || n != 1 {
				t.Errorf("ClickHouse has %d links, want 1 (%v)", n, err)
			}

			var wrong uint64
			const rows = `SELECT project_id, week, distinct_id, groupBitOr(days) AS days, arraySort(groupUniqArrayArray(names)) AS names FROM activity GROUP BY ALL`
			const want = `SELECT project_id, toDate32(toStartOfWeek(timestamp, 1)) AS week, distinct_id,
				groupBitOr(toUInt8(bitShiftLeft(1, toDayOfWeek(timestamp) - 1))) AS days, arraySort(groupUniqArray(toString(event))) AS names
				FROM events_v2 GROUP BY project_id, week, distinct_id`
			if err := db.QueryRow(t.Context(), `SELECT (SELECT count() FROM (`+rows+` EXCEPT `+want+`)) + (SELECT count() FROM (`+want+` EXCEPT `+rows+`))`).Scan(&wrong); err != nil || wrong > 0 {
				t.Errorf("%d weeks of people differ from their events (%v)", wrong, err)
			}
		})
	}
}

// A new month begins, and an old event was still on its way when the last one was deleted.
func TestDeletesLateOldEvents(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.worker.KeepWeeks, d.worker.KeepMonths, d.worker.nextDrop = 5, 2, time.Time{}
	from := postgres.FirstKept(time.Now(), 2)
	for range 2 {
		d.insert(t, by("ann", events(5, from.AddDate(0, 0, -5), time.Hour)))
		stop := d.start(t)
		d.waitUntilCopied(t)
		stop()
		// Any transaction on the database server can delay copying until after the hourly look
		// for old events. This is the next one.
		d.worker.nextDrop = time.Time{}
		stop = d.start(t)
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if n, err := d.to.Count(t.Context()); err == nil && n == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the old events were not deleted")
			}
		}
		stop()
	}
}

// A person whose only events that are kept wait to be copied must stay one person.
func TestKeepsLinksOfWaitingEvents(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	from := postgres.FirstKept(time.Now(), 2)
	for _, id := range []string{"ann", "bob", "cat"} {
		d.insert(t, []*postgres.Event{loginAt(id, id+"-anon", from.AddDate(0, 0, -5))})
	}
	stop := d.start(t)
	d.waitUntilCopied(t)
	stop()
	d.insert(t, by("ann-anon", events(1, time.Now().Add(-time.Hour), time.Second)))
	d.insert(t, by("bob", events(1, time.Now().Add(-time.Hour), time.Second)))

	source, err := d.from.OpenCopySource(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close(t.Context())
	d.worker.KeepWeeks, d.worker.KeepMonths = 5, 2
	if done, err := d.worker.dropOld(t.Context(), source); err != nil || !done {
		t.Fatalf("old weeks were not dropped: %v", err)
	}
	if err := d.worker.expire(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d.db, `SELECT count(DISTINCT person_id) FROM person_links WHERE person_id IN ('ann', 'bob')`); n != 2 {
		t.Errorf("%d people with waiting events are left, want 2", n)
	}
	if n := count(t, d.db, `SELECT count(*) FROM person_links WHERE person_id = 'cat'`); n != 0 {
		t.Errorf("%d links are left of a person without events", n)
	}
}

func TestWipesHiddenRows(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insert(t, events(100, september.AddDate(0, 0, -7), 30*24*time.Hour))
	stop := d.start(t)
	d.waitUntilCopied(t)
	stop()
	// These were received today, so none of them goes, but one whole week is counted again.
	if err := d.to.Expire(t.Context(), time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if n, err := d.to.Count(t.Context()); err != nil || n != 100 {
		t.Fatalf("%d events are left, want 100 (%v)", n, err)
	}
	if err := d.to.Expire(t.Context(), time.Now().AddDate(1, 0, 0)); err != nil { // all, by when they were received
		t.Fatal(err)
	}
	if err := d.to.Wipe(t.Context(), func(rewrite func() error) error { return rewrite() }); err != nil {
		t.Fatal(err)
	}
	if n, err := d.to.Hidden(t.Context()); err != nil || n != 0 {
		t.Errorf("%d files have hidden rows (%v)", n, err)
	}
}

func TestWipesOnceANight(t *testing.T) {
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 30, 0, 0, time.UTC) }
	for _, tt := range []struct {
		now, last time.Time
		want      bool
	}{
		{at(5, 1), at(4, 2), false},
		{at(5, 2), at(4, 2), true},
		{at(5, 23), at(5, 2), false},
		{at(5, 15), at(4, 2), true}, // no server ran at night
		{at(5, 1), at(3, 2), true},
	} {
		if got := wipeDue(tt.now, tt.last); got != tt.want {
			t.Errorf("at %s after %s: %v", tt.now, tt.last, got)
		}
	}
}
