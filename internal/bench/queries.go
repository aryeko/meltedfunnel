package bench

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	maxQueryP99 = time.Second
	// A query that cannot give 100 answers in this time is over a second each, so
	// it has failed without a p99.
	queryBudget = 2 * time.Minute
)

// QueryNames are the four queries that a mixed run sends, in order. They are the same in
// every step, so that steps can be compared.
var QueryNames = []string{"trend", "unique_users", "breakdown", "timeline"}

// browserQuery is a breakdown by a property that no step counted in advance.
const browserQuery = "browsers"

// AloneNames are the queries that a warm run times by default, each alone.
var AloneNames = slices.Concat(QueryNames, []string{browserQuery, "funnel", "retention"})

// targets holds the check that a run uses for each query.
var targets = map[string]string{
	"trend":           "trend/90d/" + eventNames[0],
	"unique_users":    "unique_users/90d",
	"breakdown":       "breakdown/90d/" + eventNames[0],
	browserQuery:      "browsers/90d/" + eventNames[0],
	"timeline":        "timeline/busy",
	"person_timeline": "person_timeline/busy",
	"funnel":          "funnel/90d",
	"funnel_twice":    "funnel_twice/90d",
	"funnel_again":    "funnel_again/90d",
	"funnel_5":        "funnel_5/90d",
	"funnel_10":       "funnel_10/90d",
	"retention":       "retention/90d",
	// The same with a filter: the browser is Chrome.
	"trend_chrome":        "trend_chrome/90d/" + eventNames[0],
	"unique_users_chrome": "unique_users_chrome/90d",
	"breakdown_chrome":    "breakdown_chrome/90d/" + eventNames[0],
	"browsers_chrome":     "browsers_chrome/90d/" + eventNames[0],
	"funnel_chrome":       "funnel_chrome/90d",
	"retention_chrome":    "retention_chrome/90d",
}

// AllNames returns the names of all queries.
func AllNames() []string { return slices.Sorted(maps.Keys(targets)) }

// QueryResult is one query's latency.
type QueryResult struct {
	Name    string   `json:"name"`
	Cache   string   `json:"cache"` // cold or warm
	Clients int      `json:"clients"`
	Latency Latency  `json:"latency"`
	Errors  []string `json:"errors"` // failures and wrong answers, at most 10
	// ErrorCount is how many there were, and FirstError and LastError when the first and
	// last one ended, in seconds after the stage began.
	ErrorCount int     `json:"error_count,omitzero"`
	FirstError float64 `json:"first_error_seconds,omitzero"`
	LastError  float64 `json:"last_error_seconds,omitzero"`
	// Failed says the query broke the failure rule. It applies to a warm cache.
	Failed bool `json:"failed"`
}

// target returns the check a run uses for a query: the busiest project over the
// whole range, which returns or counts the most rows.
func (r *Runner) target(name string) (Check, error) {
	want := targets[name]
	i := slices.IndexFunc(r.Dataset.Checks, func(c Check) bool { return want != "" && c.Name == want })
	if i < 0 {
		return Check{}, fmt.Errorf("no query named %q", name)
	}
	return r.Dataset.Checks[i], nil // the first project is the busiest
}

// queries runs one query again and again on some clients until it has enough
// samples, or until the time is up.
func (r *Runner) queries(ctx context.Context, names []string, clients, samples int, length time.Duration) ([]QueryResult, error) {
	checks := make([]Check, len(names))
	for i, name := range names {
		c, err := r.target(name)
		if err != nil {
			return nil, err
		}
		checks[i] = c
	}
	var mu sync.Mutex
	latencies := make([][]time.Duration, len(names))
	results := make([]QueryResult, len(names))
	started := time.Now()
	deadline := started.Add(length)
	var wg sync.WaitGroup
	for client := range clients {
		wg.Go(func() {
			// Clients start on different queries, so they do not all run the same one.
			for turn := client; time.Now().Before(deadline) && ctx.Err() == nil; turn++ {
				i := turn % len(names)
				mu.Lock()
				enough := samples > 0 && len(latencies[i]) >= samples
				mu.Unlock()
				if enough {
					return
				}
				latency, err := checks[i].run(ctx, r.ServerURL)
				r.telemetry.latency.WithLabelValues(names[i]).Observe(latency.Seconds())
				mu.Lock()
				latencies[i] = append(latencies[i], latency)
				if err != nil {
					at := time.Since(started).Seconds()
					if results[i].ErrorCount == 0 {
						results[i].FirstError = at
					}
					results[i].LastError = at
					results[i].ErrorCount++
					if len(results[i].Errors) < 10 {
						results[i].Errors = append(results[i].Errors, err.Error())
					}
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for i, name := range names {
		l := summarize(latencies[i])
		results[i].Name, results[i].Clients, results[i].Latency = name, clients, l
		// Too few samples means the time ran out, so the answers were too slow.
		results[i].Failed = len(results[i].Errors) > 0 || l.Samples < samples ||
			l.P99 == nil && l.P50 > ms(maxQueryP99) || l.P99 != nil && *l.P99 > ms(maxQueryP99)
	}
	return results, ctx.Err()
}

// savePlans records what ClickHouse reads and needs for each query.
func (r *Runner) savePlans(ctx context.Context, names []string) error {
	project := r.Dataset.Checks[0].Project
	from, to := firstDay, firstDay.AddDate(0, 0, days)
	one := clickhouse.Timeline{ID: distinctID(0), After: from.Add(-time.Second), Before: to, Limit: timelineLimit + 1}
	person := one
	person.Person = true
	plans := map[string]clickhouse.Query{
		"timeline":        clickhouse.TimelineQuery(project, one),
		"person_timeline": clickhouse.TimelineQuery(project, person),
	}
	for suffix, filters := range map[string][]clickhouse.Filter{"": nil, chromeSuffix: {{Property: "browser", Value: "Chrome"}}} {
		plans["trend"+suffix] = clickhouse.EventsPerDayQuery(project, eventNames[0], from, to, filters)
		plans["unique_users"+suffix] = clickhouse.UsersPerWeekQuery(project, from, to, filters)
		plans["breakdown"+suffix] = clickhouse.TopValuesQuery(project, eventNames[0], "country", from, to, filters, breakdownLimit+1)
		plans[browserQuery+suffix] = clickhouse.TopValuesQuery(project, eventNames[0], "browser", from, to, filters, breakdownLimit+1)
		plans["retention"+suffix] = clickhouse.RetentionQuery(project, "signed_up", postgres.WeekOf(from), to, filters)
		for _, f := range newFunnels([projectCount]int{}) {
			if name, whole := strings.CutSuffix(f.name, "/90d"); whole {
				var steps []string
				for _, step := range f.steps {
					steps = append(steps, eventNames[step])
				}
				plans[name+suffix] = clickhouse.FunnelQuery(project, steps, funnelWindow, from, to, filters)
			}
		}
	}
	for _, name := range names {
		q := plans[name]
		lines, err := r.columns.Explain(ctx, q.SQL, q.Args...)
		if err != nil {
			return fmt.Errorf("explain %s: %w", name, err)
		}
		file := filepath.Join(r.dir, "plan-"+name+".txt")
		if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}
