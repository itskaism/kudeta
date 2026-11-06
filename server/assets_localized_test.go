// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every user-facing literal owned by the asset slice must stay Korean. The DB
// package pins the manual provenance label; these are the server-side ones.
func TestAssetMessagesAreKorean(t *testing.T) {
	for label, message := range map[string]string{
		"task-request-too-large": errTaskAssetRequestTooLarge,
		"scope-assets-conflict":  errTaskAssetScopeConflict,
		"company-request-large":  errCompanyRequestTooLarge,
		"company-name-conflict":  errCompanyNameConflict,
		"api-provenance":         taskAssetSourceAPISummary,
		"task-provenance":        taskAssetSourceTaskSummary,
	} {
		assertKoreanError(t, label, message)
	}
}

// These validators run before any store access, so a bare Manager with one task
// reaches the conflict guard, the body cap and the company decoder.
func TestAssetValidationResponsesAreKorean(t *testing.T) {
	pinKorean(t)
	s := &Server{m: &Manager{tasks: map[string]*Task{"1": {ID: "1"}}}}

	conflict := httptest.NewRequest(http.MethodPost, "/api/tasks/1/assets",
		strings.NewReader(`{"scope":["example.com"],"asset_ids":[3]}`))
	conflict.SetPathValue("id", "1")
	rec := httptest.NewRecorder()
	s.attachTaskAssets(rec, conflict)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorField(t, rec.Body.Bytes()); got != errTaskAssetScopeConflict {
		t.Fatalf("error=%q, want %q", got, errTaskAssetScopeConflict)
	}
	assertKoreanError(t, "conflict", errTaskAssetScopeConflict)

	oversized := httptest.NewRequest(http.MethodPost, "/api/tasks/1/assets",
		strings.NewReader(`{"source_summary":"`+strings.Repeat("x", maxTaskAssetRequestBytes+1)+`"}`))
	oversized.SetPathValue("id", "1")
	rec = httptest.NewRecorder()
	s.attachTaskAssets(rec, oversized)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorField(t, rec.Body.Bytes()); got != errTaskAssetRequestTooLarge {
		t.Fatalf("error=%q, want %q", got, errTaskAssetRequestTooLarge)
	}

	company := httptest.NewRequest(http.MethodPost, "/api/companies",
		strings.NewReader(`{"name":"`+strings.Repeat("y", maxCompanyMutationBodyBytes+1)+`"}`))
	rec = httptest.NewRecorder()
	var target map[string]any
	if decodeCompanyMutationRequest(rec, company, &target) {
		t.Fatal("oversized company body decoded")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorField(t, rec.Body.Bytes()); got != errCompanyRequestTooLarge {
		t.Fatalf("error=%q, want %q", got, errCompanyRequestTooLarge)
	}
}
