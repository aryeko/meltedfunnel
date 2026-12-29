package query_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/access"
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
	keys, err := access.LoadKeys(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	h := query.NewHandler(&access.Access{Keys: keys}, store, columns, 1, 0)
	mux := http.NewServeMux()
	mux.Handle("POST "+query.Path, h)
	mux.HandleFunc("GET "+query.EventDefinitionsPath, h.EventDefinitions)
	mux.HandleFunc("GET "+query.PropertyDefinitionsPath, h.PropertyDefinitions)
	mux.HandleFunc("GET "+query.PersonsPath, h.Persons)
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
	values, err := columns.TopValues(t.Context(), 1, name, "a.b'c", from, to, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []postgres.ValueCount{{Value: postgres.NoValue, Count: 2}, {Value: "7", Count: 1}, {Value: "[1,2]", Count: 1},
		{Value: "null", Count: 1}, {Value: "tab\t é \" \\", Count: 1}, {Value: "true", Count: 1}}
	if !reflect.DeepEqual(values, want) {
		t.Errorf("got  %+v\nwant %+v", values, want)
	}
	// A filter finds each value as the breakdown shows it.
	for _, v := range want[1:] {
		for not, n := range map[bool]int64{false: 1, true: 6} {
			filter := []clickhouse.Filter{{Property: "a.b'c", Value: v.Value, Not: not}}
			days, err := columns.EventsPerDay(t.Context(), 1, name, from, to, filter)
			if err != nil || len(days) != 1 || days[0].Count != n {
				t.Errorf("%+v matches %+v, want %d (%v)", filter, days, n, err)
			}
		}
	}
	timeline, err := columns.Timeline(t.Context(), 1, clickhouse.Timeline{ID: who, After: from, Before: to, Limit: 100})
	if err != nil || len(timeline) != 7 {
		t.Errorf("%d events of %q, want 7 (%v)", len(timeline), who, err)
	}
	far, err := columns.Timeline(t.Context(), 1, clickhouse.Timeline{ID: "far", Before: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), Limit: 100})
	if err != nil || len(far) != 2 || !far[0].Timestamp.Equal(postgres.LastTime) || !far[1].Timestamp.Equal(postgres.FirstTime) {
		t.Errorf("far events: %+v, %v", far, err)
	}
}

// where returns the filters for one or more operators and values of country.
func where(conditions ...string) string {
	var filters []string
	for i := 0; i < len(conditions); i += 2 {
		filters = append(filters, fmt.Sprintf(`{"key":"country","type":"event","operator":%q,"value":%q}`, conditions[i], conditions[i+1]))
	}
	return `"properties":[` + strings.Join(filters, ",") + `]`
}

