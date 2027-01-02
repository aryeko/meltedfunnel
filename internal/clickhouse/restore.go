package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/backup"
)

// Empty reports whether there are no events, or not even tables.
func (s *Store) Empty(ctx context.Context) (bool, error) {
	var parts uint64
	err := s.conn.QueryRow(ctx, `SELECT count() FROM system.parts
		WHERE active AND rows > 0 AND database = currentDatabase() AND table IN ('events', 'events_v2')`).Scan(&parts)
	return parts == 0, err
}

// Restore reads a backup into a database of its own, and returns that. Nobody sees it before
// Publish, so a restore that stops halfway can start again.
func (s *Store) Restore(ctx context.Context, path string, months []backup.MonthEvents) (_ *Store, err error) {
	options := *s.options
	options.Auth.Database += "_restoring"
	name := "`" + options.Auth.Database + "`"
	if err := s.conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" SYNC SETTINGS max_table_size_to_drop = 0"); err != nil {
		return nil, err
	}
	if err := s.conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return nil, err
	}
	conn, err := clickhouse.Open(&options)
	if err != nil {
		return nil, err
	}
	r := &Store{conn: conn, options: &options, metrics: s.metrics}
	defer func() {
		if err != nil {
			r.Close()
		}
	}()
	tables := make([]string, len(backupTables))
	for i, table := range backupTables {
		tables[i] = fmt.Sprintf("TABLE %s.%s AS %s.%s", backupDatabase, table, name, table)
	}
	if _, err := r.inBackground(ctx, fmt.Sprintf("RESTORE %s FROM Disk('%s', '%s') ASYNC", strings.Join(tables, ", "), backupDisk, path)); err != nil {
		return nil, err
	}
	// Postgres has the links. This is empty, for DeleteAgain.
	if err := r.conn.Exec(ctx, linksSchema); err != nil {
		return nil, err
	}
	got, err := r.months(ctx, "events_v2")
	if err != nil {
		return nil, err
	}
	if len(got)+len(months) > 0 && !reflect.DeepEqual(got, months) {
		return nil, errors.New("the restored events are not those that the backup should have")
	}
	return r, nil
}

// Publish replaces the tables by those that were restored. The events come last, because Empty
// asks for them.
func (s *Store) Publish(ctx context.Context, restored *Store) error {
	from := "`" + restored.options.Auth.Database + "`"
	for _, sql := range []string{"DROP VIEW IF EXISTS activity_view SYNC", "DROP TABLE IF EXISTS person_links SYNC"} {
		if err := s.conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	for i := range backupTables {
		table := backupTables[len(backupTables)-1-i]
		if err := s.conn.Exec(ctx, "DROP TABLE IF EXISTS "+table+" SYNC SETTINGS max_table_size_to_drop = 0"); err != nil {
			return err
		}
		if err := s.conn.Exec(ctx, "RENAME TABLE "+from+"."+table+" TO "+table); err != nil {
			return err
		}
	}
	return s.conn.Exec(ctx, "DROP DATABASE "+from+" SYNC")
}

// DeleteAgain hides all that deleted people sent before they were deleted, and returns how many
// events that were. Who came back later keeps what came later. The key is that of the hashes.
func (s *Store) DeleteAgain(ctx context.Context, key []byte, deleted backup.DeletedPeople) (events uint64, err error) {
	if len(deleted) == 0 {
		return 0, nil
	}
	const drop = "DROP TABLE IF EXISTS deleted_hashes, deleted_again SYNC"
	for _, sql := range []string{drop,
		"CREATE TABLE deleted_hashes (project_id UInt64, hash String, at DateTime64(6, 'UTC')) ENGINE = Memory",
		"CREATE TABLE deleted_again (project_id UInt64, distinct_id String, at DateTime64(6, 'UTC')) ENGINE = Join(ANY, LEFT, project_id, distinct_id)",
	} {
		if err := s.conn.Exec(ctx, sql); err != nil {
			return 0, err
		}
	}
	defer func() { err = errors.Join(err, s.conn.Exec(context.WithoutCancel(ctx), drop)) }()
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO deleted_hashes (project_id, hash, at)")
	if err != nil {
		return 0, err
	}
	defer batch.Close() // does nothing after Send
	for id, at := range deleted {
		if err := batch.Append(uint64(id.ProjectID), fmt.Sprintf("%X", id.Hash), at); err != nil {
			return 0, err
		}
	}
	if err := batch.Send(); err != nil {
		return 0, err
	}
	// The same hash as deleted_id_hash in Postgres makes, as text: a String loses zeros at the end
	// of a hash. The other tables can still have someone
	// whose events are gone, if a deletion stopped halfway.
	if err := s.conn.Exec(ctx, `INSERT INTO deleted_again
		SELECT ids.project_id, ids.distinct_id, d.at FROM (
			SELECT project_id, distinct_id,
				hex(SHA256(concat(unhex($1), reverse(reinterpretAsFixedString(toInt64(project_id))), distinct_id))) AS hash
			FROM (SELECT project_id, distinct_id FROM events_v2 UNION DISTINCT SELECT project_id, distinct_id FROM activity
				UNION DISTINCT SELECT project_id, distinct_id FROM person_links)
			WHERE project_id IN (SELECT project_id FROM deleted_hashes)
		) AS ids JOIN deleted_hashes AS d ON d.project_id = ids.project_id AND d.hash = ids.hash`, fmt.Sprintf("%x", key)); err != nil {
		return 0, fmt.Errorf("find deleted people: %w", err)
	}
	var found uint64
	if err := s.conn.QueryRow(ctx, "SELECT count() FROM deleted_again").Scan(&found); err != nil || found == 0 {
		return 0, err
	}
	// Someone who is not in the table gets the start of 1970.
	var database string
	if err := s.conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&database); err != nil {
		return 0, err
	}
	at := "joinGet('" + database + ".deleted_again', 'at', project_id, distinct_id)"
	isDeleted := at + " > toDateTime64(0, 6, 'UTC')"
	old := isDeleted + " AND (timestamp < " + at + " OR received_at < " + at + ")"
	if err := s.conn.QueryRow(ctx, "SELECT count() FROM events_v2 WHERE "+old).Scan(&events); err != nil {
		return 0, err
	}
	for _, sql := range []string{
		"DELETE FROM events_v2 WHERE " + old,
		"DELETE FROM activity WHERE " + isDeleted,
		"INSERT INTO activity (project_id, week, distinct_id, days, names)" + activitySQL + " WHERE " + isDeleted + " GROUP BY project_id, week, distinct_id",
		// Who came back has events, and can have logged in again.
		"DELETE FROM person_links WHERE " + isDeleted + " AND (project_id, person_id) NOT IN (SELECT project_id, distinct_id FROM events_v2 WHERE " + isDeleted + ")",
	} {
		if err := s.conn.Exec(ctx, sql); err != nil {
			return 0, fmt.Errorf("delete people again: %w", err)
		}
	}
	return events, nil
}

// ProjectIDs returns the projects that have events.
func (s *Store) ProjectIDs(ctx context.Context) ([]int64, error) {
	return collect(ctx, s.conn, func(rows driver.Rows) (int64, error) {
		var id uint64
		err := rows.Scan(&id)
		return int64(id), err
	}, "SELECT DISTINCT project_id FROM events_v2 ORDER BY project_id")
}

// LastReceived returns when the newest event was received.
func (s *Store) LastReceived(ctx context.Context) (at time.Time, err error) {
	err = s.conn.QueryRow(ctx, "SELECT max(received_at) FROM events_v2").Scan(&at)
	return at, err
}
