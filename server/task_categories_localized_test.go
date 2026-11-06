// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// decodeErrorField extracts writeErr's error field so message content can be
// asserted word for word.
func decodeErrorField(t *testing.T, body []byte) string {
	t.Helper()
	var response struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, body)
	}
	return response.Error
}

func TestTaskCategoryMessagesAreKorean(t *testing.T) {
	for label, message := range map[string]string{
		"too-large":  errTaskCatRequestTooLarge,
		"name-empty": errTaskCatNameEmpty,
		"name-long":  errTaskCatNameTooLong,
		"conflict":   errTaskCatNameConflict,
		"invalid-id": errTaskCatInvalidID,
		"batch-size": fmt.Sprintf(errTaskCatBatchSizeFmt, db.MaxTaskCategoryBatchSize),
	} {
		assertKoreanError(t, label, message)
	}
}

// Every path here stops before a database call.
func TestTaskCategoryValidatorsRespondInKorean(t *testing.T) {
	decode := func(name, body string) string {
		req := httptest.NewRequest(http.MethodPost, "/api/task-categories", strings.NewReader(body))
		rec := httptest.NewRecorder()
		if _, ok := decodeTaskCategoryRequest(rec, req); ok {
			t.Fatalf("%s: request should fail (status=%d)", name, rec.Code)
		}
		return decodeErrorField(t, rec.Body.Bytes())
	}
	assertKoreanError(t, "blank-name", decode("blank", `{"name":"  "}`))
	assertKoreanError(t, "long-name",
		decode("long", `{"name":"`+strings.Repeat("가", db.MaxTaskCategoryNameRunes+1)+`"}`))
	assertKoreanError(t, "oversized",
		decode("oversized", `{"name":"`+strings.Repeat("a", maxTaskCategoryRequestBytes+1)+`"}`))

	rec := httptest.NewRecorder()
	if _, ok := parseCategoryIDField(rec, json.RawMessage("0")); ok {
		t.Fatal("zero category id accepted")
	}
	assertKoreanError(t, "zero-id", decodeErrorField(t, rec.Body.Bytes()))

	rec = httptest.NewRecorder()
	writeTaskCategoryError(rec, db.ErrTaskCategoryNameConflict)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status=%d, want 409", rec.Code)
	}
	assertKoreanError(t, "conflict-body", decodeErrorField(t, rec.Body.Bytes()))

	// The empty batch guard precedes every Manager dereference.
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/category/batch",
		strings.NewReader(`{"task_ids":[],"category_id":null}`))
	rec = httptest.NewRecorder()
	(&Server{}).updateTasksCategoryBatch(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty batch status=%d body=%s", rec.Code, rec.Body.String())
	}
	assertKoreanError(t, "batch-size-body", decodeErrorField(t, rec.Body.Bytes()))
}
