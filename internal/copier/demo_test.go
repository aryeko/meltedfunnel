package copier

import (
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/demo"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// The demo project arrives in one large transaction, mostly with weeks that Postgres does
// not keep.
func TestCopiesTheDemoProject(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.worker.KeepWeeks = 5
	var events []*postgres.Event
	create := func() bool {
		t.Helper()
		_, created, err := d.from.CreateDemo(t.Context(), "Demo", "key", demo.Board(), func() []*postgres.Event {
			events = demo.Events(time.Now())
			return events
		})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	if !create() || create() {
		t.Error("the project must be created the first time only")
	}
	defer d.start(t)()
	d.waitUntilCopied(t)
	if n, err := d.to.Count(t.Context()); err != nil || int(n) != len(events) {
		t.Errorf("%d events copied, want %d (%v)", n, len(events), err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		n := count(t, d.db, `SELECT count(*) FROM pg_partition_tree('events') WHERE isleaf AND relid <> 'events_default'::regclass`)
		if n == 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Postgres has %d weeks, want 5", n)
		}
	}
	if create() {
		t.Error("the project was created again after its old events were dropped")
	}
}
