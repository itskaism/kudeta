// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newAttachmentTestMux(t *testing.T, taskID string) (*http.ServeMux, string) {
	t.Helper()
	dir := t.TempDir()
	s := &Server{
		m: &Manager{
			dir: dir,
			tasks: map[string]*Task{
				taskID: {ID: taskID, ExpID: 1},
			},
		},
	}
	mux := http.NewServeMux()
	s.registerChatAttachmentRoutes(mux)
	return mux, dir
}

func attachmentRequest(mux http.Handler, scope, id, path string) *httptest.ResponseRecorder {
	qs := url.Values{}
	qs.Set("scope", scope)
	qs.Set("id", id)
	qs.Set("path", path)
	req := httptest.NewRequest(http.MethodGet, "/api/chat/attachment?"+qs.Encode(), nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func assertStrictAttachmentSecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Errorf("Content-Security-Policy=%q, want %q", got, "default-src 'none'")
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options=%q, want nosniff", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control=%q, want %q", got, "private, no-store")
	}
}

func TestChatAttachmentServeSafeRasterInline(t *testing.T) {
	mux, dir := newAttachmentTestMux(t, "7")
	pngBytes := makeTestPNG(t)

	taskUploadDir := filepath.Join(dir, "tasks", "7", "uploads")
	if err := os.MkdirAll(taskUploadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskUploadDir, "proof.png"), pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	rec := attachmentRequest(mux, "task", "7", "uploads/proof.png")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type=%q, want image/png", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); strings.Contains(strings.ToLower(cd), "attachment") {
		t.Fatalf("safe PNG should be served inline, got Content-Disposition=%q", cd)
	}
	assertStrictAttachmentSecurityHeaders(t, rec)
	if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("PNG body bytes mismatch (got %d, want %d)", rec.Body.Len(), len(pngBytes))
	}
}

func TestChatAttachmentServeUnsafeForcedDownload(t *testing.T) {
	mux, dir := newAttachmentTestMux(t, "9")
	sessUploadDir := filepath.Join(dir, "sessions", "conv-9", "uploads")
	if err := os.MkdirAll(sessUploadDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		filename string
		content  string
	}{
		{"xss.html", `<!doctype html><html><body><script>alert(1)</script></body></html>`},
		{"vector.svg", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`},
		{"disguised.png", `<html><script>alert(1)</script></html>`},
		{"script.js", `fetch('/api/auth/tokens')`},
		{"doc.pdf", "%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"},
	}

	for _, tc := range cases {
		t.Run(tc.filename, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(sessUploadDir, tc.filename), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			rec := attachmentRequest(mux, "session", "conv-9", "uploads/"+tc.filename)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
				t.Fatalf("Content-Type=%q, want application/octet-stream", ct)
			}
			cd := rec.Header().Get("Content-Disposition")
			wantCD := `attachment; filename="` + tc.filename + `"`
			if cd != wantCD {
				t.Fatalf("Content-Disposition=%q, want %q", cd, wantCD)
			}
			assertStrictAttachmentSecurityHeaders(t, rec)
			if rec.Body.String() != tc.content {
				t.Fatalf("body mismatch: got %q, want %q", rec.Body.String(), tc.content)
			}
		})
	}
}

func TestChatAttachmentSecurityAndValidation(t *testing.T) {
	mux, dir := newAttachmentTestMux(t, "21")
	uploadDir := filepath.Join(dir, "tasks", "21", "uploads")
	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Unknown scope -> 400.
	if rec := attachmentRequest(mux, "bogus", "21", "uploads/a.png"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown scope status=%d, want 400", rec.Code)
	}

	// 2. Bad id -> 400.
	for _, badID := range []string{"", "../21", "21/evil", "id with space"} {
		if rec := attachmentRequest(mux, "session", badID, "uploads/a.png"); rec.Code != http.StatusBadRequest {
			t.Errorf("bad id %q status=%d, want 400", badID, rec.Code)
		}
	}

	// 3. Unknown task id -> 404.
	if rec := attachmentRequest(mux, "task", "999", "uploads/a.png"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown task status=%d, want 404", rec.Code)
	}

	// 4. Path traversal and non-uploads paths -> 400.
	for _, badPath := range []string{
		"",
		"secret.txt",
		"uploads/",
		"uploads/.",
		"uploads/..",
		"uploads/../secret.txt",
		"uploads/sub/file.png",
		`uploads/sub\file.png`,
		"uploads/a..b.txt",
	} {
		if rec := attachmentRequest(mux, "task", "21", badPath); rec.Code != http.StatusBadRequest {
			t.Errorf("bad path %q status=%d, want 400 (body=%s)", badPath, rec.Code, rec.Body.String())
		}
	}

	// 5. Missing file -> 404.
	if rec := attachmentRequest(mux, "task", "21", "uploads/missing.png"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing file status=%d, want 404", rec.Code)
	}

	// 6. Symlink file pointing outside -> 403.
	outsideFile := filepath.Join(t.TempDir(), "outside.png")
	if err := os.WriteFile(outsideFile, makeTestPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(uploadDir, "link.png")); err != nil {
		t.Fatal(err)
	}
	if rec := attachmentRequest(mux, "task", "21", "uploads/link.png"); rec.Code != http.StatusForbidden {
		t.Fatalf("symlink file status=%d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// 7. Symlink uploads directory -> 403.
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "leak.png"), makeTestPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	draftDir := filepath.Join(dir, "drafts", "draft1")
	if err := os.MkdirAll(draftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(draftDir, "uploads")); err != nil {
		t.Fatal(err)
	}
	if rec := attachmentRequest(mux, "staging", "draft1", "uploads/leak.png"); rec.Code != http.StatusForbidden {
		t.Fatalf("symlink uploads dir status=%d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// 8. FIFO inside uploads -> 403 without blocking.
	fifoPath := filepath.Join(uploadDir, "pipe.png")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if rec := attachmentRequest(mux, "task", "21", "uploads/pipe.png"); rec.Code != http.StatusForbidden {
		t.Fatalf("FIFO attachment status=%d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// 9. File larger than 10 MiB -> 413.
	bigPath := filepath.Join(uploadDir, "huge.bin")
	bigFile, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := bigFile.Truncate(maxChatAttachmentServeBytes + 1); err != nil {
		_ = bigFile.Close()
		t.Fatal(err)
	}
	_ = bigFile.Close()
	if rec := attachmentRequest(mux, "task", "21", "uploads/huge.bin"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized attachment status=%d, want 413 (body=%s)", rec.Code, rec.Body.String())
	}
}
