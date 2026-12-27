package bench

import (
	"context"
	"encoding/csv"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// telemetry shows a run on the dashboard while it happens. Published numbers come
// from the samples a run keeps, not from here.
type telemetry struct {
	registry *prometheus.Registry
	scraped  chan struct{} // holds a value once Prometheus has read the metrics
	run      *prometheus.GaugeVec
	target   prometheus.Gauge
	stage    *prometheus.GaugeVec
	events   *prometheus.CounterVec
	latency  *prometheus.HistogramVec
}

func newTelemetry() *telemetry {
	t := &telemetry{
		registry: prometheus.NewRegistry(),
		scraped:  make(chan struct{}, 1),
		run: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mf_bench_run", Help: "1 from the start of a run to its end."}, []string{"run"}),
		target: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "mf_bench_target_events_per_second", Help: "Rate the benchmark is trying to send."}),
		stage: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mf_bench_stage", Help: "1 while a stage runs."}, []string{"run", "stage"}),
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mf_bench_events_total", Help: "Events answered, by result."}, []string{"result"}),
		latency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "mf_bench_latency_seconds", NativeHistogramBucketFactor: 1.1,
			Help: "Latency seen by the benchmark. Capture counts from the scheduled time."}, []string{"request"}),
	}
	t.registry.MustRegister(t.run, t.target, t.stage, t.events, t.latency)
	return t
}

// serve makes the metrics available until ctx ends.
func (t *telemetry) serve(ctx context.Context, addr string) {
	metrics := promhttp.HandlerFor(t.registry, promhttp.HandlerOpts{})
	server := &http.Server{Addr: addr, ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			metrics.ServeHTTP(w, r)
			select {
			case t.scraped <- struct{}{}:
			default:
			}
		})}
	go func() {
		if err := server.ListenAndServe(); err != http.ErrServerClosed {
			fmt.Fprintln(os.Stderr, "bench metrics not served:", err)
		}
	}()
	context.AfterFunc(ctx, func() { server.Close() })
}

// waitForScrape returns once Prometheus has read the metrics. A cold query run can
// be over before the first time.
func (t *telemetry) waitForScrape(ctx context.Context, limit time.Duration) error {
	select {
	case <-t.scraped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(limit):
		return fmt.Errorf("Prometheus did not collect the benchmark's metrics within %s", limit)
	}
}

// begin marks a stage on the dashboard and returns a function that ends it.
func (t *telemetry) begin(run, stage string, rate int) (end func()) {
	t.target.Set(float64(rate))
	t.stage.WithLabelValues(run, stage).Set(1)
	return func() {
		t.target.Set(0)
		t.stage.DeleteLabelValues(run, stage)
	}
}

// savedSeries are kept as CSV beside the results, because Prometheus deletes old
// data.
var savedSeries = []struct{ name, query string }{
	{"target_events_per_second", `mf_bench_target_events_per_second`},
	{"events_per_second", `sum by (result) (rate(mf_capture_events_total[5s]))`},
	{"server_stage_p99_seconds", `histogram_quantile(0.99, sum by (stage) (rate(mf_capture_stage_duration_seconds[5s])))`},
	{"server_stage_mean_seconds", `histogram_avg(sum by (stage) (rate(mf_capture_stage_duration_seconds[5s])))`},
	{"query_p99_seconds", `histogram_quantile(0.99, sum by (query, stage) (rate(mf_query_stage_duration_seconds[5s])))`},
	{"events_per_batch", `histogram_sum(rate(mf_ingest_batch_events[5s])) / histogram_count(rate(mf_ingest_batch_events[5s]))`},
	{"queued_events", `mf_ingest_queue_events`},
	{"copied_events_per_second", `rate(mf_copy_events_total[5s])`},
	{"copy_lag_seconds", `mf_copy_lag_seconds`},
	{"copy_delay_p99_seconds", `histogram_quantile(0.99, rate(mf_copy_delay_seconds[5s]))`},
	{"clickhouse_parts", `ClickHouseMetrics_PartsActive`},
	{"clickhouse_merges", `ClickHouseMetrics_Merge`},
	{"duplicates_per_second", `rate(mf_ingest_duplicates_total[5s])`},
	{"db_connections_in_use", `mf_db_connections_in_use`},
	{"sessions_by_wait", `sum by (wait) (pg_sessions_active)`},
	{"commits_per_second", `rate(pg_commits_total[5s])`},
	{"wal_bytes_per_second", `rate(pg_wal_written_bytes_total[5s])`},
	{"cache_bytes_per_second", `rate(pg_relation_hit_bytes_total[5s])`},
	{"read_bytes_per_second", `rate(pg_relation_read_bytes_total[5s])`},
	{"events_table_bytes", `pg_events_size_bytes`},
	{"cpu_cores", `sum by (container_name) (rate(container_cpu_usage_nanoseconds_total{container_name=~"meltedfunnel-.*"}[20s])) / 1e9`},
	{"cpu_throttled_seconds_per_second", `sum by (container_name) (rate(container_cpu_throttling_data_throttled_time_nanoseconds_total{container_name=~"meltedfunnel-.*"}[20s])) / 1e9`},
	{"memory_bytes", `container_memory_usage_total_bytes{container_name=~"meltedfunnel-.*"}`},
	{"disk_bytes_per_second", `sum by (container_name, operation) (rate(container_blockio_io_service_bytes_recursive_total{container_name=~"meltedfunnel-.*"}[20s]))`},
}

// saveSeries writes the main series of a run to a CSV file.
func saveSeries(ctx context.Context, prometheusURL, file string, from, to time.Time) error {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write([]string{"series", "labels", "unix_seconds", "value"})
	// Prometheus returns at most 11,000 points for each series.
	step := max(1, int(to.Sub(from).Seconds())/10_000+1)
	for i, s := range savedSeries {
		form := url.Values{"query": {s.query}, "step": {strconv.Itoa(step)},
			"start": {strconv.FormatInt(from.Unix(), 10)}, "end": {strconv.FormatInt(to.Unix(), 10)}}
		n, err := writeSeries(ctx, w, prometheusURL, s.name, form)
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		if i == 0 && n == 0 {
			return errors.New("Prometheus did not collect the benchmark's own metrics")
		}
	}
	w.Flush()
	return w.Error()
}

func writeSeries(ctx context.Context, w *csv.Writer, prometheusURL, name string, form url.Values) (series int, err error) {
	r, err := http.NewRequestWithContext(ctx, "GET", prometheusURL+"/api/v1/query_range?"+form.Encode(), nil)
	if err != nil {
		return 0, err
	}
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	var body struct {
		Error string `json:"error"`
		Data  struct {
			Result []struct {
				Metric map[string]string   `json:"metric"`
				Values [][2]jsontext.Value `json:"values"` // time, "value"
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.UnmarshalRead(response.Body, &body); err != nil {
		return 0, err
	}
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("status %d: %s", response.StatusCode, body.Error)
	}
	for _, series := range body.Data.Result {
		var labels []string
		for k, v := range series.Metric {
			if k != "__name__" && k != "job" && k != "instance" {
				labels = append(labels, k+"="+v)
			}
		}
		slices.Sort(labels)
		for _, v := range series.Values {
			w.Write([]string{name, strings.Join(labels, " "), string(v[0]), strings.Trim(string(v[1]), `"`)})
		}
	}
	return len(body.Data.Result), nil
}
