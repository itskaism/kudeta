// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceHandlersRejectInvalidTargets(t *testing.T) {
	s := &Server{m: &Manager{dir: t.TempDir()}}
	if err := os.Mkdir(filepath.Join(s.m.dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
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
	}{
		{"read missing", http.MethodGet, "", s.wsRead, "/api/workspace/read?path=nope.txt", 404},
		{"read directory", http.MethodGet, "", s.wsRead, "/api/workspace/read?path=sub", 400},
		{"list missing", http.MethodGet, "", s.wsList, "/api/workspace/list?path=nope", 404},
		{"list file", http.MethodGet, "", s.wsList, "/api/workspace/list?path=a.txt", 400},
		{"delete root", http.MethodDelete, "", s.wsDelete, "/api/workspace/delete?path=", 400},
		{"write directory", http.MethodPost, `{"path":"sub","content":"x"}`, s.wsWrite, "/api/workspace/write", 400},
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
			decodeErrorField(t, rec.Body.Bytes())
		})
	}
}
