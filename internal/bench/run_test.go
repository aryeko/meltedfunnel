package bench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/capture"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/copier"
	"github.com/aryeko/meltedfunnel/internal/ingest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
	"github.com/aryeko/meltedfunnel/internal/query"
)

func TestJudge(t *testing.T) {
	// A minute of 1,000 single events, all fast unless changed.
	stage := func(change func(i int, s *sample)) IngestStage {
		samples := make([]sample, 1000)
		for i := range samples {
			samples[i] = sample{at: time.Duration(i) * 60 * time.Millisecond, latency: 5 * time.Millisecond, ok: 1}
			change(i, &samples[i])
		}
		return judge(samples, 1, 0, time.Minute)
	}
	tests := []struct {
		name   string
		change func(i int, s *sample)
		failed []string
	}{
		{"fast", func(int, *sample) {}, nil},
		{"ten slow of 1000", func(i int, s *sample) {
			if i < 10 {
				s.latency = time.Second
			}
		}, nil},
		{"eleven slow of 1000", func(i int, s *sample) {
			if i < 11 {
				s.latency = 251 * time.Millisecond
			}
		}, []string{"p99"}},
		{"one of 1000 not ok", func(i int, s *sample) {
			if i == 0 {
				s.ok = 0
			}
		}, nil},
		{"two of 1000 not ok", func(i int, s *sample) {
			if i < 2 {
				s.ok = 0
			}
		}, []string{"not ok"}},
		{"finished after the end", func(i int, s *sample) {
			if i >= 989 {
				s.latency = time.Minute
			}
		}, []string{"p99", "throughput"}},
	}
	for _, tt := range tests {
		if got := stage(tt.change); !slices.Equal(got.Failed, tt.failed) {
			t.Errorf("%s: failed = %v, want %v", tt.name, got.Failed, tt.failed)
		}
	}
	if s := stage(func(_ int, s *sample) { s.lag = 30 * time.Millisecond }); !s.Invalid {
		t.Error("a slow generator was not noticed")
	}
}

// An event that was sent twice must count once, whichever answer arrived.
func TestCountsRepeatedEventsOnce(t *testing.T) {
	samples := make([]sample, 12)
	for i := range samples {
		samples[i].ok = 10
	}
	const every = 4
	// Request 4 copies request 2, and 8 copies 5.
	if a, b := original(4, every), original(8, every); a != 2 || b != 5 {
		t.Fatalf("requests 4 and 8 copy %d and %d, want 2 and 5", a, b)
	}
	samples[2].ok = 0 // no answer, but its copy was acknowledged
	samples[5].ok = 0 // neither was acknowledged
	samples[8].ok = 0
	samples[11].ok, samples[11].unsent = 0, true
	s := judge(samples, 10, every, time.Minute)
	if s.Repeated != 20 || s.Sent != 90 || s.Acknowledged != 80 || s.OK != 80 {
		t.Errorf("repeated %d, sent %d, acknowledged %d, ok %d; want 20, 90, 80, 80", s.Repeated, s.Sent, s.Acknowledged, s.OK)
	}
}

// A request and its copy can store different events when some of them fail.
func TestCountsPartlyRepeatedEventsOnce(t *testing.T) {
	const every = 4 // request 4 copies request 2
	for _, tt := range []struct {
		name          string
		request, copy []string
		want          int
	}{
		{"different events", []string{"a", "b"}, []string{"b", "c"}, 3},
		{"the same events", []string{"a", "b"}, []string{"b", "a"}, 2},
		{"then all", []string{"a", "b"}, []string{"a", "b", "c", "d"}, 4},
		{"all, then some", []string{"a", "b", "c", "d"}, []string{"b"}, 4},
	} {
		samples := make([]sample, 5)
		for i, uuids := range map[int][]string{2: tt.request, 4: tt.copy} {
			samples[i].ok = len(uuids)
			if len(uuids) < 4 {
				samples[i].partial = uuids
			}
		}
		if s := judge(samples, 4, every, time.Minute); s.Acknowledged != tt.want {
			t.Errorf("%s: %d acknowledged, want %d", tt.name, s.Acknowledged, tt.want)
		}
	}
}

