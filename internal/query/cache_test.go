package query

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// counting returns a question that takes a second. Its answers are 1, 2 and so on.
func counting() (ask func(context.Context) (any, error), asked, stopped *atomic.Int64) {
	asked, stopped = new(atomic.Int64), new(atomic.Int64)
	return func(ctx context.Context) (any, error) {
		n := asked.Add(1)
		select {
		case <-time.After(time.Second):
			return n, nil
		case <-ctx.Done():
			stopped.Add(1)
			return nil, ctx.Err()
		}
	}, asked, stopped
}

func newCache(keep time.Duration) *cache { return &cache{keep: keep, answers: map[string]*answer{}} }

func TestCacheKeepsAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCache(time.Minute)
		ask, _, _ := counting()
		get := func(key string, fresh bool, want string, wantEarlier bool) {
			t.Helper()
			a, earlier, err := c.get(t.Context(), key, fresh, ask)
			if err != nil || string(a.body) != want || earlier != wantEarlier {
				t.Errorf("answer %s, from earlier %t, %v; want %s, %t", a.body, earlier, err, want, wantEarlier)
			}
		}
		get("a", false, "1", false)
		get("a", false, "1", true)
		get("b", false, "2", false)
		get("a", true, "3", false)
		get("a", false, "3", true) // a fresh answer replaces the old one
		time.Sleep(time.Minute)
		get("a", false, "4", false)
		c.clear() // people were deleted
		get("a", false, "5", false)
	})
}

func TestCacheAsksOnceForAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCache(time.Minute)
		ask, asked, stopped := counting()
		first, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, _, err := c.get(first, "a", false, ask); !errors.Is(err, context.Canceled) {
				t.Errorf("error %v for the one who left", err)
			}
		})
		synctest.Wait()
		for range 3 {
			wg.Go(func() {
				if a, _, err := c.get(t.Context(), "a", false, ask); err != nil || string(a.body) != "1" {
					t.Errorf("answer %s, %v", a.body, err)
				}
			})
		}
		synctest.Wait()
		leave() // the others still get their answer
		wg.Wait()
		if asked.Load() != 1 || stopped.Load() != 0 {
			t.Errorf("asked %d times and stopped %d, want 1 and 0", asked.Load(), stopped.Load())
		}
	})
}

func TestCacheStopsWhenEveryoneLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCache(time.Minute)
		ask, _, stopped := counting()
		ctx, leave := context.WithTimeout(t.Context(), time.Millisecond)
		defer leave()
		c.get(ctx, "a", false, ask)
		synctest.Wait()
		if stopped.Load() != 1 {
			t.Error("the query still runs, although nobody waits for it")
		}
		if a, earlier, err := c.get(t.Context(), "a", false, ask); err != nil || earlier || string(a.body) != "2" {
			t.Errorf("answer %s, from earlier %t, %v; want a new one", a.body, earlier, err)
		}
	})
}

func TestCacheKeepsNoErrors(t *testing.T) {
	c := newCache(time.Minute)
	failure := errors.New("no")
	if _, _, err := c.get(t.Context(), "a", false, func(context.Context) (any, error) { return nil, failure }); err != failure {
		t.Errorf("error %v", err)
	}
	a, _, err := c.get(t.Context(), "a", false, func(context.Context) (any, error) { return "yes", nil })
	if err != nil || string(a.body) != `"yes"` {
		t.Errorf("answer %s, %v after an error", a.body, err)
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := newCache(time.Minute)
	for i := range maxAnswers + 50 {
		c.get(t.Context(), fmt.Sprint(i), false, func(context.Context) (any, error) { return i, nil })
	}
	if len(c.answers) != maxAnswers || c.answers[fmt.Sprint(maxAnswers+49)] == nil || c.answers["0"] != nil {
		t.Errorf("%d answers are kept, want the last %d", len(c.answers), maxAnswers)
	}
}

func TestCacheCanBeOff(t *testing.T) {
	c := newCache(0)
	for want := range 2 {
		a, earlier, _ := c.get(t.Context(), "a", false, func(context.Context) (any, error) { return want, nil })
		if earlier || string(a.body) != fmt.Sprint(want) {
			t.Errorf("answer %s, from earlier %t", a.body, earlier)
		}
	}
}
