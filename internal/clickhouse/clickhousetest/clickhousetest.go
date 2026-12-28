// Package clickhousetest gives tests their own ClickHouse databases.
package clickhousetest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	clickhousego "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
)

// NewDatabase creates an empty database, dropped when the test ends, and returns
// its URL. Without TEST_CLICKHOUSE_URL the test is skipped, or fails in CI. If that has several
// addresses, the database is created on each server.
func NewDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_CLICKHOUSE_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_CLICKHOUSE_URL is not set, so this would test nothing")
		}
		t.Skip("TEST_CLICKHOUSE_URL is not set; run make test")
	}
	name := "test_" + strings.ReplaceAll(uuid.New().String(), "-", "")
	servers, err := clickhouse.Servers(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, server := range servers {
		admin := Connect(t, server)
		if err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := admin.Exec(ctx, "DROP DATABASE "+name+" SYNC"); err != nil {
				t.Errorf("drop test database: %v", err)
			}
		})
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = name
	return u.String()
}

// Connect opens a connection that is closed when the test ends.
func Connect(t *testing.T, url string) driver.Conn {
	t.Helper()
	options, err := clickhousego.ParseDSN(url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := clickhousego.Open(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}