func TestSummarize(t *testing.T) {
	var samples []time.Duration
	for i := 100; i > 0; i-- {
		samples = append(samples, time.Duration(i)*time.Millisecond)
	}
	if l := summarize(samples); l.P50 != 50 || l.P99 == nil || *l.P99 != 99 || l.Max != 100 {
		t.Errorf("summary = %v", l)
	}
	if l := summarize(samples[:99]); l.P99 != nil {
		t.Error("a p99 was given for 99 samples")
	}
}

// The server here answers one request at a time, each in 10 ms, so it can answer
// at most 100 a second.
func TestLatencyIncludesQueueing(t *testing.T) {
	turn := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn <- struct{}{}
		time.Sleep(10 * time.Millisecond)
		<-turn
		w.Write([]byte(`{"results":{"a":{"result":"ok"}}}`))
	}))
	defer server.Close()
	r := &Runner{ServerURL: server.URL, dir: t.TempDir(), client: newIngestClient(256), Connections: 256,
		telemetry: newTelemetry(), source: source{events: 100_000}}

	s, err := r.ingest(t.Context(), "slow", 20, 1, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Failed) != 0 || s.OK != 100 {
		t.Errorf("at 20 a second: failed %v, %d ok of %d", s.Failed, s.OK, s.Events)
	}
	s, err = r.ingest(t.Context(), "fast", 400, 1, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Failed, "p99") || !slices.Contains(s.Failed, "throughput") || s.EventsPerSecond > 101 {
		t.Errorf("at 400 a second: failed %v, %.0f ok a second", s.Failed, s.EventsPerSecond)
	}
	// About 1.5 seconds of work is left at the end, far more than one request takes.
	if s.Latency.Max < 1000 {
		t.Errorf("slowest request took %.0f ms, so queueing was not counted", s.Latency.Max)
	}
}

