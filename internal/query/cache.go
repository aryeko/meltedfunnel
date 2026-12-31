package query

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"sync"
	"time"
)

// maxAnswers is how many answers are kept. Most are under 10 KB.
const maxAnswers = 1000

// cache keeps answers for a while, and runs a question once if several ask it at the same time.
type cache struct {
	keep    time.Duration // 0 keeps nothing
	mu      sync.Mutex
	answers map[string]*answer
}

// answer is one that is there, or on its way until done is closed.
type answer struct {
	asked   time.Time // when its query started, so it has at least all events copied before
	done    chan struct{}
	body    jsontext.Value
	err     error
	waiting int
	cancel  context.CancelFunc
}

// get returns the answer to the question that key stands for, and whether an earlier request
// asked it. With fresh, the question is always asked again. Only answers are kept, not errors.
func (c *cache) get(ctx context.Context, key string, fresh bool, ask func(context.Context) (any, error)) (a *answer, earlier bool, err error) {
	c.mu.Lock()
	a = c.answers[key]
	earlier = a != nil && !fresh && time.Since(a.asked) < c.keep
	if !earlier {
		a = c.start(ctx, key, ask)
	}
	a.waiting++
	c.mu.Unlock()

	select {
	case <-a.done:
		err = a.err
	case <-ctx.Done():
		err = ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if a.waiting--; a.waiting == 0 {
		a.cancel()
		select {
		case <-a.done:
		default: // everyone left before the answer came, so nobody may join it any more
			c.forget(key, a)
		}
	}
	return a, earlier, err
}

// start asks in the background, because whoever asked first may leave before the others.
func (c *cache) start(ctx context.Context, key string, ask func(context.Context) (any, error)) *answer {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	a := &answer{asked: time.Now(), done: make(chan struct{}), cancel: cancel}
	if c.keep > 0 {
		c.makeRoom()
		c.answers[key] = a
	}
	go func() {
		defer close(a.done)
		response, err := ask(ctx)
		if err == nil {
			a.body, err = json.Marshal(response)
		}
		if a.err = err; err != nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.forget(key, a)
		}
	}()
	return a
}

func (c *cache) forget(key string, a *answer) {
	if c.answers[key] == a {
		delete(c.answers, key)
	}
}

// clear forgets all answers, also those that are on their way.
func (c *cache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.answers)
}

// makeRoom drops what is too old, and the oldest answer if there are still too many.
func (c *cache) makeRoom() {
	oldest := ""
	for key, a := range c.answers {
		if time.Since(a.asked) >= c.keep {
			delete(c.answers, key)
		} else if oldest == "" || a.asked.Before(c.answers[oldest].asked) {
			oldest = key
		}
	}
	if len(c.answers) >= maxAnswers {
		delete(c.answers, oldest)
	}
}
