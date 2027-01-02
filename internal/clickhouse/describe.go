package clickhouse

import (
	"context"
	"fmt"
	"uuid"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Info describes the database for a benchmark report.
type Info struct {
	Version  string            `json:"version"`
	Settings map[string]string `json:"settings"` // server settings that are not at their default
	Events   uint64            `json:"events"`
	Parts    uint64            `json:"parts"` // files that a query must read, until they are merged
	Bytes    uint64            `json:"bytes"`
	Columns  map[string]uint64 `json:"column_bytes"` // compressed
	// The size of the table for weekly users and retention, which Bytes leaves out.
	ActivityBytes uint64 `json:"activity_bytes"`
}

// Describe returns the state of the database now, or of one copy.
func (s *Store) Describe(ctx context.Context) (*Info, error) {
	conn := s.inOrder()[0].conn
	info := &Info{Settings: map[string]string{}, Columns: map[string]uint64{}}
	if err := conn.QueryRow(ctx, `SELECT version(), sum(rows), count(), sum(bytes_on_disk) FROM system.parts
		WHERE active AND database = currentDatabase() AND table = 'events_v2'`).
		Scan(&info.Version, &info.Events, &info.Parts, &info.Bytes); err != nil {
		return nil, err
	}
	if err := conn.QueryRow(ctx, `SELECT sum(bytes_on_disk) FROM system.parts
		WHERE active AND database = currentDatabase() AND table = 'activity'`).Scan(&info.ActivityBytes); err != nil {
		return nil, err
	}
	type pair struct{ name, value string }
	settings, err := collect(ctx, conn, func(rows driver.Rows) (p pair, err error) {
		return p, rows.Scan(&p.name, &p.value)
	}, `SELECT name, value FROM system.server_settings WHERE changed`)
	if err != nil {
		return nil, err
	}
	for _, p := range settings {
		info.Settings[p.name] = p.value
	}
	type size struct {
		name  string
		bytes uint64
	}
	sizes, err := collect(ctx, conn, func(rows driver.Rows) (c size, err error) {
		return c, rows.Scan(&c.name, &c.bytes)
	}, `SELECT name, data_compressed_bytes FROM system.columns WHERE database = currentDatabase() AND table = 'events_v2'`)
	for _, c := range sizes {
		info.Columns[c.name] = c.bytes
	}
	return info, err
}

// Explain returns which parts of the table a query reads, and what running it once took.
func (s *Store) Explain(ctx context.Context, sql string, args ...any) ([]string, error) {
	conn := s.inOrder()[0].conn // the log of queries is not copied
	line := func(rows driver.Rows) (l string, err error) { return l, rows.Scan(&l) }
	plan, err := collect(s.limited(ctx), conn, line, "EXPLAIN indexes = 1 "+sql, args...)
	if err != nil {
		return nil, err
	}
	id := uuid.New().String()
	rows, err := conn.Query(s.limited(ctx, clickhouse.WithQueryID(id)), sql, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS query_log"); err != nil {
		return nil, err
	}
	cost, err := collect(ctx, conn, line, `
		SELECT format('{} ms, read {} rows and {}, used {} of memory', toString(query_duration_ms),
			toString(read_rows), formatReadableSize(read_bytes), formatReadableSize(memory_usage))
		FROM system.query_log WHERE query_id = $1 AND type = 'QueryFinish'`, id)
	if err == nil && len(cost) != 1 {
		err = fmt.Errorf("query %s is %d times in the log", id, len(cost))
	}
	return append(plan, append([]string{""}, cost...)...), err
}
