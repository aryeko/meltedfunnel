package postgres

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/people"
)

// Empty reports whether there are no events, and never were any.
func (c *CopySource) Empty(ctx context.Context) (empty bool, err error) {
	err = c.conn.QueryRow(ctx, `SELECT copied = 0 AND NOT EXISTS (SELECT FROM events) FROM copy_state`).Scan(&empty)
	return empty, err
}

// CopiedThen is how far copying was when a backup was made, and the key of the hashes of deleted
// people, which each database has its own of.
type CopiedThen struct {
	Below uint64
	Key   []byte
}

// ReadCopied reads it from the table copy_state of a backup.
func ReadCopied(table io.Reader) (c CopiedThen, err error) {
	rows, err := csv.NewReader(table).ReadAll()
	if err != nil {
		return c, err
	}
	if len(rows) != 2 {
		return c, errors.New("the backup's copy_state must have one row")
	}
	for i, column := range rows[0] {
		switch column {
		case "copied_below":
			_, err = fmt.Sscan(rows[1][i], &c.Below)
		case "deletion_key":
			_, err = fmt.Sscanf(rows[1][i], `\x%x`, &c.Key)
		}
		if err != nil {
			return c, fmt.Errorf("%s: %w", column, err)
		}
	}
	if c.Below == 0 || len(c.Key) == 0 {
		return c, errors.New("the backup's copy_state is incomplete")
	}
	return c, nil
}

// Hash makes the same hash of an ID as deleted_id_hash.
func (c CopiedThen) Hash(projectID int64, id string) [32]byte {
	return sha256.Sum256(append(binary.BigEndian.AppendUint64(slices.Clone(c.Key), uint64(projectID)), id...))
}

// RestoredEvents describes what ClickHouse has after it was restored.
type RestoredEvents struct {
	Events uint64
	Then   CopiedThen
	// Expired counts those of them that Postgres has as deleted, because they are too old.
	Expired func(from time.Time) (uint64, error)
}

// CopyAgain makes the worker copy everything that a restored ClickHouse lacks. It returns how
// many events are lost, because Postgres no longer has them either.
func (c *CopySource) CopyAgain(ctx context.Context, r RestoredEvents) (lost uint64, err error) {
	err = pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		var same, ready bool
		var copied, waiting, below uint64
		var from time.Time
		if err := tx.QueryRow(ctx, `SELECT deletion_key = $1 AND copied_below >= $2,
				logins_linked AND NOT upgrading AND NOT EXISTS (SELECT FROM copy_old_weeks),
				copied - coalesce(deleting, 0), copied_below, events_from
			FROM copy_state`, r.Then.Key, r.Then.Below).Scan(&same, &ready, &copied, &below, &from); err != nil {
			return err
		}
		if !same {
			return errors.New("the backup is not from this Postgres")
		}
		if !ready {
			return errors.New("events from before an upgrade were not all copied, so the backup is of no use yet")
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM events
			WHERE stored_xid >= $1 AND stored_xid < $2 AND stored_xid > '0' AND NOT EXISTS (
				SELECT FROM deleted_ids AS d WHERE d.project_id = events.project_id
					AND d.id_hash = deleted_id_hash((SELECT deletion_key FROM copy_state), events.project_id, events.distinct_id)
					AND (events.timestamp < d.deleted_at OR events.received_at < d.deleted_at))`, r.Then.Below, below).Scan(&waiting); err != nil {
			return err
		}
		expired, err := r.Expired(from)
		if err != nil {
			return err
		}
		if have := r.Events - expired + waiting; have < copied {
			lost = copied - have
		}
		// The next wipe is due at once, for what was deleted again. An unfinished deletion has no
		// events left to delete.
		_, err = tx.Exec(ctx, `UPDATE copy_state SET copied = $1, copied_below = $2, copying_below = NULL,
			copy_id = gen_random_uuid(), links_sent = 0, wiped_at = '1970-01-01Z',
			deleting = CASE WHEN EXISTS (SELECT FROM deletions WHERE started_at IS NOT NULL AND hidden_at IS NULL) THEN 0 END`,
			r.Events, r.Then.Below)
		return err
	})
	return lost, err
}

// RestoredTables describes what Restore puts into an empty database.
type RestoredTables struct {
	Open     func(table string) (io.ReadCloser, error)
	Events   uint64  // in ClickHouse
	Projects []int64 // that have events in ClickHouse
	// Deleted are the people who were deleted after the backup.
	Deleted backup.DeletedPeople
	// Links are those of ClickHouse, which had them from the lost database. Without any, those of
	// the backup count.
	Links []people.Link
	// Logins came after the backup. ClickHouse may not have got the links of the latest ones.
	Logins, Latest []people.Login
}

// Restore fills an empty database from a backup, to go with what ClickHouse has now. It returns the
// projects that are not in the backup, which get a made-up name and no keys.
func (c *CopySource) Restore(ctx context.Context, r RestoredTables) (unknown []int64, err error) {
	err = pgx.BeginFunc(ctx, c.conn, func(tx pgx.Tx) error {
		if err := lockSchema(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `LOCK TABLE events`); err != nil {
			return err
		}
		if empty, err := c.Empty(ctx); err != nil || !empty {
			return errors.Join(err, errors.New("events came in meanwhile: stop the server first"))
		}
		if _, err := tx.Exec(ctx, `TRUNCATE sessions, `+strings.Join(backupTables, ", ")); err != nil {
			return err
		}
		for _, table := range backupTables {
			if err := load(ctx, tx, table, r.Open); err != nil {
				return fmt.Errorf("restore %s: %w", table, err)
			}
		}
		rows, err := tx.Query(ctx, `INSERT INTO projects (id, name) OVERRIDING SYSTEM VALUE
			SELECT id, 'Restored project ' || id FROM unnest($1::bigint[]) AS id
			ON CONFLICT DO NOTHING RETURNING id`, r.Projects)
		if err != nil {
			return err
		}
		if unknown, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return err
		}
		for _, table := range []string{"projects", "project_keys", "dashboards", "insights", "deletions"} {
			if _, err := tx.Exec(ctx, `SELECT setval(pg_get_serial_sequence('`+table+`', 'id'), max(id)) FROM `+table); err != nil {
				return err
			}
		}
		if err := deleteLinksAgain(ctx, tx, r.Deleted); err != nil {
			return fmt.Errorf("delete people again: %w", err)
		}
		if len(r.Links) > 0 {
			if err := replaceLinks(ctx, tx, r.Links); err != nil {
				return fmt.Errorf("restore links: %w", err)
			}
		}
		if err := changeLinks(ctx, tx, r.Logins, (*people.People).MarkKnown); err != nil {
			return err
		}
		if _, err := applyLogins(ctx, tx, r.Latest); err != nil {
			return err
		}
		// Transaction numbers are those of this database now.
		_, err = tx.Exec(ctx, `UPDATE deletions SET copied_below = pg_current_xact_id() WHERE copied_below IS NOT NULL`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE copy_state SET copied = $1, copied_below = pg_current_xact_id(),
			copy_id = gen_random_uuid(), links_sent = 0, wiped_at = '1970-01-01Z'`, r.Events)
		return err
	})
	return unknown, err
}

