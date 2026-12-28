package copier

import (
	"context"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

type databases struct {
	url    string
	from   *postgres.Store
	to     *clickhouse.Store
	db     *pgx.Conn
	worker *Worker
}

func open(t *testing.T, url string) *databases {
	t.Helper()
	d := &databases{url: url}
	var err error
	if d.to, err = clickhouse.Open(clickhousetest.NewDatabase(t), 3, metrics.New()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.to.Close)
	if d.db, err = pgx.Connect(t.Context(), url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.db.Close(context.Background()) })
	d.reopen(t)
	return d
}

func (d *databases) reopen(t *testing.T) {
	t.Helper()
	var err error
	if d.from, err = postgres.Open(t.Context(), d.url, 8, metrics.New()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.from.Close)
	d.worker = &Worker{From: d.from, To: d.to, Metrics: metrics.New()}
}

// start runs the worker until the returned function is called.
func (d *databases) start(t *testing.T) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.worker.Run(ctx) }()
	return sync.OnceFunc(func() { cancel(); <-done })
}

func (d *databases) waitUntilCopied(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := postgres.WaitUntilCopied(ctx, d.db); err != nil {
		t.Fatal(err)
	}
}

// expectSame fails unless both databases hold the same events.
func (d *databases) expectSame(t *testing.T, events uint64) {
	t.Helper()
	if n, err := d.to.Count(t.Context()); err != nil || n != events {
		t.Errorf("ClickHouse has %d events, want %d (%v)", n, events, err)
	}
	want, err := postgres.WeekCounts(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.to.WeekCounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := Compare(want, got); err != nil {
		t.Error(err)
	}
}

// events makes n new events, spread evenly from a time over a duration.
func events(n int, from time.Time, over time.Duration) []*postgres.Event {
	all := make([]*postgres.Event, n)
	for i := range all {
		all[i] = &postgres.Event{ProjectID: int64(1 + i%3), UUID: uuid.New(), Name: "view", DistinctID: "ann",
			Timestamp: from.Add(over / time.Duration(n) * time.Duration(i)), ReceivedAt: time.Now(), Properties: []byte(`{"country": "IL"}`)}
	}
	return all
}

// waitUntilReady waits until a batch would have all events that were inserted. A transaction of
// another test, on the same server but in another database, can hold that up.
func (d *databases) waitUntilReady(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		var held bool
		if err := d.db.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM events
			WHERE stored_xid >= pg_snapshot_xmin(pg_current_snapshot()))`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("an older transaction did not end")
		}
	}
}

func (d *databases) insert(t *testing.T, events []*postgres.Event) {
	t.Helper()
	if err := d.from.InsertBatch(t.Context(), events); err != nil {
		t.Error(err)
	}
}

func count(t *testing.T, db *pgx.Conn, sql string) (n int) {
	t.Helper()
	if err := db.QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// september is a Monday, and the day before it is in another month.
var september = time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)

// A transaction that started first commits last. A worker that only remembers the highest
// number it saw would never copy its event.
func TestCopiesWhatCommitsLate(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insert(t, events(1, september, time.Hour)) // creates the partition
	tx, err := d.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO events (project_id, timestamp, received_at, uuid, event, distinct_id, properties)
		VALUES (1, '2026-08-31 12:00Z', now(), gen_random_uuid(), 'late', 'ann', '{}')`); err != nil {
		t.Fatal(err)
	}
	d.insert(t, events(1, september, time.Hour))
	defer d.start(t)()
	time.Sleep(2500 * time.Millisecond)
	if n, err := d.to.Count(t.Context()); err != nil || n != 1 {
		t.Errorf("%d events were copied while a transaction before them was open, want 1 (%v)", n, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.waitUntilCopied(t)
	d.expectSame(t, 3)
}

// The worker stops after ClickHouse has a batch, or a part of it, and before Postgres knows.
// The batch spans two months, which ClickHouse stores separately.
func TestRepeatsAnUnfinishedBatch(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	const total = 250_000
	d.insert(t, events(1, september, time.Hour))
	d.insert(t, events(1, september.AddDate(0, 0, 7), time.Hour))
	if _, err := d.db.Exec(t.Context(), `INSERT INTO events (project_id, timestamp, received_at, uuid, event, distinct_id, properties)
		SELECT 1 + i % 3, '2026-08-31Z'::timestamptz + i * interval '4 seconds', now(), gen_random_uuid(), 'view', 'user' || i % 1000, '{}'
		FROM generate_series(1, $1) i`, total-2); err != nil {
		t.Fatal(err)
	}
	if err := d.to.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		source, err := d.from.OpenCopySource(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		b, err := source.Unfinished(t.Context())
		if attempt == 0 {
			d.waitUntilReady(t)
			b, _, err = source.NextNew(t.Context())
		}
		if err != nil || b == nil {
			t.Fatalf("attempt %d: batch %v, %v", attempt, b, err)
		}
		n, err := d.to.Insert(t.Context(), b.Token, func(add func(*postgres.Event) error) error { return source.Read(t.Context(), b, add) })
		if err != nil || n != total {
			t.Fatalf("attempt %d copied %d events, want %d (%v)", attempt, n, total, err)
		}
		source.Close(t.Context())
	}
	d.insert(t, events(10, september, time.Hour))
	defer d.start(t)()
	d.waitUntilCopied(t)
	d.expectSame(t, total+10)
}

// Weeks are dropped while events for them still arrive. None may be lost, and those that
// come after the drop must not create the partition again.
func TestDropsOldWeeksWhileEventsArrive(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.worker.KeepWeeks = 2
	now := time.Now().UTC()
	oldWeek := postgres.WeekOf(now).AddDate(0, 0, -14)
	d.insert(t, events(1000, oldWeek.AddDate(0, 0, -7), 14*24*time.Hour)) // two old weeks
	d.insert(t, events(1000, now.Add(-time.Hour), time.Hour))
	stop := d.start(t)
	defer stop()

	total := 2000
	for start := time.Now(); time.Since(start) < 5*time.Second; total += 60 {
		var writers sync.WaitGroup
		for range 3 {
			writers.Go(func() { d.insert(t, events(20, oldWeek, 7*24*time.Hour)) })
		}
		writers.Wait()
	}
	d.waitUntilCopied(t)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if count(t, d.db, `SELECT count(*) FROM pg_partition_tree('events') WHERE relid::text = 'events_`+oldWeek.Format("2006_01_02")+`'`) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old week was not dropped")
		}
	}
	d.insert(t, events(5, oldWeek, 7*24*time.Hour))
	d.insert(t, events(5, oldWeek.AddDate(0, 0, -70), time.Hour)) // a week that never had a partition
	total += 10
	d.waitUntilCopied(t)
	stop()
	if n, err := d.to.Count(t.Context()); err != nil || int(n) != total {
		t.Errorf("ClickHouse has %d events, want %d (%v)", n, total, err)
	}
	if n := count(t, d.db, `SELECT count(*) FROM pg_partition_tree('events') WHERE isleaf`); n > 3 {
		t.Errorf("%d partitions are left, want the default one and at most two weeks", n)
	}
	if n := count(t, d.db, `SELECT count(*) FROM events_default`); n < 10 {
		t.Errorf("%d events in the catch-all partition, want at least 10", n)
	}
	// They are deleted from there five weeks later, here at once.
	if _, err := d.db.Exec(t.Context(), `UPDATE events_default SET received_at = '2020-01-01Z'`); err != nil {
		t.Fatal(err)
	}
	d.worker.nextDrop = time.Time{}
	defer d.start(t)()
	for deadline := time.Now().Add(15 * time.Second); count(t, d.db, `SELECT count(*) FROM events_default`) > 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the catch-all partition was not emptied")
		}
	}
}

