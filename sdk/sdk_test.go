package sdk

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestServe(t *testing.T) {
	h := serve(fstest.MapFS{"mf.js": {Data: []byte("code")}})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", Path, nil))
	if w.Code != 200 || w.Body.String() != "code" || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("got %d %q %v", w.Code, w.Body, w.Header())
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Cache-Control") != "public, max-age=3600" {
		t.Errorf("headers = %v", w.Header())
	}

	// Once the hour is over, a browser asks whether the script changed.
	again := httptest.NewRequest("GET", Path, nil)
	again.Header.Set("If-None-Match", w.Header().Get("ETag"))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, again)
	if w.Code != 304 {
		t.Errorf("unchanged script: status %d, want 304", w.Code)
	}
}

func TestServeNotBuilt(t *testing.T) {
	w := httptest.NewRecorder()
	serve(fstest.MapFS{".gitkeep": {}}).ServeHTTP(w, httptest.NewRequest("GET", Path, nil))
	if w.Code != 404 || !strings.Contains(w.Body.String(), "make web") {
		t.Errorf("got %d %q", w.Code, w.Body)
	}
}
