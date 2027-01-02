package clickhouse

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// With more than one address, each server holds a copy of everything. ClickHouse copies the
// tables between them, and ClickHouse Keeper knows which copy has what. The servers need the
// settings in clickhouse-copies.xml.

const (
	checkEvery   = time.Second
	checkTimeout = 2 * time.Second
	// A copy that is further behind than this gets no queries while a better one is up.
	maxDelay = 5 * time.Second
	// How long an insert waits for the other copies. One that has just stopped is noticed
	// within this time, and the next attempt no longer waits for it.
	copyTimeout = 5 * time.Second
)

// copiedTables are the tables that the servers copy between them. The view that fills activity
// is on each server, and only sees what is inserted there.
var copiedTables = []struct{ name, sql string }{
	{"events_v2", schema}, {"person_links", linksSchema}, {"activity", activitySchema}, {"activity_filled", activityFilledSQL},
}

const tableNames = `('events_v2', 'person_links', 'activity', 'activity_filled')`

// ErrCopyMissing means that a batch may be on one server only, and can still reach the others.
var ErrCopyMissing = errors.New("a ClickHouse server may have events that others do not have yet")

// node is one ClickHouse server.
type node struct {
	addr string
	conn driver.Conn
	// checks has its own connections. A check that waits for a query to end would take the
	// server for down. It is nil if there is only one server.
	checks driver.Conn
	busy   atomic.Int32 // queries running now
	state  atomic.Int32
	empty  atomic.Bool // it is up, but tables are missing
	// complete says that it had all events once, and has not been down since. If it is behind,
	// it lacks the newest events. Any other server that is behind can lack old ones.
	complete atomic.Bool
}

// What the last check found.
const (
	unknown = iota // not checked yet
	ready          // has all tables, and is up to date
	behind         // is still fetching events from another copy
	down
)

// watch checks every server until ctx ends.
func (s *Store) watch(ctx context.Context) {
	for ctx.Err() == nil {
		started := time.Now()
		s.check(ctx)
		select {
		case <-ctx.Done():
		case <-time.After(checkEvery - time.Since(started)):
		}
	}
}

func (s *Store) check(ctx context.Context) {
	outer := ctx
	ctx, cancel := context.WithTimeout(outer, checkTimeout)
	defer cancel()
	var all sync.WaitGroup
	for _, n := range s.nodes {
		all.Go(func() {
			state := int32(down)
			var tables, delay, missing, views, deletes uint64
			err := n.checks.QueryRow(ctx, `SELECT count(), max(absolute_delay), toUInt64(sum(inserts_in_queue)),
				(SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'activity_view'),
				(SELECT count() FROM system.mutations WHERE database = currentDatabase() AND NOT is_done AND command LIKE '%_row_exists%')
					+ (SELECT count() FROM system.replication_queue WHERE database = currentDatabase() AND type = 'DROP_RANGE')
				FROM system.replicas
				WHERE database = currentDatabase() AND table IN `+tableNames).Scan(&tables, &delay, &missing, &views, &deletes)
			created := int(tables) == len(copiedTables) && views == 1
			switch {
			case err != nil:
			// The delay counts from when a part was written. One that was merged just now looks
			// new even if its events are old, so a server that was not ready has to fetch all. It also has
			// to delete what the others deleted meanwhile.
			case created && time.Duration(delay)*time.Second <= maxDelay && (missing+deletes == 0 || n.state.Load() == ready):
				state = ready
			default:
				state = behind
			}
			if outer.Err() != nil {
				return
			}
			n.empty.Store(err == nil && !created)
			if state == ready {
				n.complete.Store(true)
			} else if err != nil || !created {
				n.complete.Store(false)
			}
			n.become(state, err)
			s.metrics.SetCopy(n.addr, state == ready)
		})
	}
	all.Wait()
}

func (n *node) become(state int32, err error) {
	if old := n.state.Swap(state); old == state || old == unknown && state != down {
		return
	}
	switch state {
	case ready:
		slog.Info("ClickHouse server is ready", "server", n.addr)
	case behind:
		slog.Warn("ClickHouse server does not have all events yet", "server", n.addr)
	case down:
		slog.Warn("ClickHouse server is down", "server", n.addr, "error", err)
	}
}

// inOrder returns the servers, the best one for a query first: one that is up to date, with
// the fewest queries.
func (s *Store) inOrder() []*node {
	type choice struct {
		n           *node
		state, busy int32
	}
	choices := make([]choice, len(s.nodes))
	for i, n := range s.nodes {
		choices[i] = choice{n, n.state.Load(), n.busy.Load()}
	}
	slices.SortStableFunc(choices, func(a, b choice) int {
		return cmp.Or(cmp.Compare(a.state, b.state), cmp.Compare(a.busy, b.busy))
	})
	nodes := make([]*node, len(choices))
	for i, c := range choices {
		nodes[i] = c.n
	}
	return nodes
}

