package access

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

func open(t *testing.T) *postgres.Store {
	t.Helper()
	store, err := postgres.Open(t.Context(), postgrestest.NewDatabase(t), 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

func newLogin(t *testing.T, store *postgres.Store, password string) *Login {
	t.Helper()
	l, err := NewLogin(t.Context(), store, password)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func start(l *Login, password string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	l.Start(w, httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"password":"`+password+`"}`)))
	return w
}

func with(c *http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/api/projects/", nil)
	r.AddCookie(c)
	return r
}

func TestSessions(t *testing.T) {
	store := open(t)
	l := newLogin(t, store, "first password")
	if w := start(l, "another password"); w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	w := start(l, "first password")
	if w.Code != http.StatusOK {
		t.Fatalf("right password: %d %s", w.Code, w.Body)
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Secure {
		t.Errorf("cookie %v", c)
	}
	if !l.Active(with(c)) || l.Active(with(&http.Cookie{Name: cookieName, Value: "x"})) || l.Active(httptest.NewRequest("GET", "/", nil)) {
		t.Error("only the cookie must open the session")
	}
	// It survives a restart, with the same password or without one in the settings.
	for _, password := range []string{"first password", ""} {
		if !newLogin(t, store, password).Active(with(c)) {
			t.Errorf("no session after a restart with %q", password)
		}
	}
	l.now = func() time.Time { return time.Now().Add(sessionTime + time.Minute) }
	if l.Active(with(c)) {
		t.Error("the session never ends")
	}
	l.now = time.Now
	if changed := newLogin(t, store, "second password"); changed.Active(with(c)) {
		t.Error("the session survived a new password")
	}

	c = start(l, "second password").Result().Cookies()[0]
	out := httptest.NewRecorder()
	l.End(out, with(c))
	if out.Code != http.StatusNoContent || l.Active(with(c)) || newLogin(t, store, "").Active(with(c)) {
		t.Error("the session is still active after logging out")
	}
}

func TestGuessingIsSlow(t *testing.T) {
	l := newLogin(t, open(t), "first password")
	now := time.Now().Truncate(time.Minute)
	l.now = func() time.Time { return now }
	for range maxFailures {
		if w := start(l, "guess guess"); w.Code != http.StatusUnauthorized {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if w := start(l, "first password"); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("after too many guesses: %d", w.Code)
	}
	now = now.Add(time.Minute)
	if w := start(l, "first password"); w.Code != http.StatusOK {
		t.Errorf("a minute later: %d", w.Code)
	}
}

func TestMakesUpAPassword(t *testing.T) {
	store := open(t)
	newLogin(t, store, "")
	first, err := store.Password(t.Context())
	if err != nil || first == "" {
		t.Fatalf("%q %v", first, err)
	}
	newLogin(t, store, "")
	if again, _ := store.Password(t.Context()); again != first {
		t.Error("a restart made up another password")
	}
	if _, err := NewLogin(t.Context(), store, "short"); err == nil {
		t.Error("a short password was accepted")
	}
}

// A session opens every project, and a key only its own.
func TestReader(t *testing.T) {
	store := open(t)
	if err := store.EnsureProject(t.Context(), "One", "token", "key"); err != nil {
		t.Fatal(err)
	}
	keys, err := LoadKeys(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	a := &Access{Keys: keys, Login: newLogin(t, store, "first password")}
	c := start(a.Login, "first password").Result().Cookies()[0]
	ask := func(project, key string, cookie bool) bool {
		r := httptest.NewRequest("GET", "/", nil)
		if cookie {
			r = with(c)
		}
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		r.SetPathValue("project_id", project)
		_, err := a.Reader(r)
		return err == nil
	}
	for _, tt := range []struct {
		project, key string
		cookie, want bool
	}{
		{"1", "key", false, true}, {"1", "token", false, false}, {"2", "key", false, false}, {"1", "", false, false},
		{"1", "", true, true}, {"2", "", true, true}, {"x", "", true, false}, {"2", "key", true, false},
	} {
		if got := ask(tt.project, tt.key, tt.cookie); got != tt.want {
			t.Errorf("%+v: got %v", tt, got)
		}
	}
}
