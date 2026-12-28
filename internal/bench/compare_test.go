package bench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompareSteps(t *testing.T) {
	dir := t.TempDir()
	write := func(step, run, report string) {
		t.Helper()
		folder := filepath.Join(dir, step, run)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "report.json"), []byte(report), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compare := func() string {
		t.Helper()
		var out strings.Builder
		if err := CompareSteps(&out, dir); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	if err := CompareSteps(&strings.Builder{}, dir); err == nil {
		t.Error("no error without results")
	}

	write("step-0", "1-queries-warm", `{"kind": "queries-warm", "host": "a", "dataset_events": 10,
		"queries": [{"name": "trend", "latency": {"p50_ms": 1234}}, {"name": "timeline", "latency": {"p50_ms": 0.52}}]}`)
	write("step-0", "2-mixed", `{"kind": "mixed", "host": "a", "dataset_events": 10, "ingest": [
		{"target_events_per_second": 3200, "ok_events_per_second": 3200, "latency": {"p99_ms": 1}},
		{"target_events_per_second": 3200, "ok_events_per_second": 1141.6, "latency": {"p99_ms": 9623}}]}`)
	write("step-0", "3-ingest-batch1", `{"kind": "ingest-batch1", "host": "a", "dataset_events": 10, "held_events_per_second": 12800}`)
	out := compare()
	for _, want := range []string{"step-0", "1.2 s", "0.5 ms", "1142 of 3200/s", "9.6 s", "12800/s"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing in:\n%s", want, out)
		}
	}

	const warning = "do not compare them"
	if strings.Contains(out, warning) {
		t.Errorf("warned about a single machine:\n%s", out)
	}
	write("step-1", "1-mixed", `{"kind": "mixed", "host": "b", "dataset_events": 10}`)
	if out := compare(); !strings.Contains(out, warning) {
		t.Errorf("no warning about two machines:\n%s", out)
	}
}
