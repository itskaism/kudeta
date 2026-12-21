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

	"github.com/andybalholm/brotli"
)

// webuiDist carries the static frontend export (produced by
// `cd web && npm run build:static` and copied to server/webui/dist) into the
// binary. The `all:` prefix is needed because Next's asset directory starts
// with an underscore, which plain embed patterns skip.
//
//go:embed all:webui/dist
var webuiDist embed.FS

// brotliStaticQuality balances cold-build latency with ~18-22% smaller chunks
// than gzip for immutable Next.js static bundles.
const brotliStaticQuality = 5

type cachedStaticAsset struct {
	contentType string
	brData      []byte
	brBuilt     bool
	brSkip      bool
	gzipData    []byte
	gzipBuilt   bool
	gzipSkip    bool
}

// embeddedStaticCache memoizes Brotli and gzip payloads for immutable
// /_next/static/* assets so repeated requests serve straight from memory.
type embeddedStaticCache struct {
	mu      sync.RWMutex
	entries map[string]*cachedStaticAsset
}

func newEmbeddedStaticCache() *embeddedStaticCache {
	return &embeddedStaticCache{entries: make(map[string]*cachedStaticAsset)}
}

func (c *embeddedStaticCache) getOrBuild(fsys fs.FS, name, encoding string) ([]byte, string, bool) {
	if c == nil || (encoding != "br" && encoding != "gzip") {
		return nil, "", false
	}
	c.mu.RLock()
	entry := c.entries[name]
	if entry != nil {
		if encoding == "br" && entry.brBuilt {
			data, ct, ok := entry.brData, entry.contentType, !entry.brSkip
			c.mu.RUnlock()
			return data, ct, ok
		}
		if encoding == "gzip" && entry.gzipBuilt {
			data, ct, ok := entry.gzipData, entry.contentType, !entry.gzipSkip
			c.mu.RUnlock()
			return data, ct, ok
		}
	}
	c.mu.RUnlock()

	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, "", false
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = http.DetectContentType(raw)
	}

	var encoded []byte
	skip := true
	if len(raw) >= 256 && isCompressibleContentType(ct) {
		var buf bytes.Buffer
		switch encoding {
		case "br":
			bw := brotli.NewWriterLevel(&buf, brotliStaticQuality)
			if _, wErr := bw.Write(raw); wErr == nil && bw.Close() == nil && buf.Len() < len(raw) {
				encoded = buf.Bytes()
				skip = false
			}
		case "gzip":
			gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
			if err == nil {
				if _, wErr := gz.Write(raw); wErr == nil && gz.Close() == nil && buf.Len() < len(raw) {
					encoded = buf.Bytes()
					skip = false
				}
			}
		}
	}

	c.mu.Lock()
	existing := c.entries[name]
	if existing == nil {
		existing = &cachedStaticAsset{contentType: ct}
		c.entries[name] = existing
	} else if existing.contentType == "" {
		existing.contentType = ct
	}
	switch encoding {
	case "br":
		if !existing.brBuilt {
			existing.brData = encoded
			existing.brSkip = skip
			existing.brBuilt = true
		}
		data, outCT, ok := existing.brData, existing.contentType, !existing.brSkip
		c.mu.Unlock()
		return data, outCT, ok
	default:
		if !existing.gzipBuilt {
			existing.gzipData = encoded
			existing.gzipSkip = skip
			existing.gzipBuilt = true
		}
		data, outCT, ok := existing.gzipData, existing.contentType, !existing.gzipSkip
		c.mu.Unlock()
		return data, outCT, ok
	}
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
	staticCache := newEmbeddedStaticCache()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		// In order: the file itself (_next assets, favicon), the exported
		// trailing-slash route, the sibling .html, then the SPA fallback.
		for _, cand := range []string{p, p + "/index.html", p + ".html"} {
			if serveFileIfExists(w, r, root, cand, etags, staticCache) {
				return
			}
		}
		serveEmbeddedFileWithCache(w, r, root, "index.html", etags, staticCache)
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
func serveFileIfExists(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string, staticCache *embeddedStaticCache) bool {
	info, err := fs.Stat(fsys, name)
	if err != nil || info.IsDir() {
		return false
	}
	serveEmbeddedFileWithCache(w, r, fsys, name, etags, staticCache)
	return true
}

func serveEmbeddedFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string) {
	serveEmbeddedFileWithCache(w, r, fsys, name, etags, nil)
}

func serveEmbeddedFileWithCache(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string, etags map[string]string, staticCache *embeddedStaticCache) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	immutable := strings.HasPrefix(name, "_next/static/")
	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		ensureVaryAcceptEncoding(w.Header())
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
	if immutable && staticCache != nil && r.Method == http.MethodGet && r.Header.Get("Range") == "" {
		if enc := negotiateStaticEncoding(r.Header.Get("Accept-Encoding")); enc != "" {
			if data, ct, ok := staticCache.getOrBuild(fsys, name, enc); ok {
				if ct != "" {
					w.Header().Set("Content-Type", ct)
				}
				w.Header().Set("Content-Encoding", enc)
				ensureVaryAcceptEncoding(w.Header())
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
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
