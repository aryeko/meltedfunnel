package clickhouse_test

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// monday is in the middle of the test events, which are in five months.
var monday = time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC)

// someEvents makes the same events for the same seed. Some are at the ends of what can be stored.
func someEvents(seed uint64, n int) func(func(*postgres.Event) error) error {
	return func(add func(*postgres.Event) error) error {
		r := rand.New(rand.NewPCG(seed, 0))
		for i := range n {
			at := monday.Add(time.Duration(r.Int64N(int64(100*24*time.Hour)))).AddDate(0, 0, -50)
			switch i {
			case 0:
				at = postgres.FirstTime
			case 1:
				at = postgres.LastTime
			case 2:
				at = monday
			case 3:
				at = monday.Add(-time.Microsecond)
			}
			e := &postgres.Event{ProjectID: 1 + r.Int64N(2), Name: []string{"signed_up", "view", "view", "it's \\ a click"}[r.IntN(4)],
				DistinctID: fmt.Sprint("id", r.IntN(200)), Timestamp: at, ReceivedAt: monday, Properties: []byte(`{}`)}
			binary.BigEndian.PutUint64(e.UUID[:], seed)
			binary.BigEndian.PutUint64(e.UUID[8:], uint64(i))
			if err := add(e); err != nil {
				return err
			}
		}
		return nil
	}
}

// answers returns weekly users and retention for many ranges.
func answers(t *testing.T, store *clickhouse.Store) (all []any) {
	t.Helper()
	for project := int64(1); project <= 2; project++ {
		ranges := [][2]time.Time{{postgres.FirstTime, monday}, {monday, postgres.LastTime.Truncate(24 * time.Hour)}}
		for first := range 8 {
			for _, days := range []int{1, 2, 5, 7, 9, 30} {
				from := monday.AddDate(0, 0, first)
				ranges = append(ranges, [2]time.Time{from, from.AddDate(0, 0, days)})
			}
		}
		for _, r := range ranges {
			weeks, err := store.UsersPerWeek(t.Context(), project, r[0], r[1], nil)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, weeks)
		}
		for _, event := range []string{"signed_up", "it's \\ a click", "never"} {
			for _, weeks := range []int{1, 5, 8} {
				table, err := store.Retention(t.Context(), project, event, monday.AddDate(0, 0, -21), monday.AddDate(0, 0, 7*(weeks-3)), nil)
				if err != nil {
					t.Fatal(err)
				}
				all = append(all, table)
			}
		}
	}
	return all
}

func openStore(t *testing.T, url string) *clickhouse.Store {
	t.Helper()
	store, err := clickhouse.Open(url, 3, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

// expectFilled fails unless queries use the table activity, or do not use it yet.
func expectFilled(t *testing.T, store *clickhouse.Store, want bool) {
	t.Helper()
	if filled, err := store.ActivityFilled(t.Context()); err != nil || filled != want {
		t.Fatalf("filled: %v, %v, want %v", filled, err, want)
	}
}

// An older version stored events without the table activity. Its answers must be the same
// before that is filled, after it, and with events that arrive meanwhile.
func TestFillsActivity(t *testing.T) {
	url := clickhousetest.NewDatabase(t)
	store, db := openStore(t, url), clickhousetest.Connect(t, url)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"activity_view", "activity", "activity_filled"} {
		if err := db.Exec(t.Context(), "DROP TABLE "+table+" SYNC"); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(token string, seed uint64) {
		t.Helper()
		if _, err := store.Insert(t.Context(), token, someEvents(seed, 3000)); err != nil {
			t.Fatal(err)
		}
	}
	insert("a:1", 1)
	if err := store.InsertLinks(t.Context(), func(add func(people.Link, int64) error) error {
		for i := range 60 {
			if err := add(people.Link{ProjectID: 1, DistinctID: fmt.Sprint("id", i), Person: fmt.Sprint("id", 100+i/2)}, int64(i+1)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expectFilled(t, store, false) // without its tables
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	insert("a:2", 2) // the view gets these
	expectFilled(t, store, false)
	want := answers(t, store)

	// The first attempt ends at a month that cannot be stored.
	if err := db.Exec(t.Context(), "ALTER TABLE activity ADD CONSTRAINT broken CHECK week < '2026-09-20'"); err != nil {
		t.Fatal(err)
	}
	if err := store.FillActivity(t.Context()); err == nil {
		t.Fatal("filled the table in spite of the error")
	}
	expectFilled(t, store, false)
	if err := db.Exec(t.Context(), "ALTER TABLE activity DROP CONSTRAINT broken"); err != nil {
		t.Fatal(err)
	}
	if err := store.FillActivity(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectFilled(t, store, true)
	expectFilled(t, openStore(t, url), true)
	if got := answers(t, store); !reflect.DeepEqual(got, want) {
		t.Errorf("answers differ from those of the events:\n%v\n%v", got, want)
	}
}

// ClickHouse can store a batch and then fail before the table activity has it. The next attempt
// must complete it, although the batch itself is not stored again.
func TestActivityGetsARepeatedBatch(t *testing.T) {
	url := clickhousetest.NewDatabase(t)
	store, db := openStore(t, url), clickhousetest.Connect(t, url)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectFilled(t, store, true)
	if err := db.Exec(t.Context(), "ALTER TABLE activity ADD CONSTRAINT broken CHECK week < '2026-09-20'"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Insert(t.Context(), "a:1", someEvents(1, 3000)); err == nil {
		t.Fatal("stored the batch in spite of the error")
	}
	events, err := store.Count(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d of 3000 events are stored after the error", events)
	if err := db.Exec(t.Context(), "ALTER TABLE activity DROP CONSTRAINT broken"); err != nil {
		t.Fatal(err)
	}
	// Remove what the first attempt may have added, so that only the next one can.
	if err := db.Exec(t.Context(), "TRUNCATE TABLE activity"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := store.Insert(t.Context(), "a:1", someEvents(1, 3000)); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.Count(t.Context()); err != nil || n != 3000 {
		t.Errorf("%d events, %v, want 3000", n, err)
	}
	got := answers(t, store)
	if err := db.Exec(t.Context(), "TRUNCATE TABLE activity_filled"); err != nil {
		t.Fatal(err)
	}
	fromEvents := openStore(t, url)
	expectFilled(t, fromEvents, false)
	if want := answers(t, fromEvents); !reflect.DeepEqual(got, want) {
		t.Errorf("answers differ from those of the events:\n%v\n%v", got, want)
	}
}
