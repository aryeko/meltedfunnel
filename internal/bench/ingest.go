package bench

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// The failure rule, fixed before the first run.
const (
	maxIngestP99     = 250 * time.Millisecond
	maxNotOK         = 0.001
	minThroughput    = 0.99
	maxGeneratorLag  = 25 * time.Millisecond
	requestTimeout   = 10 * time.Second
	preparedRequests = 1024
)

// IngestStage is the result of sending at one rate for a while.
type IngestStage struct {
	Name            string    `json:"name"`
	Started         time.Time `json:"started"`
	Seconds         float64   `json:"seconds"`
	TargetRate      int       `json:"target_events_per_second"`
	EventsPerSecond float64   `json:"ok_events_per_second"` // committed before the stage ended
	Events          int       `json:"events"`
	OK              int       `json:"ok"`
	// Unsent events were still waiting for a free connection when the stage ended.
	// Their latency counts as the time they had waited by then.
	Unsent  int     `json:"unsent"`
	Latency Latency `json:"latency"`
	// Repeated events were sent a second time. The other two count each event once:
	// those the server acknowledged at least once, and those that were sent.
	Repeated     int `json:"repeated,omitzero"`
	Acknowledged int `json:"acknowledged"`
	Sent         int `json:"sent"`

	GeneratorLag  Latency `json:"generator_lag"` // how late requests were handed over
	GeneratorCPUs float64 `json:"generator_cpus"`
	// Failed holds the parts of the failure rule that were broken.
	Failed []string `json:"failed"`
	// Invalid is set when the generator, not the server, was too slow.
	Invalid bool `json:"invalid"`
}

type request struct {
	body  []byte
	token string
}

type sample struct {
	at, latency, lag time.Duration // at is the scheduled time, from the stage's start
	ok               int
	unsent           bool
	status           int
}

// source makes capture requests out of generated events. Their timestamps are the
// current time, after the dataset's range, so the expected answers stay correct. Their
// uuids carry that time too, as from a real client, so they go at the end of an index.
type source struct {
	seed   uint64
	events int
	g      *Generator
}

func (s *source) next(batch int) request {
	at := time.Now().UTC()
	now := at.Format(`"2006-01-02T15:04:05.000Z"`)
	b := append(make([]byte, 0, 64+batch*400), `{"created_at":`+now+`,"batch":[`...)
	project := 0
	for i := range batch {
		var e *Event
		for e == nil {
			if s.g != nil {
				e = s.g.Next()
			}
			if e == nil { // first call, or this generator is used up
				s.seed++
				s.g = NewGenerator(s.seed, s.events)
			}
		}
		if i == 0 {
			project = e.Project
		} else {
			b = append(b, ',')
		}
		b = append(b, `{"event":"`+eventNames[e.Name]+`","uuid":"`+s.g.uuid(at).String()+`","distinct_id":"`+
			e.DistinctID()+`","timestamp":`+now+`,"properties":`...)
		b = append(append(b, e.Properties...), '}')
	}
	return request{append(b, `]}`...), projectToken(project)}
}

func newIngestClient(connections int) *http.Client {
	return &http.Client{Timeout: requestTimeout, Transport: &http.Transport{
		MaxIdleConns: connections, MaxIdleConnsPerHost: connections, MaxConnsPerHost: connections}}
}

// ingest sends events at a fixed rate, whether or not the server keeps up. Latency
// counts from when a request should have been sent, so time spent queueing shows.
func (r *Runner) ingest(ctx context.Context, name string, rate, batch int, length time.Duration) (IngestStage, error) {
	n := int(length.Seconds() * float64(rate) / float64(batch))
	if n < minSamplesForP99 {
		return IngestStage{}, fmt.Errorf("a stage of %v at %d events a second is only %d requests, and a p99 needs %d",
			length, rate, n, minSamplesForP99)
	}
	interval := length / time.Duration(n)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	prepared := make(chan request, preparedRequests)
	go func() {
		defer close(prepared)
		recent := make([]request, max(r.RepeatEvery, 1))
		for i := range n {
			q := recent[original(i, r.RepeatEvery)%len(recent)]
			if original(i, r.RepeatEvery) == i {
				q = r.source.next(batch)
			}
			recent[i%len(recent)] = q
			select {
			case prepared <- q:
			case <-ctx.Done():
				return
			}
		}
	}()
	for len(prepared) < min(n, preparedRequests) {
		if err := ctx.Err(); err != nil {
			return IngestStage{}, err
		}
		time.Sleep(time.Millisecond)
	}

	type job struct {
		request
		index int
	}
	samples := make([]sample, n)
	due := make(chan job, n) // holds every request, so the schedule never waits
	cpu := cpuTime()
	end := r.telemetry.begin(r.id, name, rate)
	defer end()
	start := time.Now()

	var workers sync.WaitGroup
	for range r.Connections {
		workers.Go(func() {
			for j := range due {
				s := &samples[j.index]
				if waited := time.Since(start); waited > length {
					s.unsent, s.latency = true, length-s.at
					continue
				}
				s.ok, s.status = r.send(ctx, j.request)
				s.latency = time.Since(start) - s.at
				r.telemetry.latency.WithLabelValues("capture").Observe(s.latency.Seconds())
				r.telemetry.events.WithLabelValues("ok").Add(float64(s.ok))
				r.telemetry.events.WithLabelValues("not_ok").Add(float64(batch - s.ok))
			}
		})
	}
	i := 0
	for q := range prepared {
		at := time.Duration(i) * interval
		// Sleeping can end over a millisecond late, so the last part is a busy wait.
		time.Sleep(at - time.Since(start) - 2*time.Millisecond)
		for time.Since(start) < at {
			runtime.Gosched()
		}
		samples[i].at, samples[i].lag = at, time.Since(start)-at
		due <- job{q, i}
		i++
	}
	close(due)
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return IngestStage{}, err
	}

	stage := judge(samples, batch, r.RepeatEvery, length)
	stage.Name, stage.Started, stage.TargetRate = name, start.UTC(), rate
	stage.GeneratorCPUs = (cpuTime() - cpu).Seconds() / time.Since(start).Seconds()
	return stage, r.saveSamples(name, samples)
}

