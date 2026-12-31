package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrNotFound means that there is no such row, or that it belongs to another project.
var ErrNotFound = errors.New("not found")

// KeyKind says what a key may do.
type KeyKind string

const (
	WriteKey KeyKind = "write" // sends events
	ReadKey  KeyKind = "read"  // runs queries
	// Deletes people, and can't read anything about them.
	DeleteKey KeyKind = "delete"
)

// Key describes a key. Its value is not stored, only its SHA-256.
type Key struct {
	ID        int64
	ProjectID int64
	Kind      KeyKind
	Name      string
	Hint      string // the last characters of the value
	CreatedAt time.Time
}

const hintLength = 4

func hint(value string) string { return value[max(0, len(value)-hintLength):] }

// moveKeys copies keys from the columns of projects that project_keys does not have yet.
const moveKeys = `
INSERT INTO project_keys (project_id, kind, name, key_hash)
SELECT p.id, k.kind, k.name, k.hash
FROM projects p, LATERAL (VALUES
	('write', 'First write key', p.token_hash), ('read', 'First read key', p.read_key_hash)) AS k (kind, name, hash)
WHERE k.hash IS NOT NULL
ON CONFLICT (kind, key_hash) DO NOTHING`

// ActiveKeys are the projects that each key opens, by the SHA-256 of the key.
type ActiveKeys map[KeyKind]map[[sha256.Size]byte]int64

// ActiveKeys returns all keys that are not revoked.
func (s *Store) ActiveKeys(ctx context.Context) (ActiveKeys, error) {
	rows, err := s.pool.Query(ctx, `SELECT kind, key_hash, project_id FROM project_keys WHERE revoked_at IS NULL`)
	if err != nil {
		return nil, err
	}
	keys := ActiveKeys{WriteKey: {}, ReadKey: {}, DeleteKey: {}}
	var kind KeyKind
	var hash []byte
	var id int64
	_, err = pgx.ForEachRow(rows, []any{&kind, &hash, &id}, func() error {
		if len(hash) != sha256.Size {
			return errors.New("a stored key hash has the wrong length")
		}
		keys[kind][[sha256.Size]byte(hash)] = id
		return nil
	})
	return keys, err
}

// Keys returns the keys of a project that are not revoked, the oldest first.
func (s *Store) Keys(ctx context.Context, projectID int64) ([]Key, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, project_id, kind, name, hint, created_at FROM project_keys
		WHERE project_id = $1 AND revoked_at IS NULL ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Key])
}

// CreateKey stores a new key for a project that exists.
func (s *Store) CreateKey(ctx context.Context, projectID int64, kind KeyKind, name, value string) (Key, error) {
	return createKey(ctx, s.pool, projectID, kind, name, value)
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func createKey(ctx context.Context, db rowQuerier, projectID int64, kind KeyKind, name, value string) (Key, error) {
	k := Key{ProjectID: projectID, Kind: kind, Name: name, Hint: hint(value)}
	hash := sha256.Sum256([]byte(value))
	err := db.QueryRow(ctx, `INSERT INTO project_keys (project_id, kind, name, key_hash, hint)
		VALUES ($1, $2, $3, $4, $5) RETURNING id, created_at`, projectID, kind, name, hash[:], k.Hint).Scan(&k.ID, &k.CreatedAt)
	return k, err
}

// RevokeKey ends a key of a project.
func (s *Store) RevokeKey(ctx context.Context, projectID, id int64) error {
	return one(s.pool.Exec(ctx, `UPDATE project_keys SET revoked_at = now()
		WHERE id = $1 AND project_id = $2 AND revoked_at IS NULL`, id, projectID))
}
