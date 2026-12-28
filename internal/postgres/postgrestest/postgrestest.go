// Package postgrestest gives tests their own Postgres databases.
package postgrestest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// NewDatabase creates an empty database, dropped when the test ends, and returns
// its URL. Without TEST_DATABASE_URL the test is skipped, or fails in CI.
func NewDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL is not set, so this would test nothing")
		}
		t.Skip("TEST_DATABASE_URL is not set; run make test")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ReplaceAll(uuid.New().String(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop test database: %v", err)
		}
		admin.Close(ctx)
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = name
	return u.String()
}

// OldTable is the events table of step 2, before partitions, rollups and copying.
const OldTable = `
CREATE TABLE events (
	project_id bigint NOT NULL, timestamp timestamptz NOT NULL, received_at timestamptz NOT NULL,
	uuid uuid NOT NULL, event text NOT NULL, distinct_id text NOT NULL, properties jsonb NOT NULL);
CREATE INDEX events_trend ON events (project_id, event, timestamp);
CREATE INDEX events_unique_users ON events (project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp);
CREATE UNIQUE INDEX events_project_uuid ON events (project_id, uuid);
`

// Exec runs SQL on its own connection.
func Exec(t *testing.T, url, sql string) {
	t.Helper()
	db, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.WithoutCancel(t.Context()))
	if _, err := db.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}
