package postgres_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// The events of these tests are spread over four weeks, Monday to Sunday.
var start = time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)

const testDays = 28

func openWithEvents(t *testing.T) (*postgres.Store, *pgx.Conn, string) {
	t.Helper()
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	store, err := postgres.Open(ctx, url, 4, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	countries := []string{`{"country":"IL"}`, `{"country":"US"}`, `{"country":""}`, `{"country":null}`, `{}`,
		`{"country":7}`, `{"country":{"a":1}}`, `{"country":"` + strings.Repeat("é", 5000) + `"}`}
	rng := rand.New(rand.NewPCG(1, 1))
	events := make([]postgres.Event, 3000)
	for i := range events {
		events[i] = postgres.Event{ProjectID: 1 + rng.Int64N(2), Name: []string{"view", "signup"}[rng.IntN(2)],
			DistinctID: fmt.Sprint("user", rng.IntN(200)), ReceivedAt: start, Properties: []byte(countries[rng.IntN(len(countries))]),
			Timestamp: start.Add(time.Duration(rng.Int64N(int64(testDays * 24 * time.Hour))))}
		binary.BigEndian.PutUint64(events[i].UUID[8:], uint64(i))
	}
	// Every event is sent by two writers, in batches that differ.
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			order := rand.New(rand.NewPCG(uint64(w), 2)).Perm(len(events))
			for chunk := range slices.Chunk(order, 100) {
				var batch []*postgres.Event
				for _, i := range chunk {
					if i%2 == w%2 {
						batch = append(batch, &events[i])
					}
				}
				if err := store.InsertBatch(ctx, batch); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	return store, db, url
}

// readRollups returns every row of both tables as text.
func readRollups(t *testing.T, db *pgx.Conn) []string {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		SELECT 'count ' || c::text FROM daily_counts c UNION ALL SELECT 'user ' || u::text FROM weekly_users u ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestRollupsMatchTheEvents(t *testing.T) {
	_, db, _ := openWithEvents(t)
	kept := readRollups(t, db)
	var events, counted int
	if err := db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM events), (SELECT sum(events) FROM daily_counts)`).Scan(&events, &counted); err != nil {
		t.Fatal(err)
	}
	if events != 3000 || counted != 3000 {
		t.Errorf("%d events stored and %d counted, want 3000", events, counted)
	}
	if err := pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error { return postgres.RebuildRollups(t.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
	if rebuilt := readRollups(t, db); !slices.Equal(kept, rebuilt) {
		t.Errorf("%d rollup rows were kept up to date, but counting the events again gives %d different ones", len(kept), len(rebuilt))
	}
}

// Every range of days, so that weeks are cut at the start, the end, both or not at all.
func TestUsersPerWeekInAnyRange(t *testing.T) {
	store, db, _ := openWithEvents(t)
	for from := range testDays {
		for to := from + 1; to <= testDays; to++ {
			first, last := start.AddDate(0, 0, from), start.AddDate(0, 0, to)
			got, err := store.UsersPerWeek(t.Context(), 1, first, last)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := db.Query(t.Context(), `
				SELECT date_trunc('week', timestamp, 'UTC'), count(DISTINCT distinct_id) FROM events
				WHERE project_id = 1 AND timestamp >= $1 AND timestamp < $2 GROUP BY 1 ORDER BY 1`, first, last)
			if err != nil {
				t.Fatal(err)
			}
			want, err := pgx.CollectRows(rows, pgx.RowToStructByPos[postgres.Bucket])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(got, want, func(a, b postgres.Bucket) bool { return a.Start.Equal(b.Start) && a.Count == b.Count }) {
				t.Errorf("days %d to %d: got %v, want %v", from, to, got, want)
			}
		}
	}
}

// A database from before step 3 has events but no rollups.
func TestOpenFillsMissingRollups(t *testing.T) {
	_, db, url := openWithEvents(t)
	want := readRollups(t, db)
	if _, err := db.Exec(t.Context(), "DROP TABLE daily_counts, weekly_users"); err != nil {
		t.Fatal(err)
	}
	store, err := postgres.Open(t.Context(), url, 1, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	if got := readRollups(t, db); !slices.Equal(got, want) {
		t.Errorf("got %d rollup rows, want the same %d as before", len(got), len(want))
	}
}
