// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

// gzipResponseMiddleware transparently gzips compressible HTTP responses when
// the client advertises gzip support. Streaming responses (SSE) and already
// compressed binary payloads pass through untouched so live events flush with
// zero buffering latency.
func gzipResponseMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || !acceptsGzip(r.Header.Get("Accept-Encoding")) || isUpgradeRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		ensureVaryAcceptEncoding(w.Header())
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}

func isUpgradeRequest(r *http.Request) bool {
	return r.Header.Get("Upgrade") != ""
}

func ensureVaryAcceptEncoding(h http.Header) {
	for _, existing := range h.Values("Vary") {
		for _, tok := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

// acceptsEncoding parses RFC 9110 section 12.5.3 Accept-Encoding quality
// weights for target. When allowWildcard is true, "*" matches unless target was
// explicitly listed (for example "gzip;q=0, *").
func acceptsEncoding(header, target string, allowWildcard bool) (bool, float64) {
	var (
		exactSet  bool
		exactQ    float64
		wildSet   bool
		wildQ     float64
	)
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segs := strings.Split(part, ";")
		coding := strings.ToLower(strings.TrimSpace(segs[0]))
		if coding != target && (!allowWildcard || coding != "*") {
			continue
		}
		q := 1.0
		for _, param := range segs[1:] {
			kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
			if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64); err == nil {
					q = parsed
				}
			}
		}
		if coding == target {
			exactSet = true
			exactQ = q
		} else if coding == "*" {
			wildSet = true
			wildQ = q
		}
	}
	if exactSet {
		return exactQ > 0, exactQ
	}
	if wildSet {
		return wildQ > 0, wildQ
	}
	return false, 0
}

// acceptsGzip reports whether an Accept-Encoding header admits gzip with a
// non-zero quality weight (RFC 9110 section 12.5.3).
func acceptsGzip(header string) bool {
	ok, _ := acceptsEncoding(header, "gzip", true)
	return ok
}

// negotiateStaticEncoding selects the preferred pre-compressed encoding for
// static assets ("br", "gzip", or "" for identity), preferring Brotli over gzip
// whenever accepted at equal or higher quality.
func negotiateStaticEncoding(header string) string {
	brOK, brQ := acceptsEncoding(header, "br", false)
	gzOK, gzQ := acceptsEncoding(header, "gzip", true)
	switch {
	case brOK && (!gzOK || brQ >= gzQ):
		return "br"
	case gzOK:
		return "gzip"
	default:
		return ""
	}
}

func isCompressibleContentType(ct string) bool {
	media := strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	if media == "" {
		return true
	}
	// Never buffer Server-Sent Events or already-compressed binary payloads.
	if media == "text/event-stream" {
		return false
	}
	switch {
	case strings.HasPrefix(media, "text/"),
		media == "application/json",
		strings.HasSuffix(media, "+json"),
		media == "application/javascript",
		media == "application/ecmascript",
		media == "application/xml",
		strings.HasSuffix(media, "+xml"),
		media == "image/svg+xml",
		media == "application/wasm":
		return true
	default:
		return false
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz            *gzip.Writer
	decided       bool
	compressing   bool
	wroteHeader   bool
	headerFlushed bool
	status        int
}

func (g *gzipResponseWriter) decide(status int, sample []byte) {
	if g.decided {
		return
	}
	g.decided = true
	if status == http.StatusNoContent || status == http.StatusNotModified || (status >= 100 && status < 200) {
		return
	}
	h := g.Header()
	if h.Get("Content-Encoding") != "" {
		return
	}
	ct := h.Get("Content-Type")
	if ct == "" && len(sample) > 0 {
		ct = http.DetectContentType(sample)
		h.Set("Content-Type", ct)
	}
	if !isCompressibleContentType(ct) {
		return
	}
	// Avoid compressing tiny payloads where the gzip header/trailer costs more bytes.
	if cl := h.Get("Content-Length"); cl != "" {
		if n, err := strconv.Atoi(cl); err == nil && n < 256 {
			return
		}
	}
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		h.Set("ETag", "W/"+etag)
	}
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(g.ResponseWriter)
	g.gz = gz
	g.compressing = true
}

func (g *gzipResponseWriter) flushHeader(status int) {
	if g.headerFlushed {
		return
	}
	g.headerFlushed = true
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.status = status
	g.wroteHeader = true
	// Defer compression decision when Content-Type is not yet set so Write can
	// sniff the body cleanly (e.g. text/event-stream vs JSON).
	if g.Header().Get("Content-Type") != "" || status == http.StatusNoContent || status == http.StatusNotModified || (status >= 100 && status < 200) {
		g.decide(status, nil)
		g.flushHeader(status)
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.decided {
		status := g.status
		if status == 0 {
			status = http.StatusOK
		}
		g.decide(status, p)
		g.wroteHeader = true
		g.flushHeader(status)
	}
	if g.compressing {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if !g.decided {
		status := g.status
		if status == 0 {
			status = http.StatusOK
		}
		g.decide(status, nil)
		g.wroteHeader = true
		g.flushHeader(status)
	}
	if g.compressing && g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) Close() {
	if g.wroteHeader && !g.headerFlushed {
		g.flushHeader(g.status)
	}
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}
