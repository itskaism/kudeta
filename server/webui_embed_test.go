// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build embedui

package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestServeEmbeddedFileCacheHeadersAndETag304(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":                  {Data: []byte("<html><body>ok</body></html>")},
		"_next/static/chunks/app.js": {Data: []byte("console.log('kudeta');")},
	}
	etags := buildEmbeddedETags(fsys)

	// Static hashed asset gets immutable cache + ETag + 304 on repeat.
	req := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/app.js", nil)
	rec := httptest.NewRecorder()
	serveEmbeddedFile(rec, req, fsys, "_next/static/chunks/app.js", etags)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control, got %q", cc)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected non-empty ETag")
	}

	req304 := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/app.js", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	serveEmbeddedFile(rec304, req304, fsys, "_next/static/chunks/app.js", etags)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
	}

	// HTML route gets no-cache + nosniff.
	reqHTML := httptest.NewRequest(http.MethodGet, "/", nil)
	recHTML := httptest.NewRecorder()
	serveEmbeddedFile(recHTML, reqHTML, fsys, "index.html", etags)
	if cc := recHTML.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("HTML Cache-Control=%q, want no-cache", cc)
	}
	if recHTML.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
}

func TestServeEmbeddedStaticAssetMemoizesGzip(t *testing.T) {
	payload := []byte(strings.Repeat("console.log('kudeta-static-chunk');\n", 40))
	fsys := fstest.MapFS{
		"_next/static/chunks/bundle.js": {Data: payload},
	}
	etags := buildEmbeddedETags(fsys)
	gzCache := newEmbeddedGzipCache()

	// Wrap with gzipResponseMiddleware to prove pre-gzipped assets pass through
	// without double compression.
	handler := gzipResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveEmbeddedFileWithCache(w, r, fsys, "_next/static/chunks/bundle.js", etags, gzCache)
	}))

	req1 := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	req1.Header.Set("Accept-Encoding", "gzip")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec1.Code)
	}
	if ce := rec1.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", ce)
	}
	gr, err := gzip.NewReader(bytes.NewReader(rec1.Body.Bytes()))
	if err != nil {
		t.Fatalf("invalid gzip body: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !bytes.Equal(decoded, payload) {
		t.Fatalf("decoded payload mismatch (len=%d want %d err=%v)", len(decoded), len(payload), err)
	}

	// Second request hits the memoized cache and serves identical bytes.
	gzCache.mu.RLock()
	cachedEntry, ok := gzCache.entries["_next/static/chunks/bundle.js"]
	gzCache.mu.RUnlock()
	if !ok || cachedEntry.skip || len(cachedEntry.data) == 0 {
		t.Fatalf("expected memoized gzip entry, got ok=%v skip=%v len=%d", ok, cachedEntry.skip, len(cachedEntry.data))
	}
	req2 := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if !bytes.Equal(rec1.Body.Bytes(), rec2.Body.Bytes()) {
		t.Fatal("second gzip response differed from memoized bytes")
	}

	// Client without Accept-Encoding: gzip receives uncompressed payload.
	reqPlain := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	recPlain := httptest.NewRecorder()
	handler.ServeHTTP(recPlain, reqPlain)
	if recPlain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("unexpected Content-Encoding for plain request: %q", recPlain.Header().Get("Content-Encoding"))
	}
	if !bytes.Equal(recPlain.Body.Bytes(), payload) {
		t.Fatal("plain request body mismatch")
	}
}
