// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The per-intent control endpoint stays registered, and batch control lives on
// its own global path rather than under a task.
func TestTaskControlRoutes(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()

	dataDir := t.TempDir()
	server := New(context.Background(), manager, dataDir, dataDir, dataDir)
	handler := server.Handler()
	token, err := authTestToken(server)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	post := func(path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	t.Run("single intent control", func(t *testing.T) {
		recorder := post("/api/tasks/missing/intents/1/control", `{"action":"pause"}`)
		if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), `"error":"task not found"`) {
			t.Fatalf("single control route: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("global batch control", func(t *testing.T) {
		recorder := post("/api/tasks/control/batch", `{"task_ids":[],"action":"pause"}`)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("batch control route: status=%d body=%s, want handler validation", recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), "task_ids") {
			t.Fatalf("batch handler not reached: %s", recorder.Body.String())
		}
	})

	t.Run("old per-task batch path", func(t *testing.T) {
		recorder := post("/api/tasks/missing/intents/control/batch", `{"action":"pause"}`)
		if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "404 page not found") {
			t.Fatalf("per-task batch path still registered: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	})
}
