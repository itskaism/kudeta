// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGzipResponseMiddlewareCompressesJSONAndRespectsQZero(t *testing.T) {
	payload := strings.Repeat(`{"status":"ok","items":[1,2,3,4,5]}`, 40)
	h := gzipResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, payload)
	}))

	// Accepts gzip -> compressed payload smaller than raw and decodes identically.
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.Header.Set("Accept-Encoding", "br, gzip;q=0.8")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", rec.Header().Get("Vary"))
	}
	if rec.Body.Len() >= len(payload) {
		t.Fatalf("expected compressed body smaller than %d, got %d", len(payload), rec.Body.Len())
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("decoded mismatch: len=%d want=%d", len(got), len(payload))
	}

	// gzip;q=0 -> must NOT compress.
	reqZero := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	reqZero.Header.Set("Accept-Encoding", "gzip;q=0")
	recZero := httptest.NewRecorder()
	h.ServeHTTP(recZero, reqZero)
	if recZero.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected no compression for gzip;q=0, got %q", recZero.Header().Get("Content-Encoding"))
	}
	if recZero.Body.String() != payload {
		t.Fatalf("body mismatch for uncompressed response")
	}
}

func TestGzipResponseMiddlewareSkipsSSEAndBinary(t *testing.T) {
	sse := gzipResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: hello\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	sse.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE must not be gzip-buffered, got Content-Encoding=%q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Body.String() != "data: hello\n\n" {
		t.Fatalf("unexpected SSE body %q", rec.Body.String())
	}

	png := gzipResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
	}))
	recPNG := httptest.NewRecorder()
	png.ServeHTTP(recPNG, req)
	if recPNG.Header().Get("Content-Encoding") != "" {
		t.Fatalf("image/png must not be re-compressed, got %q", recPNG.Header().Get("Content-Encoding"))
	}
}

func TestGzipResponseMiddlewarePreservesEmptyBodyStatus(t *testing.T) {
	h := gzipResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/missing", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("empty 404 should not set Content-Encoding, got %q", rec.Header().Get("Content-Encoding"))
	}
}
