// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDeepenFindingBodyTooLargeLocalized drives the 413 path. It fails inside
// MaxBytesReader before touching the database, so an empty Server suffices.
func TestDeepenFindingBodyTooLargeLocalized(t *testing.T) {
	s := &Server{}
	body := `{"description":"` + strings.Repeat("a", 33<<10) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/exploration/findings/1/deepen", strings.NewReader(body))
	req.SetPathValue("id", "1")
	recorder := httptest.NewRecorder()
	s.deepenFinding(recorder, req)

	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusRequestEntityTooLarge, recorder.Body.String())
	}
	var response struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v (body %q)", err, recorder.Body.String())
	}
	const want = "요청 본문이 너무 큽니다"
	if response.Error != want {
		t.Fatalf("message = %q, want %q", response.Error, want)
	}
	assertKoreanError(t, "body_too_large", response.Error)
}

// TestFindingFollowUpAuditSummaryLocalized pins the activity summary written
// with every manual deep-exploitation intent. The writer needs a transaction,
// so the constant is asserted directly.
func TestFindingFollowUpAuditSummaryLocalized(t *testing.T) {
	assertKoreanError(t, "follow_up_summary", auditFindingFollowUpSummary)
}
