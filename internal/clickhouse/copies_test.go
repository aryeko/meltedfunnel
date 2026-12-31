package clickhouse_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// newCopies returns the URL of a new database on two servers, and a connection to each. The
// test is skipped if TEST_CLICKHOUSE_URL has only one address.
func newCopies(t *testing.T) (string, []driver.Conn) {
	t.Helper()
	base := clickhousetest.NewDatabase(t)
	servers := serversOf(t, base)
	if len(servers) != 2 {
		t.Skip("TEST_CLICKHOUSE_URL does not have two addresses; run make test-copies")
	}
	return base, []driver.Conn{clickhousetest.Connect(t, servers[0]), clickhousetest.Connect(t, servers[1])}
}

func serversOf(t *testing.T, url string) []string {
	t.Helper()
	servers, err := clickhouse.Servers(url)
	if err != nil {
		t.Fatal(err)
	}
	return servers
}

func openStore(t *testing.T, url string) *clickhouse.Store {
	t.Helper()
	store, err := clickhouse.Open(url, 4, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

var at = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

// batch gives n events, numbered from first.
func batch(first, n int) func(func(*postgres.Event) error) error {
	return func(add func(*postgres.Event) error) error {
		for i := first; i < first+n; i++ {
			e := &postgres.Event{ProjectID: 1, Name: "view", DistinctID: "ann", Timestamp: at, ReceivedAt: at, Properties: []byte("{}")}
			binary.BigEndian.PutUint64(e.UUID[8:], uint64(i))
			if err := add(e); err != nil {
				return err
			}
		}
		return nil
	}
}

func insert(t *testing.T, store *clickhouse.Store, token string, first, n int) {
	t.Helper()
	if _, err := store.Insert(t.Context(), token, batch(first, n)); err != nil {
		t.Fatal(err)
	}
}

func exec(t *testing.T, conn driver.Conn, sql string) {
	t.Helper()
	if err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func rows(t *testing.T, conn driver.Conn, table string) (n uint64) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), "SELECT count() FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// eventually waits until a server has n rows, which it may still be fetching.
func eventually(t *testing.T, conn driver.Conn, table string, n uint64) {
	t.Helper()
	for range 200 {
		if rows(t, conn, table) == n {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%d rows in %s, want %d", rows(t, conn, table), table, n)
}

func TestInsertsReachEveryCopy(t *testing.T) {
	url, servers := newCopies(t)
	store := openStore(t, url)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time, it is a repeated batch
		insert(t, store, "a:1", 0, 100)
		if err := store.InsertLinks(t.Context(), func(add func(people.Link, int64) error) error {
			return add(people.Link{ProjectID: 1, DistinctID: "anon", Person: "ann"}, 1)
		}); err != nil {
			t.Fatal(err)
		}
		for i, server := range servers { // without waiting
			if n := rows(t, server, "events_v2"); n != 100 {
				t.Errorf("server %d has %d events, want 100", i, n)
			}
			if n := rows(t, server, "person_links FINAL"); n != 1 {
				t.Errorf("server %d has %d links, want 1", i, n)
			}
		}
	}
}

// A database from before there were copies keeps its events, and the second server gets them.
func TestCopiesASingleServer(t *testing.T) {
	url, servers := newCopies(t)
	for name, second := range map[string]bool{"first server": false, "second server": true} {
		t.Run(name, func(t *testing.T) {
			for _, server := range servers {
				for _, table := range []string{"activity_view", "activity", "activity_filled", "events_v2", "person_links"} {
					exec(t, server, "DROP TABLE IF EXISTS "+table+" SYNC")
				}
			}
			old := 0
			if second {
				old = 1
			}
			single := openStore(t, serversOf(t, url)[old])
			if err := single.CreateTables(t.Context()); err != nil {
				t.Fatal(err)
			}
			insert(t, single, "a:1", 0, 100)
			if second { // it is from before there was a table activity
				exec(t, servers[old], "DROP TABLE activity_view SYNC")
				exec(t, servers[old], "DROP TABLE activity SYNC")
				exec(t, servers[old], "DROP TABLE activity_filled SYNC")
			}
			if second { // as if the upgrade was cut off at its worst moment
				exec(t, servers[old], "DETACH TABLE events_v2 SYNC")
			}
			store := openStore(t, url)
			for range 2 {
				if err := store.CreateTables(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			eventually(t, servers[1-old], "events_v2", 100)
			insert(t, store, "a:2", 100, 50)
			for _, server := range servers {
				eventually(t, server, "events_v2", 150)
			}
			if err := store.FillActivity(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, server := range servers { // all events are of one person in one week
				eventually(t, server, "activity FINAL", 1)
			}
		})
	}
}

// proxy passes connections on to a server until it is told to stop.
type proxy struct {
	listener net.Listener
	mu       sync.Mutex
	down     bool
	conns    []net.Conn
}

func newProxy(t *testing.T, to string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{listener: listener}
	t.Cleanup(func() { listener.Close(); p.set(true) })
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			p.mu.Lock()
			if err != nil || p.down {
				in.Close()
				if err == nil {
					out.Close()
				}
				p.mu.Unlock()
				continue
			}
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { io.Copy(out, in); out.Close() }()
			go func() { io.Copy(in, out); in.Close() }()
		}
	}()
	return p
}

func (p *proxy) set(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
	if down {
		for _, c := range p.conns {
			c.Close()
		}
		p.conns = nil
	}
}

// newProxies returns url with every server behind a proxy that can cut it off.
func newProxies(t *testing.T, base string) (string, []*proxy) {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	var proxies []*proxy
	var addrs []string
	for host := range strings.SplitSeq(u.Host, ",") {
		p := newProxy(t, host)
		proxies, addrs = append(proxies, p), append(addrs, p.listener.Addr().String())
	}
	u.Host = strings.Join(addrs, ",")
	return u.String(), proxies
}

func TestSurvivesLosingEitherServer(t *testing.T) {
	base, servers := newCopies(t)
	url, proxies := newProxies(t, base)
	store := openStore(t, url)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	insert(t, store, "a:0", 0, 10)
	want := uint64(10)
	count := func() {
		t.Helper()
		for range 8 { // more than there are servers, so it does not depend on which is asked
			if n, err := store.Count(t.Context()); err != nil || n != want {
				t.Fatalf("%d events, %v, want %d", n, err, want)
			}
		}
	}
	for i, p := range proxies {
		count()
		p.set(true)
		count()
		insert(t, store, "a:"+string(rune('1'+i)), int(want), 10)
		want += 10
		count()
		p.set(false)
		// The next one goes down only when this one is used again.
		eventually(t, servers[i], "events_v2", want)
		time.Sleep(2500 * time.Millisecond)
	}
	for _, p := range proxies {
		p.set(true)
	}
	if _, err := store.Count(t.Context()); err == nil {
		t.Error("counted events without any server")
	}
	if _, err := store.Insert(t.Context(), "a:9", batch(0, 1)); err == nil {
		t.Error("stored an event without any server")
	}
}

// While a server is down, the other deletes people and old months. It must not answer again before
// it has deleted them too.
func TestDeletesOnAServerThatWasDown(t *testing.T) {
	base, servers := newCopies(t)
	url, proxies := newProxies(t, base)
	store := openStore(t, url)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	month := func(id string, from time.Time) func(func(*postgres.Event) error) error {
		return func(add func(*postgres.Event) error) error {
			return batch(0, 10)(func(e *postgres.Event) error {
				e.DistinctID, e.Timestamp, e.ReceivedAt = id, from, from
				return add(e)
			})
		}
	}
	old, kept := at.AddDate(0, -2, 0), at
	for token, read := range map[string]func(func(*postgres.Event) error) error{
		"a:1": month("ann", kept), "a:2": month("bob's \\ id", kept), "a:3": month("cid", old), "a:4": month("cid", kept),
	} {
		if _, err := store.Insert(t.Context(), token, read); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want uint64, servers ...driver.Conn) {
		t.Helper()
		for i, server := range servers {
			if n := rows(t, server, "events_v2"); n != want {
				t.Errorf("server %d of these has %d events, want %d", i, n, want)
			}
		}
	}
	if err := store.DeletePeople(t.Context(), 1, []string{"bob's \\ id", "nobody"}); err != nil {
		t.Fatal(err)
	}
	expect(30, servers...) // without waiting

	exec(t, servers[1], "SYSTEM STOP REPLICATION QUEUES events_v2")
	exec(t, servers[1], "SYSTEM STOP MERGES events_v2")
	proxies[1].set(true)
	if err := store.DeletePeople(t.Context(), 1, []string{"ann"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Expire(t.Context(), time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	expect(10, servers[0])
	if n := rows(t, servers[1], "events_v2"); n == 10 {
		t.Fatal("the other server deleted them too, so this tests nothing")
	}
	proxies[1].set(false)
	for range 30 { // longer than it takes to find the server again
		if n, err := store.Count(t.Context()); err != nil || n != 10 {
			t.Fatalf("%d events, %v, want 10", n, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	exec(t, servers[1], "SYSTEM START MERGES events_v2")
	exec(t, servers[1], "SYSTEM START REPLICATION QUEUES events_v2")
	eventually(t, servers[1], "events_v2", 10)
	eventually(t, servers[1], "(SELECT DISTINCT distinct_id FROM activity)", 1)
}

// A server is lost with a batch that no other has, and replaced by an empty one.
func TestStoresABatchThatWasLost(t *testing.T) {
	url, servers := newCopies(t)
	store := openStore(t, url)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	insert(t, store, "a:1", 0, 100)
	exec(t, servers[1], "SYSTEM STOP FETCHES events_v2")
	alone := openStore(t, serversOf(t, url)[0])
	insert(t, alone, "a:2", 100, 100)
	if err := store.InsertMissing(t.Context(), "a:2", batch(100, 100)); !errors.Is(err, clickhouse.ErrCopyMissing) {
		t.Fatalf("got %v while the batch can still arrive", err)
	}
	exec(t, servers[0], "DROP TABLE events_v2 SYNC")
	exec(t, servers[1], "SYSTEM START FETCHES events_v2")
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventually(t, servers[0], "events_v2", 100)
	insert(t, store, "a:2", 100, 100)
	if n := rows(t, servers[1], "events_v2"); n != 100 {
		t.Fatalf("%d events, so ClickHouse did not skip the batch and this tests nothing", n)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for {
		err := store.InsertMissing(ctx, "a:2", batch(100, 100))
		if err == nil {
			break
		}
		if !errors.Is(err, clickhouse.ErrCopyMissing) || ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, server := range servers {
		eventually(t, server, "events_v2", 200)
	}
	if err := store.InsertMissing(t.Context(), "a:2", batch(100, 100)); err != nil {
		t.Fatal(err)
	}
	if n := rows(t, servers[0], "events_v2"); n != 200 {
		t.Errorf("%d events after storing none that is missing, want 200", n)
	}
}

func TestBusyServerIsNotDown(t *testing.T) {
	url, _ := newCopies(t)
	m := metrics.New()
	store, err := clickhouse.Open(url, 1, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	// This holds the only connection for longer than a check may take.
	var seen string
	if _, err := store.Insert(t.Context(), "slow", func(add func(*postgres.Event) error) error {
		time.Sleep(4 * time.Second)
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		seen = w.Body.String()
		return batch(0, 1)(add)
	}); err != nil {
		t.Fatal(err)
	}
	servers := 0
	for line := range strings.Lines(seen) {
		if strings.HasPrefix(line, "mf_clickhouse_ready{") {
			servers++
			if !strings.HasSuffix(line, " 1\n") {
				t.Errorf("a busy server counts as down: %s", line)
			}
		}
	}
	if servers != 2 {
		t.Errorf("%d servers have a metric", servers)
	}
}

// Only a server that lacks events is left. It may answer if it lacks the newest ones, but not
// if it could lack any others.
func TestLeavesNoOldEventsOut(t *testing.T) {
	base, servers := newCopies(t)
	url, proxies := newProxies(t, base)
	before := openStore(t, url)
	if err := before.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	insert(t, before, "a:1", 0, 10)
	exec(t, servers[1], "SYSTEM STOP FETCHES events_v2")
	insert(t, openStore(t, serversOf(t, base)[0]), "a:2", 10, 10)
	time.Sleep(7500 * time.Millisecond) // until it counts as behind
	proxies[0].set(true)
	if n, err := before.Count(t.Context()); err != nil || n != 10 {
		t.Errorf("%d events, %v, want the 10 that the server has", n, err)
	}
	// This one never saw the server with all events, like after a restart.
	after := openStore(t, url)
	if n, err := after.Count(t.Context()); err == nil {
		t.Errorf("counted %d events on a server that lacks some", n)
	}
	exec(t, servers[1], "SYSTEM START FETCHES events_v2")
	eventually(t, servers[1], "events_v2", 20)
	if n, err := after.Count(t.Context()); err != nil || n != 20 {
		t.Errorf("%d events, %v, once the server has all 20", n, err)
	}
}

// Events of an older version have to be converted by one server, before there are copies.
func TestRefusesToCopyOldEvents(t *testing.T) {
	url, servers := newCopies(t)
	exec(t, servers[1], "CREATE TABLE events (project_id UInt64) ENGINE = MergeTree ORDER BY project_id")
	store := openStore(t, url)
	if err := store.CreateTables(t.Context()); err == nil || !strings.Contains(err.Error(), "older version") {
		t.Errorf("got %v, want a refusal", err)
	}
	exec(t, servers[1], "DROP TABLE events SYNC")
	if err := store.CreateTables(t.Context()); err != nil {
		t.Error(err)
	}
}
