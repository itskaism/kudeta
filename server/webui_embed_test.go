// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build embedui

package server

import (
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
