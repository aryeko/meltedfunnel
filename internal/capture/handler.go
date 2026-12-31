// Package capture accepts events over HTTP. It follows a subset of PostHog's
// capture v1 API: https://posthog.com/docs/api/capture-v1
package capture

import (
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/ingest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Path is where the handler is served. ShortPath is the same for browsers: lists that ad
// blockers use match "/analytics/event" on every site.
const (
	Path      = "/i/v1/analytics/events"
	ShortPath = "/i/v1/e"
)

const maxBodyBytes = 10 << 20

// Results an event can have. "ok" means it is committed, by
// this request or an earlier one with the same uuid and timestamp.
const (
	resultOK    = "ok"
	resultDrop  = "drop"
	resultRetry = "retry"
)

type result struct {
	Result            string `json:"result"`
	Details           string `json:"details,omitempty"`
	DuplicatesDropped int    `json:"duplicates_dropped,omitzero"`
}

// add records what happened to one event. The answer has one result per uuid, so events
// that share a uuid but not a timestamp show the worst of theirs.
func (r *result) add(outcome, details string) {
	severity := map[string]int{resultOK: 1, resultDrop: 2, resultRetry: 3}
	if severity[outcome] > severity[r.Result] {
		r.Result, r.Details = outcome, details
	}
}

// Handler answers capture requests.
type Handler struct {
	// KeepMonths is how many months are kept, without the current one, or 0 for all.
	KeepMonths int

	writer  *ingest.Writer
	keys    *access.Keys
	metrics *metrics.Metrics
}

// NewHandler returns a handler that stores events with writer.
func NewHandler(keys *access.Keys, writer *ingest.Writer, m *metrics.Metrics) *Handler {
	return &Handler{writer: writer, keys: keys, metrics: m}
}

// Preflight tells a browser that pages of every site may send events here. That is safe
// because a request needs a write key and never uses the admin's session.
func Preflight(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "POST")
	// The PostHog headers are ignored, but its SDKs send them.
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, PostHog-Sdk-Info, "+
		"PostHog-Request-Id, PostHog-Attempt, PostHog-Request-Timestamp")
	h.Set("Access-Control-Max-Age", "86400") // a day, or less where the browser has its own limit
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	receivedAt := time.Now()
	w.Header().Set("Access-Control-Allow-Origin", "*") // also on errors, so that a page can read them

	projectID, reqErr := h.authenticate(r)
	if reqErr != nil {
		writeError(w, reqErr)
		return
	}
	body, reqErr := readBody(w, r)
	if reqErr != nil {
		writeError(w, reqErr)
		return
	}
	h.metrics.ObserveStage(metrics.StageRead, receivedAt)

	start := time.Now()
	b, reqErr := parse(body)
	h.metrics.ObserveStage(metrics.StageValidate, start)
	if reqErr != nil {
		writeError(w, reqErr)
		return
	}

	for i := range b.events {
		b.events[i].ProjectID = projectID
		b.events[i].ReceivedAt = receivedAt
	}
	// Storing one that is deleted again within the hour would break the promise of ok.
	firstKept := postgres.FirstKept(receivedAt, h.KeepMonths)
	b.events = slices.DeleteFunc(b.events, func(e postgres.Event) bool {
		if !e.Expired(firstKept) {
			return false
		}
		b.results[e.UUID].add(resultDrop, "event_too_old")
		return true
	})
	var lastErr error
	failed := 0
	for i, err := range h.writer.Write(r.Context(), b.events) {
		res := b.results[b.events[i].UUID]
		switch {
		case err == nil:
			res.add(resultOK, "")
		case errors.Is(err, postgres.ErrUnstorable):
			res.add(resultDrop, "malformed_event_properties")
		default:
			res.add(resultRetry, "not_persisted")
			lastErr = err
			failed++
		}
	}
	if failed > 0 {
		slog.Error("events not stored", "count", failed, "last_error", lastErr)
	}
	for _, res := range b.results {
		h.metrics.CountEvent(res.Result)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": b.results})
}

func (h *Handler) authenticate(r *http.Request) (int64, *requestError) {
	header := r.Header.Get("Authorization")
	if header == "" {
		return 0, &requestError{http.StatusUnauthorized, "missing_authorization", "the Authorization header is missing"}
	}
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return 0, badRequest("invalid_header_value", "Authorization must be Bearer <project token>")
	}
	// PostHog answers ok for an unknown token and stores nothing. Here that would
	// acknowledge events that are lost.
	id, ok := h.keys.Project(postgres.WriteKey, token)
	if !ok {
		return 0, &requestError{http.StatusUnauthorized, "invalid_api_token", "the project token is not valid"}
	}
	return id, nil
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, *requestError) {
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		return nil, &requestError{http.StatusUnsupportedMediaType, "unsupported_content_type",
			"Content-Type must be application/json"}
	}
	if r.Header.Get("Content-Encoding") != "" {
		return nil, &requestError{http.StatusUnsupportedMediaType, "unsupported_encoding",
			"compressed bodies are not supported yet"}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		return nil, &requestError{http.StatusRequestEntityTooLarge, "request_too_large", "the body is over 10 MB"}
	}
	if err != nil {
		return nil, &requestError{http.StatusRequestTimeout, "request_timeout", "the body could not be read in full"}
	}
	return body, nil
}

func writeError(w http.ResponseWriter, e *requestError) {
	writeJSON(w, e.status, map[string]string{"error": e.code, "error_description": e.description})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.MarshalWrite(w, body); err != nil {
		slog.Debug("response not sent", "error", err)
	}
}
