// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/config"
)

// Workspace responses are rendered directly by the UI; the literals stay
// Korean (no Han characters).

func TestWorkspaceErrorConstantsLocalized(t *testing.T) {
	msgs := map[string]string{
		"illegalPath":      errWsIllegalPath,
		"pathNotFound":     errWsPathNotFound,
		"notDir":           errWsNotDir,
		"fileNotFound":     errWsFileNotFound,
		"isDir":            errWsIsDir,
		"targetIsDir":      errWsTargetIsDir,
		"cannotDeleteRoot": errWsCannotDeleteRoot,
		"uploadDirMissing": errWsUploadDirMissing,
		"uploadParse":      errWsUploadParse,
		"noUploadFile":     errWsNoUploadFile,
	}
	for label, msg := range msgs {
		assertKoreanError(t, label, msg)
	}
}

func workspaceRig(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Server{m: &Manager{dir: dir}}
	s.outputLang.Store("ko")
	prev := config.CurrentLanguage
	config.CurrentLanguage = func() string { return "ko" }
	t.Cleanup(func() { config.CurrentLanguage = prev })
	return s
}

func TestWorkspaceHandlersRejectWithLocalizedBodies(t *testing.T) {
	s := workspaceRig(t)
	if err := os.WriteFile(filepath.Join(s.m.dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		method string
		body   string
		do     func(w http.ResponseWriter, r *http.Request)
		url    string
		code   int
		want   string
	}{
		{"read missing", http.MethodGet, "", s.wsRead, "/api/workspace/read?path=nope.txt", 404, errWsFileNotFound},
		{"read directory", http.MethodGet, "", s.wsRead, "/api/workspace/read?path=sub", 400, errWsIsDir},
		{"list missing", http.MethodGet, "", s.wsList, "/api/workspace/list?path=nope", 404, errWsPathNotFound},
		{"list file", http.MethodGet, "", s.wsList, "/api/workspace/list?path=a.txt", 400, errWsNotDir},
		{"delete root", http.MethodDelete, "", s.wsDelete, "/api/workspace/delete?path=", 400, errWsCannotDeleteRoot},
		{"write directory", http.MethodPost, `{"path":"sub","content":"x"}`, s.wsWrite, "/api/workspace/write", 400, errWsTargetIsDir},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req *http.Request
			if tc.body == "" {
				req = httptest.NewRequest(tc.method, tc.url, nil)
			} else {
				req = httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
			}
			rec := httptest.NewRecorder()
			tc.do(rec, req)
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.code, rec.Body.String())
			}
			got := decodeErrorField(t, rec.Body.Bytes())
			if got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
			assertKoreanError(t, tc.name, got)
		})
	}
}