// original returns which request the i-th one is a copy of, or i if it is new. Every
// repeatEvery-th request copies a recent one, as a client does that got no answer.
func original(i, repeatEvery int) int {
	if repeatEvery < 2 || i < repeatEvery || i%repeatEvery != 0 {
		return i
	}
	return i - 1 - i/repeatEvery%(repeatEvery-1)
}

// judge applies the failure rule.
func judge(samples []sample, batch, repeatEvery int, length time.Duration) IngestStage {
	s := IngestStage{Seconds: length.Seconds(), Events: len(samples) * batch, Failed: []string{}}
	latencies := make([]time.Duration, len(samples))
	lags := make([]time.Duration, len(samples))
	inTime := 0
	// For each new request, the most events that were ok. This can be too low when a
	// request and its copy each succeed only partly, never too high.
	acknowledged := make([]int, len(samples))
	sent := make([]bool, len(samples))
	for i, x := range samples {
		first := original(i, repeatEvery)
		if first != i && !x.unsent {
			s.Repeated += batch
		}
		if !x.unsent && !sent[first] {
			sent[first] = true
			s.Sent += batch
		}
		s.Acknowledged += max(0, x.ok-acknowledged[first])
		acknowledged[first] = max(x.ok, acknowledged[first])
		latencies[i], lags[i] = x.latency, x.lag
		s.OK += x.ok
		if x.unsent {
			s.Unsent += batch
		}
		if x.at+x.latency <= length {
			inTime += x.ok
		}
	}
	s.Latency, s.GeneratorLag = summarize(latencies), summarize(lags)
	s.EventsPerSecond = float64(inTime) / length.Seconds()

	if s.Latency.P99 != nil && *s.Latency.P99 > ms(maxIngestP99) {
		s.Failed = append(s.Failed, "p99")
	}
	if float64(s.Events-s.OK) > maxNotOK*float64(s.Events) {
		s.Failed = append(s.Failed, "not ok")
	}
	if float64(inTime) < minThroughput*float64(s.Events) {
		s.Failed = append(s.Failed, "throughput")
	}
	s.Invalid = s.GeneratorLag.P99 != nil && *s.GeneratorLag.P99 > ms(maxGeneratorLag)
	return s
}

// send returns how many events the server committed, and the HTTP status or 0.
func (r *Runner) send(ctx context.Context, q request) (ok, status int) {
	post, err := http.NewRequestWithContext(ctx, "POST", r.ServerURL+"/i/v1/analytics/events", bytes.NewReader(q.body))
	if err != nil {
		return 0, 0
	}
	post.Header.Set("Authorization", "Bearer "+q.token)
	post.Header.Set("Content-Type", "application/json")
	response, err := r.client.Do(post)
	if err != nil {
		return 0, 0
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		return 0, response.StatusCode
	}
	var answer struct {
		Results map[string]struct {
			Result string `json:"result"`
		} `json:"results"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return 0, response.StatusCode
	}
	for _, e := range answer.Results {
		if e.Result == "ok" {
			ok++
		}
	}
	return ok, response.StatusCode
}

func (r *Runner) saveSamples(stage string, samples []sample) error {
	f, err := os.Create(filepath.Join(r.dir, "requests-"+stage+".csv.gz"))
	if err != nil {
		return err
	}
	defer f.Close()
	w := gzip.NewWriter(f)
	b := []byte("scheduled_us,latency_us,generator_lag_us,status,ok_events,unsent\n")
	for _, s := range samples {
		for _, n := range []int64{s.at.Microseconds(), s.latency.Microseconds(), s.lag.Microseconds(), int64(s.status), int64(s.ok)} {
			b = append(strconv.AppendInt(b, n, 10), ',')
		}
		b = append(strconv.AppendBool(b, s.unsent), '\n')
	}
	if _, err := w.Write(b); err != nil {
		return err
	}
	return w.Close()
}

func cpuTime() time.Duration {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}
