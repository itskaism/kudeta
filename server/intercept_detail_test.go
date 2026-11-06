// SPDX-License-Identifier: AGPL-3.0-or-later
// Approval detail, execution navigation and decision responses.

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
)

func TestInterceptDetailWithoutStore(t *testing.T) {
	s := &Server{m: &Manager{}}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		path    string
	}{
		{"detail", s.interceptDetail, "/api/intercept/history/1"},
		{"execution", s.interceptExecution, "/api/intercept/history/1/execution"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.SetPathValue("id", "1")
		rec := httptest.NewRecorder()
		tc.handler(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestInterceptDetailHTTP(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("no test database configured")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	// Only the interceptor is attached: no task schedulers or global tool
	// assembly are started.
	m := &Manager{pg: d, interceptor: intercept.New(d)}
	s := &Server{m: m, jwtKey: []byte("approval-http-test-signing-key")}
	handler := s.Handler()
	token, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.pg.CreateInterceptPending(0, 0, "approval-http", "test", "Write", []byte(`{}`), "[model] confirm",
		&db.InterceptAudit{InitialAction: "ask", UserMessage: "snapshot", ExecutionStatus: "not_started"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM intercept_pending WHERE id=$1`, id) })

	do := func(method, path, body string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if authenticated {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	path := fmt.Sprintf("/api/intercept/history/%d", id)
	if rec := do(http.MethodGet, path, "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unprotected detail: %d", rec.Code)
	}
	executionPath := path + "/execution"
	if rec := do(http.MethodGet, executionPath, "", false); rec.Code != http.StatusUnauthorized {
		t.Fatal("unprotected execution source")
	}
	if rec := do(http.MethodGet, executionPath, "", true); rec.Code != http.StatusConflict {
		t.Fatalf("legacy source: %d", rec.Code)
	}
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/api/intercept/history/0/execution", http.StatusBadRequest},
		{"/api/intercept/history/not-a-number/execution", http.StatusBadRequest},
		{"/api/intercept/history/9223372036854775807/execution", http.StatusNotFound},
	} {
		if rec := do(http.MethodGet, tc.path, "", true); rec.Code != tc.status {
			t.Fatalf("%s: %d", tc.path, rec.Code)
		}
	}

	conv, err := d.CreateConversation("test", "approval navigation", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM conversations WHERE id=$1`, conv.ID) })
	seq, err := d.AppendConvActivity(conv.ID, db.Activity{Worker: "test", Kind: "tool_use", Tool: "Bash", ToolUseID: "http-source", Summary: "pwd"})
	if err != nil {
		t.Fatal(err)
	}
	sourceID, err := d.CreateInterceptPending(0, conv.ID, "", "test", "Bash", []byte(`{"command":"pwd"}`), "review",
		&db.InterceptAudit{ToolUseID: "http-source", Correlation: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM intercept_pending WHERE id=$1`, sourceID) })

	reply := do(http.MethodGet, fmt.Sprintf("/api/intercept/history/%d/execution", sourceID), "", true)
	var execution struct {
		Seq            int64         `json:"seq"`
		ConversationID int64         `json:"conversation_id"`
		Items          []ActivityDTO `json:"items"`
	}
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &execution) != nil ||
		execution.Seq != seq || execution.ConversationID != conv.ID ||
		len(execution.Items) != 1 || execution.Items[0].Seq != seq {
		t.Fatalf("source reply: %d %s", reply.Code, reply.Body.String())
	}

	if err := d.DeleteConversation(conv.ID); err != nil {
		t.Fatal(err)
	}
	deleted := do(http.MethodGet, fmt.Sprintf("/api/intercept/history/%d/execution?conversation=%d", sourceID, conv.ID), "", true)
	if deleted.Code != http.StatusGone || !strings.Contains(deleted.Body.String(), "The conversation has been deleted") {
		t.Fatalf("deleted conversation: %d %s", deleted.Code, deleted.Body.String())
	}

	rec := do(http.MethodGet, path, "", true)
	var detail db.InterceptDetail
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &detail) != nil ||
		detail.Audit == nil || detail.Audit.UserMessage != "snapshot" {
		t.Fatalf("detail: %d %s", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/api/intercept/history/not-a-number", http.StatusBadRequest},
		{"/api/intercept/history/0", http.StatusBadRequest},
		{"/api/intercept/history/9223372036854775807", http.StatusNotFound},
	} {
		if rec := do(http.MethodGet, tc.path, "", true); rec.Code != tc.code {
			t.Fatalf("%s: %d", tc.path, rec.Code)
		}
	}

	decisionPath := fmt.Sprintf("/api/intercept/pending/%d/decide", id)
	if rec := do(http.MethodPost, decisionPath, `{"decision":"denied"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("decide: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, decisionPath, `{"decision":"allowed"}`, true); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate decision: %d", rec.Code)
	}
}
