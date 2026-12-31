package workspace_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
	"github.com/aryeko/meltedfunnel/internal/workspace"
)

const password = "correct horse"

type server struct {
	http.Handler
	store  *postgres.Store
	keys   *access.Keys
	cookie *http.Cookie
}

func setup(t *testing.T) *server {
	t.Helper()
	store, err := postgres.Open(t.Context(), postgrestest.NewDatabase(t), 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.EnsureProject(t.Context(), "Development", "token", "key"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateDemo(t.Context(), "Demo", "demo_key", postgres.Board{Name: "Board", Filters: []byte(`{}`)},
		func() []*postgres.Event { return nil }); err != nil {
		t.Fatal(err)
	}
	keys, err := access.LoadKeys(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	login, err := access.NewLogin(t.Context(), store, password)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", login.Start)
	workspace.NewHandler(store, &access.Access{Keys: keys, Login: login}).Register(mux)
	s := &server{Handler: mux, store: store, keys: keys}
	w := s.do("POST", "/api/login", `{"password":"`+password+`"}`)
	if len(w.Result().Cookies()) != 1 {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	s.cookie = w.Result().Cookies()[0]
	return s
}

func (s *server) do(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if s.cookie != nil {
		r.AddCookie(s.cookie)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// ask expects a status and returns the body, if there is one.
func (s *server) ask(t *testing.T, method, path, body string, status int) (got map[string]any) {
	t.Helper()
	w := s.do(method, path, body)
	if w.Code != status {
		t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, status)
	}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

func TestNeedsALogin(t *testing.T) {
	s := setup(t)
	s.cookie = nil
	for _, path := range []string{"/api/projects/", "/api/projects/1/keys/", "/api/projects/1/dashboards/", "/api/projects/1/dashboards/1/"} {
		s.ask(t, "GET", path, "", http.StatusUnauthorized)
	}
	s.ask(t, "POST", "/api/projects/", `{"name":"x"}`, http.StatusUnauthorized)
}

func TestProjectsAndKeys(t *testing.T) {
	s := setup(t)
	created := s.ask(t, "POST", "/api/projects/", `{"name":" My app "}`, http.StatusCreated)
	if created["name"] != "My app" || created["id"] != 3.0 {
		t.Errorf("created %v", created)
	}
	if id, ok := s.keys.Project(postgres.WriteKey, created["api_token"].(string)); !ok || id != 3 {
		t.Error("the new write key does not work at once")
	}
	projects := s.ask(t, "GET", "/api/projects/", "", http.StatusOK)["results"]
	if got := fmt.Sprint(projects); !strings.Contains(got, "is_demo:true name:Demo") || strings.Contains(got, "api_token") {
		t.Errorf("projects %v", got)
	}
	s.ask(t, "POST", "/api/projects/", `{"name":" "}`, http.StatusBadRequest)

	key := s.ask(t, "POST", "/api/projects/3/keys/", `{"kind":"read","name":"CI"}`, http.StatusCreated)
	value := key["value"].(string)
	if id, ok := s.keys.Project(postgres.ReadKey, value); !ok || id != 3 || !strings.HasSuffix(value, key["hint"].(string)) {
		t.Errorf("the new read key does not work: %v", key)
	}
	if _, ok := s.keys.Project(postgres.WriteKey, value); ok {
		t.Error("a read key can write")
	}
	if list := fmt.Sprint(s.ask(t, "GET", "/api/projects/3/keys/", "", http.StatusOK)); !strings.Contains(list, "count:2") || strings.Contains(list, value) {
		t.Errorf("keys %s", list)
	}
	write := s.ask(t, "POST", "/api/projects/3/keys/", `{"kind":"write","name":"App"}`, http.StatusCreated)
	if id, ok := s.keys.Project(postgres.WriteKey, write["value"].(string)); !ok || id != 3 {
		t.Errorf("the second write key does not work: %v", write)
	}
	path := fmt.Sprintf("keys/%v/", key["id"])
	s.ask(t, "DELETE", "/api/projects/1/"+path, "", http.StatusNotFound) // another project
	s.ask(t, "DELETE", "/api/projects/3/"+path, "", http.StatusNoContent)
	s.ask(t, "DELETE", "/api/projects/3/"+path, "", http.StatusNotFound)
	if _, ok := s.keys.Project(postgres.ReadKey, value); ok {
		t.Error("the revoked key still works")
	}
	s.ask(t, "POST", "/api/projects/3/keys/", `{"kind":"admin","name":"x"}`, http.StatusBadRequest)
	s.ask(t, "POST", "/api/projects/9/keys/", `{"kind":"read","name":"x"}`, http.StatusNotFound)
	s.ask(t, "POST", "/api/projects/2/keys/", `{"kind":"write","name":"x"}`, http.StatusBadRequest) // the demo
}

// A request can end between the change in the database and the one in memory.
func TestRevokingAgainEndsTheKey(t *testing.T) {
	s := setup(t)
	key := s.ask(t, "POST", "/api/projects/1/keys/", `{"kind":"read","name":"CI"}`, http.StatusCreated)
	if err := s.store.RevokeKey(t.Context(), 1, int64(key["id"].(float64))); err != nil {
		t.Fatal(err)
	}
	s.ask(t, "DELETE", fmt.Sprintf("/api/projects/1/keys/%v/", key["id"]), "", http.StatusNotFound)
	if _, ok := s.keys.Project(postgres.ReadKey, key["value"].(string)); ok {
		t.Error("the revoked key still works")
	}
}

func TestBoardsHoldAtMost50Charts(t *testing.T) {
	s := setup(t)
	const trend = `{"kind":"TrendsQuery","series":[{"kind":"EventsNode","event":"view","math":"total"}]}`
	board := func(charts, status int) map[string]any {
		t.Helper()
		tiles := strings.Repeat(`,{"insight":{"name":"Views","query":`+trend+`}}`, charts)[1:]
		return s.ask(t, "POST", "/api/projects/1/dashboards/", `{"name":"Full","filters":{"date_from":"-28d"},"tiles":[`+tiles+`]}`, status)
	}
	board(51, http.StatusBadRequest)
	board(50, http.StatusCreated)
	chart := fmt.Sprintf(`{"name":"One more","query":%s,"dashboards":[%v]}`, trend, board(49, http.StatusCreated)["id"])
	s.ask(t, "POST", "/api/projects/1/insights/", chart, http.StatusCreated)
	s.ask(t, "POST", "/api/projects/1/insights/", chart, http.StatusBadRequest)

	boards := s.ask(t, "GET", "/api/projects/1/dashboards/", "", http.StatusOK)["results"].([]any)
	if len(boards) != 2 { // the refused one was not stored
		t.Errorf("%d boards, want 2", len(boards))
	}
}

func TestBoardsAndCharts(t *testing.T) {
	s := setup(t)
	const trend = `{"kind":"TrendsQuery","series":[{"kind":"EventsNode","event":"view","math":"total"}]}`
	board := s.ask(t, "POST", "/api/projects/1/dashboards/", `{"name":"Mine","filters":{"date_from":"-28d"},
		"tiles":[{"insight":{"name":"Views","query":`+trend+`}}]}`, http.StatusCreated)
	if got := fmt.Sprint(board); !strings.Contains(got, "name:Views") || !strings.Contains(got, "date_from:-28d") {
		t.Errorf("board %v", got)
	}
	path := fmt.Sprintf("dashboards/%v/", board["id"])
	chart := s.ask(t, "POST", "/api/projects/1/insights/", fmt.Sprintf(`{"name":"Again","query":%s,"dashboards":[%v]}`, trend, board["id"]), http.StatusCreated)
	chartPath := fmt.Sprintf("insights/%v/", chart["id"])
	renamed := s.ask(t, "PATCH", "/api/projects/1/"+chartPath, `{"name":"Renamed"}`, http.StatusOK)
	if renamed["name"] != "Renamed" || renamed["query"] == nil {
		t.Errorf("chart %v", renamed)
	}
	changed := s.ask(t, "PATCH", "/api/projects/1/"+path, `{"filters":{"date_from":"-12w"}}`, http.StatusOK)
	if got := fmt.Sprint(changed); changed["name"] != "Mine" || !strings.Contains(got, "-12w") || strings.Count(got, "insight:") != 2 {
		t.Errorf("board %v", got)
	}

	// Another project can neither see nor change them.
	for _, p := range []string{path, chartPath} {
		s.ask(t, "GET", "/api/projects/2/"+p, "", http.StatusNotFound)
		s.ask(t, "PATCH", "/api/projects/2/"+p, `{"name":"x"}`, http.StatusNotFound)
		s.ask(t, "DELETE", "/api/projects/2/"+p, "", http.StatusNotFound)
	}
	s.ask(t, "POST", "/api/projects/2/insights/", fmt.Sprintf(`{"name":"x","query":%s,"dashboards":[%v]}`, trend, board["id"]), http.StatusNotFound)

	for _, body := range []string{
		`{"name":"x"}`,
		`{"name":"","filters":{"date_from":"-28d"}}`,
		`{"name":"x","filters":{"date_from":"yesterday"}}`,
		`{"name":"x","filters":{"date_from":"-28d"},"tiles":[{"insight":{"name":"x","query":{}}}]}`,
		`{"name":"x","filters":{"date_from":"-28d"},"color":"red"}`,
	} {
		s.ask(t, "POST", "/api/projects/1/dashboards/", body, http.StatusBadRequest)
	}
	s.ask(t, "PATCH", "/api/projects/1/"+chartPath, `{"query":{"kind":"EventsQuery"}}`, http.StatusBadRequest)
	s.ask(t, "POST", "/api/projects/1/insights/", `{"name":"x","query":`+trend+`}`, http.StatusBadRequest)
	s.ask(t, "POST", "/api/projects/9/dashboards/", `{"name":"x","filters":{"date_from":"-28d"}}`, http.StatusNotFound)

	s.ask(t, "DELETE", "/api/projects/1/"+chartPath, "", http.StatusNoContent)
	s.ask(t, "DELETE", "/api/projects/1/"+path, "", http.StatusNoContent)
	s.ask(t, "GET", "/api/projects/1/"+path, "", http.StatusNotFound)
	s.ask(t, "GET", "/api/projects/1/dashboards/x/", "", http.StatusNotFound)
}

func TestDeletesPeople(t *testing.T) {
	s := setup(t)
	const path = "/api/projects/1/persons/"
	accepted := s.ask(t, "POST", path+"bulk_delete/", `{"distinct_ids":["b","a","b"],"delete_events":true}`, http.StatusAccepted)
	if accepted["status"] != "pending" || accepted["distinct_ids"] != 2.0 {
		t.Errorf("accepted %v", accepted)
	}
	for _, body := range []string{
		`{"distinct_ids":["a"]}`,
		`{"distinct_ids":["a"],"delete_events":false}`,
		`{"distinct_ids":[],"delete_events":true}`,
		`{"distinct_ids":[""],"delete_events":true}`,
		`{"distinct_ids":["` + strings.Repeat("a", 201) + `"],"delete_events":true}`,
		`{"distinct_ids":["a` + strings.Repeat(`","a`, 1000) + `"],"delete_events":true}`,
		`{"ids":["a"],"delete_events":true}`,
	} {
		s.ask(t, "POST", path+"bulk_delete/", body, http.StatusBadRequest)
	}
	s.ask(t, "POST", "/api/projects/99/persons/bulk_delete/", `{"distinct_ids":["a"],"delete_events":true}`, http.StatusNotFound)

	key := s.ask(t, "POST", "/api/projects/1/keys/", `{"kind":"delete","name":"Our server"}`, http.StatusCreated)["value"].(string)
	s.cookie = nil
	with := func(method, path, key string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(`{"distinct_ids":["c"],"delete_events":true}`))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	for _, tt := range []struct {
		method, path, key string
		want              int
	}{
		{"POST", path + "bulk_delete/", key, http.StatusAccepted},
		{"GET", path + "deletion_status/", key, http.StatusOK},
		{"POST", "/api/projects/2/persons/bulk_delete/", key, http.StatusForbidden},
		{"GET", "/api/projects/1/keys/", key, http.StatusUnauthorized},
		{"POST", path + "bulk_delete/", "key", http.StatusUnauthorized},   // it can read
		{"POST", path + "bulk_delete/", "token", http.StatusUnauthorized}, // it can write
		{"POST", path + "bulk_delete/", "", http.StatusUnauthorized},
	} {
		if got := with(tt.method, tt.path, tt.key); got != tt.want {
			t.Errorf("%s %s: got %d, want %d", tt.method, tt.path, got, tt.want)
		}
	}
	if _, ok := s.keys.Project(postgres.ReadKey, key); ok {
		t.Error("a delete key can read")
	}
	list, err := s.store.Deletions(t.Context(), 1, 10)
	if err != nil || len(list) != 2 || list[0].IDs != 1 {
		t.Errorf("deletions %+v (%v)", list, err)
	}
}
