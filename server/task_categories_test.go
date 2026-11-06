// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The batch route must be registered ahead of /api/tasks/{id}/..., validate
// before touching the database, and report stale ids per item.
func TestTaskCategoryBatchRoute(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer m.Close()

	dir := t.TempDir()
	s := New(context.Background(), m, dir, dir, dir)
	token, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/category/batch", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := post(`{"task_ids":["1"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "category_id is required") {
		t.Fatalf("omitted category_id: status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = post(`{"task_ids":[],"category_id":null}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "task_ids must be between") {
		t.Fatalf("empty selection: status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = post(`{"task_ids":["999999999","abc","999999999"],"category_id":null}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Items []struct {
			ID    string `json:"id"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		} `json:"items"`
		Category *struct {
			ID int64 `json:"id"`
		} `json:"category"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	if len(response.Items) != 2 {
		t.Fatalf("items=%+v, want deduplicated pair", response.Items)
	}
	if response.Items[0].ID != "999999999" || response.Items[0].OK || response.Items[0].Error != "task not found" {
		t.Fatalf("stale id item=%+v", response.Items[0])
	}
	if response.Items[1].ID != "abc" || response.Items[1].OK || response.Items[1].Error != "bad task id" {
		t.Fatalf("malformed id item=%+v", response.Items[1])
	}
	if response.Category != nil {
		t.Fatalf("category=%+v, want null while clearing", response.Category)
	}
}
