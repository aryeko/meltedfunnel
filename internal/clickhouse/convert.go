package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// ErrConverting means that some events are still in the table of an older version, so any
// answer would be wrong.
var ErrConverting = errors.New("events of an older version are still being converted")

// maxConvertEvents is how many events one INSERT converts. One for a whole month of 34 million
// events once got stuck until ClickHouse gave up after 5 minutes.
const maxConvertEvents = 1_000_000

// HasOldEvents reports whether the table of an older version is there. Servers that hold copies
// never have it, because createCopies refuses it.
func (s *Store) HasOldEvents(ctx context.Context) (bool, error) {
	if s.Copied() {
		return false, nil
	}
	var tables uint64
	err := s.nodes[0].conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'events'").Scan(&tables)
	return tables > 0, err
}

// InsertOld is Insert for the table of an older version. It completes a batch that this
// version started, because only the old table knows its token.
func (s *Store) InsertOld(ctx context.Context, token string, read func(func(*postgres.Event) error) error) (events uint64, err error) {
	return s.insert(ctx, "events", clickhouse.Settings{"insert_deduplication_token": token}, read,
		func(object []byte) (any, error) { return object, nil })
}

// CountOld is Count for the table of an older version.
func (s *Store) CountOld(ctx context.Context) (n uint64, err error) {
	err = s.nodes[0].conn.QueryRow(ctx, "SELECT count() FROM events").Scan(&n)
	return n, err
}

// checkConverted returns ErrConverting while old events are left. It asks ClickHouse until
// there are none, because another server may convert them.
func (s *Store) checkConverted(ctx context.Context) error {
	if s.converted.Load() {
		return nil
	}
	old, err := s.HasOldEvents(ctx)
	if err != nil {
		return err
	}
	if old {
		return ErrConverting
	}
	s.converted.Store(true)
	return nil
}

// Convert moves all events from the old table to the new one. It goes month by month, and an
// old month is dropped only once the new table has it. So it can be stopped at any time and
// called again. Nothing else may write to either table before it ends.
func (s *Store) Convert(ctx context.Context) error {
	months, err := collect(ctx, s.nodes[0].conn, func(rows driver.Rows) (id string, err error) { return id, rows.Scan(&id) },
		`SELECT DISTINCT partition_id FROM system.parts
		WHERE active AND database = currentDatabase() AND table = 'events' ORDER BY partition_id`)
	if err != nil {
		return err
	}
	// By default, files that were dropped or merged stay for another 8 minutes, in case the
	// disk does not have the merged ones yet. That took more than twice the size of all events.
	// So have merged files on disk at once while this runs. The ones they replace are then
	// deleted with ClickHouse's next cleanup.
	for _, sql := range []string{
		"ALTER TABLE events MODIFY SETTING old_parts_lifetime = 0",
		"ALTER TABLE events_v2 MODIFY SETTING min_rows_to_fsync_after_merge = 1, old_parts_lifetime = 0",
	} {
		if err := s.nodes[0].conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	for i, month := range months {
		slog.Info("converting events to a faster format", "month", month, "number", i+1, "of", len(months))
		if err := s.convertMonth(ctx, month); err != nil {
			return fmt.Errorf("month %s: %w", month, err)
		}
	}
	for _, sql := range []string{
		"ALTER TABLE events_v2 RESET SETTING old_parts_lifetime",
		"ALTER TABLE events_v2 RESET SETTING min_rows_to_fsync_after_merge",
		"DROP TABLE events SYNC", // last, because it ends the conversion
	} {
		if err := s.nodes[0].conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	slog.Info("all events are converted, queries work again")
	return nil
}

func (s *Store) convertMonth(ctx context.Context, month string) error {
	// An attempt that was stopped can have left a part of the month.
	if err := s.nodes[0].conn.Exec(ctx, "ALTER TABLE events_v2 DROP PARTITION ID $1", month); err != nil {
		return err
	}
	rows, err := s.nodes[0].conn.Query(ctx, `SELECT project_id, event, timestamp, received_at, uuid, distinct_id, properties
		FROM events WHERE _partition_id = $1`, month)
	if err != nil {
		return err
	}
	defer rows.Close()
	var e postgres.Event
	var project, inserted uint64
	var split splitter
	for more := true; more; {
		n, err := s.insert(ctx, "events_v2", clickhouse.Settings{"insert_deduplicate": 0}, func(add func(*postgres.Event) error) error {
			for range maxConvertEvents {
				if more = rows.Next(); !more {
					return rows.Err()
				}
				if err := rows.Scan(&project, &e.Name, &e.Timestamp, &e.ReceivedAt, (*uuid.UUID)(&e.UUID), &e.DistinctID, &e.Properties); err != nil {
					return err
				}
				e.ProjectID = int64(project)
				if err := add(&e); err != nil {
					return err
				}
			}
			return nil
		}, split.column)
		if err != nil {
			return err
		}
		inserted += n
	}
	var stored uint64
	if err := s.nodes[0].conn.QueryRow(ctx, "SELECT count() FROM events_v2 WHERE _partition_id = $1", month).Scan(&stored); err != nil {
		return err
	}
	if stored != inserted {
		return fmt.Errorf("the new table has %d events, want %d", stored, inserted)
	}
	return s.nodes[0].conn.Exec(ctx, "ALTER TABLE events DROP PARTITION ID $1", month)
}
