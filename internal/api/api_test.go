package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An unexpected error can hold SQL, addresses or passwords, so the answer must not show it.
func TestHidesUnexpectedErrors(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, errors.New("dial postgres://admin:secret@db"))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), "the request failed") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	WriteError(w, fmt.Errorf("board: %w", NotFound("board")))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "there is no such board") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}
