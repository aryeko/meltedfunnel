package bench

import (
	"math"
	"slices"
	"time"
)

// minSamplesForP99 is the fewest samples a 99th percentile is reported for.
const minSamplesForP99 = 100

// Latency summarizes samples, in milliseconds. P99 is null for too few samples.
type Latency struct {
	Samples int      `json:"samples"`
	P50     float64  `json:"p50_ms"`
	P99     *float64 `json:"p99_ms"`
	Max     float64  `json:"max_ms"`
}

func summarize(samples []time.Duration) Latency {
	if len(samples) == 0 {
		return Latency{}
	}
	sorted := slices.Sorted(slices.Values(samples))
	l := Latency{Samples: len(sorted), P50: ms(percentile(sorted, 0.50)), Max: ms(sorted[len(sorted)-1])}
	if len(sorted) >= minSamplesForP99 {
		p99 := ms(percentile(sorted, 0.99))
		l.P99 = &p99
	}
	return l
}

// tooSlow says whether the p99, or the median without one, is over the limit. Fewer samples
// than asked for means the time ran out, so the answers were too slow.
func (l Latency) tooSlow(limit time.Duration, samples int) bool {
	slow := l.P50
	if l.P99 != nil {
		slow = *l.P99
	}
	return l.Samples < samples || slow > ms(limit)
}

// percentile returns the smallest sample that at least a share p of them do not
// exceed.
func percentile(sorted []time.Duration, p float64) time.Duration {
	return sorted[max(0, int(math.Ceil(p*float64(len(sorted))))-1)]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
