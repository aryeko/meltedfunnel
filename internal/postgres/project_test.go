package postgres_test

import (
	"errors"
	"testing"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

func TestCreateDemoWaitsForTheUpgrade(t *testing.T) {
	url := postgrestest.NewDatabase(t)
	postgrestest.Exec(t, url, postgrestest.OldTable+`INSERT INTO events VALUES
		(1, '2026-10-05Z', now(), gen_random_uuid(), 'view', 'ann', '{}')`)
	store, err := postgres.Open(t.Context(), url, 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	_, _, err = store.CreateDemo(t.Context(), "Demo", "key", postgres.Board{Name: "Board", Filters: []byte("{}")}, func() []*postgres.Event { return nil })
	if !errors.Is(err, postgres.ErrUpgrading) {
		t.Errorf("got %v, want a refusal", err)
	}
	if projects, err := store.Projects(t.Context()); err != nil || len(projects) != 0 {
		t.Errorf("%d projects, %v", len(projects), err)
	}
}
