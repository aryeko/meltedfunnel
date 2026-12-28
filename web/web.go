// Package web serves the dashboard's pages, which Vite builds from src into dist.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// The placeholder in dist lets the server build without Node.
//
//go:embed all:dist
var dist embed.FS

const notBuilt = "The pages are not built yet. Run make web, then build the server again. The API works without them.\n"

// policy allows only what this server sends. Nobody can put a page in a frame, to trick the admin into a click.
const policy = "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"

// Handler serves the pages.
func Handler() http.Handler {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the directory is part of the binary
	}
	return serve(files)
}

func serve(files fs.FS) http.Handler {
	server := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		name := strings.TrimPrefix(r.URL.Path, "/")
		info, err := fs.Stat(files, name)
		isFile := err == nil && !info.IsDir() && name != "index.html"
		switch {
		case isFile && strings.HasPrefix(name, "assets/"):
			h.Set("Cache-Control", "public, max-age=31536000, immutable") // the name changes with the content
			server.ServeHTTP(w, r)
		case isFile:
			server.ServeHTTP(w, r)
		case strings.HasPrefix(name, "assets/"):
			http.NotFound(w, r)
		default: // the browser app reads the address itself
			h.Set("Cache-Control", "no-cache")
			if _, err := fs.Stat(files, "index.html"); err != nil {
				http.Error(w, notBuilt, http.StatusNotFound)
				return
			}
			http.ServeFileFS(w, r, files, "index.html")
		}
	})
}