func TestFilters(t *testing.T) {
	h := setup(t)
	trend := func(filter string, count int, data string) {
		t.Helper()
		expect(t, h, trends("2026-10-04", "2026-10-08", views+","+filter), fmt.Sprintf(`{"hasMore":false,"results":[{"label":"view","count":%d,
			"days":["2026-10-04","2026-10-05","2026-10-06","2026-10-07","2026-10-08"],"data":%s}]}`, count, data))
	}
	trend(where(), 7, `[2,2,0,2,1]`)
	trend(where("exact", "US"), 2, `[1,1,0,0,0]`)
	// Events without a country, or with an empty one, are not from the US.
	trend(where("is_not", "US"), 5, `[1,1,0,2,1]`)
	trend(where("is_not", "US", "is_not", "IL"), 3, `[0,0,0,2,1]`)
	trend(where("exact", "US", "exact", "IL"), 0, `[0,0,0,0,0]`)
	trend(where(slices.Repeat([]string{"exact", "US"}, 20)...), 2, `[1,1,0,0,0]`) // the most that a query can have

	expect(t, h, trends("2026-10-04", "2026-10-21", users+","+where("exact", "IL")), `{"hasMore":false,"results":[{"label":"All events","count":3,
		"days":["2026-09-28","2026-10-05","2026-10-12","2026-10-19"],"data":[1,1,0,1]}]}`)

	row := func(value string, n int) string {
		return fmt.Sprintf(`{"label":%q,"breakdown_value":%q,"aggregated_value":%d,"count":0,"data":[],"days":[]}`, value, value, n)
	}
	expect(t, h, trends("2026-10-04", "2026-10-09", fmt.Sprintf(country, 10)+","+where("is_not", "US")),
		`{"hasMore":false,"results":[`+row(postgres.NoValue, 3)+`,`+row("IL", 2)+`,`+row("FR", 1)+`]}`)

	for _, limit := range []int{1, 100} { // the least and the most
		if w := post(t.Context(), h, "1", "Bearer key_1", trends("2026-10-04", "2026-10-09", fmt.Sprintf(country, limit))); w.Code != http.StatusOK {
			t.Errorf("breakdown_limit %d: %d %s", limit, w.Code, w.Body)
		}
	}

	// Every step must match. Only Bob signs up in time, and he does both in France.
	funnel := func(filter string, viewed, signedUp int) {
		t.Helper()
		body := trends("2026-10-01", "2026-10-31", `"series":[{"kind":"EventsNode","event":"view"},{"kind":"EventsNode","event":"signup"}],`+filter)
		expect(t, h, strings.Replace(body, "TrendsQuery", "FunnelsQuery", 1), fmt.Sprintf(`{"results":[
			{"action_id":"view","name":"view","order":0,"count":%d,"type":"events"},
			{"action_id":"signup","name":"signup","order":1,"count":%d,"type":"events"}]}`, viewed, signedUp))
	}
	funnel(where(), 3, 1)
	funnel(where("exact", "FR"), 1, 1)
	funnel(where("exact", "US"), 2, 0)

	// Ann signs up in the last week, in Israel. Bob does in the first, in France.
	expect(t, h, `{"query":{"kind":"RetentionQuery","dateRange":{"date_from":"2026-10-05","date_to":"2026-10-25"},"retentionFilter":
		{"period":"Week","retentionType":"retention_first_ever_occurrence","targetEntity":{"id":"signup","type":"events"},
		"returningEntity":{"id":null,"type":"events"}},`+where("exact", "IL")+`}}`, `{"results":[
		{"label":"Week 0","date":"2026-10-05T00:00:00Z","values":[{"label":"Week 0","count":0},{"label":"Week 1","count":0},{"label":"Week 2","count":0}]},
		{"label":"Week 1","date":"2026-10-12T00:00:00Z","values":[{"label":"Week 0","count":0},{"label":"Week 1","count":0}]},
		{"label":"Week 2","date":"2026-10-19T00:00:00Z","values":[{"label":"Week 0","count":1}]}]}`)
}

