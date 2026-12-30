// Package sdk serves the script that sends events from a website, which build.mjs makes from src.
package sdk

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
)

// The placeholder in dist lets the server build without Node.
//
//go:embed all:dist
var dist embed.FS

const notBuilt = "The script is not built yet. Run make web, then build the server again.\n"

// Path is where the script is served.
const Path = "/mf.js"

// Handler serves the script to pages of every site.
func Handler() http.Handler {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the directory is part of the binary
	}
	return serve(files)
}

func serve(files fs.FS) http.Handler {
	script, err := fs.ReadFile(files, "mf.js")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, notBuilt, http.StatusNotFound)
		})
	}
	tag := fmt.Sprintf(`"%x"`, sha256.Sum256(script))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Cross-Origin-Resource-Policy", "cross-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "public, max-age=3600") // the name stays the same after an upgrade
		h.Set("ETag", tag)
		http.ServeFileFS(w, r, files, "mf.js")
	})
}
