package bench

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/metrics"
)

// ingestSeedOffset makes a run send other events than the dataset holds, but the same
// ones every time.
const ingestSeedOffset = 1_000_000

// Runner runs one benchmark and saves what it measured.
type Runner struct {
	DatabaseURL   string
	ClickHouseURL string
	ServerURL     string
	PrometheusURL string // empty when monitoring is off
	MetricsAddr   string
	ResultsDir    string
	Dataset       *Dataset
	Commit        string
	Host          string // the machine under test
	Client        string // where the load comes from
	Connections   int    // most ingest requests open at once
	Server        string // settings of the server under test
	RepeatEvery   int    // every n-th ingest request copies a recent one, or 0 for none

	id        string
	dir       string
	source    source
	client    *http.Client
	telemetry *telemetry
	columns   *clickhouse.Store
	report    Report
}

// Report is what a run saves as report.json.
type Report struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended"`
	Commit     string    `json:"commit"`
	Host       string    `json:"host"`
	Client     string    `json:"client"`
	Server     string    `json:"server_settings"`
	Monitoring bool      `json:"monitoring"`

	Seed          uint64            `json:"seed"`
	DatasetEvents int               `json:"dataset_events"`
	Digest        string            `json:"digest"`
	Logins        bool              `json:"logins"`
	Postgres      string            `json:"postgres"`
	Settings      map[string]string `json:"postgres_settings"` // those not at their default
	Indexes       []Index           `json:"indexes"`           // on the events table in Postgres, when the run started

	ClickHouse *clickhouse.Info `json:"clickhouse"` // when the run ended

	// Network times requests that the server answers without the database, sent one
	// at a time before the run. It is the part of every latency that is not work.
	Network     Latency `json:"network"`
	Connections int     `json:"connections"`

	Batch  int           `json:"batch,omitzero"`
	Ingest []IngestStage `json:"ingest,omitzero"`
	// HeldRate is the last rate that passed the failure rule before one that did not.
	HeldRate int `json:"held_events_per_second,omitzero"`
	// LimitFound is false when the run stopped at its highest rate without failing.
	LimitFound bool `json:"limit_found,omitzero"`
	// Stored counts the new rows. It must be at least Acknowledged and at most Sent,
	// which count an event once even if it was sent twice. An event can be stored
	// without its answer arriving in time.
	RepeatEvery  int `json:"repeat_every,omitzero"`
	Acknowledged int `json:"acknowledged,omitzero"`
	Sent         int `json:"sent,omitzero"`
	Stored       int `json:"stored,omitzero"`
	// CatchUp is how long copying to ClickHouse took after the last event was sent.
	CatchUp float64       `json:"catch_up_seconds,omitzero"`
	Queries []QueryResult `json:"queries,omitzero"`
}

// Ramp doubles the ingest rate until a stage fails or the rate passes maxRate.
func (r *Runner) Ramp(ctx context.Context, start, maxRate, batch int, stage time.Duration) (*Report, error) {
	return r.run(ctx, fmt.Sprintf("ingest-batch%d", batch), true, func() error {
		r.report.Batch = batch
		for rate := start; rate <= maxRate; rate *= 2 {
			s, err := r.ingest(ctx, fmt.Sprintf("%d", rate), rate, batch, stage)
			if err != nil {
				return err
			}
			r.addIngest(s)
			if s.Invalid {
				return errors.New("the generator could not keep up, so this says nothing about the server")
			}
			if len(s.Failed) > 0 {
				r.report.LimitFound = true
				return nil
			}
			r.report.HeldRate = rate
		}
		return nil
	})
}

// Warm times each query on its own with its data cached where it fits. Each runs on the
// given number of clients at once.
func (r *Runner) Warm(ctx context.Context, names []string, clients int) (*Report, error) {
	return r.run(ctx, "queries-warm", false, func() error {
		for _, name := range names {
			end := r.telemetry.begin(r.id, name, 0)
			// One run first, not counted, to fill the cache.
			if _, err := r.queries(ctx, []string{name}, 1, 1, queryBudget); err != nil {
				return err
			}
			results, err := r.queries(ctx, []string{name}, clients, minSamplesForP99, queryBudget)
			end()
			if err != nil {
				return err
			}
			r.addQueries("warm", results)
		}
		return r.savePlans(ctx, names)
	})
}

