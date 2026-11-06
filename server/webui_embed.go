// SPDX-License-Identifier: AGPL-3.0-or-later
// Embedded-frontend handler, compiled only with -tags embedui.

//go:build embedui

package server

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// webuiDist carries the static frontend export (produced by
// `cd web && npm run build:static` and copied to server/webui/dist) into the
// binary. The `all:` prefix is needed because Next's asset directory starts
// with an underscore, which plain embed patterns skip.
//
//go:embed all:webui/dist
var webuiDist embed.FS

// webuiHandler serves the embedded SPA without JWT checks (auth lives in the
// client and behind /api). It tries the request path, the route's index.html,
// and a .html sibling, then falls back to the root index.html so client-side
// routing owns unknown paths.
func (s *Server) webuiHandler() http.Handler {
	root, err := fs.Sub(webuiDist, "webui/dist")
	if err != nil {
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		// In order: the file itself (_next assets, favicon), the exported
		// trailing-slash route, the sibling .html, then the SPA fallback.
		for _, cand := range []string{p, p + "/index.html", p + ".html"} {
			if serveFileIfExists(w, r, root, cand) {
				return
			}
		}
		http.ServeFileFS(w, r, root, "index.html")
	})
}

// serveFileIfExists reports whether name is a regular file in fsys and, if so,
// serves it.
func serveFileIfExists(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) bool {
	info, err := fs.Stat(fsys, name)
	if err != nil || info.IsDir() {
		return false
	}
	http.ServeFileFS(w, r, fsys, name)
	return true
}
