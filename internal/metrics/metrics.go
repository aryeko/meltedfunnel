// Package metrics defines what the server reports to Prometheus.
package metrics

import (
	"net/http"
	"strconv"
	"sync/atomic"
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
	QueryFunnel      = "funnel"
	QueryRetention   = "retention"

	QueryEventNames    = "event_names"
	QueryPropertyNames = "property_names"
	QueryPerson        = "person"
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

	copied      prometheus.Counter
	copyBatches prometheus.Histogram
	copyDelay   prometheus.Histogram
	logins      *prometheus.CounterVec
	copies      *prometheus.GaugeVec
	// oldestUncopied is when the oldest event that waits to be copied was received, in
	// microseconds since 1970, or 0 if none waits.
	oldestUncopied atomic.Int64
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
		copied: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "mf_copy_events_total", Help: "Events copied to ClickHouse."}),
		copyBatches: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "mf_copy_batch_duration_seconds", Help: "Time to copy a batch to ClickHouse.", NativeHistogramBucketFactor: 1.1}),
		copyDelay: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "mf_copy_delay_seconds", NativeHistogramBucketFactor: 1.1,
			Help: "From receiving an event to having it in ClickHouse, where queries see it."}),
		logins: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mf_logins_total", Help: "Logins that name a second ID, by what they did."}, []string{"result"}),
		copies: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mf_clickhouse_ready", Help: "1 if a ClickHouse server is up and has all events. Only with more than one."}, []string{"server"}),
	}
	// Read at every scrape, so it also rises while copying is stuck.
	m.registry.MustRegister(m.copied, m.copyBatches, m.copyDelay, m.logins, m.copies, prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "mf_copy_lag_seconds", Help: "Age of the oldest event that is not in ClickHouse yet."},
		func() float64 {
			oldest := m.oldestUncopied.Load()
			if oldest == 0 {
				return 0
			}
			return time.Since(time.UnixMicro(oldest)).Seconds()
		}))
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

// SetOldestUncopied records when the oldest event that waits to be copied was received, or
// the zero time if none waits.
func (m *Metrics) SetOldestUncopied(received time.Time) {
	if received.IsZero() {
		m.oldestUncopied.Store(0)
		return
	}
	m.oldestUncopied.Store(received.UnixMicro())
}

// ObserveCopy records a batch that was copied, and when its new events were received.
func (m *Metrics) ObserveCopy(start, visible time.Time, events int, received []time.Time) {
	m.copied.Add(float64(events))
	m.copyBatches.Observe(time.Since(start).Seconds())
	for _, t := range received {
		m.copyDelay.Observe(visible.Sub(t).Seconds())
	}
}

// CountLogins adds logins that had one result.
func (m *Metrics) CountLogins(result string, n int) { m.logins.WithLabelValues(result).Add(float64(n)) }

// SetCopy records whether a ClickHouse server is up and has all events.
func (m *Metrics) SetCopy(server string, ready bool) {
	value := 0.0
	if ready {
		value = 1
	}
	m.copies.WithLabelValues(server).Set(value)
}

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
