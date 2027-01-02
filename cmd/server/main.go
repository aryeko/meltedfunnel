// Command server runs the meltedfunnel HTTP API and serves the dashboard.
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

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/capture"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/copier"
	"github.com/aryeko/meltedfunnel/internal/demo"
	"github.com/aryeko/meltedfunnel/internal/ingest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/query"
	"github.com/aryeko/meltedfunnel/internal/workspace"
	"github.com/aryeko/meltedfunnel/sdk"
	"github.com/aryeko/meltedfunnel/web"
)

func main() {
	if len(os.Args) == 1 {
		if err := run(); err != nil {
			slog.Error("server stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := command(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const usage = `usage:
  server                 runs the server
  server backup          asks the running server for a backup
  server restore         lists the backups
  server restore <name>  fills empty databases from a backup, while no server runs`

func command(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch {
	case len(args) == 1 && args[0] == "backup":
		return askForBackup(ctx, env("METRICS_ADDR", ":9464"))
	case len(args) == 1 && args[0] == "restore":
		return listBackups(os.Stdout)
	case len(args) == 2 && args[0] == "restore":
		return restoreBackup(ctx, os.Stdout, args[1])
	}
	return errors.New(usage)
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolSize, err := positive("POOL_SIZE", "16")
	if err != nil {
		return err
	}
	writers, err := positive("WRITERS", "4")
	if err != nil {
		return err
	}
	maxBatch, err := positive("MAX_BATCH", "1000")
	if err != nil {
		return err
	}
	maxQueries, err := positive("MAX_QUERIES", "4")
	if err != nil {
		return err
	}
	wait, err := time.ParseDuration(env("BATCH_WAIT", "0s"))
	if err != nil || wait < 0 {
		return errors.New("BATCH_WAIT must be a duration such as 10ms, or 0s")
	}
	keepWeeks, err := strconv.Atoi(env("KEEP_WEEKS", "5"))
	if err != nil || keepWeeks < 0 {
		return errors.New("KEEP_WEEKS must be a whole number, or 0 to keep all events in Postgres")
	}
	keepMonths, err := strconv.Atoi(env("KEEP_MONTHS", "0"))
	if err != nil || keepMonths < 0 || keepMonths == 1 {
		return errors.New("KEEP_MONTHS must be 2 or more, or 0 to keep all events")
	}
	// The shortest two months in a row have 59 days, and three have 89.
	if keepMonths > 0 && (keepWeeks == 0 || keepWeeks*7 >= keepMonths*30) {
		return errors.New("KEEP_WEEKS must be shorter than KEEP_MONTHS, or Postgres would keep events that are too old")
	}
	queryMemory, err := strconv.ParseInt(env("QUERY_MEMORY_MB", "1500"), 10, 32)
	if err != nil || queryMemory < 0 {
		return errors.New("QUERY_MEMORY_MB must be a whole number, or 0 for no limit on each query")
	}
	keepAnswers, err := time.ParseDuration(env("QUERY_CACHE", "1m"))
	if err != nil || keepAnswers < 0 {
		return errors.New("QUERY_CACHE must be a duration such as 1m, or 0s to keep no answers")
	}
	keepBackups, err := strconv.Atoi(env("BACKUPS", "0"))
	if err != nil || keepBackups < 0 {
		return errors.New("BACKUPS must be how many nightly backups to keep, or 0 to make none")
	}
	var backups *backup.Folder
	if path := os.Getenv("BACKUP_DIR"); path != "" {
		backups = &backup.Folder{Path: path}
	} else if keepBackups > 0 {
		return errors.New("BACKUPS needs BACKUP_DIR, a folder that ClickHouse has as its disk backups")
	}
	if keepBackups == 0 {
		slog.Warn("no backups are made at night; BACKUPS=7 makes them and keeps the last seven")
	}
	m := metrics.New()
	store, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"), int32(poolSize), m)
	if err != nil {
		return err
	}
	defer store.Close()
	// Four connections more than queries: one to copy events, one to fill the table for weekly
	// users and retention, one to remove deleted rows from the files, one to spare.
	columns, err := clickhouse.Open(os.Getenv("CLICKHOUSE_URL"), maxQueries+4, m)
	if err != nil {
		return err
	}
	defer columns.Close()
	columns.QueryMemory = queryMemory << 20

	if token := os.Getenv("DEV_PROJECT_TOKEN"); token != "" {
		if os.Getenv("DEV_PROJECT_READ_KEY") == "" {
			return errors.New("DEV_PROJECT_TOKEN needs DEV_PROJECT_READ_KEY")
		}
		if err := store.EnsureProject(ctx, "Development", token, os.Getenv("DEV_PROJECT_READ_KEY")); err != nil {
			return fmt.Errorf("create development project: %w", err)
		}
	}
	if env("DEMO_DATA", "0") == "1" {
		if err := addDemo(ctx, store); err != nil {
			return err
		}
	}
	keys, err := access.LoadKeys(ctx, store)
	if err != nil {
		return fmt.Errorf("load keys: %w", err)
	}
	login, err := access.NewLogin(ctx, store, os.Getenv("ADMIN_PASSWORD"))
	if err != nil {
		return err
	}
	who := &access.Access{Keys: keys, Login: login}
	captureHandler := capture.NewHandler(keys, ingest.NewWriter(store, writers, maxBatch, wait, m), m)
	captureHandler.KeepMonths = keepMonths
	queryHandler := query.NewHandler(who, store, columns, maxQueries, keepAnswers)

	worker := &copier.Worker{From: store, To: columns, Metrics: m, KeepWeeks: keepWeeks, KeepMonths: keepMonths,
		Deleted: queryHandler.Forget, Backups: backups, KeepBackups: keepBackups}
	copying := make(chan struct{})
	go func() {
		defer close(copying)
		worker.Run(ctx)
	}()
	defer func() { stop(); <-copying }() // before the databases are closed

	private := http.NewServeMux()
	private.Handle("POST "+query.Path, m.Instrument("query", queryHandler))
	private.Handle("GET "+query.EventDefinitionsPath, m.Instrument("event_definitions", http.HandlerFunc(queryHandler.EventDefinitions)))
	private.Handle("GET "+query.PropertyDefinitionsPath, m.Instrument("property_definitions", http.HandlerFunc(queryHandler.PropertyDefinitions)))
	private.Handle("GET "+query.PersonsPath, m.Instrument("persons", http.HandlerFunc(queryHandler.Persons)))
	private.HandleFunc("POST /api/login", login.Start)
	private.HandleFunc("POST /api/logout", login.End)
	workspace.NewHandler(store, who).Register(private)

	public := http.NewServeMux()
	for _, path := range []string{capture.Path, capture.ShortPath} {
		public.Handle("POST "+path, m.Instrument("capture", captureHandler))
		public.HandleFunc("OPTIONS "+path, capture.Preflight)
	}
	// A page of another site must not use the admin's session.
	public.Handle("/api/", http.NewCrossOriginProtection().Handler(private))
	public.Handle("GET "+sdk.Path, sdk.Handler())
	public.Handle("/", web.Handler())
	public.HandleFunc("/i/", http.NotFound) // a wrong path for events must not look like a page

	// Metrics and profiles have their own port, so the API can be exposed alone.
	internal := http.NewServeMux()
	internal.Handle("GET /metrics", m.Handler())
	internal.Handle("POST "+backupPath, http.NewCrossOriginProtection().Handler(backUp(worker.BackUp)))
	internal.HandleFunc("GET /debug/pprof/", pprof.Index)
	internal.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	internal.HandleFunc("GET /debug/pprof/trace", pprof.Trace)

	servers := []*http.Server{
		{Addr: env("LISTEN_ADDR", ":8000"), Handler: public, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second},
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

// addDemo creates the demo project the first time.
func addDemo(ctx context.Context, store *postgres.Store) error {
	id, created, err := store.CreateDemo(ctx, "Demo", "mf_demo_read_key", demo.Board(), func() []*postgres.Event { return demo.Events(time.Now()) })
	if errors.Is(err, postgres.ErrUpgrading) {
		slog.Warn("no demo data yet: restart the server once all events are copied to ClickHouse")
		return nil
	}
	if err == nil {
		slog.Info("demo project", "id", id, "created", created)
	}
	return err
}

func positive(name, fallback string) (int, error) {
	n, err := strconv.ParseInt(env(name, fallback), 10, 32)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a whole number from 1", name)
	}
	return int(n), nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