// on runs do with the best server, and with the next one if that server stops meanwhile. It
// returns an error rather than ask a server that would leave out old events.
func (s *Store) on(ctx context.Context, do func(driver.Conn) error) error {
	if len(s.nodes) == 1 {
		return do(s.nodes[0].conn)
	}
	done, err := s.try(ctx, do)
	if !done {
		// The last check may be old, or there was none yet.
		s.check(ctx)
		done, err = s.try(ctx, do)
	}
	if !done {
		return errors.Join(errors.New("no ClickHouse server is up and has all events"), err)
	}
	return err
}

// try reports whether a server gave an answer or a final error.
func (s *Store) try(ctx context.Context, do func(driver.Conn) error) (done bool, err error) {
	for _, n := range s.inOrder() {
		if state := n.state.Load(); state != ready && (state != behind || !n.complete.Load()) {
			continue
		}
		n.busy.Add(1)
		err = do(n.conn)
		n.busy.Add(-1)
		if err == nil || ctx.Err() != nil || !unavailable(err) {
			return true, err
		}
		n.become(down, err)
	}
	return false, err
}

// unavailable reports whether another server may still answer.
func unavailable(err error) bool {
	e, ok := errors.AsType[*clickhouse.Exception](err)
	if !ok {
		return true // the connection failed
	}
	switch e.Code {
	case codeUnknownTable, codeUnknownDatabase, codeAborted, codeQueryCancelled: // it is starting or stopping
		return true
	}
	return false
}

const (
	codeUnknownTable    = 60
	codeUnknownDatabase = 81
	codeAborted         = 236
	codeReplicaExists   = 253
	codeQueryCancelled  = 394
)

// writer returns the server to insert into, and the settings that make an insert wait until
// every copy that is up has it.
func (s *Store) writer(ctx context.Context) (*node, clickhouse.Settings, error) {
	if len(s.nodes) == 1 {
		return s.nodes[0], clickhouse.Settings{}, nil
	}
	s.check(ctx)
	first := s.inOrder()[0]
	if state := first.state.Load(); state != ready {
		return nil, nil, errors.New("no ClickHouse server is up and has all events")
	}
	copies := 0
	for _, n := range s.nodes {
		if n.state.Load() == ready {
			copies++
		}
	}
	return first, clickhouse.Settings{"insert_quorum": copies, "insert_quorum_timeout": copyTimeout.Milliseconds()}, nil
}

// TablesMissing reports whether a server is up without tables, which happens when an empty
// one replaces another. CreateTables then fills it.
func (s *Store) TablesMissing() bool {
	return slices.ContainsFunc(s.nodes, func(n *node) bool { return n.empty.Load() })
}

// createCopies creates the missing tables on every server that is up. If one server has
// tables from before there were copies, the others get their events.
func (s *Store) createCopies(ctx context.Context) error {
	var single, copied, empty []*node
	var errs []error
	for _, n := range s.nodes {
		var old, plain, replicated uint64
		if err := n.conn.QueryRow(ctx, `SELECT countIf(engine = 'old'), countIf(engine != 'old' AND engine NOT LIKE 'Replicated%'), countIf(engine LIKE 'Replicated%') FROM (
				SELECT engine FROM system.tables WHERE database = currentDatabase() AND name IN `+tableNames+`
				UNION ALL -- of an older version
				SELECT 'old' FROM system.tables WHERE database = currentDatabase() AND name = 'events'
				UNION ALL -- left by a conversion that was cut off
				SELECT 'detached' FROM system.detached_tables WHERE database = currentDatabase() AND table IN `+tableNames+`
			)`).Scan(&old, &plain, &replicated); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n.addr, err))
			continue
		}
		// Afterwards, with a server down, nobody could tell whether it still had old events.
		if old > 0 {
			return fmt.Errorf("%s has events of an older version: start once with only this server in CLICKHOUSE_URL, until they are converted", n.addr)
		}
		switch {
		case plain > 0:
			single = append(single, n)
		case int(replicated) == len(copiedTables):
			copied = append(copied, n)
		default:
			empty = append(empty, n)
		}
	}
	if len(errs) == len(s.nodes) {
		return errors.Join(errs...)
	}
	if len(single) > 1 || len(single) == 1 && len(copied) > 0 {
		return fmt.Errorf("%s has events of its own, from before there were copies, and so has another server", single[0].addr)
	}
	// An empty server that is asked first would start without the events of one that is down.
	if len(single)+len(copied) == 0 && len(errs) > 0 {
		return fmt.Errorf("the first start needs all ClickHouse servers: %w", errors.Join(errs...))
	}
	for _, n := range single {
		if err := n.convert(ctx); err != nil {
			return fmt.Errorf("prepare the events on %s for copies: %w", n.addr, err)
		}
	}
	for _, n := range copied {
		if err := n.restore(ctx); err != nil {
			return fmt.Errorf("register the events on %s in ClickHouse Keeper: %w", n.addr, err)
		}
	}
	for _, n := range empty {
		if err := n.createTables(ctx); err != nil {
			return fmt.Errorf("create tables on %s: %w", n.addr, err)
		}
	}
	for _, n := range slices.Concat(single, copied, empty) {
		for _, sql := range []string{activityViewSQL, deletingSchema} { // these are not copied
			if err := n.conn.Exec(ctx, sql); err != nil {
				return fmt.Errorf("create tables on %s: %w", n.addr, err)
			}
		}
	}
	s.check(ctx)
	return s.markIfEmpty(ctx)
}

