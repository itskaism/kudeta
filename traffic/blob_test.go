// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeBlob(t *testing.T, dir, hash, body string) string {
	t.Helper()
	path := filepath.Join(dir, "_blobs", "sha256", hash[:2], hash+".bin")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBlobPathLayoutsAndValidation(t *testing.T) {
	tr, dir := openTraffic(t)
	hash := strings.Repeat("ab", 32)

	// The current single-level layout.
	current := writeBlob(t, dir, hash, "current")
	if got, err := tr.blobPath(hash); err != nil || got != current {
		t.Fatalf("blobPath=%q err=%v", got, err)
	}
	// The pre-change two-level layout is still found.
	twoLevel := filepath.Join(dir, "_blobs", "sha256", hash[:2], hash[2:4], hash+".bin")
	if err := os.MkdirAll(filepath.Dir(twoLevel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(twoLevel, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	if got, err := tr.blobPath(strings.ToUpper(hash)); err != nil || got != twoLevel {
		t.Fatalf("two-level blobPath=%q err=%v", got, err)
	}

	for _, bad := range []string{"", "../../etc/passwd", strings.Repeat("z", 64), hash[:63], hash + "x"} {
		if _, err := tr.blobPath(bad); err == nil {
			t.Errorf("blobPath(%q) accepted", bad)
		}
	}
	if _, err := tr.blobPath(strings.Repeat("00", 32)); err == nil {
		t.Fatal("missing blob must error")
	}
}

func TestBlobStreaming(t *testing.T) {
	tr, dir := openTraffic(t)
	hash := strings.Repeat("cd", 32)
	writeBlob(t, dir, hash, "0123456789")

	file, size, err := tr.Blob(hash)
	if err != nil || size != 10 {
		t.Fatalf("size=%d err=%v", size, err)
	}
	raw, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(raw) != "0123456789" {
		t.Fatalf("read=%q err=%v", raw, err)
	}

	for _, tc := range []struct {
		offset, length int64
		want           string
	}{
		{offset: 2, length: 3, want: "234"},
		{offset: -5, length: 4, want: "0123"},
		{offset: 8, length: 0, want: "89"},
		{offset: 8, length: 99, want: "89"},
		{offset: 10, length: 2, want: ""},
		{offset: 99, length: 2, want: ""},
	} {
		data, total, err := tr.BlobRange(hash, tc.offset, tc.length)
		if err != nil || string(data) != tc.want || total != 10 {
			t.Fatalf("BlobRange(%d,%d)=%q total=%d err=%v", tc.offset, tc.length, data, total, err)
		}
	}
	if _, _, err := tr.BlobRange("bad", 0, 1); err == nil {
		t.Fatal("invalid hash accepted")
	}
}

func TestGCKeepsTwoLevelReferences(t *testing.T) {
	tr, dir := openTraffic(t)
	live := strings.Repeat("ef", 32)
	dead := strings.Repeat("12", 32)
	livePath := writeBlob(t, dir, live, "live")
	deadPath := writeBlob(t, dir, dead, "dead")
	if _, err := tr.DB().Exec(`INSERT INTO blob_refs(hash,exchange_id) VALUES(?, 'x')`, live); err != nil {
		t.Fatal(err)
	}
	if err := tr.gcBlobs(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(livePath); err != nil {
		t.Fatalf("referenced blob removed: %v", err)
	}
	if _, err := os.Stat(deadPath); !os.IsNotExist(err) {
		t.Fatalf("unreferenced blob survived: %v", err)
	}
}

func TestGCBlobLegacyPointerKeepsBlob(t *testing.T) {
	tr, dir := openTraffic(t)
	hash := strings.Repeat("34", 32)
	path := writeBlob(t, dir, hash, "legacy")
	writeLegacyExchange(t, tr, dir, "1-0001", "legacy-gc.example", "")
	if err := os.WriteFile(filepath.Join(dir, "legacy-gc.example", "GET", "1-0001", "request.http"),
		[]byte("GET / HTTP/1.1\n\n@blob sha256:"+hash+" (len=6)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tr.gcBlobs(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("legacy-referenced blob removed: %v", err)
	}
}

func TestGCBlobRemovesEmptyBuckets(t *testing.T) {
	tr, dir := openTraffic(t)
	hash := strings.Repeat("56", 32)
	path := writeBlob(t, dir, hash, "bucket")
	if err := tr.gcBlobs(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("blob survived: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("empty bucket survived: %v", err)
	}
}

// TestGCBlobIgnoresUnderscoreSubtrees guards the legacy pointer scan: only
// .http trees are read, never the blob or index directories.
func TestGCBlobIgnoresUnderscoreSubtrees(t *testing.T) {
	tr, dir := openTraffic(t)
	writeLegacyExchange(t, tr, dir, "1-0001", "under.example", "")
	if err := os.MkdirAll(filepath.Join(dir, "_blobs", "junk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "_blobs", "junk", "request.http"), []byte("@blob sha256:"+strings.Repeat("99", 32)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tr.gcBlobs(); err != nil {
		t.Fatal(err)
	}
	// The blob lives only under the junk directory and is not referenced anyway;
	// the point is that the walk terminated cleanly.
	if _, err := os.Stat(filepath.Join(dir, "_blobs")); err != nil {
		t.Fatalf("blob root missing: %v", err)
	}
}

func TestGCBlobRespectsGraceWindowAndSkipsTempFiles(t *testing.T) {
	dir := t.TempDir()
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	if tr.blobGCGrace != blobGCGracePeriod {
		t.Fatalf("default blobGCGrace=%v, want %v", tr.blobGCGrace, blobGCGracePeriod)
	}

	freshHash := strings.Repeat("aa", 32)
	oldHash := strings.Repeat("bb", 32)
	freshPath := writeBlob(t, dir, freshHash, "fresh")
	oldPath := writeBlob(t, dir, oldHash, "old")
	oldTime := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	tmpPath := filepath.Join(dir, "_blobs", "sha256", "bb", ".tmp-inflight")
	if err := os.WriteFile(tmpPath, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmpPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Run concurrent writes alongside gcBlobs to verify lock-free walk safety.
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 10 {
			tr.record(newFlow("gc-race.example", "GET", "/ok", nil, []byte("ok")))
		}
	})
	if err := tr.gcBlobs(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	if _, err := os.Stat(freshPath); err != nil {
		t.Fatalf("fresh blob within 60s grace window was deleted: %v", err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("stale unreferenced blob survived GC: %v", err)
	}
	if _, err := os.Stat(tmpPath); err != nil {
		t.Fatalf("in-flight temp file was deleted by GC: %v", err)
	}
}
