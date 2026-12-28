package postgres_test

import (
	"testing"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// Keys from before they had their own table keep working, and a revoked one stays revoked.
func TestMovesOldKeysOnce(t *testing.T) {
	url := postgrestest.NewDatabase(t)
	postgrestest.Exec(t, url, `
		CREATE TABLE projects (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL,
			token_hash bytea NOT NULL UNIQUE, read_key_hash bytea NOT NULL UNIQUE);
		INSERT INTO projects (name, token_hash, read_key_hash) VALUES ('Old', sha256('token'), sha256('key'))`)
	reopen := func() (*postgres.Store, []postgres.Key) {
		t.Helper()
		store, err := postgres.Open(t.Context(), url, 2, metrics.New())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.Close)
		if err := store.EnsureProject(t.Context(), "Old", "token", "key"); err != nil {
			t.Fatal(err)
		}
		keys, err := store.Keys(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		return store, keys
	}
	store, keys := reopen()
	if len(keys) != 2 || keys[0].Kind == keys[1].Kind {
		t.Fatalf("keys %+v", keys)
	}
	if err := store.RevokeKey(t.Context(), 1, keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, left := reopen(); len(left) != 1 || left[0].ID != keys[1].ID {
		t.Errorf("after revoking and a restart: %+v", left)
	}
	if projects, err := store.Projects(t.Context()); err != nil || len(projects) != 1 {
		t.Errorf("projects %+v, %v", projects, err)
	}
}