// Cold times a query once. The caller must have emptied the caches.
func (r *Runner) Cold(ctx context.Context, name string) (*Report, error) {
	return r.run(ctx, "query-cold-"+name, false, func() error {
		defer r.telemetry.begin(r.id, name, 0)()
		results, err := r.queries(ctx, []string{name}, 1, 1, queryBudget)
		if err != nil {
			return err
		}
		results[0].Failed = len(results[0].Errors) > 0
		r.addQueries("cold", results)
		return nil
	})
}

// Mixed sends events at a fixed rate while more and more clients run queries. The
// first stage has none, to compare the others with.
func (r *Runner) Mixed(ctx context.Context, rate int, names []string, clients []int, stage time.Duration) (*Report, error) {
	return r.run(ctx, "mixed", true, func() error {
		r.report.Batch = 1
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
				results, err := r.queries(ctx, names, n, 0, stage)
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
	})
}

func (r *Runner) run(ctx context.Context, kind string, ingests bool, body func() error) (*Report, error) {
	if ingests && r.Dataset.ClickHouseOnly {
		return nil, errors.New("this dataset is in ClickHouse only; to send events, load one without -direct")
	}
	started := time.Now().UTC()
	r.id = started.Format("20060102-150405-") + kind
	r.dir = filepath.Join(r.ResultsDir, r.id)
	r.source = source{seed: r.Dataset.Seed + ingestSeedOffset, events: max(r.Dataset.Events, 100_000)}
	r.client = newIngestClient(r.Connections)
	r.telemetry = newTelemetry()
	r.report = Report{ID: r.id, Kind: kind, Started: started, Commit: r.Commit, Host: r.Host, Client: r.Client, Server: r.Server, RepeatEvery: r.RepeatEvery, Connections: r.Connections,
		Monitoring: r.PrometheusURL != "", Seed: r.Dataset.Seed, DatasetEvents: r.Dataset.Events, Digest: r.Dataset.Digest, Logins: r.Dataset.Logins}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return nil, err
	}
	if err := waitForServer(ctx, r.ServerURL); err != nil {
		return nil, fmt.Errorf("server not reachable: %w", err)
	}
	var err error
	if r.columns, err = clickhouse.Open(r.ClickHouseURL, 1, metrics.New()); err != nil {
		return nil, err
	}
	defer r.columns.Close()
	if r.report.Network, err = r.checkNetwork(ctx); err != nil {
		return nil, fmt.Errorf("network check: %w", err)
	}
	serving, stop := context.WithCancel(ctx)
	defer stop()
	r.telemetry.run.WithLabelValues(r.id).Set(1)
	r.telemetry.serve(serving, r.MetricsAddr)

	if err := r.describePostgres(ctx); err != nil {
		return nil, err
	}
	if r.PrometheusURL != "" {
		if err := r.telemetry.waitForScrape(ctx, 15*time.Second); err != nil {
			return nil, err
		}
	}
	// Counting reads the whole table into the cache, so query runs must not do it.
	before := 0
	if ingests {
		if before, err = r.countEvents(ctx); err != nil {
			return nil, err
		}
	}
	fmt.Printf("run %s\n  %-12s %s\n", r.id, "network", r.report.Network)
	runErr := body()
	r.report.Ended = time.Now().UTC()
	if ingests {
		// Part of the run, so that the saved series show it.
		catchUp, err := WaitUntilCopied(ctx, r.DatabaseURL)
		runErr = errors.Join(runErr, err)
		r.report.CatchUp = catchUp.Seconds()
		r.report.Ended = time.Now().UTC()
		fmt.Printf("  %-12s %.1f s\n", "catching up", r.report.CatchUp)
		if err == nil {
			runErr = errors.Join(runErr, CompareDatabases(ctx, r.DatabaseURL, r.ClickHouseURL))
		}
	}
	if r.report.ClickHouse, err = r.columns.Describe(ctx); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("describe ClickHouse: %w", err))
	}

	// Whatever happened, keep what was measured.
	if ingests {
		after, err := r.countEvents(ctx)
		if err != nil {
			return nil, errors.Join(runErr, err)
		}
		r.report.Stored = after - before
		if r.report.Stored < r.report.Acknowledged {
			runErr = errors.Join(runErr, fmt.Errorf("%d events were acknowledged but only %d stored", r.report.Acknowledged, r.report.Stored))
		}
		if r.report.Stored > r.report.Sent {
			runErr = errors.Join(runErr, fmt.Errorf("%d events were stored but only %d different ones sent", r.report.Stored, r.report.Sent))
		}
	}
	if r.PrometheusURL != "" {
		// Container metrics arrive every 5 seconds, so a short run's show up after it.
		time.Sleep(6 * time.Second)
		if err := saveSeries(ctx, r.PrometheusURL, filepath.Join(r.dir, "series.csv"), r.report.Started, r.report.Ended.Add(5*time.Second)); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("save series: %w", err))
		}
		fmt.Printf("dashboard http://localhost:3000/d/meltedfunnel-run?from=%d&to=%d\n",
			r.report.Started.Add(-5*time.Second).UnixMilli(), r.report.Ended.Add(5*time.Second).UnixMilli())
	}
	data, err := json.Marshal(r.report, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return nil, errors.Join(runErr, err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "report.json"), append(data, '\n'), 0o644); err != nil {
		return nil, errors.Join(runErr, err)
	}
	report := r.report // the runner reuses its own
	return &report, runErr
}

