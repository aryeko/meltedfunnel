package copier

import (
	_ "embed"
	"errors"
	"strings"
	"testing"
	"time"

	driver "github.com/ClickHouse/clickhouse-go/v2"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// The table of versions that stored properties as one text.
//
//go:embed testdata/events_before_split.sql
var oldTable string

// An older version stored events in ClickHouse, and stopped after a part of a batch. A first
// attempt to convert its table was cut off in the middle of a month.
func TestConvertsOldEvents(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	servers, err := clickhouse.Servers(clickhousetest.NewDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	url := servers[0] // only a single server converts
	if d.to, err = clickhouse.Open(url, 3, metrics.New()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.to.Close)
	d.worker.To = d.to
	old := clickhousetest.Connect(t, url)
	if err := old.Exec(t.Context(), oldTable); err != nil {
		t.Fatal(err)
	}

	source, err := d.from.OpenCopySource(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// store copies the events before a time from one batch, as the older version did.
	store := func(until time.Time) (b *postgres.Batch, stored uint64) {
		t.Helper()
		d.waitUntilReady(t)
		b, _, err := source.NextNew(t.Context())
		if err != nil || b == nil {
			t.Fatalf("batch %v, %v", b, err)
		}
		ctx := driver.Context(t.Context(), driver.WithSettings(driver.Settings{"insert_deduplication_token": b.Token,
			"async_insert": 0, "max_insert_threads": 1, "min_insert_block_size_rows": 1 << 20, "min_insert_block_size_bytes": 256 << 20}))
		batch, err := old.PrepareBatch(ctx, "INSERT INTO events (project_id, event, timestamp, received_at, uuid, distinct_id, properties)")
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Read(t.Context(), b, func(e *postgres.Event) error {
			if !e.Timestamp.Before(until) {
				return nil
			}
			stored++
			return batch.Append(uint64(e.ProjectID), e.Name, e.Timestamp, e.ReceivedAt, e.UUID.String(), e.DistinctID, e.Properties)
		}); err != nil {
			t.Fatal(err)
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
		return b, stored
	}
	finished := events(1000, september.AddDate(0, 0, -30), 90*24*time.Hour) // four months
	finished[0].Properties = []byte(`{"plan": "Team", "price": 5.0, "seats": {"b": [1, 2.50], "a": 12345678901234567890123}}`)
	// ClickHouse stores the same time for both of these, because it has none before 1900.
	early := events(2, time.Date(1800, 1, 1, 0, 0, 0, 0, time.UTC), 50*365*24*time.Hour)
	early[1].ProjectID, early[1].UUID = early[0].ProjectID, early[0].UUID
	d.insert(t, append(finished, early[0]))
	b, n := store(september.AddDate(1, 0, 0))
	if _, err := source.Finish(t.Context(), b, n); err != nil {
		t.Fatal(err)
	}
	d.insert(t, append(events(300, september, 21*24*time.Hour), early[1]))
	// Months are stored separately, so August can be there without September.
	if _, n := store(september.AddDate(0, 0, 1)); n < 2 || n > 100 {
		t.Fatalf("%d events of the unfinished batch are stored, want a part", n)
	}
	source.Close(t.Context())

	if err := d.to.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.to.Insert(t.Context(), "cut off", func(add func(*postgres.Event) error) error {
		for _, e := range finished[500:510] {
			if err := add(e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	from, to := september.AddDate(0, 0, -35), september.AddDate(0, 0, 70)
	if _, err := d.to.EventsPerDay(t.Context(), 1, "view", from, to, nil); !errors.Is(err, clickhouse.ErrConverting) {
		t.Errorf("a query during the conversion got %v", err)
	}

	d.insert(t, events(50, september, time.Hour))
	defer d.start(t)()
	d.waitUntilCopied(t)
	d.expectSame(t, 1352)
	if old, err := d.to.HasOldEvents(t.Context()); err != nil || old {
		t.Errorf("the old table is still there (%v)", err)
	}
	var settings string
	if err := old.QueryRow(t.Context(), `SELECT engine_full FROM system.tables WHERE database = currentDatabase() AND name = 'events_v2'`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(settings, "old_parts_lifetime") || strings.Contains(settings, "after_merge") {
		t.Errorf("settings of the conversion are left: %s", settings)
	}

	want := map[string]int{} // how many events have an ID and properties
	rows, err := d.db.Query(t.Context(), `SELECT uuid::text, properties::text FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, properties string
		if err := rows.Scan(&id, &properties); err != nil {
			t.Fatal(err)
		}
		want[id+properties]++
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	for project := range int64(3) {
		all, err := d.to.Timeline(t.Context(), project+1, clickhouse.Timeline{Before: to, Limit: 2000})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all {
			want[e.UUID.String()+string(e.Properties)]--
		}
	}
	for event, n := range want {
		if n != 0 {
			t.Errorf("%d more in Postgres than in ClickHouse: %s", n, event)
		}
	}
}
