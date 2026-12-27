package clickhouse_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// ClickHouse writes a batch over 256 MB in several parts, so one that is cut off can be
// there in part. Repeating it must add only what is missing.
func TestCompletesAPartlyStoredBatch(t *testing.T) {
	store, err := clickhouse.Open(clickhousetest.NewDatabase(t), 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	const total = 350
	properties := append(append([]byte(`{"a": "`), bytes.Repeat([]byte("x"), 2<<20)...), `"}`...)
	cutOff := errors.New("cut off")
	read := func(until int) func(func(*postgres.Event) error) error {
		return func(add func(*postgres.Event) error) error {
			at := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
			for i := range total {
				if i == until {
					time.Sleep(3 * time.Second) // time to store what it has
					return cutOff
				}
				e := &postgres.Event{ProjectID: 1, Name: "view", DistinctID: "ann", Timestamp: at, ReceivedAt: at, Properties: properties}
				binary.BigEndian.PutUint64(e.UUID[8:], uint64(i))
				if err := add(e); err != nil {
					return err
				}
			}
			return nil
		}
	}
	count := func() uint64 {
		n, err := store.Count(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := store.Insert(t.Context(), "a:1", read(300)); !errors.Is(err, cutOff) {
		t.Fatalf("got %v, want the read's own error", err)
	}
	partly := count()
	if partly == 0 || partly >= total {
		t.Errorf("%d of %d events are stored after the cut, so this does not test a part", partly, total)
	}
	for range 2 {
		if n, err := store.Insert(t.Context(), "a:1", read(total)); err != nil || n != total {
			t.Fatalf("inserted %d events, %v", n, err)
		}
		if n := count(); n != total {
			t.Errorf("%d events after repeating, want %d", n, total)
		}
	}
	if _, err := store.Insert(t.Context(), "a:2", read(total)); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2*total {
		t.Errorf("%d events after another batch, want %d", n, 2*total)
	}
}
