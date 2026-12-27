package query_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/copier"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
	"github.com/aryeko/meltedfunnel/internal/query"
)

// The expected answers in these tests are worked out by hand from this table.
// October 5, 2026 is a Monday.
const fixture = `
INSERT INTO events (project_id, timestamp, received_at, uuid, event, distinct_id, properties)
SELECT project, ts::timestamptz, now(), ('00000000-0000-0000-0000-0000000000' || id)::uuid, event, who, props::jsonb
FROM (VALUES
    (1, '01', '2026-10-04 23:59:59.999999Z', 'view',   'ann', '{"country":"IL"}'),
    (1, '02', '2026-10-05 00:00:00Z',        'view',   'ann', '{"country":"IL"}'),
    (1, '03', '2026-10-05 01:00:00+02:00',   'view',   'bob', '{"country":"US"}'),
    (1, '04', '2026-10-05 12:00:00Z',        'view',   'ann', '{"country":"US"}'),
    (1, '05', '2026-10-07 12:00:00Z',        'view',   'bob', '{"country":"FR"}'),
    (1, '06', '2026-10-07 12:00:00Z',        'signup', 'bob', '{"country":"FR"}'),
    (1, '07', '2026-10-07 12:00:00Z',        'view',   'bob', '{"country":""}'),
    (1, '08', '2026-10-08 23:59:59.999999Z', 'view',   'cat', '{}'),
    (1, '09', '2026-10-09 00:00:00Z',        'view',   'cat', '{"country":null}'),
    (1, '10', '2026-10-21 09:00:00Z',        'signup', 'ann', '{"country":"IL","plan":{"seats":3}}'),
    (2, '11', '2026-10-05 12:00:00Z',        'view',   'ann', '{"country":"IL"}')
) AS v(project, id, ts, event, who, props)`

// setup returns a server that asks ClickHouse.
func setup(t *testing.T) http.Handler {
	t.Helper()
	url := postgrestest.NewDatabase(t)
	store, columns := open(t, url)
	db := connect(t, url)
	err := pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error {
		from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		if err := postgres.CreateWeeks(t.Context(), tx, from, from.AddDate(0, 1, 0)); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), fixture)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	copyAll(t, store, columns, db)
	return handler(t, store, columns)
}

// copyAll runs a worker until ClickHouse has all events.
func copyAll(t *testing.T, store *postgres.Store, columns *clickhouse.Store, db *pgx.Conn) {
	t.Helper()
	copying, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&copier.Worker{From: store, To: columns, Metrics: metrics.New()}).Run(copying)
	}()
	defer func() { stop(); <-done }()
	waiting, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := postgres.WaitUntilCopied(waiting, db); err != nil {
		t.Fatal(err)
	}
}

// setupOld returns a server whose events are from before step 4 and not copied yet, so it
// asks Postgres.
func setupOld(t *testing.T) (http.Handler, *pgx.Conn) {
	t.Helper()
	url := postgrestest.NewDatabase(t)
	postgrestest.Exec(t, url, postgrestest.OldTable+fixture)
	store, columns := open(t, url)
	if !store.Answering() {
		t.Fatal("queries go to ClickHouse, which has no events yet")
	}
	return handler(t, store, columns), connect(t, url)
}

// eachStore runs a test against both.
func eachStore(t *testing.T, test func(*testing.T, http.Handler)) {
	t.Run("ClickHouse", func(t *testing.T) { test(t, setup(t)) })
	t.Run("Postgres", func(t *testing.T) { h, _ := setupOld(t); test(t, h) })
}