// replaceLinks replaces all links that lead to another ID. ClickHouse has only these, but whoever
// has one is known: others only ever join a person who has logged in.
func replaceLinks(ctx context.Context, tx pgx.Tx, links []people.Link) error {
	if _, err := tx.Exec(ctx, `DELETE FROM person_links WHERE person_id <> distinct_id`); err != nil {
		return err
	}
	var version int64
	if err := tx.QueryRow(ctx, `UPDATE copy_state SET links_version = links_version + 1 RETURNING links_version`).Scan(&version); err != nil {
		return err
	}
	persons := map[people.ID]bool{}
	for _, l := range links {
		persons[people.ID{ProjectID: l.ProjectID, DistinctID: l.Person}] = true
	}
	for id := range persons {
		links = append(links, people.Link{ID: id, Person: id.DistinctID, Known: true})
	}
	for some := range slices.Chunk(links, loginsAtOnce) {
		if err := storeLinks(ctx, tx, some, version); err != nil {
			return err
		}
	}
	return nil
}

// load fills a table. A backup of an older version can lack columns, which get their defaults.
func load(ctx context.Context, tx pgx.Tx, table string, open func(string) (io.ReadCloser, error)) error {
	file, err := open(table)
	if err != nil {
		return err
	}
	defer file.Close()
	rows := bufio.NewReader(file)
	header, err := rows.ReadString('\n')
	if err != nil {
		return fmt.Errorf("read the names of the columns: %w", err)
	}
	columns := pgx.Identifier(strings.Split(strings.TrimSpace(header), ","))
	for i, column := range columns {
		columns[i] = pgx.Identifier{column}.Sanitize()
	}
	_, err = tx.Conn().PgConn().CopyFrom(ctx, rows, `COPY `+table+` (`+strings.Join(columns, ", ")+`) FROM STDIN (FORMAT csv)`)
	return err
}

// deleteLinksAgain deletes the links of people who were deleted after the backup, and remembers
// them for events that arrive late.
func deleteLinksAgain(ctx context.Context, tx pgx.Tx, deleted backup.DeletedPeople) error {
	var projects []int64
	var hashes [][]byte
	var times []time.Time
	for id, at := range deleted {
		projects, hashes, times = append(projects, id.ProjectID), append(hashes, id.Hash[:]), append(times, at)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO deleted_ids (project_id, id_hash, deleted_at)
		SELECT * FROM unnest($1::bigint[], $2::bytea[], $3::timestamptz[])
		ON CONFLICT (project_id, id_hash) DO UPDATE SET deleted_at = excluded.deleted_at`, projects, hashes, times); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		DELETE FROM person_links AS l USING unnest($1::bigint[], $2::bytea[]) AS d (project_id, id_hash)
		WHERE d.project_id = l.project_id
			AND d.id_hash = deleted_id_hash((SELECT deletion_key FROM copy_state), l.project_id, l.distinct_id)`, projects, hashes)
	return err
}
