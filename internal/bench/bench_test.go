package bench_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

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

func TestAnswersMatchTheServer(t *testing.T) {
	ctx := t.Context()
	url, clickHouseURL := postgrestest.NewDatabase(t), clickhousetest.NewDatabase(t)
	load := func(replace bool) (*bench.Dataset, error) {
		return bench.Load(ctx, url, clickHouseURL, 1, 50_000, replace, func(int) {})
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
	kept, err := bench.Loaded(ctx, url, 1, 50_000, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Digest != dataset.Digest || !reflect.DeepEqual(kept.Checks, dataset.Checks) {
		t.Error("the answers for loaded events differ from those worked out while loading")
	}

	handler, err := query.NewHandler(ctx, store, columns, 4)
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

	// One missing event must be noticed, by the comparison and in the answers.
	db := clickhousetest.Connect(t, clickHouseURL)
	if err := db.Exec(ctx, `DELETE FROM events WHERE uuid = (SELECT min(uuid) FROM events
		WHERE project_id = $1 AND event = 'page_viewed')`, dataset.Checks[0].Project); err != nil {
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
