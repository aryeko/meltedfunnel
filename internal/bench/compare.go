package bench

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
)

// CompareSteps prints one row for each step that bench/lab.sh replayed. The reports are in
// <dir>/<step>/<run>/report.json.
func CompareSteps(w io.Writer, dir string) error {
	steps, err := filepath.Glob(filepath.Join(dir, "step-*"))
	if err != nil {
		return err
	}
	slices.Sort(steps)
	table := tabwriter.NewWriter(w, 0, 0, 3, ' ', tabwriter.AlignRight)
	fmt.Fprintln(table, "\tevents per day\tweekly users\ttop countries\tone user\tbrowsers\tfunnel\tretention\tstored with 16 clients\tingest p99\trate held\t")
	hosts := map[string]bool{}
	sizes := map[int]bool{}
	for _, step := range steps {
		row, err := readStep(step)
		if err != nil {
			return err
		}
		if row.host == "" {
			continue
		}
		hosts[row.host] = true
		sizes[row.events] = true
		fmt.Fprintf(table, "%s\t", filepath.Base(step))
		for _, query := range []string{"trend", "unique_users", "breakdown", "timeline", "browsers", "funnel", "retention"} {
			fmt.Fprintf(table, "%s\t", orDash(row.queries[query]))
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t\n", orDash(row.stored), orDash(row.ingestP99), orDash(row.held))
	}
	if len(hosts) == 0 {
		return errors.New("no step has results yet; replay one with: make lab STEP=0")
	}
	if err := table.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "\nQueries: median, one at a time. A dash means that the step was not tested for it.")
	if len(hosts) > 1 || len(sizes) > 1 {
		fmt.Fprintln(w, "These steps ran on different machines or with different EVENTS, so do not compare them.")
	}
	return nil
}

type stepRow struct {
	host                    string
	events                  int
	queries                 map[string]string
	stored, ingestP99, held string
}

func readStep(dir string) (stepRow, error) {
	row := stepRow{queries: map[string]string{}}
	files, err := filepath.Glob(filepath.Join(dir, "*", "report.json"))
	if err != nil {
		return row, err
	}
	slices.Sort(files) // by start time, so that a later run replaces an earlier one
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return row, err
		}
		var r Report
		if err := json.Unmarshal(data, &r); err != nil {
			return row, fmt.Errorf("read %s: %w", file, err)
		}
		row.host, row.events = r.Host, r.DatasetEvents
		switch {
		case r.Kind == "queries-warm":
			for _, q := range r.Queries {
				row.queries[q.Name] = milliseconds(q.Latency.P50)
			}
		case r.Kind == "mixed" && len(r.Ingest) > 0:
			last := r.Ingest[len(r.Ingest)-1]
			row.stored = fmt.Sprintf("%.0f of %d/s", last.EventsPerSecond, last.TargetRate)
			if last.Latency.P99 != nil {
				row.ingestP99 = milliseconds(*last.Latency.P99)
			}
		case strings.HasPrefix(r.Kind, "ingest"):
			row.held = fmt.Sprintf("%d/s", r.HeldRate)
		}
	}
	return row, nil
}

func milliseconds(ms float64) string {
	switch {
	case ms >= 1000:
		return fmt.Sprintf("%.1f s", ms/1000)
	case ms >= 10:
		return fmt.Sprintf("%.0f ms", ms)
	}
	return fmt.Sprintf("%.1f ms", ms)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
