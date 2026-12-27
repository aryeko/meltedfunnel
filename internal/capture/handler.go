// Package capture accepts events over HTTP. It follows a subset of PostHog's
// capture v1 API: https://posthog.com/docs/api/capture-v1
package capture

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/aryeko/meltedfunnel/internal/ingest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Path is where the handler is served.
const Path = "/i/v1/analytics/events"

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
	writer   *ingest.Writer
	projects map[[sha256.Size]byte]int64
	metrics  *metrics.Metrics
}

// NewHandler loads the projects once, so checking a token costs no query.
func NewHandler(ctx context.Context, store *postgres.Store, writer *ingest.Writer, m *metrics.Metrics) (*Handler, error) {
	projects, err := store.ProjectsByToken(ctx)
	if err != nil {
		return nil, err
	}
	return &Handler{writer: writer, projects: projects, metrics: m}, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	receivedAt := time.Now()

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
	id, ok := h.projects[sha256.Sum256([]byte(token))]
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
