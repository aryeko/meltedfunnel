package ingest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// database stands in for Postgres. It refuses a batch that holds an event named "bad".
type database struct {
	mu      sync.Mutex
	batches [][]string
	started chan struct{} // receives a value when an insert starts
	proceed chan struct{} // an insert waits here until it is closed
}

func (d *database) insert(_ context.Context, events []*postgres.Event) error {
	if d.started != nil {
		d.started <- struct{}{}
		<-d.proceed
	}
	var names []string
	for _, e := range events {
		names = append(names, e.Name)
	}
	if slices.Contains(names, "bad") {
		return postgres.ErrUnstorable
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.batches = append(d.batches, names)
	return nil
}

func named(names ...string) []postgres.Event {
	events := make([]postgres.Event, len(names))
	for i, name := range names {
		events[i].Name = name
	}
	return events
}

// While the only writer is busy, events of other requests queue up. It then takes
// them together, up to the largest batch.
func TestGroupsEventsOfDifferentRequests(t *testing.T) {
	d := &database{started: make(chan struct{}, 10), proceed: make(chan struct{})}
	w := start(d.insert, 1, 4, 0, metrics.New())
	var requests sync.WaitGroup
	requests.Go(func() { w.Write(t.Context(), named("first")) })
	<-d.started
	for range 6 {
		requests.Go(func() { w.Write(t.Context(), named("later")) })
	}
	for len(w.queue) < 6 {
		if t.Context().Err() != nil {
			t.Fatal("the events were not queued")
		}
	}
	close(d.proceed)
	requests.Wait()

	var sizes []int
	for _, batch := range d.batches {
		sizes = append(sizes, len(batch))
	}
	if !slices.Equal(sizes, []int{1, 4, 2}) {
		t.Errorf("batch sizes = %v, want [1 4 2]", sizes)
	}
}

// An idle writer waits for a second event, but no longer than it was told to.
func TestWaitsForMoreEvents(t *testing.T) {
	const wait = 200 * time.Millisecond
	d := &database{}
	w := start(d.insert, 1, 100, wait, metrics.New())
	began := time.Now()
	var requests sync.WaitGroup
	requests.Go(func() { w.Write(t.Context(), named("first")) })
	time.Sleep(wait / 10)
	requests.Go(func() { w.Write(t.Context(), named("second")) })
	requests.Wait()
	if len(d.batches) != 1 || time.Since(began) < wait {
		t.Errorf("batches %v after %v, want one after %v", d.batches, time.Since(began), wait)
	}

	// A full batch does not wait.
	w = start(d.insert, 1, 2, time.Hour, metrics.New())
	w.Write(t.Context(), named("a", "b"))
}

func TestOnlyTheBadEventFails(t *testing.T) {
	d := &database{}
	w := start(d.insert, 1, 100, 0, metrics.New())
	errs := w.Write(t.Context(), named("a", "b", "bad", "c", "d", "bad", "e"))
	for i, err := range errs {
		if bad := i == 2 || i == 5; errors.Is(err, postgres.ErrUnstorable) != bad {
			t.Errorf("event %d: error %v", i, err)
		}
	}
	stored := slices.Concat(d.batches...)
	slices.Sort(stored)
	if !slices.Equal(stored, []string{"a", "b", "c", "d", "e"}) {
		t.Errorf("stored %v", stored)
	}
}

// A client that disconnects must not leave its handler waiting for a full queue.
func TestStopsQueueingWhenTheRequestEnds(t *testing.T) {
	w := &Writer{queue: make(chan item)} // no writer takes anything
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if errs := w.Write(ctx, named("a")); !errors.Is(errs[0], context.Canceled) {
		t.Errorf("error = %v", errs[0])
	}
}
