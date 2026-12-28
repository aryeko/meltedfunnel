package postgres_test

import (
	"context"
	"encoding/binary"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

func event(id uint64, timestamp string) *postgres.Event {
	at, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		panic(err)
	}
	e := &postgres.Event{ProjectID: 1, Name: "view", DistinctID: "ann", Timestamp: at, ReceivedAt: at, Properties: []byte("{}")}
	binary.BigEndian.PutUint64(e.UUID[8:], id)
	return e
}

// readPartitions returns where every event is.
func readPartitions(t *testing.T, db *pgx.Conn) []string {
	t.Helper()
	rows, err := db.Query(t.Context(), `SELECT right(uuid::text, 2) || ' ' || tableoid::regclass FROM events ORDER BY uuid, timestamp`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEventsGoToTheirWeek(t *testing.T) {
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	store, err := postgres.Open(ctx, url, 8, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	// All writers need the same new partitions at once.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := store.InsertBatch(ctx, []*postgres.Event{
				event(1, "0001-01-01T00:00:00Z"),
				event(2, "2020-01-05T23:59:59.999999999Z"),
				event(8, "9999-12-31T23:59:59Z"),
				event(3, "2020-01-06T00:00:00Z"),
				event(4, "2026-10-04T23:59:59.999999999Z"), // a Sunday
				event(5, "2026-10-05T00:00:00Z"),
				event(6, "2026-10-05T01:00:00+02:00"), // still Sunday in UTC
				event(7, "2026-10-08T00:00:00Z"),
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// The same uuid at another time is another event, also in the same week.
	if err := store.InsertBatch(ctx, []*postgres.Event{event(7, "2026-10-08T00:00:01Z")}); err != nil {
		t.Fatal(err)
	}

	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.WithoutCancel(ctx))
	want := []string{"01 events_default", "02 events_default", "03 events_2020_01_06", "04 events_2026_09_28",
		"05 events_2026_10_05", "06 events_2026_09_28", "07 events_2026_10_05", "07 events_2026_10_05", "08 events_default"}
	if got := readPartitions(t, db); !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// An event can arrive before its week has a partition, and be sent again afterwards.
func TestEarlyEventsMoveToTheirWeek(t *testing.T) {
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	store, err := postgres.Open(ctx, url, 1, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.WithoutCancel(ctx))

	first := event(0, "2100-01-04T00:00:00Z") // a Monday, at the first moment of the week
	early := event(1, "2100-01-06T00:00:00Z") // the Wednesday after it
	later := event(2, "2100-01-11T00:00:00Z") // the next Monday
	if err := store.InsertBatch(ctx, []*postgres.Event{first, early, later}); err != nil {
		t.Fatal(err)
	}
	if got, want := readPartitions(t, db), []string{"00 events_default", "01 events_default", "02 events_default"}; !slices.Equal(got, want) {
		t.Errorf("before: got %v, want %v", got, want)
	}
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return postgres.CreateWeeks(ctx, tx, early.Timestamp, early.Timestamp.Add(1))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertBatch(ctx, []*postgres.Event{first, early, later}); err != nil {
		t.Fatal(err)
	}
	if got, want := readPartitions(t, db), []string{"00 events_2100_01_04", "01 events_2100_01_04", "02 events_default"}; !slices.Equal(got, want) {
		t.Errorf("after: got %v, want %v", got, want)
	}
}

func TestOpenPartitionsAnOldDatabase(t *testing.T) {
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.WithoutCancel(ctx))
	_, err = db.Exec(ctx, postgrestest.OldTable+`
		INSERT INTO events SELECT 1, at::timestamptz, now(), ('00000000-0000-0000-0000-0000000000' || id)::uuid, 'view', 'ann', '{}'
		FROM (VALUES ('01', '1999-01-01Z'), ('02', '2026-10-04 23:59Z'), ('03', '2026-10-05Z')) v(id, at)`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time there is nothing to do
		store, err := postgres.Open(ctx, url, 1, metrics.New())
		if err != nil {
			t.Fatal(err)
		}
		store.Close()
	}
	want := []string{"01 events_default", "02 events_2026_09_28", "03 events_2026_10_05"}
	if got := readPartitions(t, db); !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if got := len(readRollups(t, db)); got != 3+3 {
		t.Errorf("%d rollup rows, want 3 counts and 3 users", got)
	}
	// Every week is listed for copying. The event in events_default can still move, so it
	// has a transaction number instead.
	var weeks, numbered int
	err = db.QueryRow(ctx, `SELECT (SELECT count(*) FROM copy_old_weeks), (SELECT count(*) FROM events WHERE stored_xid > '0')`).Scan(&weeks, &numbered)
	if err != nil {
		t.Fatal(err)
	}
	if weeks != 2 || numbered != 1 {
		t.Errorf("%d weeks are listed and %d events numbered, want 2 and 1", weeks, numbered)
	}
	// Each of the five indexes must exist in every partition, and nothing else be left.
	var indexes, tables int
	err = db.QueryRow(ctx, `SELECT count(*), (SELECT count(*) FROM pg_tables WHERE tablename LIKE 'events%')
		FROM pg_indexes WHERE tablename LIKE 'events\_%'`).Scan(&indexes, &tables)
	if err != nil {
		t.Fatal(err)
	}
	if indexes != 5*3 || tables != 1+3 {
		t.Errorf("%d partition indexes and %d tables, want 15 and 4", indexes, tables)
	}
}
