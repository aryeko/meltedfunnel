package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// SetPassword calls choose with the hash of the admin's password, or with "" if there is
// none, and stores the hash that it returns. A new one ends all sessions.
func (s *Store) SetPassword(ctx context.Context, choose func(hash string) (string, error)) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Two servers can start together, and must not both make up a password.
		if err := lockSchema(ctx, tx); err != nil {
			return err
		}
		var stored string
		if err := tx.QueryRow(ctx, `SELECT password_hash FROM admin`).Scan(&stored); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		chosen, err := choose(stored)
		if err != nil || chosen == stored {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO admin (password_hash) VALUES ($1)
			ON CONFLICT (only_row) DO UPDATE SET password_hash = excluded.password_hash`, chosen)
		return err
	})
}

// Password returns the hash of the admin's password.
func (s *Store) Password(ctx context.Context) (hash string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT password_hash FROM admin`).Scan(&hash)
	return hash, err
}

// Sessions deletes those that have ended, and returns when each of the others ends, by the
// SHA-256 of its token.
func (s *Store) Sessions(ctx context.Context) (map[[sha256.Size]byte]time.Time, error) {
	if _, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT token_hash, expires_at FROM sessions`)
	if err != nil {
		return nil, err
	}
	sessions := map[[sha256.Size]byte]time.Time{}
	var hash []byte
	var expires time.Time
	_, err = pgx.ForEachRow(rows, []any{&hash, &expires}, func() error {
		if len(hash) != sha256.Size {
			return errors.New("a stored session hash has the wrong length")
		}
		sessions[[sha256.Size]byte(hash)] = expires
		return nil
	})
	return sessions, err
}

// CreateSession stores a session.
func (s *Store) CreateSession(ctx context.Context, hash [sha256.Size]byte, expires time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions (token_hash, expires_at) VALUES ($1, $2)`, hash[:], expires)
	return err
}

// DeleteSession ends a session. It is not an error if there is none.
func (s *Store) DeleteSession(ctx context.Context, hash [sha256.Size]byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hash[:])
	return err
}