// createTables creates the tables on an empty server, which then fetches all events. If it
// replaces one whose disk was lost, Keeper must forget the old one first.
func (n *node) createTables(ctx context.Context) error {
	for _, t := range copiedTables {
		sql := strings.Replace(t.sql, "ENGINE = ", "ENGINE = Replicated", 1)
		err := n.conn.Exec(ctx, sql)
		if e, ok := errors.AsType[*clickhouse.Exception](err); ok && e.Code == codeReplicaExists {
			if err := n.forget(ctx, t.name); err != nil {
				return err
			}
			err = n.conn.Exec(ctx, sql)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// forget removes an earlier server with the same name from Keeper. ClickHouse refuses while
// that one is still connected, or counts as connected because it stopped a moment ago.
func (n *node) forget(ctx context.Context, table string) error {
	var name, path string
	if err := n.conn.QueryRow(ctx, `SELECT getMacro('replica'), replaceAll(replaceAll(value, '{database}', currentDatabase()), '{table}', $1)
		FROM system.server_settings WHERE name = 'default_replica_path'`, table).Scan(&name, &path); err != nil {
		return err
	}
	slog.Warn("a ClickHouse server is empty and gets its events from the others", "server", n.addr, "table", table)
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	return n.conn.Exec(ctx, "SYSTEM DROP REPLICA "+quote(name)+" FROM ZKPATH "+quote(path))
}

// convert turns the tables of a single server into the first copy, without rewriting events.
// It can be repeated if it was cut off.
func (n *node) convert(ctx context.Context) error {
	detached := map[string]bool{}
	names, err := collect(ctx, n.conn, func(rows driver.Rows) (t string, err error) { return t, rows.Scan(&t) },
		"SELECT table FROM system.detached_tables WHERE database = currentDatabase()")
	if err != nil {
		return err
	}
	for _, name := range names {
		detached[name] = true
	}
	// First create what an older version did not have, so that a conversion that is cut off
	// always leaves a table that shows it.
	for _, t := range copiedTables {
		if detached[t.name] {
			continue
		}
		if err := n.conn.Exec(ctx, t.sql); err != nil {
			return err
		}
	}
	for _, t := range copiedTables {
		if !detached[t.name] {
			var engine string
			if err := n.conn.QueryRow(ctx, "SELECT engine FROM system.tables WHERE database = currentDatabase() AND name = $1", t.name).Scan(&engine); err != nil {
				return err
			}
			if strings.HasPrefix(engine, "Replicated") {
				continue
			}
			slog.Info("preparing a ClickHouse table for copies", "server", n.addr, "table", t.name)
			if err := n.conn.Exec(ctx, "DETACH TABLE "+t.name+" SYNC"); err != nil {
				return err
			}
		}
		if err := n.conn.Exec(ctx, "ATTACH TABLE "+t.name+" AS REPLICATED"); err != nil {
			return err
		}
	}
	return n.restore(ctx)
}

// restore registers events that Keeper does not know, because a conversion was cut off or
// Keeper lost its data. While Keeper is down it returns an error.
func (n *node) restore(ctx context.Context) error {
	tables, err := collect(ctx, n.conn, func(rows driver.Rows) (t string, err error) { return t, rows.Scan(&t) },
		`SELECT table FROM system.replicas WHERE database = currentDatabase() AND is_readonly AND table IN `+tableNames)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if err := n.conn.Exec(ctx, "SYSTEM RESTORE REPLICA "+table); err != nil {
			return err
		}
	}
	return nil
}