func TestWaitsForPrometheus(t *testing.T) {
	telemetry := newTelemetry()
	if err := telemetry.waitForScrape(t.Context(), 10*time.Millisecond); err == nil {
		t.Error("no error although nothing read the metrics")
	}
	telemetry.serve(t.Context(), "127.0.0.1:19467")
	go func() {
		for t.Context().Err() == nil {
			if response, err := http.Get("http://127.0.0.1:19467/metrics"); err == nil {
				response.Body.Close()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if err := telemetry.waitForScrape(t.Context(), 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &Runner{telemetry: newTelemetry(), source: source{events: 100_000}}
	if _, err := r.ingest(ctx, "cancelled", 1000, 1, time.Minute); err == nil {
		t.Error("a cancelled stage returned no error")
	}
}

func TestTooFewQuerySamplesFail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.Write([]byte(`{}`))
	}))
	defer server.Close()
	r := &Runner{ServerURL: server.URL, telemetry: newTelemetry(), Dataset: &Dataset{
		Checks: []Check{{Name: "timeline/busy", Want: []byte(`{}`)}}}}
	results, err := r.queries(t.Context(), []string{"timeline"}, 1, 100, 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if q := results[0]; !q.Failed || q.Latency.Samples == 0 || len(q.Errors) > 0 {
		t.Errorf("result = %+v, want a failure without errors", q)
	}
}

func TestRunsAgainstTheServer(t *testing.T) {
	ctx := t.Context()
	url, clickHouseURL := postgrestest.NewDatabase(t), clickhousetest.NewDatabase(t)
	dataset, err := Load(ctx, url, clickHouseURL, 1, 20_000, false, false, false, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	m := metrics.New()
	store, err := postgres.Open(ctx, url, 4, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	columns, err := clickhouse.Open(clickHouseURL, 6, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(columns.Close)
	copying := make(chan struct{})
	workerCtx, stop := context.WithCancel(ctx)
	go func() {
		defer close(copying)
		(&copier.Worker{From: store, To: columns, Metrics: m}).Run(workerCtx)
	}()
	defer func() { stop(); <-copying }()
	if _, err := WaitUntilCopied(ctx, url); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	keys, err := access.LoadKeys(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	captures := capture.NewHandler(keys, ingest.NewWriter(store, 2, 100, 0, m), m)
	queries := query.NewHandler(&access.Access{Keys: keys}, store, columns, 4, 0)
	mux.Handle("POST "+capture.Path, captures)
	mux.Handle("POST "+query.Path, queries)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	r := &Runner{DatabaseURL: url, ClickHouseURL: clickHouseURL, ServerURL: server.URL, MetricsAddr: "127.0.0.1:0", ResultsDir: t.TempDir(), Dataset: dataset, Connections: 32}

	ramp, err := r.Ramp(ctx, 200, 400, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// A busy machine can be too slow for the first rate, and then the run rightly ends there.
	want := 600
	if first := ramp.Ingest[0]; len(first.Failed) > 0 {
		t.Logf("the run ended after its first rate: %v", first.Failed)
		want = 200
	}
	if ramp.Acknowledged != want || ramp.Stored != want {
		t.Errorf("acknowledged %d and stored %d, want %d", ramp.Acknowledged, ramp.Stored, want)
	}
	// Another seed, because each run sends the same events and these are stored now.
	dataset.Seed++
	r.RepeatEvery = 5
	repeats, err := r.Ramp(ctx, 400, 400, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if s := repeats.Ingest[0]; s.Repeated != 78 || repeats.Stored != 400-78 {
		t.Errorf("%d events repeated and %d stored, want 78 and 322", s.Repeated, repeats.Stored)
	}
	r.RepeatEvery = 0
	dataset.Seed++
	mixed, err := r.Mixed(ctx, 100, QueryNames, []int{2}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := r.Warm(ctx, AllNames(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(warm.Indexes) != 2 || warm.Indexes[0].Name != "events_project_uuid" || warm.Indexes[0].Bytes == 0 {
		t.Errorf("report has indexes %+v, want events_project_uuid and events_stored_xid", warm.Indexes)
	}
	if c := warm.ClickHouse; int(c.Events) != 20_000+ramp.Stored+repeats.Stored+mixed.Stored || c.Bytes == 0 || len(c.Columns) != 7 {
		t.Errorf("report describes ClickHouse as %+v", c)
	}
	if ramp.Network.Samples != networkSamples {
		t.Errorf("network check has %d samples", ramp.Network.Samples)
	}
	if len(mixed.Ingest) != 2 || len(mixed.Queries) != 4 || len(warm.Queries) != len(AllNames()) {
		t.Errorf("stages: %d ingest, %d mixed queries, %d warm queries", len(mixed.Ingest), len(mixed.Queries), len(warm.Queries))
	}
	// Events sent during a run must not change the answers.
	for _, q := range slices.Concat(mixed.Queries, warm.Queries) {
		if len(q.Errors) > 0 || q.Latency.Samples == 0 {
			t.Errorf("%s: %d samples, errors %v", q.Name, q.Latency.Samples, q.Errors)
		}
	}
	plan, err := os.ReadFile(r.dir + "/plan-timeline.txt")
	if err != nil || !strings.Contains(string(plan), "Granules") || !strings.Contains(string(plan), "ms, read") {
		t.Errorf("plan = %q, %v", plan, err)
	}
	for _, rate := range []int{0, 100} {
		dataset.Seed++
		board, err := r.Board(ctx, []int{2}, rate, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		last := 0
		for _, q := range board.Queries {
			if len(q.Errors) > 0 || q.Latency.Samples != board.Queries[0].Latency.Samples {
				t.Errorf("%s: %d samples, errors %v", q.Name, q.Latency.Samples, q.Errors)
			}
			last += q.Last
		}
		if whole := board.Queries[0]; len(board.Queries) != 7 || whole.Name != BoardName || last != whole.Latency.Samples || last < 2 {
			t.Errorf("a board at %d events a second has results %+v", rate, board.Queries)
		}
	}
	mux = http.NewServeMux()
	mux.Handle("POST "+query.Path, query.NewHandler(&access.Access{Keys: keys}, store, columns, 4, 300*time.Millisecond))
	cached := httptest.NewServer(mux)
	t.Cleanup(cached.Close)
	r.ServerURL, r.CacheFor = cached.URL, 300*time.Millisecond
	r.telemetry = newTelemetry()
	results, err := r.boards(ctx, 2, 4, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if first, again := results[0], results[len(results)-1]; first.Failed || again.Failed || again.Name != "board_again" || again.Latency.Samples != 4 || again.Latency.P50 > first.Latency.P50 {
		t.Errorf("with a cache, the first opening took %+v and the second %+v", first, again)
	}
	if err := Verify(context.WithoutCancel(ctx), server.URL, dataset.Checks); err != nil {
		t.Error(err)
	}
}
