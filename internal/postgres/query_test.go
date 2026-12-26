package postgres

import (
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// Postgres can switch a prepared statement to a plan made without the real values
// after five runs, so the queries must not leave prepared statements behind.
func TestQueriesArePlannedWithTheirValues(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, postgrestest.NewDatabase(t), 1, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 90)
	for range 10 {
		if _, err := s.EventsPerDay(ctx, 1, "a", from, to); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UsersPerWeek(ctx, 1, from, to); err != nil {
			t.Fatal(err)
		}
		if _, err := s.TopValues(ctx, 1, "a", "country", from, to, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UserTimeline(ctx, 1, "u", from, to, 10); err != nil {
			t.Fatal(err)
		}
	}
	var prepared int
	err = s.pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_prepared_statements WHERE statement LIKE '%FROM events%' AND statement NOT LIKE '%pg_prepared%'`).Scan(&prepared)
	if err != nil {
		t.Fatal(err)
	}
	if prepared != 0 {
		t.Errorf("%d event queries were left prepared, want 0", prepared)
	}
}
