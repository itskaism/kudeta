// SPDX-License-Identifier: AGPL-3.0-or-later
// Embedded-frontend handler, compiled only with -tags embedui.

//go:build embedui

package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// webuiDist carries the static frontend export (produced by
// `cd web && npm run build:static` and copied to server/webui/dist) into the
// binary. The `all:` prefix is needed because Next's asset directory starts
// with an underscore, which plain embed patterns skip.
//
//go:embed all:webui/dist
var webuiDist embed.FS

type cachedGzipAsset struct {
	data        []byte
	contentType string
	skip        bool
}

// embeddedGzipCache memoizes gzipped bytes for immutable /_next/static/* assets
// so repeated requests do not re-compress JS/CSS on CPU.
type embeddedGzipCache struct {
	mu      sync.RWMutex
	entries map[string]cachedGzipAsset
}

func newEmbeddedGzipCache() *embeddedGzipCache {
	return &embeddedGzipCache{entries: make(map[string]cachedGzipAsset)}
}

func (c *embeddedGzipCache) getOrBuild(fsys fs.FS, name string) (cachedGzipAsset, bool) {
	if c == nil {
		return cachedGzipAsset{}, false
	}
	c.mu.RLock()
	entry, ok := c.entries[name]
	c.mu.RUnlock()
	if ok {
		return entry, !entry.skip
	}

	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return cachedGzipAsset{}, false
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = http.DetectContentType(raw)
	}
	built := cachedGzipAsset{contentType: ct, skip: true}
	if len(raw) >= 256 && isCompressibleContentType(ct) {
		var buf bytes.Buffer
		gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
		if err == nil {
			if _, wErr := gz.Write(raw); wErr == nil && gz.Close() == nil && buf.Len() < len(raw) {
				built = cachedGzipAsset{data: buf.Bytes(), contentType: ct, skip: false}
			}
		}
	}

	c.mu.Lock()
	if existing, exists := c.entries[name]; exists {
		c.mu.Unlock()
		return existing, !existing.skip
	}
	c.entries[name] = built
	c.mu.Unlock()
	return built, !built.skip
}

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
	gzCache := newEmbeddedGzipCache()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		// In order: the file itself (_next assets, favicon), the exported
		// trailing-slash route, the sibling .html, then the SPA fallback.
		for _, cand := range []string{p, p + "/index.html", p + ".html"} {
			if serveFileIfExists(w, r, root, cand, etags, gzCache) {
				return
			}
		}
		serveEmbeddedFileWithCache(w, r, root, "index.html", etags, gzCache)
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
func serveFileIfExists(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string, gzCache *embeddedGzipCache) bool {
	info, err := fs.Stat(fsys, name)
	if err != nil || info.IsDir() {
		return false
	}
	serveEmbeddedFileWithCache(w, r, fsys, name, etags, gzCache)
	return true
}

func serveEmbeddedFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string) {
	serveEmbeddedFileWithCache(w, r, fsys, name, etags, nil)
}

func serveEmbeddedFileWithCache(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string, gzCache *embeddedGzipCache) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	immutable := strings.HasPrefix(name, "_next/static/")
	if immutable {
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
	if immutable && gzCache != nil && r.Method == http.MethodGet && r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		if asset, ok := gzCache.getOrBuild(fsys, name); ok {
			if asset.contentType != "" {
				w.Header().Set("Content-Type", asset.contentType)
			}
			w.Header().Set("Content-Encoding", "gzip")
			if !strings.Contains(strings.ToLower(w.Header().Get("Vary")), "accept-encoding") {
				w.Header().Add("Vary", "Accept-Encoding")
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(asset.data)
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
