// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConstraintMessagesAreKorean(t *testing.T) {
	for label, message := range map[string]string{
		"add-blocked":    errConstraintTaskDeletingAdd,
		"edit-blocked":   errConstraintTaskDeletingEdit,
		"delete-blocked": errConstraintTaskDeletingDelete,
		"empty-text":     errConstraintTextEmpty,
		"bad-kind":       errConstraintKindInvalid,
	} {
		assertKoreanError(t, label, message)
	}
}

// Both barrier states and the text/kind validators run without touching a
// Store, so an empty Engine and one task suffice.
func TestConstraintHandlerResponsesAreKorean(t *testing.T) {
	server := func(deleting bool) *Server {
		s := &Server{
			m:      &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}},
			engine: &Engine{},
		}
		if deleting {
			s.engine.deleting.Store("t1", true)
		}
		return s
	}
	request := func(body, cid string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/t1/constraints", strings.NewReader(body))
		req.SetPathValue("id", "t1")
		if cid != "" {
			req.SetPathValue("cid", cid)
		}
		return req
	}

	cases := []struct {
		name     string
		handler  func(*Server) http.HandlerFunc
		deleting bool
		body     string
		cid      string
		status   int
		want     string
	}{
		{"add-deleting", func(s *Server) http.HandlerFunc { return s.addConstraint }, true,
			`{"text":"port only","kind":"allow"}`, "", http.StatusConflict, errConstraintTaskDeletingAdd},
		{"add-empty", func(s *Server) http.HandlerFunc { return s.addConstraint }, false,
			`{"text":"  ","kind":"allow"}`, "", http.StatusBadRequest, errConstraintTextEmpty},
		{"add-bad-kind", func(s *Server) http.HandlerFunc { return s.addConstraint }, false,
			`{"text":"no scans","kind":"maybe"}`, "", http.StatusBadRequest, errConstraintKindInvalid},
		{"edit-deleting", func(s *Server) http.HandlerFunc { return s.editConstraint }, true,
			`{"text":"edited","kind":"deny"}`, "8", http.StatusConflict, errConstraintTaskDeletingEdit},
		{"edit-empty", func(s *Server) http.HandlerFunc { return s.editConstraint }, false,
			`{"text":" ","kind":"deny"}`, "8", http.StatusBadRequest, errConstraintTextEmpty},
		{"edit-bad-kind", func(s *Server) http.HandlerFunc { return s.editConstraint }, false,
			`{"text":"edited","kind":"sometimes"}`, "8", http.StatusBadRequest, errConstraintKindInvalid},
		{"delete-deleting", func(s *Server) http.HandlerFunc { return s.deleteConstraint }, true,
			"", "8", http.StatusConflict, errConstraintTaskDeletingDelete},
		{"edit-bad-id", func(s *Server) http.HandlerFunc { return s.editConstraint }, false,
			`{"text":"edited","kind":"deny"}`, "0", http.StatusBadRequest, "bad constraint id"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c.handler(server(c.deleting))(rec, request(c.body, c.cid))
			if rec.Code != c.status {
				t.Fatalf("status=%d, want %d (body %q)", rec.Code, c.status, rec.Body.String())
			}
			got := decodeErrorField(t, rec.Body.Bytes())
			if got != c.want {
				t.Fatalf("error=%q, want %q", got, c.want)
			}
			assertKoreanError(t, c.name, got)
		})
	}
}

func TestNormalizeConstraintKind(t *testing.T) {
	for input, want := range map[string]string{
		" ALLOW ": "allow",
		"deny":    "deny",
		"maybe":   "",
		"":        "",
	} {
		if got := normalizeConstraintKind(input); got != want {
			t.Fatalf("normalize(%q)=%q, want %q", input, got, want)
		}
	}
}
