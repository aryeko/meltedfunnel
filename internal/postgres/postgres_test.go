package postgres_test

import (
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// Writers store the same events at the same time, in opposite orders. Without a fixed
// order inside InsertBatch, Postgres ends some of them because of a deadlock.
func TestBatchesWithTheSameEventsDoNotDeadlock(t *testing.T) {
	const writers, rounds, size = 4, 30, 500
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)
	store, err := postgres.Open(ctx, url, writers, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for round := range rounds {
				batch := make([]*postgres.Event, size)
				for i := range batch {
					e := &postgres.Event{ProjectID: 1, Name: "e", DistinctID: "u", Timestamp: time.Now(),
						ReceivedAt: time.Now(), Properties: []byte("{}")}
					n := i
					if w%2 == 1 {
						n = size - 1 - i
					}
					binary.BigEndian.PutUint64(e.UUID[8:], uint64(round*size+n))
					batch[i] = e
				}
				if err := store.InsertBatch(ctx, batch); err != nil {
					t.Errorf("writer %d, round %d: %v", w, round, err)
				}
			}
		})
	}
	wg.Wait()

	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.WithoutCancel(ctx))
	var stored int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM events").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != rounds*size {
		t.Errorf("%d events stored, want %d", stored, rounds*size)
	}
}