func get(t *testing.T, h http.Handler, project, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/projects/"+project+path, nil)
	r.Header.Set("Authorization", "Bearer key_1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestDefinitions(t *testing.T) {
	h := setup(t)
	for path, want := range map[string]string{
		"/event_definitions/":    "view signup",
		"/property_definitions/": "country plan",
		"/property_definitions/?event_names=" + url.QueryEscape(`["view"]`):          "country",
		"/property_definitions/?event_names=" + url.QueryEscape(`["it's","signup"]`): "country plan",
		"/property_definitions/?event_names=" + url.QueryEscape(`["none"]`):          "",
	} {
		w := get(t, h, "1", path)
		var got struct {
			Count   int `json:"count"`
			Results []struct {
				Name     string     `json:"name"`
				LastSeen *time.Time `json:"last_seen_at"`
			} `json:"results"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, %v", path, w.Code, w.Body, err)
		}
		var names []string
		for _, r := range got.Results {
			names = append(names, r.Name)
			if path == "/event_definitions/" && (r.LastSeen == nil || time.Since(*r.LastSeen).Abs() > time.Hour) {
				t.Errorf("%s was last seen at %v, want about now", r.Name, r.LastSeen)
			}
		}
		if strings.Join(names, " ") != want || got.Count != len(names) {
			t.Errorf("%s: %s, want %s", path, w.Body, want)
		}
	}
	for path, want := range map[string]string{
		"/event_definitions/?search=a":         "search is not supported",
		"/property_definitions/?limit=1":       "limit is not supported",
		"/property_definitions/?event_names=a": "event_names must be",
	} {
		if w := get(t, h, "1", path); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := get(t, h, "2", "/event_definitions/"); w.Code != http.StatusForbidden {
		t.Errorf("another project: %d %s", w.Code, w.Body)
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

// The second page starts within three events of the same time.
func TestTimelineOffset(t *testing.T) {
	h := setup(t)
	id := "00000000-0000-0000-0000-0000000000"
	expect(t, h, events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"limit":2,"offset":2`),
		`{"columns":["uuid","event","timestamp"],"offset":2,"limit":2,"hasMore":false,"results":[["`+id+`05","view","2026-10-07T12:00:00Z"],["`+id+`03","view","2026-10-04T23:00:00Z"]]}`)
}

func TestRejects(t *testing.T) {
	h := setup(t)
	ok := trends("2026-10-04", "2026-10-08", views)
	bob := events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", "")
	funnel := func(steps, filter string) string {
		return trends("2026-10-04", "2026-10-08", `"series":[`+steps+`],"funnelsFilter":{`+filter+`}`)
	}
	view := `{"kind":"EventsNode","event":"view"}`
	asFunnel := func(body string) string { return strings.Replace(body, "TrendsQuery", "FunnelsQuery", 1) }
	retention := `{"query":{"kind":"RetentionQuery","dateRange":{"date_from":"2026-10-05","date_to":"2026-10-11"},"retentionFilter":
		{"period":"Week","retentionType":"retention_first_ever_occurrence","targetEntity":{"id":"signup","type":"events"},
		"returningEntity":{"id":null,"type":"events"}}}}`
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
		{"other refresh", "", "", `{"refresh":"async","query":{"kind":"TrendsQuery"}}`, 400, "invalid_input", "refresh"},
		{"other kind", "", "", `{"query":{"kind":"HogQLQuery"}}`, 400, "invalid_input", "query.kind"},
		{"unknown field", "", "", trends("2026-10-04", "2026-10-08", views+`,"samplingFactor":0.1`), 400, "invalid_input", "field samplingFactor is not supported"},
		{"unknown nested field", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode","event":"view","properties":[]}]`), 400, "invalid_input", "field series.0.properties is not supported"},
		{"wrong type", "", "", trends("2026-10-04", "2026-10-08", `"series":1`), 400, "invalid_input", "field series has the wrong type"},
		{"two series", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode"},{"kind":"EventsNode"}]`), 400, "invalid_input", "exactly one"},
		{"other math", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode","event":"view","math":"avg"}]`), 400, "invalid_input", "math"},
		{"other interval", "", "", trends("2026-10-04", "2026-10-08", `"interval":"hour",`+views), 400, "invalid_input", "interval day"},
		{"other row expected", "", "", strings.Replace(trends("2026-10-04", "2026-10-08", fmt.Sprintf(country, 10)), "true", "false", 1), 400, "invalid_input", "hide_other"},
		{"breakdown limit", "", "", trends("2026-10-04", "2026-10-08", fmt.Sprintf(country, 0)), 400, "invalid_input", "breakdown_limit"},
		{"breakdown limit too high", "", "", trends("2026-10-04", "2026-10-08", fmt.Sprintf(country, 101)), 400, "invalid_input", "breakdown_limit"},
		{"too many filters", "", "", trends("2026-10-04", "2026-10-08", views+","+where(slices.Repeat([]string{"exact", "US"}, 21)...)), 400, "invalid_input", "at most 20 filters"},
		{"relative date", "", "", trends("-7d", "2026-10-08", views), 400, "invalid_input", "YYYY-MM-DD"},
		{"dates reversed", "", "", trends("2026-10-08", "2026-10-04", views), 400, "invalid_input", "dateRange"},
		{"too many days", "", "", trends("1900-01-01", "2026-10-04", views), 400, "invalid_input", "dateRange"},
		{"NUL", "", "", trends("2026-10-04", "2026-10-08", `"series":[{"kind":"EventsNode","event":"a\u0000"}]`), 400, "invalid_input", "NUL"},
		{"other column", "", "", strings.Replace(bob, `"uuid"`, `"*"`, 1), 400, "invalid_input", "select"},
		{"other filter", "", "", strings.Replace(bob, `"exact"`, `"icontains"`, 1), 400, "invalid_input", "filter"},
		{"filter on another key", "", "", strings.Replace(bob, `"key":"distinct_id"`, `"key":"country"`, 1), 400, "invalid_input", "distinct_id exact"},
		{"filter of another type", "", "", strings.Replace(bob, `"event_metadata"`, `"event"`, 1), 400, "invalid_input", "distinct_id exact"},
		{"no range", "", "", strings.Replace(bob, "2026-10-01T00:00:00Z", "", 1), 400, "invalid_input", "after and before"},
		{"events limit", "", "", events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"limit":101`), 400, "invalid_input", "limit"},
		{"events offset", "", "", events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"offset":-1`), 400, "invalid_input", "offset"},
		{"person and filter", "", "", events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"personId":"ann"`), 400, "invalid_input", "personId"},
		{"other order", "", "", events("bob", "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z", `,"orderBy":["event"]`), 400, "invalid_input", "orderBy"},
		{"one step", "", "", asFunnel(funnel(view, "")), 400, "invalid_input", "2 to 10 steps"},
		{"any event as a step", "", "", asFunnel(funnel(view+`,{"kind":"EventsNode"}`, "")), 400, "invalid_input", "event name"},
		{"unordered funnel", "", "", asFunnel(funnel(view+","+view, `"funnelOrderType":"unordered"`)), 400, "invalid_input", "funnelOrderType"},
		{"funnel over time", "", "", asFunnel(funnel(view+","+view, `"funnelVizType":"trends"`)), 400, "invalid_input", "funnelVizType"},
		{"funnel window unit", "", "", asFunnel(funnel(view+","+view, `"funnelWindowIntervalUnit":"month"`)), 400, "invalid_input", "funnelWindowIntervalUnit"},
		{"no funnel window", "", "", asFunnel(funnel(view+","+view, `"funnelWindowInterval":0`)), 400, "invalid_input", "funnelWindowInterval"},
		{"long funnel window", "", "", asFunnel(funnel(view+","+view, `"funnelWindowInterval":9223372036854775807`)), 400, "invalid_input", "funnelWindowInterval"},
		{"retention period", "", "", strings.Replace(retention, "Week", "Day", 1), 400, "invalid_input", "period"},
		{"retention type", "", "", strings.Replace(retention, "first_ever_occurrence", "recurring", 1), 400, "invalid_input", "retentionType"},
		{"no first event", "", "", strings.Replace(retention, `"signup"`, "null", 1), 400, "invalid_input", "targetEntity"},
		{"one returning event", "", "", strings.Replace(retention, "null", `"view"`, 1), 400, "invalid_input", "returningEntity"},
		{"filter operator", "", "", trends("2026-10-04", "2026-10-08", views+","+where("icontains", "U")), 400, "invalid_input", "exact or is_not"},
		{"filter without a value", "", "", trends("2026-10-04", "2026-10-08", views+","+where("exact", "")), 400, "invalid_input", "a key and a value"},
		{"person filter", "", "", trends("2026-10-04", "2026-10-08", views+","+strings.Replace(where("exact", "US"), `"event"`, `"person"`, 1)), 400, "invalid_input", "type event"},
		{"filter with a list", "", "", trends("2026-10-04", "2026-10-08", views+`,"properties":[{"key":"country","type":"event","operator":"exact","value":["US"]}]`), 400, "invalid_input", "properties.0.value has the wrong type"},
		{"funnel filter", "", "", asFunnel(trends("2026-10-04", "2026-10-08", `"series":[`+view+","+view+`],`+where("gt", "1"))), 400, "invalid_input", "exact or is_not"},
		{"retention filter", "", "", strings.Replace(retention, `"dateRange"`, where("gt", "1")+`,"dateRange"`, 1), 400, "invalid_input", "exact or is_not"},
		{"no whole week", "", "", strings.Replace(retention, "2026-10-11", "2026-10-10", 1), 400, "invalid_input", "Sunday"},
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

func TestPeople(t *testing.T) {
	url := postgrestest.NewDatabase(t)
	store, columns := open(t, url)
	var batch []*postgres.Event
	var id uint16
	add := func(project int64, who, name, at, properties string) {
		id++
		when, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		batch = append(batch, &postgres.Event{ProjectID: project, UUID: uuid.UUID{14: byte(id >> 8), 15: byte(id)}, Name: name, DistinctID: who,
			Timestamp: when, ReceivedAt: when, Properties: []byte(properties)})
	}
	login := func(known, anonymous, at string) {
		add(1, known, "$identify", at, `{"$anon_distinct_id":"`+anonymous+`"}`)
	}
	// Dan looks around without an account, then signs up and buys under his own ID.
	add(1, "anon-1", "view", "2026-10-05T10:00:00Z", `{}`)
	add(1, "dan", "signup", "2026-10-06T10:00:00Z", `{}`)
	add(1, "dan", "order", "2026-10-12T10:00:00Z", `{}`)
	login("dan", "anon-1", "2026-10-06T10:00:01Z")
	// Eve does the steps in another order, so she reaches only the first, and orders too late.
	add(1, "eve", "signup", "2026-10-05T09:00:00Z", `{}`)
	add(1, "eve", "view", "2026-10-05T10:00:00Z", `{}`)
	add(1, "eve", "order", "2026-10-13T10:00:00Z", `{}`)
	// Fay views twice. The window runs from any view, not only the first.
	add(1, "fay", "view", "2026-10-01T10:00:00Z", `{}`)
	add(1, "fay", "view", "2026-10-13T10:00:00Z", `{}`)
	add(1, "fay", "signup", "2026-10-14T10:00:00Z", `{}`)
	for i := range 1000 {
		add(1, "gus", []string{"a", "b"}[i%2], time.Date(2026, 11, 2, 0, 0, i, 0, time.UTC).Format(time.RFC3339), `{}`)
	}
	add(1, "gus", "c", "2026-11-02T00:16:38Z", `{}`)
	// Eve then uses Dan's browser. Both are known, so they stay two people.
	login("eve", "dan", "2026-10-13T11:00:00Z")
	// The same IDs in another project are other people.
	add(2, "anon-1", "view", "2026-10-05T10:00:00Z", `{}`)
	add(2, "dan", "signup", "2026-10-06T10:00:00Z", `{}`)
	if err := store.InsertBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	copyAll(t, store, columns, connect(t, url))
	h := handler(t, store, columns)

	steps := func(names ...string) string {
		var nodes []string
		for _, name := range names {
			nodes = append(nodes, fmt.Sprintf(`{"kind":"EventsNode","event":%q}`, name))
		}
		return strings.Join(nodes, ",")
	}
	funnel := func(from, to, filter string, names ...string) string {
		return fmt.Sprintf(`{"query":{"kind":"FunnelsQuery","dateRange":{"date_from":%q,"date_to":%q},"series":[%s],"funnelsFilter":{%s}}}`,
			from, to, steps(names...), filter)
	}
	reached := func(names []string, counts ...int) string {
		var results []string
		for i, name := range names {
			results = append(results, fmt.Sprintf(`{"action_id":%q,"name":%q,"order":%d,"count":%d,"type":"events"}`, name, name, i, counts[i]))
		}
		return `{"results":[` + strings.Join(results, ",") + `]}`
	}
	buy := []string{"view", "signup", "order"}
	week := `"funnelWindowInterval":7,"funnelWindowIntervalUnit":"day"`
	expect(t, h, funnel("2026-10-01", "2026-10-31", week, buy...), reached(buy, 3, 2, 1))
	// Dan's order comes exactly 7 days after his view, which is still inside. One hour is too short for any signup.
	expect(t, h, funnel("2026-10-01", "2026-10-31", `"funnelWindowInterval":1,"funnelWindowIntervalUnit":"hour"`, buy...), reached(buy, 3, 0, 0))
	// The order is outside the range.
	expect(t, h, funnel("2026-10-01", "2026-10-11", week, buy...), reached(buy, 3, 1, 0))
	// One view is not two steps.
	twice := []string{"view", "view"}
	expect(t, h, funnel("2026-10-01", "2026-10-31", `"funnelWindowInterval":2,"funnelWindowIntervalUnit":"week"`, twice...), reached(twice, 3, 1))
	expect(t, h, funnel("2025-10-01", "2025-10-31", "", buy...), reached(buy, 0, 0, 0))
	// Gus is busy. He does "a" and "b" in turns, and "c" at the same time as his last "a".
	turns := []string{"a", "b", "a", "b", "a", "b", "a", "b", "a", "b"}
	expect(t, h, funnel("2026-11-01", "2026-11-30", week, turns...), reached(turns, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1))
	expect(t, h, funnel("2026-11-01", "2026-11-30", week, "a", "c", "b"), reached([]string{"a", "c", "b"}, 1, 1, 1))
	expect(t, h, funnel("2026-11-01", "2026-11-30", week, "c", "b", "b"), reached([]string{"c", "b", "b"}, 1, 1, 0))

	// Weeks start on October 5 and 12. Eve and Dan signed up in the first, Fay in the second.
	retention := `{"query":{"kind":"RetentionQuery","dateRange":{"date_from":"2026-10-07","date_to":"2026-10-20"},"retentionFilter":
		{"period":"Week","retentionType":"retention_first_ever_occurrence","targetEntity":{"id":"signup","type":"events"},
		"returningEntity":{"id":null,"type":"events"}}}}`
	expect(t, h, retention, `{"results":[
		{"label":"Week 0","date":"2026-10-05T00:00:00Z","values":[{"label":"Week 0","count":2},{"label":"Week 1","count":2}]},
		{"label":"Week 1","date":"2026-10-12T00:00:00Z","values":[{"label":"Week 0","count":1}]}]}`)
	// A first signup before the range is still the first.
	expect(t, h, strings.Replace(retention, "2026-10-07", "2026-10-12", 1), `{"results":[
		{"label":"Week 0","date":"2026-10-12T00:00:00Z","values":[{"label":"Week 0","count":1}]}]}`)

	expect(t, h, trends("2026-10-05", "2026-10-11", users), `{"hasMore":false,"results":[{"label":"All events","count":2,
		"days":["2026-10-05"],"data":[2]}]}`)

	// Any ID of a person finds all their events. The filter on distinct_id finds only its own.
	timeline := `{"query":{"kind":"EventsQuery","select":["event","distinct_id"],"personId":%q,
		"after":"2026-10-01T00:00:00Z","before":"2026-11-01T00:00:00Z"}}`
	head := `{"columns":["event","distinct_id"],"offset":0,"limit":100,"hasMore":false,"results":[`
	for _, who := range []string{"dan", "anon-1"} {
		expect(t, h, fmt.Sprintf(timeline, who), head+`["order","dan"],["$identify","dan"],["signup","dan"],["view","anon-1"]]}`)
	}
	expect(t, h, fmt.Sprintf(timeline, "fay"), head+`["signup","fay"],["view","fay"],["view","fay"]]}`)
	expect(t, h, fmt.Sprintf(timeline, "nobody"), head+`]}`)
	// One event name, the oldest first, and everyone's events.
	expect(t, h, strings.Replace(fmt.Sprintf(timeline, "anon-1"), `"after"`, `"event":"signup","orderBy":["timestamp ASC"],"limit":1,"after"`, 1),
		`{"columns":["event","distinct_id"],"offset":0,"limit":1,"hasMore":false,"results":[["signup","dan"]]}`)
	expect(t, h, `{"query":{"kind":"EventsQuery","select":["event","distinct_id"],"event":"signup","orderBy":["timestamp ASC"],"limit":1,
		"after":"2026-10-01T00:00:00Z","before":"2026-11-01T00:00:00Z"}}`,
		`{"columns":["event","distinct_id"],"offset":0,"limit":1,"hasMore":true,"results":[["signup","eve"]]}`)

	// Any ID finds the person, whose known ID comes first although the other one is older.
	for _, who := range []string{"dan", "anon-1"} {
		w := get(t, h, "1", "/persons/?distinct_id="+who)
		if want := `"distinct_ids":["dan","anon-1"]`; w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), `"event_count":4`) {
			t.Errorf("person %s: %d %s", who, w.Code, w.Body)
		}
	}
	if w := get(t, h, "1", "/persons/?distinct_id=nobody"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"results":[]`) {
		t.Errorf("nobody: %d %s", w.Code, w.Body)
	}
	if w := get(t, h, "1", "/persons/"); w.Code != http.StatusBadRequest {
		t.Errorf("no ID: %d %s", w.Code, w.Body)
	}

	columns.QueryMemory = 1 << 10
	w := post(t.Context(), h, "1", "Bearer key_1", retention)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "query_memory_limit") {
		t.Errorf("over the memory limit: %d %s", w.Code, w.Body)
	}
}