func open(t *testing.T, url string) (*postgres.Store, *clickhouse.Store) {
	t.Helper()
	store, err := postgres.Open(t.Context(), url, 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	for i := 1; i <= 2; i++ {
		if err := store.EnsureProject(t.Context(), "Test", fmt.Sprintf("token_%d", i), fmt.Sprintf("key_%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	columns, err := clickhouse.Open(clickhousetest.NewDatabase(t), 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(columns.Close)
	return store, columns
}

func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	db, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	return db
}

func handler(t *testing.T, store *postgres.Store, columns *clickhouse.Store) http.Handler {
	t.Helper()
	h, err := query.NewHandler(t.Context(), store, columns, 1)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST "+query.Path, h)
	return mux
}

func post(ctx context.Context, h http.Handler, project, authorization, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/projects/"+project+"/query/", strings.NewReader(body))
	r.Header.Set("Authorization", authorization)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// expect runs a query on project 1 and compares the whole response.
func expect(t *testing.T, h http.Handler, body, want string) {
	t.Helper()
	w := post(t.Context(), h, "1", "Bearer key_1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var gotJSON, wantJSON any
	if err := json.Unmarshal(w.Body.Bytes(), &gotJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Errorf("got  %s\nwant %s", w.Body, want)
	}
}

func trends(from, to, rest string) string {
	return fmt.Sprintf(`{"query":{"kind":"TrendsQuery","dateRange":{"date_from":%q,"date_to":%q},%s}}`, from, to, rest)
}

const (
	views   = `"series":[{"kind":"EventsNode","event":"view","math":"total"}]`
	users   = `"interval":"week","series":[{"kind":"EventsNode","event":null,"math":"dau"}]`
	country = views + `,"trendsFilter":{"display":"ActionsBarValue"},"breakdownFilter":` +
		`{"breakdown":"country","breakdown_type":"event","breakdown_limit":%d,"breakdown_hide_other_aggregation":true}`
)

func TestTrend(t *testing.T) { eachStore(t, testTrend) }

func testTrend(t *testing.T, h http.Handler) {
	// 03 is on October 4 in UTC. 08 is in the last microsecond of the range, 09 just after it.
	expect(t, h, trends("2026-10-04", "2026-10-08", views), `{"hasMore":false,"results":[{"label":"view","count":7,
		"days":["2026-10-04","2026-10-05","2026-10-06","2026-10-07","2026-10-08"],"data":[2,2,0,2,1]}]}`)
	expect(t, h, trends("2025-01-01", "2025-01-01", views), `{"hasMore":false,"results":[{"label":"view","count":0,
		"days":["2025-01-01"],"data":[0]}]}`)
}

func TestUniqueUsers(t *testing.T) { eachStore(t, testUniqueUsers) }

func testUniqueUsers(t *testing.T, h http.Handler) {
	// Ann and Bob are active in two of these weeks and count once in each.
	expect(t, h, trends("2026-10-04", "2026-10-21", users), `{"hasMore":false,"results":[{"label":"All events","count":6,
		"days":["2026-09-28","2026-10-05","2026-10-12","2026-10-19"],"data":[2,3,0,1]}]}`)
}

func TestBreakdown(t *testing.T) { eachStore(t, testBreakdown) }

func testBreakdown(t *testing.T, h http.Handler) {
	row := func(value string, n int) string {
		return fmt.Sprintf(`{"label":%q,"breakdown_value":%q,"aggregated_value":%d,"count":0,"data":[],"days":[]}`, value, value, n)
	}
	none := row(postgres.NoValue, 3) // empty, missing and null
	body := func(limit int) string { return trends("2026-10-04", "2026-10-09", fmt.Sprintf(country, limit)) }
	expect(t, h, body(10), `{"hasMore":false,"results":[`+none+`,`+row("IL", 2)+`,`+row("US", 2)+`,`+row("FR", 1)+`]}`)
	expect(t, h, body(4), `{"hasMore":false,"results":[`+none+`,`+row("IL", 2)+`,`+row("US", 2)+`,`+row("FR", 1)+`]}`)
	expect(t, h, body(2), `{"hasMore":true,"results":[`+none+`,`+row("IL", 2)+`]}`)
}

// Values that are not plain strings, and names that would break badly quoted SQL.
func TestUnusualValues(t *testing.T) {
	url := postgrestest.NewDatabase(t)
	store, columns := open(t, url)
	at := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	name, who := `it's a "test" \\n $1 ? {x:String}`, "o'brien\\\t\n%"
	var batch []*postgres.Event
	add := func(e postgres.Event) {
		e.ProjectID, e.UUID, e.ReceivedAt = 1, uuid.New(), at
		batch = append(batch, &e)
	}
	for _, value := range []string{`"null"`, `null`, `""`, `7`, `true`, `"tab\t é \" \\"`, `[1,2]`} {
		add(postgres.Event{Name: name, DistinctID: who, Timestamp: at, Properties: []byte(`{"a.b'c":` + value + `}`)})
	}
	// ClickHouse cannot store these times. They spread over more months than it accepts by
	// default in one insert.
	add(postgres.Event{Name: "far", DistinctID: "far", Timestamp: time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), Properties: []byte(`{}`)})
	add(postgres.Event{Name: "far", DistinctID: "far", Timestamp: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), Properties: []byte(`{}`)})
	for month := range 150 {
		add(postgres.Event{Name: "old", DistinctID: "old", Timestamp: time.Date(2020, time.Month(month+1), 1, 0, 0, 0, 0, time.UTC), Properties: []byte(`{}`)})
	}
	total := len(batch)
	if err := store.InsertBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	copyAll(t, store, columns, connect(t, url))
	if n, err := columns.Count(t.Context()); err != nil || int(n) != total {
		t.Errorf("%d events copied, want %d (%v)", n, total, err)
	}

	from, to := at.Truncate(24*time.Hour), at.Truncate(24*time.Hour).AddDate(0, 0, 1)
	values, err := columns.TopValues(t.Context(), 1, name, "a.b'c", from, to, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []postgres.ValueCount{{Value: postgres.NoValue, Count: 2}, {Value: "7", Count: 1}, {Value: "[1,2]", Count: 1},
		{Value: "null", Count: 1}, {Value: "tab\t é \" \\", Count: 1}, {Value: "true", Count: 1}}
	if !reflect.DeepEqual(values, want) {
		t.Errorf("got  %+v\nwant %+v", values, want)
	}
	timeline, err := columns.UserTimeline(t.Context(), 1, who, from, to, 100)
	if err != nil || len(timeline) != 7 {
		t.Errorf("%d events of %q, want 7 (%v)", len(timeline), who, err)
	}
	far, err := columns.UserTimeline(t.Context(), 1, "far", time.Time{}, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 100)
	if err != nil || len(far) != 2 || !far[0].Timestamp.Equal(postgres.LastTime) || !far[1].Timestamp.Equal(postgres.FirstTime) {
		t.Errorf("far events: %+v, %v", far, err)
	}
}

func events(who, after, before, rest string) string {
	return fmt.Sprintf(`{"query":{"kind":"EventsQuery","select":["uuid","event","timestamp"],"properties":
		[{"key":"distinct_id","type":"event_metadata","operator":"exact","value":%q}],"after":%q,"before":%q%s}}`,
		who, after, before, rest)
}

func TestTimeline(t *testing.T) { eachStore(t, testTimeline) }

func testTimeline(t *testing.T, h http.Handler) {
	id := "00000000-0000-0000-0000-0000000000"
	// Three of Bob's events share a time, so their UUIDs order them.
	at := `"2026-10-07T12:00:00Z"`
	first := `["` + id + `07","view",` + at + `],["` + id + `06","signup",` + at + `]`
	rest := `,["` + id + `05","view",` + at + `],["` + id + `03","view","2026-10-04T23:00:00Z"]`
	head := `{"columns":["uuid","event","timestamp"],"offset":0,`
	expect(t, h, events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", ""),
		head+`"limit":100,"hasMore":false,"results":[`+first+rest+`]}`)
	expect(t, h, events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"limit":2`),
		head+`"limit":2,"hasMore":true,"results":[`+first+`]}`)
	// Both ends are exclusive.
	expect(t, h, events("bob", "2026-10-04T23:00:00Z", "2026-10-07T12:00:00Z", ""),
		head+`"limit":100,"hasMore":false,"results":[]}`)

	expect(t, h, `{"query":{"kind":"EventsQuery","select":["properties","distinct_id"],"orderBy":["timestamp DESC"],
		"properties":[{"key":"distinct_id","type":"event_metadata","operator":"exact","value":"ann"}],
		"after":"2026-10-20T00:00:00Z","before":"2026-10-22T00:00:00Z"}}`,
		`{"columns":["properties","distinct_id"],"offset":0,"limit":100,"hasMore":false,
		"results":[[{"country":"IL","plan":{"seats":3}},"ann"]]}`)
}

func TestRejects(t *testing.T) {
	h := setup(t)
	ok := trends("2026-10-04", "2026-10-08", views)
	bob := events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", "")
	tests := []struct {
		name, project, authorization, body string
		status                             int
		code, says                         string
	}{
		{"no key", "1", "", ok, 401, "authentication_failed", ""},
		{"write token", "1", "Bearer token_1", ok, 401, "authentication_failed", ""},
		{"another project", "2", "Bearer key_1", ok, 403, "permission_denied", ""},
		{"not JSON", "", "", `{`, 400, "invalid_input", "not valid JSON"},
		{"no query", "", "", `{}`, 400, "invalid_input", "query must be an object"},
		{"other kind", "", "", `{"query":{"kind":"HogQLQuery"}}`, 400, "invalid_input", "query.kind"},
		{"unknown field", "", "", trends("2026-10-04", "2026-10-08", views+`,"samplingFactor":0.1`), 400, "invalid_input", "field samplingFactor is not supported"},
		{"unknown nested field", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode","event":"view","properties":[]}]`), 400, "invalid_input", "field series.0.properties is not supported"},
		{"wrong type", "", "", trends("2026-10-04", "2026-10-08", `"series":1`), 400, "invalid_input", "field series has the wrong type"},
		{"two series", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode"},{"kind":"EventsNode"}]`), 400, "invalid_input", "exactly one"},
		{"other math", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode","event":"view","math":"avg"}]`), 400, "invalid_input", "math"},
		{"other interval", "", "", trends("2026-10-04", "2026-10-08", `"interval":"hour",`+views), 400, "invalid_input", "interval day"},
		{"other row expected", "", "", strings.Replace(trends("2026-10-04", "2026-10-08", fmt.Sprintf(country, 10)), "true", "false", 1), 400, "invalid_input", "hide_other"},
		{"breakdown limit", "", "", trends("2026-10-04", "2026-10-08", fmt.Sprintf(country, 0)), 400, "invalid_input", "breakdown_limit"},
		{"relative date", "", "", trends("-7d", "2026-10-08", views), 400, "invalid_input", "YYYY-MM-DD"},
		{"dates reversed", "", "", trends("2026-10-08", "2026-10-04", views), 400, "invalid_input", "dateRange"},
		{"too many days", "", "", trends("1900-01-01", "2026-10-04", views), 400, "invalid_input", "dateRange"},
		{"NUL", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode","event":"a\u0000"}]`), 400, "invalid_input", "NUL"},
		{"other column", "", "", strings.Replace(bob, `"uuid"`, `"*"`, 1), 400, "invalid_input", "select"},
		{"other filter", "", "", strings.Replace(bob, `"exact"`, `"icontains"`, 1), 400, "invalid_input", "filter"},
		{"no range", "", "", strings.Replace(bob, "2026-10-01T00:00:00Z", "", 1), 400, "invalid_input", "after and before"},
		{"events limit", "", "", events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"limit":101`), 400, "invalid_input", "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.project == "" {
				tt.project, tt.authorization = "1", "Bearer key_1"
			}
			w := post(t.Context(), h, tt.project, tt.authorization, tt.body)
			var got struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body %q: %v", w.Body, err)
			}
			if w.Code != tt.status || got.Code != tt.code || !strings.Contains(got.Detail, tt.says) {
				t.Errorf("got %d %+v, want %d %s %q", w.Code, got, tt.status, tt.code, tt.says)
			}
		})
	}
}

// A lock makes the query wait forever, so only the deadline can end it.
func TestTimeoutStopsTheQueryInPostgres(t *testing.T) {
	h, db := setupOld(t)
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), "LOCK TABLE daily_counts"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	w := post(ctx, h, "1", "Bearer key_1", trends("2026-10-04", "2026-10-08", views))
	if w.Code != http.StatusGatewayTimeout {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
	// pgx asks Postgres to stop the query in the background.
	for running, start := -1, time.Now(); running != 0; time.Sleep(10 * time.Millisecond) {
		// Inside a transaction, Postgres repeats its first answer about activity
		// until told to look again.
		if _, err := tx.Exec(t.Context(), "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatal(err)
		}
		err := tx.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND state = 'active' AND pid <> pg_backend_pid()`).Scan(&running)
		if err != nil {
			t.Fatal(err)
		}
		if running > 0 && time.Since(start) > 5*time.Second {
			t.Fatalf("%d queries still running in Postgres", running)
		}
	}
}

// The handler under test runs one query at a time.
func TestQueriesWaitForEachOther(t *testing.T) {
	handler, db := setupOld(t)
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "LOCK TABLE daily_counts"); err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			codes <- post(ctx, handler, "1", "Bearer key_1", trends("2026-10-05", "2026-10-08", views)).Code
		}()
	}
	waiting := func() (n int) {
		if _, err := tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatal(err)
		}
		err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); waiting() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no query reached Postgres")
		}
	}
	time.Sleep(200 * time.Millisecond) // time for the second one to arrive, if it could
	if n := waiting(); n != 1 {
		t.Errorf("%d queries run at once, want 1", n)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code := <-codes; code != http.StatusOK {
			t.Errorf("status %d, want 200", code)
		}
	}
}
