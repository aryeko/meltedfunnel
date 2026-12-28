package access

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aryeko/meltedfunnel/internal/api"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	cookieName  = "meltedfunnel_session"
	sessionTime = 30 * 24 * time.Hour

	minPassword = 8
	iterations  = 600_000 // OWASP's advice for PBKDF2 with SHA-256
	saltBytes   = 16

	// After this many wrong passwords in a minute, nobody can log in until the next one.
	maxFailures = 10
)

// Login knows the admin's password and who is logged in. It keeps the sessions in memory
// too, so checking one costs no query.
type Login struct {
	store *postgres.Store
	now   func() time.Time

	mu       sync.RWMutex
	sessions map[[sha256.Size]byte]time.Time // when each one ends

	checking sync.Mutex // one password at a time, because each check is slow on purpose
	minute   time.Time
	failures int
}

// NewLogin sets the admin's password. If it is empty, the stored one stays, and if there is
// none, it makes one up and writes it to the log.
func NewLogin(ctx context.Context, store *postgres.Store, password string) (*Login, error) {
	if password != "" && len(password) < minPassword {
		return nil, fmt.Errorf("ADMIN_PASSWORD needs at least %d characters", minPassword)
	}
	madeUp := ""
	err := store.SetPassword(ctx, func(stored string) (string, error) {
		switch {
		case password == "" && stored != "", password != "" && matches(password, stored):
			return stored, nil
		case password == "":
			madeUp = rand.Text()
			return hash(madeUp)
		}
		return hash(password)
	})
	if err != nil {
		return nil, fmt.Errorf("set the admin password: %w", err)
	}
	if madeUp != "" {
		slog.Warn("this password for the dashboard is shown only once; set ADMIN_PASSWORD to choose another", "password", madeUp)
	}
	sessions, err := store.Sessions(ctx)
	return &Login{store: store, now: time.Now, sessions: sessions}, err
}

// Start checks the password in the body and starts a session.
func (l *Login) Start(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := api.Read(w, r, &body); err != nil {
		api.WriteError(w, err)
		return
	}
	if err := l.check(r.Context(), body.Password); err != nil {
		if e, ok := errors.AsType[*api.Error](err); ok && e.Status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "60")
		}
		api.WriteError(w, err)
		return
	}
	token := rand.Text() + rand.Text()
	tokenHash, expires := sha256.Sum256([]byte(token)), l.now().Add(sessionTime)
	if err := l.store.CreateSession(r.Context(), tokenHash, expires); err != nil {
		api.WriteError(w, err)
		return
	}
	l.mu.Lock()
	for old, end := range l.sessions {
		if !l.now().Before(end) {
			delete(l.sessions, old)
		}
	}
	l.sessions[tokenHash] = expires
	l.mu.Unlock()
	http.SetCookie(w, cookie(r, token, int(sessionTime/time.Second)))
	api.Write(w, http.StatusOK, map[string]bool{"success": true})
}

// End ends the session of the request, if it has one.
func (l *Login) End(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		tokenHash := sha256.Sum256([]byte(c.Value))
		if err := l.store.DeleteSession(r.Context(), tokenHash); err != nil {
			api.WriteError(w, err)
			return
		}
		l.mu.Lock()
		delete(l.sessions, tokenHash)
		l.mu.Unlock()
	}
	http.SetCookie(w, cookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

func cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: cookieName, Value: value, MaxAge: maxAge, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		// Without HTTPS a browser would drop a secure cookie. A proxy says if it has it.
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	}
}

// Active reports whether the request belongs to someone who is logged in.
func (l *Login) Active(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.now().Before(l.sessions[sha256.Sum256([]byte(c.Value))])
}

// check compares a password with the stored one.
func (l *Login) check(ctx context.Context, password string) error {
	l.checking.Lock()
	defer l.checking.Unlock()
	if minute := l.now().Truncate(time.Minute); !minute.Equal(l.minute) {
		l.minute, l.failures = minute, 0
	}
	if l.failures >= maxFailures {
		return &api.Error{Status: http.StatusTooManyRequests, Kind: "throttled_error", Code: "throttled",
			Detail: "too many wrong passwords: try again in a minute"}
	}
	stored, err := l.store.Password(ctx)
	if err != nil {
		return err
	}
	if !matches(password, stored) {
		l.failures++
		return &api.Error{Status: http.StatusUnauthorized, Kind: "authentication_error", Code: "invalid_credentials",
			Detail: "the password is not right"}
	}
	return nil
}

// hash returns a random salt and the PBKDF2 key of the password with it.
func hash(password string) (string, error) {
	salt := make([]byte, saltBytes)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	return base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key), err
}

func matches(password, stored string) bool {
	salt, key, _ := strings.Cut(stored, "$")
	saltBytes, err := base64.RawStdEncoding.DecodeString(salt)
	want, err2 := base64.RawStdEncoding.DecodeString(key)
	if err != nil || err2 != nil || len(want) != sha256.Size {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, saltBytes, iterations, sha256.Size)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