// While Postgres still answers, it cannot answer these.
func TestWaitsForTheUpgrade(t *testing.T) {
	h, _ := setupOld(t)
	for _, path := range []string{"/event_definitions/", "/property_definitions/", "/persons/?distinct_id=bob"} {
		if w := get(t, h, "1", path); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, body := range []string{
		`{"query":{"kind":"FunnelsQuery","dateRange":{"date_from":"2026-10-01","date_to":"2026-10-31"},
			"series":[{"kind":"EventsNode","event":"view"},{"kind":"EventsNode","event":"signup"}]}}`,
		`{"query":{"kind":"RetentionQuery","dateRange":{"date_from":"2026-10-05","date_to":"2026-10-11"},"retentionFilter":
			{"period":"Week","retentionType":"retention_first_ever_occurrence","targetEntity":{"id":"signup","type":"events"},
			"returningEntity":{"id":null,"type":"events"}}}}`,
		trends("2026-10-04", "2026-10-08", views+","+where("exact", "US")),
		trends("2026-10-04", "2026-10-21", users+","+where("exact", "US")),
		trends("2026-10-04", "2026-10-08", fmt.Sprintf(country, 10)+","+where("exact", "US")),
		`{"query":{"kind":"EventsQuery","select":["event"],"personId":"bob","after":"2026-10-01T00:00:00Z","before":"2026-11-01T00:00:00Z"}}`,
		`{"query":{"kind":"EventsQuery","select":["event"],"after":"2026-10-01T00:00:00Z","before":"2026-11-01T00:00:00Z"}}`,
	} {
		w := post(t.Context(), h, "1", "Bearer key_1", body)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "upgrading") {
			t.Errorf("status %d: %s", w.Code, w.Body)
		}
	}
}
