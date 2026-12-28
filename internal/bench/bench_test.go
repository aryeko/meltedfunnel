package bench_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/bench"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/copier"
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
	url, clickHouseURL := postgrestest.NewDatabase(t), clickhousetest.NewDatabase(t)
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
		_, err := bench.Load(ctx, url, clickHouseURL, 1, 20_000, false, false, false, func(int) {})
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
		// No partitions are found until the load has created the schema.
		if err := monitor.QueryRow(ctx, `SELECT coalesce(min(vacuum_count), 0) FROM pg_stat_user_tables
			WHERE relid IN (SELECT relid FROM pg_partition_tree(to_regclass('events')) WHERE isleaf)`).Scan(&vacuums); err != nil {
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
		WHERE relkind = 'r' AND relname LIKE 'events\_%'`).Scan(&pages, &marked); err != nil {
		t.Fatal(err)
	}
	if pages == 0 || marked*100 < pages*99 {
		t.Errorf("%d of %d pages are visible to everyone", marked, pages)
	}
}

func TestAnswersMatchTheServer(t *testing.T) {
	ctx := t.Context()
	url, clickHouseURL := postgrestest.NewDatabase(t), clickhousetest.NewDatabase(t)
	load := func(replace bool) (*bench.Dataset, error) {
		return bench.Load(ctx, url, clickHouseURL, 1, 50_000, false, replace, false, func(int) {})
	}
	dataset, err := load(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := load(false); !errors.Is(err, bench.ErrNotEmpty) {
		t.Errorf("a second load gave %v, want a refusal to delete events", err)
	}

	store, err := postgres.Open(ctx, url, 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	columns, err := clickhouse.Open(clickHouseURL, 4, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(columns.Close)
	// start runs a worker, as a server does, until the returned function is called.
	start := func() (stop func()) {
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			(&copier.Worker{From: store, To: columns, Metrics: metrics.New()}).Run(ctx)
		}()
		return func() { cancel(); <-done }
	}
	stop := start()
	if _, err := bench.WaitUntilCopied(ctx, url); err != nil {
		t.Fatal(err)
	}
	if _, err := load(true); !errors.Is(err, postgres.ErrCopying) {
		t.Errorf("a load while a server runs gave %v, want a refusal", err)
	}
	stop()
	again, err := load(true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Digest != dataset.Digest {
		t.Error("two loads gave different events")
	}
	defer start()()
	if _, err := bench.WaitUntilCopied(ctx, url); err != nil {
		t.Fatal(err)
	}
	if err := bench.CompareDatabases(ctx, url, clickHouseURL); err != nil {
		t.Error(err)
	}
	kept, err := bench.Loaded(ctx, url, 1, 50_000, false, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Digest != dataset.Digest || !reflect.DeepEqual(kept.Checks, dataset.Checks) {
		t.Error("the answers for loaded events differ from those worked out while loading")
	}

	keys, err := access.LoadKeys(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	handler := query.NewHandler(&access.Access{Keys: keys}, store, columns, 4, 0)
	mux := http.NewServeMux()
	mux.Handle("POST "+query.Path, handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	if err := bench.Verify(ctx, server.URL, dataset.Checks); err != nil {
		t.Fatal(err)
	}

	// Logins change who past events belong to, and with that these answers.
	linked, err := bench.Loaded(ctx, url, 1, 50_000, true, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := bench.AddLogins(ctx, url, 1, 50_000); err != nil || n < 100 {
		t.Fatalf("added %d logins, %v", n, err)
	}
	if n, err := bench.AddLogins(ctx, url, 1, 50_000); err != nil || n != 0 {
		t.Errorf("added %d logins again, %v", n, err)
	}
	if _, err := bench.WaitUntilCopied(ctx, url); err != nil {
		t.Fatal(err)
	}
	if err := bench.Verify(ctx, server.URL, linked.Checks); err != nil {
		t.Fatal(err)
	}
	err = bench.Verify(ctx, server.URL, dataset.Checks)
	for _, name := range []string{"unique_users/90d", "funnel/90d", "retention/90d", "person_timeline/busy"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s is the same with logins", name)
		}
	}

	// One missing event must be noticed, by the comparison and in the answers.
	db := clickhousetest.Connect(t, clickHouseURL)
	var uuid string
	if err := db.QueryRow(ctx, `SELECT toString(min(uuid)) FROM events_v2
		WHERE project_id = $1 AND event = 'page_viewed'`, dataset.Checks[0].Project).Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	// Copied tables refuse a DELETE with a subquery.
	if err := db.Exec(ctx, `DELETE FROM events_v2 WHERE uuid = toUUID($1)`, uuid); err != nil {
		t.Fatal(err)
	}
	if err := bench.CompareDatabases(ctx, url, clickHouseURL); err == nil {
		t.Error("the comparison did not notice a missing event")
	}
	err = bench.Verify(ctx, server.URL, dataset.Checks)
	if err == nil || !strings.Contains(err.Error(), "trend/90d/page_viewed") {
		t.Errorf("a wrong count was not noticed: %v", err)
	}
}

func TestLoadsIntoClickHouseOnly(t *testing.T) {
	ctx := t.Context()
	url, clickHouseURL := postgrestest.NewDatabase(t), clickhousetest.NewDatabase(t)
	const events = 1<<20 + 1000 // more than one batch
	var dataset *bench.Dataset
	for _, replace := range []bool{false, true} { // the second load must not count as a repeat
		var err error
		if dataset, err = bench.Load(ctx, url, clickHouseURL, 1, events, true, replace, true, func(int) {}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := bench.AddLogins(ctx, url, 1, events); err != nil {
		t.Fatal(err)
	}
	store, err := postgres.Open(ctx, url, 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	columns, err := clickhouse.Open(clickHouseURL, 4, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(columns.Close)
	working, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&copier.Worker{From: store, To: columns, Metrics: metrics.New()}).Run(working)
	}()
	defer func() { stop(); <-done }()
	if _, err := bench.WaitUntilCopied(ctx, url); err != nil {
		t.Fatal(err)
	}
	if err := bench.CompareCounts(ctx, url, clickHouseURL, events); err != nil {
		t.Error(err)
	}
	if err := bench.CompareCounts(ctx, url, clickHouseURL, events+1); err == nil {
		t.Error("a missing event was not noticed")
	}
	keys, err := access.LoadKeys(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	handler := query.NewHandler(&access.Access{Keys: keys}, store, columns, 4, 0)
	mux := http.NewServeMux()
	mux.Handle("POST "+query.Path, handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	if err := bench.Verify(ctx, server.URL, dataset.Checks); err != nil {
		t.Error(err)
	}
}
