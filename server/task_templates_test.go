// SPDX-License-Identifier: AGPL-3.0-or-later
// Task-template HTTP contract; requires Postgres and skips without it.

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestTaskTemplateCRUDOverHTTP(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	s := New(context.Background(), m, t.TempDir(), t.TempDir(), t.TempDir())
	handler := s.Handler()
	token, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}

	request := func(method, path string, body any) (int, map[string]any) {
		var payload []byte
		if body != nil {
			payload, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	name := fmt.Sprintf("http-template-%d", time.Now().UnixNano())
	code, created := request(http.MethodPost, "/api/task-templates", map[string]any{
		"name": name, "description": "description", "goal": "goal",
	})
	if code != http.StatusCreated {
		t.Fatalf("create status=%d body=%v", code, created)
	}
	id := int64(created["id"].(float64))
	t.Cleanup(func() { _, _ = m.pg.DeleteTaskTemplate(id) })

	code, _ = request(http.MethodPost, "/api/task-templates", map[string]any{
		"name": "  " + name + "  ", "description": "dup", "goal": "dup",
	})
	if code != http.StatusConflict {
		t.Fatalf("duplicate create status=%d, want 409", code)
	}

	code, updated := request(http.MethodPatch, fmt.Sprintf("/api/task-templates/%d", id), map[string]any{"goal": "patched goal"})
	if code != http.StatusOK || updated["goal"] != "patched goal" || updated["description"] != "description" {
		t.Fatalf("patch status=%d body=%v", code, updated)
	}
	code, _ = request(http.MethodPatch, fmt.Sprintf("/api/task-templates/%d", id), map[string]any{})
	if code != http.StatusBadRequest {
		t.Fatalf("empty patch status=%d, want 400", code)
	}
	code, _ = request(http.MethodPatch, fmt.Sprintf("/api/task-templates/%d", id), map[string]any{
		"goal": strings.Repeat("x", db.MaxTaskTemplateTextRunes+1),
	})
	if code != http.StatusBadRequest {
		t.Fatalf("overlong patch status=%d, want 400", code)
	}
	code, _ = request(http.MethodPost, "/api/task-templates", map[string]any{
		"name": "oversized", "description": strings.Repeat("x", maxTaskTemplateRequestBytes+1), "goal": "goal",
	})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized create status=%d, want 413", code)
	}

	code, _ = request(http.MethodPatch, fmt.Sprintf("/api/task-templates/%d", id), map[string]any{
		"intercept_rules": []map[string]any{{"action": "bogus", "kind": "fuzzy_domain", "pattern": "x"}},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("invalid rule status=%d, want 400", code)
	}
	code, ruled := request(http.MethodPatch, fmt.Sprintf("/api/task-templates/%d", id), map[string]any{
		"intercept_rules": []map[string]any{{"enabled": true, "action": "allow", "kind": "fuzzy_domain", "pattern": "*.example.com"}},
	})
	if code != http.StatusOK {
		t.Fatalf("rule patch status=%d body=%v", code, ruled)
	}
	if rules, _ := ruled["intercept_rules"].([]any); len(rules) != 1 {
		t.Fatalf("rules not patched: %v", ruled)
	}
	code, nulled := request(http.MethodPatch, fmt.Sprintf("/api/task-templates/%d", id), map[string]any{"category_id": nil})
	if code != http.StatusOK || nulled["category_id"] != nil {
		t.Fatalf("category null status=%d body=%v", code, nulled)
	}

	code, listed := request(http.MethodGet, "/api/task-templates", nil)
	if code != http.StatusOK || listed["templates"] == nil {
		t.Fatalf("list status=%d body=%v", code, listed)
	}
	code, deleted := request(http.MethodDelete, fmt.Sprintf("/api/task-templates/%d", id), nil)
	if code != http.StatusOK || int64(deleted["deleted"].(float64)) != id {
		t.Fatalf("delete status=%d body=%v", code, deleted)
	}
	code, _ = request(http.MethodDelete, fmt.Sprintf("/api/task-templates/%d", id), nil)
	if code != http.StatusNotFound {
		t.Fatalf("second delete status=%d, want 404", code)
	}
}

// Conversation PATCH still returns the pin state and enforces both body limits.
func TestConversationPatchPinContract(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	s := New(context.Background(), m, t.TempDir(), t.TempDir(), t.TempDir())
	conversation, err := m.pg.CreateConversation("mainagent", "pin through http", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteConversation(conversation.ID) })
	token, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}
	patch := func(body any) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/conversations/%d", conversation.ID), bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := patch(map[string]any{"title": "  pinned title  ", "pinned": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var updated struct {
		Title    string  `json:"title"`
		Pinned   bool    `json:"pinned"`
		PinnedAt *string `json:"pinned_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Title != "pinned title" || !updated.Pinned || updated.PinnedAt == nil {
		t.Fatalf("unexpected patch response: %+v", updated)
	}
	if rec := patch(map[string]any{"title": strings.Repeat("x", maxConversationTitleRunes+1)}); rec.Code != http.StatusBadRequest {
		t.Fatalf("overlong title status=%d, want 400", rec.Code)
	}
	if rec := patch(map[string]any{"title": strings.Repeat("x", maxConversationRequestBytes+1)}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized patch status=%d, want 413", rec.Code)
	}
}
