// Package ingest groups events from many requests into batches and stores each
// batch in one transaction.
package ingest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	// queueSize is how many events can wait for a writer. When the queue is full,
	// requests wait to add theirs.
	queueSize = 10_000
	// maxBatchBytes stops a batch of very large events from growing further.
	maxBatchBytes = 8 << 20
	// writeTimeout frees a writer, and the requests waiting for it, from a database
	// that does not answer.
	writeTimeout = 30 * time.Second
)

// item is one queued event and where to report what happened to it.
type item struct {
	event  *postgres.Event
	err    *error
	done   *sync.WaitGroup
	queued time.Time
}

// Writer stores events. A free writer takes everything that is queued, then waits a
// little for more, so batches also grow by themselves when the database is slow.
type Writer struct {
	insert   func(context.Context, []*postgres.Event) error
	metrics  *metrics.Metrics
	queue    chan item
	maxBatch int
	wait     time.Duration
}

// NewWriter starts the given number of writers. A batch is written once it has maxBatch
// events or its first event has waited this long. Writers run until the process ends:
// every request waits for its own events, so none are queued once requests are done.
func NewWriter(store *postgres.Store, writers, maxBatch int, wait time.Duration, m *metrics.Metrics) *Writer {
	return start(store.InsertBatch, writers, maxBatch, wait, m)
}

func start(insert func(context.Context, []*postgres.Event) error, writers, maxBatch int, wait time.Duration, m *metrics.Metrics) *Writer {
	w := &Writer{insert: insert, metrics: m, queue: make(chan item, queueSize), maxBatch: maxBatch, wait: wait}
	m.WatchQueue(func() int { return len(w.queue) })
	for range writers {
		go w.run()
	}
	return w
}

// Write queues the events and waits until each is committed or has failed. It returns
// one error per event, nil where the commit succeeded. Events can be stored in
// different transactions. If ctx ends, events already queued are still stored.
func (w *Writer) Write(ctx context.Context, events []postgres.Event) []error {
	errs := make([]error, len(events))
	var done sync.WaitGroup
	now := time.Now()
	for i := range events {
		done.Add(1)
		select {
		case w.queue <- item{&events[i], &errs[i], &done, now}:
		case <-ctx.Done():
			errs[i] = ctx.Err()
			done.Done()
		}
	}
	done.Wait()
	return errs
}

func (w *Writer) run() {
	batch := make([]item, 0, w.maxBatch)
	for first := range w.queue {
		batch = w.fill(append(batch[:0], first))
		w.metrics.ObserveStage(metrics.StageQueue, first.queued)
		w.metrics.ObserveBatch(len(batch))
		w.store(batch)
		clear(batch) // the events can be freed while this writer is idle
	}
}

// fill adds events until the batch is full or its first event has waited long enough.
// Events that are already queued are always taken.
func (w *Writer) fill(batch []item) []item {
	bytes := len(batch[0].event.Properties)
	timeUp := time.After(time.Until(batch[0].queued.Add(w.wait)))
	for len(batch) < w.maxBatch && bytes < maxBatchBytes {
		var next item
		select {
		case next = <-w.queue:
		default:
			if w.wait == 0 {
				return batch
			}
			select {
			case next = <-w.queue:
			case <-timeUp:
				return batch
			}
		}
		batch = append(batch, next)
		bytes += len(next.event.Properties)
	}
	return batch
}

// store commits the batch. If an event in it can never be stored, it tries each half
// alone, so that only that event fails.
func (w *Writer) store(batch []item) {
	events := make([]*postgres.Event, len(batch))
	for i, item := range batch {
		events[i] = item.event
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	err := w.insert(ctx, events)
	cancel()
	if len(batch) > 1 && errors.Is(err, postgres.ErrUnstorable) {
		half := len(batch) / 2
		w.store(batch[:half])
		w.store(batch[half:])
		return
	}
	for _, item := range batch {
		*item.err = err
		item.done.Done()
	}
}
