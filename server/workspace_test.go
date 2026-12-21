// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newWorkspaceTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	return &Server{m: &Manager{dir: dir}}, dir
}

func decodeWSList(t *testing.T, body []byte) []wsEntry {
	t.Helper()
	var resp struct {
		Path    string    `json:"path"`
		Entries []wsEntry `json:"entries"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode wsList response: %v (%s)", err, body)
	}
	return resp.Entries
}

func TestWorkspaceProtectedControlPlaneEntriesBlocked(t *testing.T) {
	s, dir := newWorkspaceTestServer(t)

	// Seed protected control-plane files/directories at dataDir root.
	protectedFiles := map[string]string{
		"secret.key":     "TOP-SECRET-KEY",
		"jwt.key":        "JWT-SIGNING-KEY",
		"traffic.db":     "sqlite-traffic",
		"traffic.db-wal": "wal-data",
		"traffic.db-shm": "shm-data",
		"kudeta.db":      "sqlite-kudeta",
		".env":           "DB_PASS=secret",
		"config.json":    `{"dsn":"secret"}`,
	}
	for name, content := range protectedFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, sub := range []string{".opsec", "_blobs", ".run"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".opsec", "proxies.txt"), []byte("socks5://user:pass@1.2.3.4:1080"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tasks", "42"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks", "42", "report.txt"), []byte("legit"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Root listing must exclude every protected entry and keep tasks/.
	rec := httptest.NewRecorder()
	s.wsList(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/list?path=", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("root wsList status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	entries := decodeWSList(t, rec.Body.Bytes())
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Name] = true
		if wsProtectedRootEntries[e.Name] {
			t.Fatalf("protected root entry %q leaked in wsList", e.Name)
		}
	}
	if !seen["tasks"] {
		t.Fatalf("expected tasks directory in root listing, got %+v", entries)
	}

	// Direct read, download, write, mkdir, and delete on protected paths must return 403.
	targets := []string{"secret.key", "/secret.key", "jwt.key", "traffic.db", ".opsec", ".opsec/proxies.txt", "_blobs"}
	for _, target := range targets {
		q := url.QueryEscape(target)

		rec = httptest.NewRecorder()
		s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path="+q, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsRead(%q) status = %d, want 403", target, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsDownload(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/download?path="+q, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsDownload(%q) status = %d, want 403", target, rec.Code)
		}

		body, _ := json.Marshal(map[string]string{"path": target, "content": "overwritten"})
		rec = httptest.NewRecorder()
		s.wsWrite(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/write", bytes.NewReader(body)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsWrite(%q) status = %d, want 403", target, rec.Code)
		}

		mkBody, _ := json.Marshal(map[string]string{"path": target})
		rec = httptest.NewRecorder()
		s.wsMkdir(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/mkdir", bytes.NewReader(mkBody)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsMkdir(%q) status = %d, want 403", target, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsDelete(rec, httptest.NewRequest(http.MethodDelete, "/api/workspace/delete?path="+q, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsDelete(%q) status = %d, want 403", target, rec.Code)
		}
	}

	// Upload attempting to overwrite secret.key at root must be rejected.
	var uploadBuf bytes.Buffer
	mw := multipart.NewWriter(&uploadBuf)
	fw, err := mw.CreateFormFile("file", "secret.key")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("evil"))
	_ = mw.Close()
	uploadReq := httptest.NewRequest(http.MethodPost, "/api/workspace/upload?path=", &uploadBuf)
	uploadReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	s.wsUpload(rec, uploadReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wsUpload overwriting secret.key status = %d, want 403", rec.Code)
	}

	// Verify secret.key content was never modified or deleted.
	gotKey, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || string(gotKey) != "TOP-SECRET-KEY" {
		t.Fatalf("secret.key altered: err=%v content=%q", err, gotKey)
	}
}

func TestWorkspaceTraversalRejected(t *testing.T) {
	s, dir := newWorkspaceTestServer(t)
	if err := os.WriteFile(filepath.Join(dir, "root.txt"), []byte("root"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tasks", "1"), 0o755); err != nil {
		t.Fatal(err)
	}

	traversals := []string{
		"..",
		"../etc/passwd",
		"../root.txt",
		"/../root.txt",
		"tasks/../../etc/passwd",
		"tasks/1/../../secret.key",
		`tasks\..\secret.key`,
	}
	for _, p := range traversals {
		q := url.QueryEscape(p)

		rec := httptest.NewRecorder()
		s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path="+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("wsRead(%q) status = %d, want 400", p, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsList(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/list?path="+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("wsList(%q) status = %d, want 400", p, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsDownload(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/download?path="+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("wsDownload(%q) status = %d, want 400", p, rec.Code)
		}

		body, _ := json.Marshal(map[string]string{"path": p, "content": "x"})
		rec = httptest.NewRecorder()
		s.wsWrite(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/write", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("wsWrite(%q) status = %d, want 400", p, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsDelete(rec, httptest.NewRequest(http.MethodDelete, "/api/workspace/delete?path="+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("wsDelete(%q) status = %d, want 400", p, rec.Code)
		}
	}
}

func TestWorkspaceSymlinkEscapeBlocked(t *testing.T) {
	s, dir := newWorkspaceTestServer(t)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("OUTSIDE-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("KEY-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	taskDir := filepath.Join(dir, "tasks", "7")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "report.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	danglingTarget := filepath.Join(outsideDir, "must-not-create.txt")
	danglingDirTarget := filepath.Join(outsideDir, "missing-dir")
	links := map[string]string{
		"escape_file":   outsideFile,
		"escape_dir":    outsideDir,
		"dangling_file": danglingTarget,
		"dangling_dir":  danglingDirTarget,
		"secret_link":   filepath.Join("..", "..", "secret.key"),
		"root_link":     filepath.Join("..", ".."),
	}
	if _, err := os.Stat("/etc/passwd"); err == nil {
		links["passwd_link"] = "/etc/passwd"
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(taskDir, name)); err != nil {
			t.Fatal(err)
		}
	}

	// Listing tasks/7 must hide all escaping, dangling, and protected-targeting symlinks.
	rec := httptest.NewRecorder()
	s.wsList(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/list?path=tasks/7", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("wsList(tasks/7) status = %d, want 200", rec.Code)
	}
	entries := decodeWSList(t, rec.Body.Bytes())
	if len(entries) != 2 {
		// Only report.txt and root_link (which points inside realBase) may appear;
		// escaping, dangling, and secret_link symlinks must be filtered out.
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name)
		}
		t.Fatalf("wsList(tasks/7) entries = %v, want only report.txt and root_link", names)
	}
	for _, e := range entries {
		switch e.Name {
		case "escape_file", "escape_dir", "dangling_file", "dangling_dir", "secret_link", "passwd_link":
			t.Fatalf("dangerous symlink %q leaked in wsList", e.Name)
		}
	}

	// Every read/download/write/mkdir/delete through escaping, dangling, or protected symlinks must fail with 403.
	blockedPaths := []string{
		"tasks/7/escape_file",
		"tasks/7/escape_dir",
		"tasks/7/escape_dir/outside.txt",
		"tasks/7/escape_dir/new-file.txt",
		"tasks/7/dangling_file",
		"tasks/7/dangling_dir/new-file.txt",
		"tasks/7/secret_link",
		"tasks/7/root_link/secret.key",
	}
	if _, ok := links["passwd_link"]; ok {
		blockedPaths = append(blockedPaths, "tasks/7/passwd_link")
	}

	for _, p := range blockedPaths {
		q := url.QueryEscape(p)

		rec = httptest.NewRecorder()
		s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path="+q, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsRead(%q) status = %d, want 403", p, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsDownload(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/download?path="+q, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsDownload(%q) status = %d, want 403", p, rec.Code)
		}

		body, _ := json.Marshal(map[string]string{"path": p, "content": "pwned"})
		rec = httptest.NewRecorder()
		s.wsWrite(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/write", bytes.NewReader(body)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsWrite(%q) status = %d, want 403", p, rec.Code)
		}

		mkBody, _ := json.Marshal(map[string]string{"path": p})
		rec = httptest.NewRecorder()
		s.wsMkdir(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/mkdir", bytes.NewReader(mkBody)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsMkdir(%q) status = %d, want 403", p, rec.Code)
		}

		rec = httptest.NewRecorder()
		s.wsDelete(rec, httptest.NewRequest(http.MethodDelete, "/api/workspace/delete?path="+q, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("wsDelete(%q) status = %d, want 403", p, rec.Code)
		}
	}

	// Confirm outside files were neither modified nor created.
	gotOutside, err := os.ReadFile(outsideFile)
	if err != nil || string(gotOutside) != "OUTSIDE-SECRET" {
		t.Fatalf("outside file modified: err=%v content=%q", err, gotOutside)
	}
	if _, err := os.Stat(danglingTarget); !os.IsNotExist(err) {
		t.Fatalf("dangling symlink target was created: err=%v", err)
	}
}

func TestWorkspaceLegitimateTaskFilesCRUD(t *testing.T) {
	s, dir := newWorkspaceTestServer(t)

	// 1. mkdir tasks/99/notes
	rec := httptest.NewRecorder()
	s.wsMkdir(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/mkdir", strings.NewReader(`{"path":"tasks/99/notes"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("wsMkdir status = %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. write tasks/99/notes/report.txt
	rec = httptest.NewRecorder()
	s.wsWrite(rec, httptest.NewRequest(http.MethodPost, "/api/workspace/write", strings.NewReader(`{"path":"tasks/99/notes/report.txt","content":"finding details"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("wsWrite status = %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. list tasks/99/notes
	rec = httptest.NewRecorder()
	s.wsList(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/list?path=tasks/99/notes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("wsList status = %d (%s)", rec.Code, rec.Body.String())
	}
	entries := decodeWSList(t, rec.Body.Bytes())
	if len(entries) != 1 || entries[0].Name != "report.txt" || entries[0].Path != "tasks/99/notes/report.txt" {
		t.Fatalf("unexpected entries = %+v", entries)
	}

	// 4. read tasks/99/notes/report.txt
	rec = httptest.NewRecorder()
	s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path=tasks/99/notes/report.txt", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("wsRead status = %d (%s)", rec.Code, rec.Body.String())
	}
	var readResp struct {
		Path    string `json:"path"`
		Binary  bool   `json:"binary"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &readResp); err != nil {
		t.Fatal(err)
	}
	if readResp.Binary || readResp.Content != "finding details" || readResp.Path != "tasks/99/notes/report.txt" {
		t.Fatalf("unexpected read response = %+v", readResp)
	}

	// 5. download tasks/99/notes/report.txt
	rec = httptest.NewRecorder()
	s.wsDownload(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/download?path=tasks/99/notes/report.txt", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "finding details" {
		t.Fatalf("wsDownload = %d %q", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "report.txt") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}

	// 6. upload into tasks/99/notes
	var uploadBuf bytes.Buffer
	mw := multipart.NewWriter(&uploadBuf)
	fw, err := mw.CreateFormFile("file", "extra.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("uploaded payload"))
	_ = mw.Close()
	uploadReq := httptest.NewRequest(http.MethodPost, "/api/workspace/upload?path=tasks/99/notes", &uploadBuf)
	uploadReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	s.wsUpload(rec, uploadReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("wsUpload status = %d (%s)", rec.Code, rec.Body.String())
	}
	if got, err := os.ReadFile(filepath.Join(dir, "tasks", "99", "notes", "extra.txt")); err != nil || string(got) != "uploaded payload" {
		t.Fatalf("uploaded file mismatch: err=%v content=%q", err, got)
	}

	// 7. delete tasks/99/notes/report.txt
	rec = httptest.NewRecorder()
	s.wsDelete(rec, httptest.NewRequest(http.MethodDelete, "/api/workspace/delete?path=tasks/99/notes/report.txt", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("wsDelete status = %d (%s)", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "tasks", "99", "notes", "report.txt")); !os.IsNotExist(err) {
		t.Fatalf("deleted file still exists: err=%v", err)
	}
}
