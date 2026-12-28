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

func TestCreateDemoGivesAnOlderDemoItsBoard(t *testing.T) {
	url := postgrestest.NewDatabase(t)
	store, err := postgres.Open(t.Context(), url, 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	start := func() (int64, bool) {
		id, created, err := store.CreateDemo(t.Context(), "Demo", "key", postgres.Board{Name: "Board", Filters: []byte("{}")}, func() []*postgres.Event { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return id, created
	}
	id, _ := start()
	postgrestest.Exec(t, url, `DELETE FROM dashboards; UPDATE projects SET is_demo = false`) // as before there were boards
	for range 2 {
		if again, created := start(); again != id || created {
			t.Errorf("project %d, created %v", again, created)
		}
		p, err := store.Project(t.Context(), id)
		if err != nil || !p.Demo {
			t.Errorf("not marked as a demo: %+v, %v", p, err)
		}
		if boards, err := store.Boards(t.Context(), id); err != nil || len(boards) != 1 {
			t.Errorf("%d boards, %v", len(boards), err)
		}
	}
}
