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

	"github.com/andybalholm/brotli"
)

func TestWebUIServeEmbeddedFileCacheHeadersAndETag304(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":                 {Data: []byte("<html><body>ok</body></html>")},
		"_next/static/chunks/app.js": {Data: []byte("console.log('kudeta');")},
	}
	etags := buildEmbeddedETags(fsys)

	// Static hashed asset gets immutable cache + Vary + ETag + 304 on repeat.
	req := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/app.js", nil)
	rec := httptest.NewRecorder()
	serveEmbeddedFile(rec, req, fsys, "_next/static/chunks/app.js", etags)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control, got %q", cc)
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(strings.ToLower(vary), "accept-encoding") {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", vary)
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

func TestWebUIStaticAssetMemoizesBrotliGzipAndIdentity(t *testing.T) {
	payload := []byte(strings.Repeat("export function renderWidget(id) { return 'kudeta-static-chunk-' + id; }\n", 80))
	fsys := fstest.MapFS{
		"_next/static/chunks/bundle.js": {Data: payload},
	}
	etags := buildEmbeddedETags(fsys)
	cache := newEmbeddedStaticCache()

	// Wrap with gzipResponseMiddleware to prove pre-encoded assets pass through
	// without double compression.
	handler := gzipResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveEmbeddedFileWithCache(w, r, fsys, "_next/static/chunks/bundle.js", etags, cache)
	}))

	// 1. Accept-Encoding: gzip, br prefers Brotli and round-trips cleanly.
	reqBr1 := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	reqBr1.Header.Set("Accept-Encoding", "gzip, br")
	recBr1 := httptest.NewRecorder()
	handler.ServeHTTP(recBr1, reqBr1)
	if recBr1.Code != http.StatusOK {
		t.Fatalf("br status=%d, want 200", recBr1.Code)
	}
	if ce := recBr1.Header().Get("Content-Encoding"); ce != "br" {
		t.Fatalf("Content-Encoding=%q, want br", ce)
	}
	if vary := recBr1.Header().Values("Vary"); len(vary) != 1 || !strings.EqualFold(vary[0], "Accept-Encoding") {
		t.Fatalf("expected single Vary: Accept-Encoding, got %v", vary)
	}
	decodedBr, err := io.ReadAll(brotli.NewReader(bytes.NewReader(recBr1.Body.Bytes())))
	if err != nil || !bytes.Equal(decodedBr, payload) {
		t.Fatalf("brotli round-trip mismatch (len=%d want %d err=%v)", len(decodedBr), len(payload), err)
	}

	// Second Brotli request serves identical memoized bytes.
	reqBr2 := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	reqBr2.Header.Set("Accept-Encoding", "br")
	recBr2 := httptest.NewRecorder()
	handler.ServeHTTP(recBr2, reqBr2)
	if recBr2.Header().Get("Content-Encoding") != "br" || !bytes.Equal(recBr1.Body.Bytes(), recBr2.Body.Bytes()) {
		t.Fatal("second brotli response differed from memoized bytes")
	}

	// 2. Accept-Encoding: gzip falls back to memoized gzip without double compression.
	reqGz1 := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	reqGz1.Header.Set("Accept-Encoding", "gzip")
	recGz1 := httptest.NewRecorder()
	handler.ServeHTTP(recGz1, reqGz1)
	if recGz1.Code != http.StatusOK || recGz1.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip status=%d ce=%q", recGz1.Code, recGz1.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(recGz1.Body.Bytes()))
	if err != nil {
		t.Fatalf("invalid gzip body: %v", err)
	}
	decodedGz, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !bytes.Equal(decodedGz, payload) {
		t.Fatalf("gzip round-trip mismatch (len=%d want %d err=%v)", len(decodedGz), len(payload), err)
	}
	if recBr1.Body.Len() >= recGz1.Body.Len() {
		t.Fatalf("expected brotli (%d bytes) smaller than gzip (%d bytes)", recBr1.Body.Len(), recGz1.Body.Len())
	}

	// Quality weight br;q=0, gzip must negotiate gzip, and br;q=0.5, gzip;q=1.0 must negotiate gzip.
	for _, ae := range []string{"br;q=0, gzip", "br;q=0.5, gzip;q=1.0"} {
		req := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
		req.Header.Set("Accept-Encoding", ae)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if ce := rec.Header().Get("Content-Encoding"); ce != "gzip" {
			t.Fatalf("Accept-Encoding=%q got Content-Encoding=%q, want gzip", ae, ce)
		}
		if !bytes.Equal(rec.Body.Bytes(), recGz1.Body.Bytes()) {
			t.Fatalf("Accept-Encoding=%q did not reuse memoized gzip bytes", ae)
		}
	}

	// Verify both br and gzip representations are memoized in the cache.
	cache.mu.RLock()
	entry := cache.entries["_next/static/chunks/bundle.js"]
	cache.mu.RUnlock()
	if entry == nil || !entry.brBuilt || entry.brSkip || len(entry.brData) == 0 ||
		!entry.gzipBuilt || entry.gzipSkip || len(entry.gzipData) == 0 {
		t.Fatalf("expected both br and gzip memoized in cache, got %+v", entry)
	}

	// 3. Identity request receives uncompressed payload and still carries Vary: Accept-Encoding.
	reqPlain := httptest.NewRequest(http.MethodGet, "/_next/static/chunks/bundle.js", nil)
	recPlain := httptest.NewRecorder()
	handler.ServeHTTP(recPlain, reqPlain)
	if recPlain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("unexpected Content-Encoding for plain request: %q", recPlain.Header().Get("Content-Encoding"))
	}
	if vary := recPlain.Header().Get("Vary"); !strings.Contains(strings.ToLower(vary), "accept-encoding") {
		t.Fatalf("plain static response missing Vary: Accept-Encoding, got %q", vary)
	}
	if !bytes.Equal(recPlain.Body.Bytes(), payload) {
		t.Fatal("plain request body mismatch")
	}
}
