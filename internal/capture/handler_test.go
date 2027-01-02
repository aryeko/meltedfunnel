package capture_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/capture"
	"github.com/aryeko/meltedfunnel/internal/ingest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

const (
	token = "test_token"
	id1   = "019a0000-0000-7000-8000-000000000001"
	id2   = "019a0000-0000-7000-8000-000000000002"
)

type env struct {
	db      *pgx.Conn
	store   *postgres.Store
	handler http.Handler
}

// setup gives each test its own empty database.
func setup(t *testing.T) env {
	t.Helper()
	ctx := t.Context()
	url := postgrestest.NewDatabase(t)

	m := metrics.New()
	store, err := postgres.Open(ctx, url, 2, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.EnsureProject(ctx, "Test", token, "test_read_key"); err != nil {
		t.Fatal(err)
	}
	keys, err := access.LoadKeys(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	handler := capture.NewHandler(keys, ingest.NewWriter(store, 2, 100, 0, m), m)
	db, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	return env{db, store, handler}
}

func (e env) stored(t *testing.T) (n int) {
	t.Helper()
	if err := e.db.QueryRow(t.Context(), "SELECT count(*) FROM events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func post(h http.Handler, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", capture.Path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type eventResult struct {
	Result            string `json:"result"`
	Details           string `json:"details"`
	DuplicatesDropped int    `json:"duplicates_dropped"`
}

func results(t *testing.T, w *httptest.ResponseRecorder) map[string]eventResult {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var response struct {
		Results map[string]eventResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response.Results
}

func batch(events ...string) string {
	return `{"created_at":"2026-10-19T12:00:00Z","batch":[` + strings.Join(events, ",") + `]}`
}

// event returns a valid event with some fields replaced. An empty value removes
// the field.
func event(id string, changes ...string) string {
	fields := []string{"event", `"signed_up"`, "uuid", `"` + id + `"`, "distinct_id", `"user_1"`,
		"timestamp", `"2026-10-19T14:00:00.123+02:00"`, "properties", `{"country":"IL"}`}
	for i := 0; i < len(changes); i += 2 {
		found := false
		for j := 0; j < len(fields); j += 2 {
			if fields[j] == changes[i] {
				fields[j+1], found = changes[i+1], true
			}
		}
		if !found {
			fields = append(fields, changes[i], changes[i+1])
		}
	}
	var parts []string
	for i := 0; i < len(fields); i += 2 {
		if fields[i+1] != "" {
			parts = append(parts, fmt.Sprintf("%q:%s", fields[i], fields[i+1]))
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func TestStoresEvent(t *testing.T) {
	e := setup(t)
	before := time.Now().Add(-time.Second)
	got := results(t, post(e.handler, batch(event(strings.ToUpper(id1)))))
	if got[id1] != (eventResult{Result: "ok"}) {
		t.Fatalf("results = %+v", got)
	}

	var project int64
	var name, distinctID, country string
	var timestamp, receivedAt time.Time
	err := e.db.QueryRow(t.Context(), `SELECT project_id, event, distinct_id, timestamp, received_at,
		properties->>'country' FROM events WHERE uuid = $1`, id1).
		Scan(&project, &name, &distinctID, &timestamp, &receivedAt, &country)
	if err != nil {
		t.Fatal(err)
	}
	if project != 1 || name != "signed_up" || distinctID != "user_1" || country != "IL" {
		t.Errorf("row = %d %q %q %q", project, name, distinctID, country)
	}
	if want := time.Date(2026, 10, 19, 12, 0, 0, 123e6, time.UTC); !timestamp.Equal(want) {
		t.Errorf("timestamp = %v, want %v", timestamp, want)
	}
	if receivedAt.Before(before) || receivedAt.After(time.Now().Add(time.Second)) {
		t.Errorf("received_at = %v", receivedAt)
	}
}

func TestRejectsRequest(t *testing.T) {
	e := setup(t)
	valid := batch(event(id1))
	tests := []struct {
		name    string
		body    string
		headers []string
		status  int
		code    string
		says    string
	}{
		{"no authorization", valid, []string{"Authorization", ""}, 401, "missing_authorization", ""},
		{"not bearer", valid, []string{"Authorization", "Basic abc"}, 400, "invalid_header_value", ""},
		{"unknown token", valid, []string{"Authorization", "Bearer nope"}, 401, "invalid_api_token", ""},
		{"content type", valid, []string{"Content-Type", "text/plain"}, 415, "unsupported_content_type", ""},
		{"compressed", valid, []string{"Content-Encoding", "gzip"}, 415, "unsupported_encoding", ""},
		{"too large", strings.Repeat(" ", 10<<20+1), nil, 413, "request_too_large", ""},
		{"empty body", " ", nil, 400, "empty_body", ""},
		{"bad JSON", `{"created_at":`, nil, 400, "request_parsing_error", "invalid JSON"},
		{"not an object", `[]`, nil, 400, "request_parsing_error", "the body must be an object, got array."},
		{"no created_at", `{"batch":[]}`, nil, 400, "request_parsing_error", "created_at is missing."},
		{"bad created_at", `{"created_at":"today","batch":[` + event(id1) + `]}`, nil, 400, "invalid_batch", ""},
		{"no batch", `{"created_at":"2026-10-19T12:00:00Z"}`, nil, 400, "request_parsing_error", "batch is missing."},
		{"batch type", `{"created_at":"2026-10-19T12:00:00Z","batch":{}}`, nil, 400, "request_parsing_error", "batch must be an array, got object."},
		{"empty batch", batch(), nil, 400, "empty_batch", ""},
		{"wrong type", batch(event(id1), event(id2, "distinct_id", "7")), nil, 400, "request_parsing_error", "batch[1].distinct_id must be a string, got number."},
		{"missing field", batch(event(id1, "event", "")), nil, 400, "request_parsing_error", "batch[0].event is missing."},
		{"null field", batch(event(id1, "timestamp", "null")), nil, 400, "request_parsing_error", "batch[0].timestamp is missing."},
		{"repeated field", batch(`{"event":"a","event":"b"}`), nil, 400, "request_parsing_error", "a field appears twice"},
		{"empty uuid", batch(event("")), nil, 400, "missing_event_uuid", ""},
		{"bad uuid", batch(event(id1), event("42")), nil, 400, "invalid_event_uuid", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := post(e.handler, tt.body, tt.headers...)
			var got struct {
				Error       string `json:"error"`
				Description string `json:"error_description"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body %q: %v", w.Body, err)
			}
			if w.Code != tt.status || got.Error != tt.code || !strings.Contains(got.Description, tt.says) {
				t.Errorf("got %d %+v, want %d %s %q", w.Code, got, tt.status, tt.code, tt.says)
			}
		})
	}
	if n := e.stored(t); n != 0 {
		t.Errorf("%d events stored by rejected requests", n)
	}
}

func TestDropsOnlyTheBadEvent(t *testing.T) {
	e := setup(t)
	long := `"` + strings.Repeat("x", 201) + `"`
	tests := []struct{ name, field, value, details string }{
		{"empty name", "event", `""`, "missing_event_name"},
		{"long name", "event", long, "event_name_too_long"},
		{"blank distinct_id", "distinct_id", `"  "`, "missing_distinct_id"},
		{"long distinct_id", "distinct_id", long, "distinct_id_too_large"},
		{"NUL in distinct_id", "distinct_id", `"a\u0000"`, "invalid_characters"},
		{"bad timestamp", "timestamp", `"yesterday"`, "invalid_event_timestamp"},
		{"options type", "options", `[]`, "invalid_options"},
		{"null properties", "properties", `null`, "malformed_event_properties"},
		{"properties type", "properties", `"a"`, "malformed_event_properties"},
		{"NUL in properties", "properties", `{"a":"\u0000"}`, "malformed_event_properties"},
		{"too big", "properties", `{"a":"` + strings.Repeat("x", 1<<20) + `"}`, "event_too_big"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			good := fmt.Sprintf("019a0000-0000-7000-8000-%012d", 100+i) // a new event each time
			got := results(t, post(e.handler, batch(event(id1, tt.field, tt.value), event(good))))
			if got[id1] != (eventResult{Result: "drop", Details: tt.details}) {
				t.Errorf("bad event: %+v, want drop %s", got[id1], tt.details)
			}
			if got[good] != (eventResult{Result: "ok"}) {
				t.Errorf("good event: %+v", got[good])
			}
			if n := e.stored(t); n != i+1 {
				t.Errorf("%d events stored, want %d", n, i+1)
			}
		})
	}
}

func TestAcceptsOptionalFields(t *testing.T) {
	e := setup(t)
	got := results(t, post(e.handler, batch(
		event(id1, "properties", ""),
		event(id2, "options", "null", "session_id", `"s"`, "unknown", "1"))))
	if got[id1].Result != "ok" || got[id2].Result != "ok" {
		t.Errorf("results = %+v", got)
	}
}

func TestDuplicates(t *testing.T) {
	e := setup(t)
	got := results(t, post(e.handler, batch(event(id1), event(strings.ToUpper(id1)), event(id1))))
	if len(got) != 1 || got[id1] != (eventResult{Result: "ok", DuplicatesDropped: 2}) {
		t.Errorf("results = %+v", got)
	}
	if n := e.stored(t); n != 1 {
		t.Errorf("%d events stored, want 1", n)
	}

	// A retry is ok, and changes nothing.
	got = results(t, post(e.handler, batch(event(id1, "event", `"changed"`), event(id2))))
	if got[id1] != (eventResult{Result: "ok"}) || got[id2] != (eventResult{Result: "ok"}) {
		t.Errorf("results of a retry = %+v", got)
	}
	var changed int
	if err := e.db.QueryRow(t.Context(), "SELECT count(*) FROM events WHERE event = 'changed'").Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if n := e.stored(t); n != 2 || changed != 0 {
		t.Errorf("%d events stored and %d changed after a retry, want 2 and 0", n, changed)
	}

	// With another timestamp it is another event, in one request as in two. They share a
	// result, which shows the worst.
	const id3 = "019a0000-0000-7000-8000-000000000003"
	later, invalid := `"2026-10-19T15:00:00Z"`, `"soon"`
	got = results(t, post(e.handler, batch(event(id3), event(id3, "timestamp", later), event(id3))))
	if len(got) != 1 || got[id3] != (eventResult{Result: "ok", DuplicatesDropped: 1}) {
		t.Errorf("results of two timestamps = %+v", got)
	}
	got = results(t, post(e.handler, batch(event(id3, "timestamp", invalid), event(id3, "timestamp", later))))
	if got[id3] != (eventResult{Result: "drop", Details: "invalid_event_timestamp"}) {
		t.Errorf("results of a valid and an invalid timestamp = %+v", got)
	}
	if n := e.stored(t); n != 4 {
		t.Errorf("%d events stored after two timestamps, want 4", n)
	}

	// Another project may use the same uuid.
	if err := e.store.EnsureProject(t.Context(), "Other", "other_token", "other_read_key"); err != nil {
		t.Fatal(err)
	}
	m := metrics.New()
	keys, err := access.LoadKeys(t.Context(), e.store)
	if err != nil {
		t.Fatal(err)
	}
	other := capture.NewHandler(keys, ingest.NewWriter(e.store, 1, 100, 0, m), m)
	results(t, post(other, batch(event(id1)), "Authorization", "Bearer other_token"))
	if n := e.stored(t); n != 5 {
		t.Errorf("%d events stored after another project used the uuid, want 5", n)
	}
}

func TestAsksForRetryWhenDatabaseIsUnavailable(t *testing.T) {
	e := setup(t)
	e.store.Close()
	got := results(t, post(e.handler, batch(event(id1), event(id2, "event", `""`))))
	if got[id1] != (eventResult{Result: "retry", Details: "not_persisted"}) {
		t.Errorf("valid event: %+v", got[id1])
	}
	if got[id2] != (eventResult{Result: "drop", Details: "missing_event_name"}) {
		t.Errorf("invalid event: %+v", got[id2])
	}
}

// Browsers ask first whether a page of another site may send events, and hide an answer
// that doesn't say so.
func TestAcceptsOtherSites(t *testing.T) {
	w := httptest.NewRecorder()
	capture.Preflight(w, httptest.NewRequest("OPTIONS", capture.ShortPath, nil))
	allowed := strings.ToLower(w.Header().Get("Access-Control-Allow-Headers"))
	for _, header := range []string{"authorization", "content-type"} {
		if !strings.Contains(allowed, header) {
			t.Errorf("%s is not allowed: %q", header, allowed)
		}
	}
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Methods") != "POST" {
		t.Errorf("preflight = %d %v", w.Code, w.Header())
	}

	e := setup(t)
	stored, refused := post(e.handler, batch(event(id1))), post(e.handler, "", "Authorization", "Bearer nope")
	if stored.Code != http.StatusOK || refused.Code != http.StatusUnauthorized {
		t.Errorf("status = %d and %d, want 200 and 401", stored.Code, refused.Code)
	}
	for _, answer := range []*httptest.ResponseRecorder{w, stored, refused} {
		if got := answer.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("status %d allows %q, want *", answer.Code, got)
		}
	}
}

// With a limit on how long events are kept, ok must not be the answer to one that is over it.
func TestDropsEventsOverTheLimit(t *testing.T) {
	e := setup(t)
	e.handler.(*capture.Handler).KeepMonths = 2
	from := postgres.FirstKept(time.Now(), 2)
	event := func(id string, at time.Time) string {
		return fmt.Sprintf(`{"event": "view", "uuid": %q, "distinct_id": "ann", "timestamp": %q, "properties": {}}`, id, at.Format(time.RFC3339))
	}
	r := httptest.NewRequest("POST", capture.Path, strings.NewReader(`{"created_at": "2026-12-26T12:00:00Z", "batch": [`+
		event(id1, from.Add(-time.Second))+","+event(id2, from)+`]}`))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	want := `{"results":{"` + id1 + `":{"result":"drop","details":"event_too_old"},"` + id2 + `":{"result":"ok"}}}`
	var got, wanted any
	if json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(want), &wanted) != nil || fmt.Sprint(got) != fmt.Sprint(wanted) {
		t.Errorf("got %s, want %s", w.Body, want)
	}
}
