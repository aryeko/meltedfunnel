// Package metrics defines what the server reports to Prometheus.
package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Stages of a capture request, in the order they happen.
const (
	StageRead     = "read"     // reading the request body
	StageValidate = "validate" // parsing and checking the events
	StageQueue    = "queue"    // the first event of a batch waiting for a writer, once per batch
	StageAcquire  = "acquire"  // waiting for a database connection, once per batch
	StageInsert   = "insert"   // inserting the events, once per batch
	// Adding the events to weekly_users and to daily_counts, once per batch each. Both
	// include waiting for rows that another writer has locked.
	StageRollupUsers  = "rollup_users"
	StageRollupCounts = "rollup_counts"
	StageCommit       = "commit" // the commit of all of it, once per batch
)

// StageExecute is running a query and reading its rows. It follows StageAcquire.
const StageExecute = "execute"

// Queries the server can run.
const (
	QueryTrend       = "trend"
	QueryUniqueUsers = "unique_users"
	QueryBreakdown   = "breakdown"
	QueryTimeline    = "timeline"
)

// Metrics holds the server's collectors in their own registry.
type Metrics struct {
	registry *prometheus.Registry
	requests *prometheus.HistogramVec
	inFlight prometheus.Gauge
	stages   *prometheus.HistogramVec
	events   *prometheus.CounterVec
	batches  prometheus.Histogram
	repeats  prometheus.Counter
	queries  *prometheus.HistogramVec
}

// New creates and registers the collectors.
func New() *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		requests: histogram("mf_http_request_duration_seconds",
			"Time to answer a request.", "route", "code"),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "mf_http_requests_in_flight", Help: "Requests being answered now."}),
		stages: histogram("mf_capture_stage_duration_seconds",
			"Time spent in each stage of a capture request.", "stage"),
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mf_capture_events_total", Help: "Events received, by result."}, []string{"result"}),
		batches: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "mf_ingest_batch_events", Help: "Events in each batch.", NativeHistogramBucketFactor: 1.1}),
		repeats: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "mf_ingest_duplicates_total", Help: "Events skipped because they were already stored."}),
		queries: histogram("mf_query_stage_duration_seconds",
			"Time spent in each stage of a query.", "query", "stage"),
	}
	m.registry.MustRegister(m.requests, m.inFlight, m.stages, m.events, m.batches, m.repeats, m.queries,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// histogram uses native buckets, each at most 10% wider than the last, so a p99
// is not distorted by bucket limits picked in advance.
func histogram(name, help string, labels ...string) *prometheus.HistogramVec {
	return prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: name, Help: help, NativeHistogramBucketFactor: 1.1}, labels)
}

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// ObserveStage records the time since start.
func (m *Metrics) ObserveStage(stage string, start time.Time) {
	m.stages.WithLabelValues(stage).Observe(time.Since(start).Seconds())
}

// ObserveQuery records the time since start for one stage of a query.
func (m *Metrics) ObserveQuery(query, stage string, start time.Time) {
	m.queries.WithLabelValues(query, stage).Observe(time.Since(start).Seconds())
}

// CountEvent records the result of one event.
func (m *Metrics) CountEvent(result string) { m.events.WithLabelValues(result).Inc() }

// ObserveBatch records the size of one batch.
func (m *Metrics) ObserveBatch(events int) { m.batches.Observe(float64(events)) }

// CountDuplicates adds events that were already stored.
func (m *Metrics) CountDuplicates(events int) { m.repeats.Add(float64(events)) }

// WatchQueue reports how many events wait for a writer, read at every scrape.
func (m *Metrics) WatchQueue(length func() int) {
	m.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "mf_ingest_queue_events", Help: "Events waiting for a writer."},
		func() float64 { return float64(length()) }))
}

// WatchPool reports the connection pool, read at every scrape.
func (m *Metrics) WatchPool(stat func() (inUse, size int32)) {
	m.registry.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "mf_db_connections_in_use", Help: "Database connections in use."},
			func() float64 { n, _ := stat(); return float64(n) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "mf_db_connections_max", Help: "Size of the connection pool."},
			func() float64 { _, n := stat(); return float64(n) }))
}

// Instrument times every request to a route.
func (m *Metrics) Instrument(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.inFlight.Inc()
		defer m.inFlight.Dec()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		m.requests.WithLabelValues(route, strconv.Itoa(rec.status)).Observe(time.Since(start).Seconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap lets net/http reach the original writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
