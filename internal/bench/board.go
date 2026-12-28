package bench

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// BoardName is the result that times a whole board. The others are its charts.
	BoardName   = "board"
	maxBoardP99 = 2 * time.Second
	boardBudget = 5 * time.Minute // without the time that a cache needs to forget
)

// boardCharts are the charts of the test board, in the order the page asks for them.
var boardCharts = []string{"trend", "breakdown", browserQuery, "unique_users", "funnel", "retention"}

// Board times a dashboard of six charts from the first request to the last answer. All
// viewers open it at the same moment, and again once everyone has every chart. With a rate,
// events arrive meanwhile and each number of viewers gets one stage. If the server keeps
// answers, everyone also opens the board a second time while it has them.
func (r *Runner) Board(ctx context.Context, viewers []int, rate int, stage time.Duration) (*Report, error) {
	return r.run(ctx, BoardName, rate > 0, func() error {
		// One board first, not counted, to have the data in memory.
		if _, err := r.boards(ctx, 1, 1, boardBudget); err != nil {
			return err
		}
		if rate > 0 {
			r.report.Batch = 1
			return r.whileIngesting(ctx, rate, viewers, stage, func(n int) ([]QueryResult, error) {
				return r.boards(ctx, n, 0, stage)
			})
		}
		for _, n := range viewers {
			end := r.telemetry.begin(r.id, fmt.Sprintf("%d-viewers", n), 0)
			results, err := r.boards(ctx, n, minSamplesForP99, boardBudget+minSamplesForP99*r.CacheFor)
			end()
			if err != nil {
				return err
			}
			r.addQueries("warm", results)
		}
		return nil
	})
}

// boards opens the board again and again until it has enough samples, or until the time is
// up. The first result is the whole board and the next ones are its charts.
func (r *Runner) boards(ctx context.Context, viewers, samples int, length time.Duration) ([]QueryResult, error) {
	checks := make([]Check, len(boardCharts))
	for i, name := range boardCharts {
		c, err := r.target(name)
		if err != nil {
			return nil, err
		}
		checks[i] = c
	}
	type answer struct {
		latency time.Duration // from when the board was opened
		err     error
	}
	open := func() [][]answer {
		answers := make([][]answer, viewers)
		opened := time.Now()
		var wg sync.WaitGroup
		for v := range answers {
			answers[v] = make([]answer, len(checks))
			for i := range checks {
				wg.Go(func() {
					_, err := checks[i].run(ctx, r.ServerURL)
					answers[v][i] = answer{time.Since(opened), err}
				})
			}
		}
		wg.Wait()
		return answers
	}
	var boards, again []time.Duration
	charts := make([][]time.Duration, len(checks))
	results := make([]QueryResult, 1+len(checks))
	// failed adds an error to the results it belongs to.
	failed := func(chart string, err error, to ...*QueryResult) {
		for _, q := range to {
			if len(q.Errors) < 10 {
				q.Errors = append(q.Errors, fmt.Sprintf("%s: %v", chart, err))
			}
		}
	}
	second := QueryResult{Name: BoardName + "_again", Clients: viewers}
	deadline := time.Now().Add(length)
	for time.Now().Before(deadline) && ctx.Err() == nil && (samples == 0 || len(boards) < samples) {
		opened := time.Now()
		for _, board := range open() {
			last := 0
			for i, a := range board {
				charts[i] = append(charts[i], a.latency)
				r.telemetry.latency.WithLabelValues(boardCharts[i]).Observe(a.latency.Seconds())
				if a.latency > board[last].latency {
					last = i
				}
				if a.err != nil {
					failed(boardCharts[i], a.err, &results[0], &results[1+i])
				}
			}
			results[1+last].Last++
			boards = append(boards, board[last].latency)
		}
		if r.CacheFor == 0 {
			continue
		}
		for _, board := range open() {
			var last time.Duration
			for i, a := range board {
				last = max(last, a.latency)
				if a.err != nil {
					failed(boardCharts[i], a.err, &second)
				}
			}
			again = append(again, last)
		}
		// Until the server has forgotten the answers, so that the next opening is a first one.
		select {
		case <-time.After(time.Until(opened.Add(r.CacheFor + 200*time.Millisecond))):
		case <-ctx.Done():
		}
	}
	l := summarize(boards)
	results[0].Name, results[0].Clients, results[0].Latency = BoardName, viewers, l
	results[0].Failed = len(results[0].Errors) > 0 || l.tooSlow(maxBoardP99, samples)
	for i, name := range boardCharts {
		q := &results[1+i]
		q.Name, q.Clients, q.Latency = name, viewers, summarize(charts[i])
		q.Failed = len(q.Errors) > 0 // the limit is for the whole board
	}
	if r.CacheFor > 0 {
		second.Latency = summarize(again)
		second.Failed = len(second.Errors) > 0 || second.Latency.tooSlow(maxBoardP99, samples)
		results = append(results, second)
	}
	return results, ctx.Err()
}

// whileIngesting sends events at a fixed rate, one stage for each number of clients, while
// ask queries on that many.
func (r *Runner) whileIngesting(ctx context.Context, rate int, clients []int, stage time.Duration, ask func(clients int) ([]QueryResult, error)) error {
	for _, n := range append([]int{0}, clients...) {
		type answer struct {
			results []QueryResult
			err     error
		}
		answers := make(chan answer, 1)
		go func() {
			if n == 0 {
				answers <- answer{}
				return
			}
			results, err := ask(n)
			answers <- answer{results, err}
		}()
		s, err := r.ingest(ctx, fmt.Sprintf("%d-clients", n), rate, 1, stage)
		a := <-answers
		if err := errors.Join(err, a.err); err != nil {
			return err
		}
		r.addIngest(s)
		r.addQueries("warm", a.results)
		if s.Invalid {
			return errors.New("the generator could not keep up, so this says nothing about the server")
		}
	}
	return nil
}
