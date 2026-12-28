package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestServe(t *testing.T) {
	built := fstest.MapFS{
		"index.html":      {Data: []byte("the app")},
		"icon.svg":        {Data: []byte("<svg/>")},
		"assets/app-1.js": {Data: []byte("code")},
	}
	for _, c := range []struct {
		name, path, body, cache string
		status                  int
	}{
		{"start", "/", "the app", "no-cache", 200},
		{"index by name", "/index.html", "the app", "no-cache", 0},
		{"an address of the app", "/p/1/people/a%2Fb", "the app", "no-cache", 200},
		{"asset", "/assets/app-1.js", "code", "public, max-age=31536000, immutable", 200},
		{"asset of an older version", "/assets/app-0.js", "404", "", 404},
		{"directory", "/assets", "the app", "no-cache", 200},
		{"icon", "/icon.svg", "<svg/>", "", 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			serve(built).ServeHTTP(w, httptest.NewRequest("GET", c.path, nil))
			if c.status == 0 { // Go sends the name on to the directory
				if w.Code != 301 {
					t.Fatalf("status %d", w.Code)
				}
				return
			}
			if w.Code != c.status || !strings.Contains(w.Body.String(), c.body) || w.Header().Get("Cache-Control") != c.cache {
				t.Errorf("got %d %q, cache %q", w.Code, w.Body, w.Header().Get("Cache-Control"))
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Error("no content policy")
			}
		})
	}
}

func TestServeNotBuilt(t *testing.T) {
	w := httptest.NewRecorder()
	serve(fstest.MapFS{".gitkeep": {}}).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 404 || !strings.Contains(w.Body.String(), "make web") {
		t.Errorf("got %d %q", w.Code, w.Body)
	}
}
