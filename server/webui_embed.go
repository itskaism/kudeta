// SPDX-License-Identifier: AGPL-3.0-or-later
// Embedded-frontend handler, compiled only with -tags embedui.

//go:build embedui

package server

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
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
	etags := buildEmbeddedETags(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		// In order: the file itself (_next assets, favicon), the exported
		// trailing-slash route, the sibling .html, then the SPA fallback.
		for _, cand := range []string{p, p + "/index.html", p + ".html"} {
			if serveFileIfExists(w, r, root, cand, etags) {
				return
			}
		}
		serveEmbeddedFile(w, r, root, "index.html", etags)
	})
}

func buildEmbeddedETags(fsys fs.FS) map[string]string {
	tags := make(map[string]string)
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		tags[p] = `W/"` + hex.EncodeToString(sum[:12]) + `"`
		return nil
	})
	return tags
}

// serveFileIfExists reports whether name is a regular file in fsys and, if so,
// serves it with immutable caching for hashed Next assets and ETag validation.
func serveFileIfExists(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string) bool {
	info, err := fs.Stat(fsys, name)
	if err != nil || info.IsDir() {
		return false
	}
	serveEmbeddedFile(w, r, fsys, name, etags)
	return true
}

func serveEmbeddedFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	if strings.HasPrefix(name, "_next/static/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if tag, ok := etags[name]; ok {
		w.Header().Set("ETag", tag)
		if ifNoneMatchMatches(r.Header.Get("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	http.ServeFileFS(w, r, fsys, name)
}

func ifNoneMatchMatches(header, tag string) bool {
	if header == "" {
		return false
	}
	if strings.TrimSpace(header) == "*" {
		return true
	}
	norm := strings.TrimPrefix(tag, "W/")
	for _, candidate := range strings.Split(header, ",") {
		c := strings.TrimSpace(candidate)
		if c == tag || strings.TrimPrefix(c, "W/") == norm {
			return true
		}
	}
	return false
}
