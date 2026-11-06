// SPDX-License-Identifier: AGPL-3.0-or-later
// Task-template messages are Korean and the bounded decoder behaves on the wire.

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestTaskTemplateMessagesAreKorean(t *testing.T) {
	assertKoreanError(t, "request-too-large", errTaskTemplateRequestTooLarge)
	assertKoreanError(t, "name-conflict", errTaskTemplateNameConflict)
	assertKoreanError(t, "rule-invalid", errTaskTemplateRuleInvalid)
	assertKoreanError(t, "no-fields", errTaskTemplateNoFields)
	assertKoreanError(t, "field-too-long",
		fmt.Sprintf(errTaskTemplateFieldTooLongFmt, "name", db.MaxTaskTemplateNameRunes))
}

func TestTaskTemplateDecodeAndValidation(t *testing.T) {
	// Oversize is rejected before any database access.
	body := `{"name":"` + strings.Repeat("a", maxTaskTemplateRequestBytes+1) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/task-templates", strings.NewReader(body))
	rec := httptest.NewRecorder()
	var decoded taskTemplateRequest
	if _, ok := decodeTaskTemplateRequest(rec, req, &decoded); ok {
		t.Fatalf("oversize body decoded (status=%d)", rec.Code)
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status=%d, want 413", rec.Code)
	}
	assertKoreanError(t, "oversize-body", decodeErrorField(t, rec.Body.Bytes()))

	// Malformed JSON gets a 400.
	req = httptest.NewRequest(http.MethodPost, "/api/task-templates", strings.NewReader("{"))
	rec = httptest.NewRecorder()
	if _, ok := decodeTaskTemplateRequest(rec, req, &decoded); ok || rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body: ok=true or status=%d", rec.Code)
	}

	// Presence detection keeps explicit nulls visible to PATCH.
	req = httptest.NewRequest(http.MethodPatch, "/api/task-templates/1", strings.NewReader(`{"category_id":null}`))
	rec = httptest.NewRecorder()
	present, ok := decodeTaskTemplateRequest(rec, req, &decoded)
	if !ok {
		t.Fatalf("patch decode failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, found := present["category_id"]; !found {
		t.Fatal("explicit null category_id lost")
	}

	longName := strings.Repeat("가", db.MaxTaskTemplateNameRunes+1)
	if err := validateTaskTemplateRequest(taskTemplateRequest{Name: &longName}); err == nil {
		t.Fatal("overlong name accepted")
	} else {
		assertKoreanError(t, "name-too-long", err.Error())
	}
	// Name length is measured after whitespace collapsing.
	spaced := "  " + strings.Repeat("가", db.MaxTaskTemplateNameRunes-1) + "  "
	if err := validateTaskTemplateRequest(taskTemplateRequest{Name: &spaced}); err != nil {
		t.Fatalf("collapsed name wrongly rejected: %v", err)
	}
	goal := strings.Repeat("x", db.MaxTaskTemplateTextRunes+1)
	if err := validateTaskTemplateRequest(taskTemplateRequest{Goal: &goal}); err == nil {
		t.Fatal("overlong goal accepted")
	}

	rec = httptest.NewRecorder()
	writeTaskTemplateErr(rec, db.ErrTaskTemplateNameConflict)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status=%d, want 409", rec.Code)
	}
	assertKoreanError(t, "name-conflict-response", decodeErrorField(t, rec.Body.Bytes()))

	rec = httptest.NewRecorder()
	writeTaskTemplateErr(rec, db.ErrTaskTemplateNotFound)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing status=%d, want 404", rec.Code)
	}
}
