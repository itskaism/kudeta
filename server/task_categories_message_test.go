// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func decodeErrorField(t *testing.T, body []byte) string {
	t.Helper()
	var response struct {
		Error *string `json:"error"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, body)
	}
	if response.Error == nil {
		t.Fatalf("response must contain a string error field: %s", body)
	}
	return *response.Error
}
func TestTaskCategoryValidatorsRespond(t *testing.T) {
	decode := func(name, body string, code int) {
		req := httptest.NewRequest(http.MethodPost, "/api/task-categories", strings.NewReader(body))
		rec := httptest.NewRecorder()
		if _, ok := decodeTaskCategoryRequest(rec, req); ok {
			t.Fatalf("%s: request should fail (status=%d)", name, rec.Code)
		}
		if rec.Code != code {
			t.Fatalf("%s: status=%d, want %d (body %s)", name, rec.Code, code, rec.Body.Bytes())
		}
		decodeErrorField(t, rec.Body.Bytes())
	}
	decode("long", `{"name":"`+strings.Repeat("가", db.MaxTaskCategoryNameRunes+1)+`"}`, http.StatusBadRequest)
	decode("oversized", `{"name":"`+strings.Repeat("a", maxTaskCategoryRequestBytes+1)+`"}`, http.StatusRequestEntityTooLarge)

	rec := httptest.NewRecorder()
	if _, ok := parseCategoryIDField(rec, json.RawMessage("0")); ok {
		t.Fatal("zero category id accepted")
	}

	rec = httptest.NewRecorder()
	writeTaskCategoryError(rec, db.ErrTaskCategoryNameConflict)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status=%d, want 409", rec.Code)
	}

	// The empty batch guard precedes every Manager dereference.
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/category/batch",
		strings.NewReader(`{"task_ids":[],"category_id":null}`))
	rec = httptest.NewRecorder()
	(&Server{}).updateTasksCategoryBatch(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty batch status=%d body=%s", rec.Code, rec.Body.String())
	}
}
