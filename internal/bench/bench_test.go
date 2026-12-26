package bench_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

func TestAnswersMatchTheServer(t *testing.T) {
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	load := func(replace bool) (*bench.Dataset, error) {
		return bench.Load(ctx, url, 1, 50_000, replace, func(int) {})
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
	handler, err := query.NewHandler(ctx, store)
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

	// Losing one event must be noticed.
	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err := db.Exec(ctx, `DELETE FROM events WHERE ctid =
		(SELECT ctid FROM events WHERE event = 'page_viewed' ORDER BY timestamp LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	err = bench.Verify(ctx, server.URL, dataset.Checks)
	if err == nil || !strings.Contains(err.Error(), "trend/90d/page_viewed") {
		t.Errorf("a lost event was not noticed: %v", err)
	}
}
