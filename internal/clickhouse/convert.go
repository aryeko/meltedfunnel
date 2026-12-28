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

// EventKey tells events apart.
type EventKey struct {
	project int64
	uuid    [16]byte
	micros  int64
}

// KeyOf returns the key of an event.
func KeyOf(e *postgres.Event) EventKey {
	return EventKey{e.ProjectID, e.UUID, e.Timestamp.UnixMicro()}
}

// HasOldEvents reports whether the table of an older version is there.
func (s *Store) HasOldEvents(ctx context.Context) (bool, error) {
	var tables uint64
	err := s.conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'events'").Scan(&tables)
	return tables > 0, err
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

// Convert moves all events from the old table to the new one, except those that skip
// returns true for, which are deleted. It goes month by month, and an old month is dropped
// only once the new table has it. So it can be stopped at any time and called again. Nothing
// else may write to the new table before it ends.
func (s *Store) Convert(ctx context.Context, skip func(*postgres.Event) bool) error {
	months, err := collect(ctx, s.conn, func(rows driver.Rows) (id string, err error) { return id, rows.Scan(&id) },
		`SELECT DISTINCT partition_id FROM system.parts
		WHERE active AND database = currentDatabase() AND table = 'events' ORDER BY partition_id`)
	if err != nil {
		return err
	}
	// By default, the files of a dropped month stay for another 8 minutes. The new table has
	// that month on disk by then, so they only take space.
	if err := s.conn.Exec(ctx, "ALTER TABLE events MODIFY SETTING old_parts_lifetime = 0"); err != nil {
		return err
	}
	for i, month := range months {
		slog.Info("converting events to a faster format", "month", month, "number", i+1, "of", len(months))
		if err := s.convertMonth(ctx, month, skip); err != nil {
			return fmt.Errorf("month %s: %w", month, err)
		}
	}
	if err := s.conn.Exec(ctx, "DROP TABLE events SYNC"); err != nil {
		return err
	}
	slog.Info("all events are converted, queries work again")
	return nil
}

func (s *Store) convertMonth(ctx context.Context, month string, skip func(*postgres.Event) bool) error {
	// An attempt that was stopped can have left a part of the month.
	if err := s.conn.Exec(ctx, "ALTER TABLE events_v2 DROP PARTITION ID $1", month); err != nil {
		return err
	}
	rows, err := s.conn.Query(ctx, `SELECT project_id, event, timestamp, received_at, uuid, distinct_id, properties
		FROM events WHERE _partition_id = $1`, month)
	if err != nil {
		return err
	}
	defer rows.Close()
	var e postgres.Event
	var project, inserted uint64
	for more := true; more; {
		n, err := s.insert(ctx, clickhouse.Settings{"insert_deduplicate": 0}, func(add func(*postgres.Event) error) error {
			for range maxConvertEvents {
				if more = rows.Next(); !more {
					return rows.Err()
				}
				if err := rows.Scan(&project, &e.Name, &e.Timestamp, &e.ReceivedAt, (*uuid.UUID)(&e.UUID), &e.DistinctID, &e.Properties); err != nil {
					return err
				}
				e.ProjectID = int64(project)
				if skip(&e) {
					continue
				}
				if err := add(&e); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		inserted += n
	}
	var stored uint64
	if err := s.conn.QueryRow(ctx, "SELECT count() FROM events_v2 WHERE _partition_id = $1", month).Scan(&stored); err != nil {
		return err
	}
	if stored != inserted {
		return fmt.Errorf("the new table has %d events, want %d", stored, inserted)
	}
	return s.conn.Exec(ctx, "ALTER TABLE events DROP PARTITION ID $1", month)
}
