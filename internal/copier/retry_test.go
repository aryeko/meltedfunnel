package copier

import (
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// The server keeps running while ClickHouse is down, and nobody restarts it afterwards.
func TestCopiesOnceClickHouseIsBack(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	u, err := url.Parse(clickhousetest.NewDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	server, _, _ := strings.Cut(u.Host, ",")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var up atomic.Bool
	refused := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if !up.Load() {
				conn.Close()
				select {
				case refused <- struct{}{}:
				default:
				}
				continue
			}
			go forward(conn, server)
		}
	}()
	u.Host = listener.Addr().String()
	if d.to, err = clickhouse.Open(u.String(), 3, metrics.New()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.to.Close)
	d.worker.To = d.to

	d.insert(t, events(10, september, time.Hour))
	defer d.start(t)()
	select {
	case <-refused:
	case <-time.After(time.Minute):
		t.Fatal("the worker did not try to reach ClickHouse")
	}
	d.insert(t, events(5, september, time.Hour)) // still stored while it is down
	up.Store(true)
	d.waitUntilCopied(t)
	d.expectSame(t, 15)
}

func forward(conn net.Conn, server string) {
	defer conn.Close()
	to, err := net.Dial("tcp", server)
	if err != nil {
		return
	}
	defer to.Close()
	go func() { io.Copy(to, conn); to.Close() }()
	io.Copy(conn, to)
}
