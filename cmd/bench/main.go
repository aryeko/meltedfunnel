// Command bench loads benchmark data, checks the server's answers and measures it.
package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aryeko/meltedfunnel/internal/bench"
)

const usage = `usage:
  bench load -events <count> [-seed <n>] [-replace]    fill the events table; stop the server first
  bench load -events <count> [-seed <n>] -keep         work out the answers for events that are already there
  bench load ... -logins                               also add logins, which give some people several IDs
  bench verify                                         wait until all is copied, check the answers
  bench ingest [-start <n>] [-max <n>] [-batch <n>]    double the event rate until it fails
  bench warm [-query <names>] [-clients <n>]           time each query, data cached
  bench cold -query <name>                             time one query once
  bench mixed -rate <n> [-clients 1,4,16] [-query ...] queries while events arrive
  bench board [-clients 1,4] [-rate <n>]               time a dashboard of six charts, with -rate while events arrive
  bench compare <folder>                               the steps that bench/lab.sh replayed, side by side

Use bench/run.sh for a real run: it also reloads the data and empties the caches.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "compare" {
		return bench.CompareSteps(os.Stdout, args[1])
	}
	file := os.Getenv("DATASET_FILE")
	if len(args) == 0 || file == "" {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("a command and DATASET_FILE are required")
	}
	switch args[0] {
	case "load":
		return load(ctx, file, args[1:])
	case "verify":
		return verify(ctx, file)
	}
	return measure(ctx, file, args[0], args[1:])
}

func measure(ctx context.Context, file, command string, args []string) error {
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	stage := flags.Duration("stage", time.Minute, "length of each stage")
	start := flags.Int("start", 100, "first rate, in events per second")
	maxRate := flags.Int("max", 409_600, "highest rate, in events per second")
	batch := flags.Int("batch", 1, "events in each request")
	connections := flags.Int("connections", 256, "most ingest requests open at once")
	repeatEvery := flags.Int("repeat-every", 0, "send every n-th request a second time instead of a new one")
	rate := flags.Int("rate", 0, "events per second for a mixed run, or for a board")
	clients := flags.String("clients", "", "query clients: one number for a warm run (1), or one for each stage of a mixed run (1,4,16) or a board (1,4)")
	query := flags.String("query", "", "queries, separated by commas: "+strings.Join(bench.AllNames(), ", "))
	cache := flags.Duration("cache", 0, "for a board: how long the server keeps answers")
	flags.Parse(args)

	if *repeatEvery < 0 || *repeatEvery == 1 {
		return errors.New("-repeat-every must be at least 2, or 0 for no repeats")
	}
	if *connections < 1 {
		return errors.New("-connections must be at least 1")
	}
	names := func(fallback []string) []string {
		if *query == "" {
			return fallback
		}
		return strings.Split(*query, ",")
	}
	d, err := readDataset(file)
	if err != nil {
		return err
	}
	r := &bench.Runner{
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		ClickHouseURL: os.Getenv("CLICKHOUSE_URL"),
		ServerURL:     os.Getenv("SERVER_URL"),
		PrometheusURL: os.Getenv("PROMETHEUS_URL"),
		MetricsAddr:   cmp.Or(os.Getenv("METRICS_ADDR"), ":9467"),
		ResultsDir:    filepath.Join(filepath.Dir(file), "results"),
		Dataset:       d,
		Commit:        os.Getenv("GIT_COMMIT"),
		Host:          os.Getenv("HOST_INFO"),
		Client:        os.Getenv("CLIENT_INFO"),
		Connections:   *connections,
		Server:        os.Getenv("SERVER_SETTINGS"),
		RepeatEvery:   *repeatEvery,
		CacheFor:      *cache,
	}
	var report *bench.Report
	switch command {
	case "ingest":
		if *start < 1 || *batch < 1 {
			return errors.New("-start and -batch must be at least 1")
		}
		report, err = r.Ramp(ctx, *start, *maxRate, *batch, *stage)
	case "warm":
		n, err := strconv.Atoi(cmp.Or(*clients, "1"))
		if err != nil || n < 1 {
			return errors.New("-clients must be a number from 1")
		}
		report, err = r.Warm(ctx, names(bench.AloneNames), n)
		if err != nil {
			return err
		}
	case "cold":
		report, err = r.Cold(ctx, *query)
	case "mixed":
		counts, err := parseClients(cmp.Or(*clients, "1,4,16"))
		if err != nil {
			return err
		}
		if *rate < 1 {
			return errors.New("-rate is required: half of what the ingest run held")
		}
		report, err = r.Mixed(ctx, *rate, names(bench.QueryNames), counts, *stage)
		if err != nil {
			return err
		}
	case "board":
		counts, err := parseClients(cmp.Or(*clients, "1,4"))
		if err != nil {
			return err
		}
		if *rate < 0 {
			return errors.New("-rate must be at least 1, or 0 for no events")
		}
		report, err = r.Board(ctx, counts, *rate, *stage)
		if err != nil {
			return err
		}
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", command)
	}
	if report != nil && command == "ingest" {
		fmt.Printf("held %d events/s, limit found: %t\n", report.HeldRate, report.LimitFound)
	}
	return err
}

func parseClients(list string) ([]int, error) {
	var counts []int
	for c := range strings.SplitSeq(list, ",") {
		n, err := strconv.Atoi(c)
		if err != nil || n < 1 {
			return nil, errors.New("-clients must be numbers from 1, such as 1,4,16")
		}
		counts = append(counts, n)
	}
	return counts, nil
}

func readDataset(file string) (*bench.Dataset, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("%w; run bench load first", err)
	}
	var d bench.Dataset
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	return &d, nil
}

func load(ctx context.Context, file string, args []string) error {
	flags := flag.NewFlagSet("load", flag.ExitOnError)
	events := flags.Int("events", 0, "number of events")
	seed := flags.Uint64("seed", 1, "the same seed and count give the same events")
	replace := flags.Bool("replace", false, "delete ALL existing events first")
	keep := flags.Bool("keep", false, "the databases hold this dataset already: only work out its answers")
	logins := flags.Bool("logins", false, "add logins, if they are not there yet, so that three in ten IDs belong to another ID's person")
	direct := flags.Bool("direct", false, "store the events in ClickHouse only, for a dataset that is too large for Postgres")
	flags.Parse(args)

	progress := func(n int) { fmt.Printf("%d of %d events\n", n, *events) }
	var d *bench.Dataset
	var err error
	if *keep {
		d, err = bench.Loaded(ctx, os.Getenv("DATABASE_URL"), *seed, *events, *logins, progress)
	} else {
		d, err = bench.Load(ctx, os.Getenv("DATABASE_URL"), os.Getenv("CLICKHOUSE_URL"), *seed, *events, *logins, *replace, *direct, progress)
	}
	if errors.Is(err, bench.ErrNotEmpty) {
		return fmt.Errorf("%w; to delete every event in it, add -replace", err)
	}
	if err != nil {
		return err
	}
	d.ClickHouseOnly = *direct
	if *logins {
		added, err := bench.AddLogins(ctx, os.Getenv("DATABASE_URL"), *seed, *events)
		if err != nil {
			return err
		}
		fmt.Printf("added %d logins\n", added)
	}
	data, err := json.Marshal(d, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("loaded %d events, seed %d\ndigest %s\ntable %d bytes, %d per event\n",
		d.Events, d.Seed, d.Digest, d.TableBytes, d.TableBytes/int64(d.Events))
	for _, index := range d.Indexes {
		fmt.Printf("index %s %d bytes, %d per event\n", index.Name, index.Bytes, index.Bytes/int64(d.Events))
	}
	return nil
}

func verify(ctx context.Context, file string) error {
	d, err := readDataset(file)
	if err != nil {
		return err
	}
	if err := bench.WaitUntilConverted(ctx, os.Getenv("CLICKHOUSE_URL")); err != nil {
		return err
	}
	took, err := bench.WaitUntilCopied(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	fmt.Printf("waited %.1f s until all events were in ClickHouse\n", took.Seconds())
	if d.ClickHouseOnly {
		err = bench.CompareCounts(ctx, os.Getenv("DATABASE_URL"), os.Getenv("CLICKHOUSE_URL"), d.Events)
	} else {
		err = bench.CompareDatabases(ctx, os.Getenv("DATABASE_URL"), os.Getenv("CLICKHOUSE_URL"))
	}
	if err != nil {
		return err
	}
	if err := bench.Verify(ctx, os.Getenv("SERVER_URL"), d.Checks); err != nil {
		return err
	}
	fmt.Printf("all %d answers are correct for %d events, seed %d\n", len(d.Checks), d.Events, d.Seed)
	return nil
}
