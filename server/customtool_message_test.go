// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestCustomToolCreateValidation(t *testing.T) {
	cases := []struct {
		name, body string
	}{
		{"bad-key", `{"key":"BadKey","kind":"command"}`},
		{"bad-kind", `{"key":"goodkey","kind":"bogus"}`},
		{"http-no-schema", `{"key":"goodkey","kind":"http"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{m: &Manager{pg: &db.DB{}}}
			req := httptest.NewRequest(http.MethodPost, "/api/tools/custom", strings.NewReader(c.body))
			rec := httptest.NewRecorder()
			s.pgCreateCustomTool(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d (%q)", rec.Code, rec.Body.String())
			}
			decodeErrorField(t, rec.Body.Bytes())
		})
	}
}

func TestCustomToolTestRunValidation(t *testing.T) {
	cases := []struct {
		name, body, kind string
	}{
		{"bad-body", `not-json`, ""},
		{"shell", `{"kind":"shell"}`, ""},
		{"unknown-kind", `{"kind":"bogus"}`, "bogus"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{m: &Manager{pg: &db.DB{}}}
			req := httptest.NewRequest(http.MethodPost, "/api/tools/custom/test", strings.NewReader(c.body))
			rec := httptest.NewRecorder()
			s.pgTestCustomTool(rec, req)
			if rec.Code != 400 {
				t.Fatalf("expected 400, got %d (%q)", rec.Code, rec.Body.String())
			}
			got := decodeErrorField(t, rec.Body.Bytes())
			if c.kind != "" && !strings.Contains(got, c.kind) {
				t.Fatalf("unknown kind %q missing from error: %q", c.kind, got)
			}
		})
	}
}