// A database of step 3 is upgraded while events arrive.
func TestUpgradesFromStep3(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insert(t, events(3000, september, 21*24*time.Hour))
	d.insert(t, events(3, time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC), time.Hour))
	d.from.Close()
	counted, err := os.ReadFile("../postgres/counted.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), string(counted)+`;
		ALTER TABLE events DROP COLUMN stored_xid;
		DROP TABLE copy_state, copy_old_weeks;
		INSERT INTO daily_counts SELECT project_id, event, (timestamp AT TIME ZONE 'UTC')::date, 'IL', count(*) FROM events GROUP BY 1, 2, 3;
		INSERT INTO weekly_users SELECT DISTINCT project_id, (date_trunc('week', timestamp, 'UTC') AT TIME ZONE 'UTC')::date, distinct_id FROM events`); err != nil {
		t.Fatal(err)
	}
	d.reopen(t)
	if !d.from.Answering() {
		t.Error("queries go to ClickHouse before it has the old events")
	}
	d.insert(t, events(500, september, 7*24*time.Hour))
	if n := count(t, d.db, `SELECT sum(events) FROM daily_counts`); n != 3503 {
		t.Errorf("%d events are counted, want 3503", n)
	}
	stop := d.start(t)
	defer stop()
	total := uint64(3503)
	for deadline := time.Now().Add(30 * time.Second); count(t, d.db, `SELECT count(*) FROM pg_tables WHERE tablename IN ('daily_counts', 'weekly_users')`) > 0; total += 50 {
		if time.Now().After(deadline) {
			t.Fatal("the upgrade did not finish")
		}
		d.insert(t, events(50, september, 7*24*time.Hour))
	}
	d.insert(t, events(50, september, 7*24*time.Hour))
	d.waitUntilCopied(t)
	if d.from.Answering() {
		t.Error("queries still go to Postgres")
	}
	d.expectSame(t, total+50)
	if n := count(t, d.db, `SELECT count(*) FROM pg_index WHERE indrelid = 'events'::regclass`); n != 2 {
		t.Errorf("%d indexes are left on events, want 2", n)
	}
	stop()
	d.reopen(t)
	if d.from.Answering() {
		t.Error("the upgrade starts again after a restart")
	}
}

// If one of the databases was deleted or restored, copying must stop, not skip or repeat
// events.
func TestStopsWhenDatabasesDoNotMatch(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insert(t, events(10, september, time.Hour))
	stop := d.start(t)
	d.waitUntilCopied(t)
	stop()
	if err := d.to.Truncate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := d.worker.work(t.Context()); err == nil || !strings.Contains(err.Error(), "has 0 events, but 10") {
		t.Errorf("after deleting ClickHouse's events: %v", err)
	}

	d = open(t, postgrestest.NewDatabase(t))
	if _, err := d.db.Exec(t.Context(), `UPDATE copy_state SET copied_below = '9000000000'`); err != nil {
		t.Fatal(err)
	}
	if err := d.worker.work(t.Context()); err == nil || !strings.Contains(err.Error(), "restored") {
		t.Errorf("after transaction numbers started over: %v", err)
	}
}

// The server can start while ClickHouse is down. Events are stored then, so the lag must show.
func TestReportsLagWhileClickHouseIsDown(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	down, err := clickhouse.Open("clickhouse://127.0.0.1:1/none", 1, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(down.Close)
	d.worker.To = down
	waiting := events(1, september, time.Hour)
	waiting[0].ReceivedAt = time.Now().Add(-time.Hour)
	d.insert(t, waiting)
	if err := d.worker.work(t.Context()); err == nil {
		t.Fatal("copying worked without ClickHouse")
	}
	r := httptest.NewRecorder()
	d.worker.Metrics.Handler().ServeHTTP(r, httptest.NewRequest("GET", "/metrics", nil))
	var lag float64
	for line := range strings.Lines(r.Body.String()) {
		if value, ok := strings.CutPrefix(line, "mf_copy_lag_seconds "); ok {
			if lag, err = strconv.ParseFloat(strings.TrimSpace(value), 64); err != nil {
				t.Fatal(err)
			}
		}
	}
	if lag < 3600 {
		t.Errorf("the lag is %v s, want at least an hour", lag)
	}
}

// The SQL that docs/step-4 gives for a restored database must copy exactly what was not
// copied before.
func TestContinuesAfterARestore(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insert(t, events(10, september, time.Hour))
	stop := d.start(t)
	d.waitUntilCopied(t)
	stop()
	d.insert(t, events(5, september, time.Hour))
	doc, err := os.ReadFile("../../docs/step-4/README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sql, _ := strings.Cut(string(doc), "```sql\n")
	sql, _, found := strings.Cut(sql, "```")
	if !found {
		t.Fatal("the SQL is not in docs/step-4/README.md")
	}
	// The old database was a billion transactions ahead of this one.
	if _, err := d.db.Exec(t.Context(), `UPDATE events SET stored_xid = (stored_xid::text::bigint + 1000000000)::text::xid8;
		UPDATE copy_state SET copied_below = (copied_below::text::bigint + 1000000000)::text::xid8`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
	d.insert(t, events(5, september, time.Hour))
	defer d.start(t)()
	d.waitUntilCopied(t)
	d.expectSame(t, 20)
}
