package copier

import (
	_ "embed"
	"errors"
	"strings"
	"testing"
	"time"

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

// An older version stored events in ClickHouse, and stopped after a part of a batch. The
// conversion of its table is cut off in its second month and starts again.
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
	// store copies one batch as the older version did, but at most this many events.
	store := func(most int) (b *postgres.Batch, stored uint64) {
		t.Helper()
		d.waitUntilReady(t)
		b, _, err := source.NextNew(t.Context())
		if err != nil || b == nil {
			t.Fatalf("batch %v, %v", b, err)
		}
		batch, err := old.PrepareBatch(t.Context(), "INSERT INTO events (project_id, event, timestamp, received_at, uuid, distinct_id, properties)")
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Read(t.Context(), b, func(e *postgres.Event) error {
			if int(stored) == most {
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
	d.insert(t, finished)
	b, n := store(1 << 30)
	if _, err := source.Finish(t.Context(), b, n); err != nil {
		t.Fatal(err)
	}
	unfinished := map[clickhouse.EventKey]bool{}
	batch := events(300, september, 21*24*time.Hour)
	for _, e := range batch {
		unfinished[clickhouse.KeyOf(e)] = true
	}
	d.insert(t, batch)
	store(120)
	source.Close(t.Context())

	if err := d.to.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	cutOff := errors.New("cut off")
	func() {
		defer func() {
			if r := recover(); r != cutOff {
				t.Fatalf("the conversion ended with %v before it was cut off", r)
			}
		}()
		seen := 0
		err := d.to.Convert(t.Context(), func(e *postgres.Event) bool {
			if seen++; seen == 400 {
				panic(cutOff)
			}
			return unfinished[clickhouse.KeyOf(e)]
		})
		t.Errorf("the conversion was not cut off: %v", err)
	}()
	from, to := september.AddDate(0, 0, -35), september.AddDate(0, 0, 70)
	if _, err := d.to.EventsPerDay(t.Context(), 1, "view", from, to, nil); !errors.Is(err, clickhouse.ErrConverting) {
		t.Errorf("a query during the conversion got %v", err)
	}

	d.insert(t, events(50, september, time.Hour))
	defer d.start(t)()
	d.waitUntilCopied(t)
	d.expectSame(t, 1350)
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

	want := map[string]string{}
	rows, err := d.db.Query(t.Context(), `SELECT uuid::text, properties::text FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, properties string
		if err := rows.Scan(&id, &properties); err != nil {
			t.Fatal(err)
		}
		want[id] = properties
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	for project := range int64(3) {
		all, err := d.to.Timeline(t.Context(), project+1, clickhouse.Timeline{After: from, Before: to, Limit: 2000})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all {
			if id := e.UUID.String(); want[id] != string(e.Properties) {
				t.Errorf("event %s has properties %s, want %s", id, e.Properties, want[id])
			} else {
				delete(want, id)
			}
		}
	}
	if len(want) > 0 {
		t.Errorf("%d events are missing", len(want))
	}
}
