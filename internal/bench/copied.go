package bench

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/copier"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// maxCatchUp is how long the server may take to copy what it has stored.
const maxCatchUp = time.Hour

// WaitUntilCopied waits until every event is in ClickHouse, and returns how long that took.
func WaitUntilCopied(ctx context.Context, databaseURL string) (time.Duration, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	ctx, cancel := context.WithTimeout(ctx, maxCatchUp)
	defer cancel()
	start := time.Now()
	if err := postgres.WaitUntilCopied(ctx, conn); err != nil {
		return 0, fmt.Errorf("wait until all events are in ClickHouse: %w", err)
	}
	return time.Since(start), nil
}

// WaitUntilConverted waits until the server has moved all events of an older version to the
// tables for this one.
func WaitUntilConverted(ctx context.Context, clickHouseURL string) error {
	columns, err := clickhouse.Open(clickHouseURL, 1, metrics.New())
	if err != nil {
		return err
	}
	defer columns.Close()
	ctx, cancel := context.WithTimeout(ctx, maxCatchUp)
	defer cancel()
	for {
		old, err := columns.HasOldEvents(ctx)
		if err != nil {
			return err
		}
		if !old {
			if filled, err := columns.ActivityFilled(ctx); err != nil || filled {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait until old events are converted: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// CompareDatabases checks that both databases hold the same events, for each project and
// week. All events must have been copied, and none dropped from Postgres.
func CompareDatabases(ctx context.Context, databaseURL, clickHouseURL string) error {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	want, err := postgres.WeekCounts(ctx, conn)
	if err != nil {
		return err
	}
	columns, err := clickhouse.Open(clickHouseURL, 1, metrics.New())
	if err != nil {
		return err
	}
	defer columns.Close()
	got, err := columns.WeekCounts(ctx)
	if err != nil {
		return err
	}
	return copier.Compare(want, got)
}
