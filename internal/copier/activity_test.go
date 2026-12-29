package copier

import (
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// An older version had no table for weekly users and retention. The worker fills it while it
// copies new events.
func TestFillsActivityAfterAnUpgrade(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	url := clickhousetest.NewDatabase(t)
	upgrade := func() {
		t.Helper()
		var err error
		if d.to, err = clickhouse.Open(url, 3, metrics.New()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.to.Close)
		d.worker.To = d.to
	}
	upgrade()
	d.insert(t, events(300, september, 21*24*time.Hour))
	stop := d.start(t)
	d.waitUntilCopied(t)
	stop()
	db := clickhousetest.Connect(t, url)
	for _, table := range []string{"activity_view", "activity", "activity_filled"} {
		if err := db.Exec(t.Context(), "DROP TABLE "+table+" SYNC"); err != nil {
			t.Fatal(err)
		}
	}

	upgrade()
	d.insert(t, events(30, september.AddDate(0, 0, 21), 7*24*time.Hour))
	defer d.start(t)()
	d.waitUntilCopied(t)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		filled, err := d.to.ActivityFilled(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if filled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the table was not filled")
		}
	}
	weeks, err := d.to.UsersPerWeek(t.Context(), 1, september, september.AddDate(0, 0, 28), nil)
	if err != nil || len(weeks) != 4 {
		t.Errorf("weeks %v, %v, want 4", weeks, err)
	}
}
