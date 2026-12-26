// Command server runs the meltedfunnel HTTP API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/aryeko/meltedfunnel/internal/capture"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/query"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolSize, err := strconv.ParseInt(env("POOL_SIZE", "16"), 10, 32)
	if err != nil || poolSize < 1 {
		return fmt.Errorf("POOL_SIZE must be a whole number from 1")
	}
	m := metrics.New()
	store, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"), int32(poolSize), m)
	if err != nil {
		return err
	}
	defer store.Close()

	if token := os.Getenv("DEV_PROJECT_TOKEN"); token != "" {
		if os.Getenv("DEV_PROJECT_READ_KEY") == "" {
			return errors.New("DEV_PROJECT_TOKEN needs DEV_PROJECT_READ_KEY")
		}
		if err := store.EnsureProject(ctx, "Development", token, os.Getenv("DEV_PROJECT_READ_KEY")); err != nil {
			return fmt.Errorf("create development project: %w", err)
		}
	}
	captureHandler, err := capture.NewHandler(ctx, store, m)
	if err != nil {
		return fmt.Errorf("load projects: %w", err)
	}

	queryHandler, err := query.NewHandler(ctx, store)
	if err != nil {
		return fmt.Errorf("load projects: %w", err)
	}

	api := http.NewServeMux()
	api.Handle("POST "+capture.Path, m.Instrument("capture", captureHandler))
	api.Handle("POST "+query.Path, m.Instrument("query", queryHandler))

	// Metrics and profiles have their own port, so the API can be exposed alone.
	internal := http.NewServeMux()
	internal.Handle("GET /metrics", m.Handler())
	internal.HandleFunc("GET /debug/pprof/", pprof.Index)
	internal.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	internal.HandleFunc("GET /debug/pprof/trace", pprof.Trace)

	servers := []*http.Server{
		{Addr: env("LISTEN_ADDR", ":8000"), Handler: api, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second},
		{Addr: env("METRICS_ADDR", ":9464"), Handler: internal, ReadHeaderTimeout: 5 * time.Second},
	}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		go func() { failed <- s.ListenAndServe() }()
		slog.Info("listening", "addr", s.Addr)
	}

	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		err = errors.Join(err, s.Shutdown(shutdown))
	}
	return err
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
