// Command bench loads benchmark data and checks the server's answers against it.
package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/aryeko/meltedfunnel/internal/bench"
)

const usage = `usage:
  bench load -events <count> [-seed <n>] [-replace]   fill the events table
  bench verify                                        check the server's answers

Both use DATASET_FILE, which holds the queries and their expected answers. load
needs DATABASE_URL and verify needs SERVER_URL. Restart the server after the first
load, because it reads the projects when it starts.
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
	return fmt.Errorf("unknown command %q", args[0])
}

func load(ctx context.Context, file string, args []string) error {
	flags := flag.NewFlagSet("load", flag.ExitOnError)
	events := flags.Int("events", 0, "number of events")
	seed := flags.Uint64("seed", 1, "the same seed and count give the same events")
	replace := flags.Bool("replace", false, "delete ALL existing events first")
	flags.Parse(args)

	d, err := bench.Load(ctx, os.Getenv("DATABASE_URL"), *seed, *events, *replace, func(n int) {
		fmt.Printf("%d of %d events\n", n, *events)
	})
	if errors.Is(err, bench.ErrNotEmpty) {
		return fmt.Errorf("%w; to delete every event in it, add -replace", err)
	}
	if err != nil {
		return err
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
	return nil
}

func verify(ctx context.Context, file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var d bench.Dataset
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	if err := bench.Verify(ctx, os.Getenv("SERVER_URL"), d.Checks); err != nil {
		return err
	}
	fmt.Printf("all %d answers are correct for %d events, seed %d\n", len(d.Checks), d.Events, d.Seed)
	return nil
}
