package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/people"
)

const (
	backupDisk = "backups" // a disk in clickhouse.xml
	// The database that the tables have inside a backup, whatever it is called here.
	backupDatabase = "meltedfunnel"
)

// The links are left out, because Postgres has them. activity_filled is among them, or a restored
// server would fill the table activity again. It comes before activity: a month that is filled
// between the two is then filled again, which is harmless.
var backupTables = []string{"events_v2", "activity_filled", "activity"}

// Freeze clones all tables as they are now into a database of their own. A clone shares the files
// of its table, so this takes no time and no space. Nothing but FillActivity may write meanwhile.
func (s *Store) Freeze(ctx context.Context) error {
	frozen, err := s.frozenName(ctx)
	if err != nil {
		return err
	}
	if err := s.Unfreeze(ctx); err != nil { // one that is left from a crash
		return err
	}
	if err := s.conn.Exec(ctx, "CREATE DATABASE "+frozen); err != nil {
		return err
	}
	for _, table := range backupTables {
		if err := s.conn.Exec(ctx, "CREATE TABLE "+frozen+"."+table+" CLONE AS "+table); err != nil {
			return fmt.Errorf("clone %s: %w", table, err)
		}
		if err := s.conn.Exec(ctx, "SYSTEM STOP MERGES "+frozen+"."+table); err != nil {
			return err
		}
	}
	return nil
}

// Unfreeze deletes the clones, if there are any.
func (s *Store) Unfreeze(ctx context.Context) error {
	frozen, err := s.frozenName(ctx)
	if err != nil {
		return err
	}
	// By default, ClickHouse refuses to drop tables above 50 GB.
	return s.conn.Exec(ctx, "DROP DATABASE IF EXISTS "+frozen+" SYNC SETTINGS max_table_size_to_drop = 0")
}

func (s *Store) frozenName(ctx context.Context) (name string, err error) {
	err = s.conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&name)
	return "`" + name + "_frozen`", err
}

// FrozenMonths counts the events in the clones.
func (s *Store) FrozenMonths(ctx context.Context) ([]backup.MonthEvents, error) {
	frozen, err := s.frozenName(ctx)
	if err != nil {
		return nil, err
	}
	return s.months(ctx, frozen+".events_v2")
}

func (s *Store) months(ctx context.Context, table string) ([]backup.MonthEvents, error) {
	return collect(ctx, s.conn, func(rows driver.Rows) (m backup.MonthEvents, err error) {
		return m, rows.Scan(&m.ProjectID, &m.Month, &m.Events)
	}, `SELECT project_id, _partition_id AS month, count() FROM `+table+`
		GROUP BY project_id, month ORDER BY project_id, month`)
}

// FrozenLogins returns the uuids of the logins in the clones that were received from a time on.
func (s *Store) FrozenLogins(ctx context.Context, from time.Time) ([]string, error) {
	frozen, err := s.frozenName(ctx)
	if err != nil {
		return nil, err
	}
	return collect(ctx, s.conn, func(rows driver.Rows) (id string, err error) { return id, rows.Scan(&id) },
		`SELECT toString(uuid) FROM `+frozen+`.events_v2
		WHERE event IN ($1, $2) AND received_at >= fromUnixTimestamp64Micro($3, 'UTC')`, people.Identify, people.Alias, from.UnixMicro())
}

// BackUpFrozen writes the clones to a file in the folder for backups, and returns its size.
func (s *Store) BackUpFrozen(ctx context.Context, path string) (bytes uint64, err error) {
	frozen, err := s.frozenName(ctx)
	if err != nil {
		return 0, err
	}
	tables := make([]string, len(backupTables))
	for i, table := range backupTables {
		tables[i] = fmt.Sprintf("TABLE %s.%s AS %s.%s", frozen, table, backupDatabase, table)
	}
	// The files are compressed already, so the archive only stores them. One file is easier to
	// copy than thousands, and the server can delete it, although ClickHouse wrote it.
	return s.inBackground(ctx, fmt.Sprintf("BACKUP %s TO Disk('%s', '%s') SETTINGS compression_method = 'store' ASYNC",
		strings.Join(tables, ", "), backupDisk, path))
}

// inBackground runs a BACKUP or RESTORE that has ASYNC, and returns the size of the backup. It
// waits like waitForMutations, for the same reason.
func (s *Store) inBackground(ctx context.Context, sql string) (bytes uint64, err error) {
	var id, query, status string
	if err := s.conn.QueryRow(ctx, sql).Scan(&id, &status); err != nil {
		return 0, err
	}
	for {
		var problem string
		if err := s.conn.QueryRow(ctx, `SELECT query_id, toString(status), error, total_size FROM system.backups WHERE id = $1`, id).
			Scan(&query, &status, &problem, &bytes); err != nil {
			return 0, err
		}
		switch status {
		case "BACKUP_CREATED", "RESTORED":
			return bytes, nil
		case "CREATING_BACKUP", "RESTORING":
		default:
			return 0, errors.Join(errors.New(strings.ToLower(status)), errors.New(problem))
		}
		select {
		case <-ctx.Done():
			// It would go on without us.
			kill, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return 0, errors.Join(ctx.Err(), s.conn.Exec(kill, "KILL QUERY WHERE query_id = $1 SYNC FORMAT Null", query))
		case <-time.After(100 * time.Millisecond):
		}
	}
}
