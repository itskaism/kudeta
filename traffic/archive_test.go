// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveRoundTripAndCurrentRowWins(t *testing.T) {
	tr, _ := openTraffic(t)
	const id, host = "archive-1", "archive.example"
	if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,'POST','/v1/test','https://archive.example/v1/test',200,'application/json',7,11,'')`, id, 1, host); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.DB().Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,resp_head,resp_body)
VALUES(?,'POST /v1/test HTTP/1.1','payload','HTTP/1.1 200 OK','{"ok":true}')`, id); err != nil {
		t.Fatal(err)
	}

	archiveDir := filepath.Join(t.TempDir(), "traffic")
	count, err := tr.ExportHosts([]string{host, host, " "}, archiveDir)
	if err != nil || count != 1 {
		t.Fatalf("export=(%d,%v)", count, err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, "traffic.json")); err != nil {
		t.Fatal(err)
	}
	if deleted, err := tr.DeleteHostsExact([]string{host}); err != nil || deleted != 1 {
		t.Fatalf("delete=(%d,%v)", deleted, err)
	}
	if _, _, err := tr.Get(id); err == nil {
		t.Fatal("deleted exchange still readable")
	}
	if imported, err := tr.ImportArchive(archiveDir); err != nil || imported != 1 {
		t.Fatalf("import=(%d,%v)", imported, err)
	}
	request, response, err := tr.Get(id)
	if err != nil || !strings.Contains(request, "payload") || !strings.Contains(response, `{"ok":true}`) {
		t.Fatalf("restored request=%q response=%q err=%v", request, response, err)
	}
	// A current row wins over the archive.
	if _, err := tr.DB().Exec(`UPDATE exchange_bodies SET resp_body=? WHERE id=?`, []byte(`{"current":true}`), id); err != nil {
		t.Fatal(err)
	}
	if imported, err := tr.ImportArchive(archiveDir); err != nil || imported != 0 {
		t.Fatalf("second import=(%d,%v)", imported, err)
	}
	_, response, _ = tr.Get(id)
	if !strings.Contains(response, `{"current":true}`) || strings.Contains(response, `{"ok":true}`) {
		t.Fatalf("archive overwrote current row: %q", response)
	}
}

func TestExportHostsCopiesBlobs(t *testing.T) {
	tr, dir := openTraffic(t)
	big := []byte(strings.Repeat("B", maxInlineBody+5))
	tr.record(newFlow("blob-archive.example", "GET", "/big", nil, big, withResponseType("application/sql")))
	var hash string
	if err := tr.DB().QueryRow(`SELECT resp_blob FROM exchange_bodies`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	archiveDir := filepath.Join(t.TempDir(), "traffic")
	if count, err := tr.ExportHosts([]string{"blob-archive.example"}, archiveDir); err != nil || count != 1 {
		t.Fatalf("export=(%d,%v)", count, err)
	}
	data, err := os.ReadFile(filepath.Join(archiveDir, "blobs", hash+".bin"))
	if err != nil || len(data) != len(big) {
		t.Fatalf("archived blob len=%d err=%v", len(data), err)
	}

	// Importing into a store where the blob was collected restores it.
	if _, err := tr.DeleteHostsExact([]string{"blob-archive.example"}); err != nil {
		t.Fatal(err)
	}
	tr.reaping.Wait()
	if _, err := os.Stat(filepath.Join(dir, "_blobs", "sha256", hash[:2], hash+".bin")); !os.IsNotExist(err) {
		t.Fatalf("blob not collected: %v", err)
	}
	if imported, err := tr.ImportArchive(archiveDir); err != nil || imported != 1 {
		t.Fatalf("import=(%d,%v)", imported, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "_blobs", "sha256", hash[:2], hash+".bin")); err != nil {
		t.Fatalf("blob not restored: %v", err)
	}
}

func TestArchiveEdgeCases(t *testing.T) {
	tr, _ := openTraffic(t)
	if count, err := tr.ExportHosts(nil, filepath.Join(t.TempDir(), "x")); err != nil || count != 0 {
		t.Fatalf("empty export=(%d,%v)", count, err)
	}
	if count, err := (*Traffic)(nil).ExportHosts([]string{"x"}, t.TempDir()); err != nil || count != 0 {
		t.Fatalf("nil export=(%d,%v)", count, err)
	}
	if count, err := tr.ImportArchive(filepath.Join(t.TempDir(), "missing")); err != nil || count != 0 {
		t.Fatalf("missing import=(%d,%v)", count, err)
	}
	if count, err := (*Traffic)(nil).ImportArchive(t.TempDir()); err != nil || count != 0 {
		t.Fatalf("nil import=(%d,%v)", count, err)
	}

	badVersion := t.TempDir()
	if err := os.WriteFile(filepath.Join(badVersion, "traffic.json"), []byte(`{"version":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.ImportArchive(badVersion); err == nil {
		t.Fatal("unsupported version accepted")
	}

	badHash := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badHash, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badHash, "traffic.json"), []byte(`{"version":1,"blobs":["../evil"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.ImportArchive(badHash); err == nil {
		t.Fatal("invalid blob name accepted")
	}

	badSum := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badSum, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(badSum, "blobs", hash+".bin"), []byte("wrong"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badSum, "traffic.json"), []byte(`{"version":1,"blobs":["`+hash+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.ImportArchive(badSum); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("checksum error=%v", err)
	}
}

func TestExportLegacyExchange(t *testing.T) {
	tr, dir := openTraffic(t)
	rel := writeLegacyExchange(t, tr, dir, "1-0001", "legacy-archive.example", "legacy body")
	archiveDir := filepath.Join(t.TempDir(), "traffic")
	if count, err := tr.ExportHosts([]string{"legacy-archive.example"}, archiveDir); err != nil || count != 1 {
		t.Fatalf("export=(%d,%v)", count, err)
	}
	raw, err := os.ReadFile(filepath.Join(archiveDir, "traffic.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "legacy body") || !strings.Contains(string(raw), "GET / HTTP/1.1") {
		t.Fatalf("legacy bodies missing from snapshot: %s", raw)
	}
	if rel == "" {
		t.Fatal("empty legacy path")
	}
}
