package bench_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/bench"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
	"github.com/aryeko/meltedfunnel/internal/query"
)

func digest(seed uint64, count int) string {
	g := bench.NewGenerator(seed, count)
	for g.Next() != nil {
	}
	return g.Digest()
}

// If this digest changes, results from before and after cannot be compared.
func TestSameSeedGivesTheSameEvents(t *testing.T) {
	const want = "7d73a74dd5d86b37dbfa26479d5a173758fc651ee7086cfbacbf88f49bb72e06"
	if got := digest(1, 50_000); got != want {
		t.Errorf("digest = %s, want %s", got, want)
	}
	if digest(2, 50_000) == want {
		t.Error("another seed gave the same events")
	}
}

// A session that looked at the database before the load keeps VACUUM from finishing its job.
func TestLoadWaitsForOldSnapshots(t *testing.T) {
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "BEGIN ISOLATION LEVEL REPEATABLE READ; SELECT 1"); err != nil {
		t.Fatal(err)
	}

	loaded := make(chan error, 1)
	go func() {
		_, err := bench.Load(ctx, url, 1, 20_000, nil, false, func(int) {})
		loaded <- err
	}()
	monitor, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer monitor.Close(ctx)
	for vacuums := 0; vacuums == 0; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-loaded:
			t.Fatalf("the load ended while an old snapshot was open: %v", err)
		default:
		}
		// The table appears once the load has created the schema.
		if err := monitor.QueryRow(ctx, `SELECT coalesce(sum(vacuum_count), 0) FROM pg_stat_user_tables
			WHERE relname = 'weekly_users'`).Scan(&vacuums); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-loaded; err != nil {
		t.Fatal(err)
	}
	var pages, marked int
	if err := monitor.QueryRow(ctx, `SELECT sum(relpages), sum(relallvisible) FROM pg_class
		WHERE relkind = 'r' AND relname ~ '^(events_|daily_counts|weekly_users)'`).Scan(&pages, &marked); err != nil {
		t.Fatal(err)
	}
	if pages == 0 || marked*100 < pages*99 {
		t.Errorf("%d of %d pages are visible to everyone", marked, pages)
	}
}

func TestAnswersMatchTheServer(t *testing.T) {
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	load := func(replace bool, indexes ...string) (*bench.Dataset, error) {
		return bench.Load(ctx, url, 1, 50_000, indexes, replace, func(int) {})
	}
	dataset, err := load(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := load(false); err == nil {
		t.Error("a second load deleted events without being asked to")
	}
	again, err := load(true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Digest != dataset.Digest {
		t.Error("two loads gave different events")
	}

	store, err := postgres.Open(ctx, url, 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	handler, err := query.NewHandler(ctx, store, 4)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST "+query.Path, handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	if err := bench.Verify(ctx, server.URL, dataset.Checks); err != nil {
		t.Fatal(err)
	}

	// No index may change an answer, and each load must leave only its own indexes.
	if _, err := load(true, "no_such_index"); err == nil {
		t.Error("an unknown index was accepted")
	}
	for _, indexes := range [][]string{bench.IndexNames(), nil} {
		d, err := load(true, indexes...)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, index := range d.Indexes {
			if name, ok := strings.CutPrefix(index.Name, "candidate_"); ok {
				got = append(got, name)
			}
		}
		if !slices.Equal(got, indexes) || len(d.Indexes) != 4+len(indexes) {
			t.Errorf("table has indexes %+v, want the server's 4 and candidates %v", d.Indexes, indexes)
		}
		if d.TableBytes != dataset.TableBytes {
			t.Errorf("indexes %v changed the table size from %d to %d", indexes, dataset.TableBytes, d.TableBytes)
		}
		if err := bench.Verify(ctx, server.URL, d.Checks); err != nil {
			t.Errorf("with indexes %v: %v", indexes, err)
		}
	}

	// A daily count that misses one event must be noticed.
	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err := db.Exec(ctx, `UPDATE daily_counts SET events = events - 1 WHERE ctid =
		(SELECT ctid FROM daily_counts WHERE event = 'page_viewed' ORDER BY day LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	err = bench.Verify(ctx, server.URL, dataset.Checks)
	if err == nil || !strings.Contains(err.Error(), "trend/90d/page_viewed") {
		t.Errorf("a wrong count was not noticed: %v", err)
	}
}
