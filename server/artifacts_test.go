// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func newArtifactTestMux(t *testing.T, taskID string) (*http.ServeMux, string) {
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
	s.registerArtifactRoutes(mux)
	return mux, dir
}

func TestArtifactReadPaginationAndSHA256(t *testing.T) {
	mux, dir := newArtifactTestMux(t, "12")
	artDir := filepath.Join(dir, "tasks", "12", ".kudeta-artifacts")
	if err := os.MkdirAll(artDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Place a 3-byte UTF-8 rune ("…", 0xE2 0x80 0xA6) so it straddles the 1024-byte
	// slice boundary (bytes 1023, 1024, 1025) and verify clean boundary trimming.
	var payload strings.Builder
	payload.WriteString(strings.Repeat("A", 1023))
	payload.WriteString("…") // 3 bytes: indices 1023..1025
	payload.WriteString(strings.Repeat("B", 1020))
	payload.WriteString("🚀") // 4 bytes
	payload.WriteString("tail-line\n")
	raw := payload.String()

	const name = "0001-bash-deadbeef.log"
	if err := os.WriteFile(filepath.Join(artDir, name), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	wantSHA := hex.EncodeToString(sum[:])

	var reconstructed strings.Builder
	var offset int64
	pages := 0
	for {
		url := "/api/tasks/12/artifacts/" + name + "?limit=1024&offset=" + strconvFormatInt(offset)
		req := httptest.NewRequest(http.MethodGet, url, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d status=%d body=%s", pages, rec.Code, rec.Body.String())
		}
		var slice spilledArtifactSlice
		if err := json.Unmarshal(rec.Body.Bytes(), &slice); err != nil {
			t.Fatalf("unmarshal page %d: %v", pages, err)
		}
		if slice.Name != name || slice.Path != ".kudeta-artifacts/"+name {
			t.Fatalf("unexpected identity fields: %+v", slice)
		}
		if slice.SizeBytes != int64(len(raw)) {
			t.Fatalf("size_bytes=%d, want %d", slice.SizeBytes, len(raw))
		}
		if slice.SHA256 != wantSHA {
			t.Fatalf("sha256=%q, want %q", slice.SHA256, wantSHA)
		}
		if slice.Offset != offset {
			t.Fatalf("offset=%d, want %d", slice.Offset, offset)
		}
		if pages == 0 && slice.NextOffset != 1023 {
			t.Fatalf("page 0 next_offset=%d, want 1023 (trimmed before split UTF-8 rune)", slice.NextOffset)
		}
		reconstructed.WriteString(slice.Content)
		offset = slice.NextOffset
		pages++
		if !slice.HasMore {
			break
		}
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}

	if reconstructed.String() != raw {
		t.Fatalf("reconstructed length=%d, want %d (content mismatch across UTF-8 boundary)", reconstructed.Len(), len(raw))
	}

	// Verify worker intent subdirectory fallback (<dir>/tasks/12/i77/.kudeta-artifacts/<name>).
	workerArtDir := filepath.Join(dir, "tasks", "12", "i77", ".kudeta-artifacts")
	if err := os.MkdirAll(workerArtDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const workerFile = "0002-curl-cafebabe.log"
	if err := os.WriteFile(filepath.Join(workerArtDir, workerFile), []byte("worker output line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/tasks/12/artifacts/"+workerFile, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("worker artifact status=%d body=%s", rec.Code, rec.Body.String())
	}
	var workerSlice spilledArtifactSlice
	if err := json.Unmarshal(rec.Body.Bytes(), &workerSlice); err != nil {
		t.Fatal(err)
	}
	if workerSlice.Content != "worker output line\n" || workerSlice.HasMore {
		t.Fatalf("unexpected worker slice: %+v", workerSlice)
	}
}

func TestArtifactSecurityRejections(t *testing.T) {
	mux, dir := newArtifactTestMux(t, "15")
	artDir := filepath.Join(dir, "tasks", "15", ".kudeta-artifacts")
	if err := os.MkdirAll(artDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Bad / traversal names -> 400.
	for _, bad := range []string{
		"not-a-log.txt",
		".hidden.log",
		"foo.bar.log",
		"evil..log",
		"bad%20name.log",
		strings.Repeat("a", 129) + ".log",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/15/artifacts/"+bad, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("bad name %q: status=%d, want 400 (body=%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// Also invoke handler directly with traversal PathValue (bypassing ServeMux cleaning).
	s := &Server{m: &Manager{dir: dir, tasks: map[string]*Task{"15": {ID: "15"}}}}
	for _, rawName := range []string{"../secret.log", `..\secret.log`, "sub/file.log", ""} {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/15/artifacts/x", nil)
		req.SetPathValue("id", "15")
		req.SetPathValue("name", rawName)
		rec := httptest.NewRecorder()
		s.readTaskArtifact(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("raw traversal name %q: status=%d, want 400", rawName, rec.Code)
		}
	}

	// 2. Negative offset / bad limit -> 400.
	for _, qs := range []string{"?offset=-1", "?offset=abc", "?limit=0", "?limit=-5", "?limit=nope"} {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/15/artifacts/0001-ok.log"+qs, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("query %q: status=%d, want 400", qs, rec.Code)
		}
	}

	// 3. Missing file -> 404.
	req404 := httptest.NewRequest(http.MethodGet, "/api/tasks/15/artifacts/0009-missing.log", nil)
	rec404 := httptest.NewRecorder()
	mux.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("missing file status=%d, want 404", rec404.Code)
	}

	// 4. Symlink file escape -> 403 (must never leak outside file).
	outsideSecret := filepath.Join(t.TempDir(), "secret.log")
	if err := os.WriteFile(outsideSecret, []byte("TOP-SECRET-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(artDir, "0001-escape.log")); err != nil {
		t.Fatal(err)
	}
	reqSym := httptest.NewRequest(http.MethodGet, "/api/tasks/15/artifacts/0001-escape.log", nil)
	recSym := httptest.NewRecorder()
	mux.ServeHTTP(recSym, reqSym)
	if recSym.Code != http.StatusForbidden {
		t.Fatalf("symlink file status=%d, want 403 (body=%s)", recSym.Code, recSym.Body.String())
	}
	if strings.Contains(recSym.Body.String(), "TOP-SECRET-TOKEN") {
		t.Fatal("symlink file leaked outside content")
	}

	// 5. FIFO (non-regular file) -> 403 immediately without hanging!
	fifoPath := filepath.Join(artDir, "0002-pipe.log")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	reqFIFO := httptest.NewRequest(http.MethodGet, "/api/tasks/15/artifacts/0002-pipe.log", nil)
	recFIFO := httptest.NewRecorder()
	mux.ServeHTTP(recFIFO, reqFIFO)
	if recFIFO.Code != http.StatusForbidden {
		t.Fatalf("FIFO artifact status=%d, want 403 (body=%s)", recFIFO.Code, recFIFO.Body.String())
	}

	// 6. Symlink .kudeta-artifacts directory -> 403.
	mux2, dir2 := newArtifactTestMux(t, "16")
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "0001-dirsym.log"), []byte("LEAKED"), 0o600); err != nil {
		t.Fatal(err)
	}
	task16Dir := filepath.Join(dir2, "tasks", "16")
	if err := os.MkdirAll(task16Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(task16Dir, ".kudeta-artifacts")); err != nil {
		t.Fatal(err)
	}
	reqDirSym := httptest.NewRequest(http.MethodGet, "/api/tasks/16/artifacts/0001-dirsym.log", nil)
	recDirSym := httptest.NewRecorder()
	mux2.ServeHTTP(recDirSym, reqDirSym)
	if recDirSym.Code != http.StatusForbidden {
		t.Fatalf("symlink dir status=%d, want 403 (body=%s)", recDirSym.Code, recDirSym.Body.String())
	}
	if strings.Contains(recDirSym.Body.String(), "LEAKED") {
		t.Fatal("symlink .kudeta-artifacts leaked outside content")
	}
}

func TestReadTaskArtifactPaginationCachesSHA256(t *testing.T) {
	artifactHashCache.reset()
	t.Cleanup(func() { artifactHashCache.reset() })

	dir := t.TempDir()
	path := filepath.Join(dir, "0001-big-output.log")

	// Build a multi-page payload with multi-byte UTF-8 runes crossing page boundaries.
	var b strings.Builder
	for range 6 {
		b.WriteString(strings.Repeat("x", 1023))
		b.WriteString("…") // 3-byte rune straddling 1024-byte boundary
	}
	b.WriteString("final-line\n")
	raw := b.String()
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	wantSHA := hex.EncodeToString(sum[:])

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var reconstructed strings.Builder
	var offset int64
	pages := 0
	for {
		slice, err := readArtifactSlice(f, "0001-big-output.log", offset, 1024)
		if err != nil {
			t.Fatalf("page %d readArtifactSlice: %v", pages, err)
		}
		if slice.SHA256 != wantSHA {
			t.Fatalf("page %d sha256=%q, want %q", pages, slice.SHA256, wantSHA)
		}
		if slice.SizeBytes != int64(len(raw)) {
			t.Fatalf("page %d size=%d, want %d", pages, slice.SizeBytes, len(raw))
		}
		reconstructed.WriteString(slice.Content)
		offset = slice.NextOffset
		pages++
		if !slice.HasMore {
			break
		}
		if pages > 20 {
			t.Fatal("pagination did not terminate")
		}
	}
	if pages < 5 {
		t.Fatalf("expected multi-page read, got %d pages", pages)
	}
	if reconstructed.String() != raw {
		t.Fatalf("reconstructed mismatch: got %d bytes, want %d", reconstructed.Len(), len(raw))
	}
	// First page hashed once; all subsequent pages must hit the SHA-256 cache.
	if got := artifactHashCache.computes.Load(); got != 1 {
		t.Fatalf("sha256 computes=%d across %d pages, want 1", got, pages)
	}

	// Concurrent reads across multiple goroutines must stay race-free and hit cache.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(off int64) {
			defer wg.Done()
			sl, err := readArtifactSlice(f, "0001-big-output.log", off, 1024)
			if err != nil {
				t.Errorf("concurrent read offset %d: %v", off, err)
				return
			}
			if sl.SHA256 != wantSHA {
				t.Errorf("concurrent read sha256=%q, want %q", sl.SHA256, wantSHA)
			}
		}(int64(g * 512))
	}
	wg.Wait()
	if got := artifactHashCache.computes.Load(); got != 1 {
		t.Fatalf("sha256 computes after concurrent cached reads=%d, want 1", got)
	}

	// Mutating the file must invalidate the cache key and produce the new SHA-256.
	updated := raw + "appended-bytes\n"
	if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(path, future, future)

	f2, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	sl2, err := readArtifactSlice(f2, "0001-big-output.log", 0, 1024)
	if err != nil {
		t.Fatalf("post-mutation readArtifactSlice: %v", err)
	}
	sum2 := sha256.Sum256([]byte(updated))
	wantSHA2 := hex.EncodeToString(sum2[:])
	if sl2.SHA256 != wantSHA2 {
		t.Fatalf("post-mutation sha256=%q, want %q", sl2.SHA256, wantSHA2)
	}
	if got := artifactHashCache.computes.Load(); got != 2 {
		t.Fatalf("sha256 computes after mutation=%d, want 2", got)
	}

	// Verify bounded cache eviction never exceeds maxArtifactSHA256CacheEntries.
	for i := range maxArtifactSHA256CacheEntries + 40 {
		artifactHashCache.put(artifactSHA256Key{
			path:            "/tmp/evict-" + strconvFormatInt(int64(i)),
			size:            10,
			modTimeUnixNano: int64(i),
		}, "deadbeef")
	}
	if got := artifactHashCache.size(); got > maxArtifactSHA256CacheEntries {
		t.Fatalf("cache size=%d exceeds cap %d", got, maxArtifactSHA256CacheEntries)
	}
}

func strconvFormatInt(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
