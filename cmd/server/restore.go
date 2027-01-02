package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/restore"
)

func backupFolder() (*backup.Folder, error) {
	path := os.Getenv("BACKUP_DIR")
	if path == "" {
		return nil, errors.New("BACKUP_DIR must be the folder with the backups")
	}
	return &backup.Folder{Path: path}, nil
}

func listBackups(out io.Writer) error {
	folder, err := backupFolder()
	if err != nil {
		return err
	}
	all, err := folder.List()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Fprintln(out, "There are no backups.")
	}
	for _, b := range all {
		made := "on request"
		if b.Nightly {
			made = "at night"
		}
		fmt.Fprintf(out, "%s  made %s, %d events\n", b.Name, made, b.Events)
	}
	return nil
}

// restoreBackup fills the databases that are empty from a backup.
func restoreBackup(ctx context.Context, out io.Writer, name string) error {
	folder, err := backupFolder()
	if err != nil {
		return err
	}
	if _, err := folder.Open(name); err != nil { // before anything is created
		return err
	}
	m := metrics.New()
	store, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"), 4, m)
	if err != nil {
		return err
	}
	defer store.Close()
	columns, err := clickhouse.Open(os.Getenv("CLICKHOUSE_URL"), 2, m)
	if err != nil {
		return err
	}
	defer columns.Close()
	// With a new volume, ClickHouse takes a few seconds to start.
	for deadline := time.Now().Add(time.Minute); ; {
		if _, err = columns.Empty(ctx); err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("ask ClickHouse: %w", err)
		}
		time.Sleep(time.Second)
	}
	return (&restore.Restore{Folder: folder, Postgres: store, ClickHouse: columns, Out: out}).Run(ctx, name)
}
