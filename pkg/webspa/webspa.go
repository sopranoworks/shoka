// Package webspa serves a compiled single-page-application bundle from an
// embedded (or any) fs.FS, falling back to the index document for request
// paths that do not resolve to a real asset so the SPA's client-side routes
// still load.
//
// It was promoted (2026-07-22, D7) from the SPA static-serve fallback block
// that was duplicated line-for-line in Shoka's cmd/shoka setupWebHandler,
// GitCote's cmd/gitcote setupWebHandler, and Rohrpost's internal/web
// spaHandler — each stuck in a non-importable location (package main /
// internal/). This is the one shared, correct implementation the whole service
// family adopts. The surrounding auth-gated mux routing is genuinely
// service-specific and is deliberately NOT part of this package: callers wrap
// Handler with whatever routing, tracing, and auth they need (e.g. Shoka's
// reqtrace.Route, GitCote's git Smart-HTTP check).
package webspa

import (
	"io/fs"
	"net/http"
	"strings"
)

// Handler serves static files from fsys, falling back to "/" (the index
// document, conventionally index.html) for any request path that does not
// resolve to a real file — so a single-page application's client-side routes
// load correctly instead of 404ing.
//
// The empty path and any path whose asset exists are served directly by the
// underlying http.FileServer; a path with no matching asset is rewritten to
// "/" before serving. The existence probe closes the file handle it opens: the
// earlier hand-copied variants in Shoka and GitCote discarded it without
// Close (harmless for an embed.FS, whose files hold no OS descriptor, but
// incorrect for an arbitrary fs.FS) — this promotion standardizes on the
// closing form.
func Handler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			fileServer.ServeHTTP(w, r)
			return
		}
		if f, err := fsys.Open(p); err != nil {
			r.URL.Path = "/" // SPA fallback → index document
		} else {
			_ = f.Close()
		}
		fileServer.ServeHTTP(w, r)
	})
}