const networkSamples = 500

// checkNetwork asks for a page that does not exist, on one connection.
func (r *Runner) checkNetwork(ctx context.Context) (Latency, error) {
	samples := make([]time.Duration, networkSamples)
	for i := range samples {
		q, err := http.NewRequestWithContext(ctx, "GET", r.ServerURL+"/", nil)
		if err != nil {
			return Latency{}, err
		}
		start := time.Now()
		response, err := r.client.Do(q)
		if err != nil {
			return Latency{}, err
		}
		_, err = io.Copy(io.Discard, response.Body)
		samples[i] = time.Since(start)
		if err := errors.Join(err, response.Body.Close()); err != nil {
			return Latency{}, err
		}
	}
	return summarize(samples), nil
}

func (r *Runner) countEvents(ctx context.Context) (n int, err error) {
	conn, err := pgx.Connect(ctx, r.DatabaseURL)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	err = conn.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&n)
	return n, err
}

// describePostgres records the version, the settings that were changed and the
// indexes on the events table.
func (r *Runner) describePostgres(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, r.DatabaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := conn.QueryRow(ctx, "SELECT version()").Scan(&r.report.Postgres); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, `SELECT name, current_setting(name) FROM pg_settings
		WHERE source NOT IN ('default', 'client', 'override')`)
	if err != nil {
		return err
	}
	r.report.Settings = map[string]string{}
	var name, value string
	_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		r.report.Settings[name] = value
		return nil
	})
	if err != nil {
		return err
	}
	r.report.Indexes, err = readIndexes(ctx, conn)
	return err
}

func (r *Runner) addIngest(s IngestStage) {
	r.report.Ingest = append(r.report.Ingest, s)
	r.report.Acknowledged += s.Acknowledged
	r.report.Sent += s.Sent
	fmt.Printf("  %-12s target %d/s, ok %.0f/s, %s", s.Name, s.TargetRate, s.EventsPerSecond, s.Latency)
	if len(s.Failed) > 0 {
		fmt.Printf(", FAILED: %v", s.Failed)
	}
	fmt.Println()
}

func (r *Runner) addQueries(cache string, results []QueryResult) {
	for _, q := range results {
		q.Cache = cache
		if q.Errors == nil {
			q.Errors = []string{}
		}
		r.report.Queries = append(r.report.Queries, q)
		fmt.Printf("  %-12s %s, %d clients, %s", q.Name, q.Cache, q.Clients, q.Latency)
		if q.Failed {
			fmt.Printf(", FAILED %v", q.Errors)
		}
		fmt.Println()
	}
}

func (l Latency) String() string {
	p99 := "not enough samples"
	if l.P99 != nil {
		p99 = fmt.Sprintf("%.1f ms", *l.P99)
	}
	return fmt.Sprintf("p50 %.1f ms, p99 %s, max %.1f ms, %d samples", l.P50, p99, l.Max, l.Samples)
}
