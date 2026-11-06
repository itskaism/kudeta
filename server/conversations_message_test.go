// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeConversationRequestTooLarge(t *testing.T) {
	body := `{"title":"` + strings.Repeat("가", maxConversationRequestBytes) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/conversations", strings.NewReader(body))
	rec := httptest.NewRecorder()
	var out struct {
		Title string `json:"title"`
	}
	if decodeConversationRequest(rec, req, &out) {
		t.Fatal("oversized body decoded successfully")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
	decodeErrorField(t, rec.Body.Bytes())
}

func TestIsDefaultConversationTitle(t *testing.T) {
	for _, title := range []string{"", convDefaultTitle} {
		if !isDefaultConversationTitle(title) {
			t.Fatalf("%q should be auto-titled", title)
		}
	}
	if isDefaultConversationTitle("my own title") {
		t.Fatal("a user title must survive auto-titling")
	}
}

func TestTranscriptErrorSummary(t *testing.T) {
	for _, tc := range []struct{ label, prefix string }{
		{"chat_turn", ""},
		{"main_agent", "Main agent"},
	} {
		got := transcriptErrorSummary(tc.prefix, "connection reset")
		if !strings.Contains(got, "connection reset") {
			t.Fatalf("%s: original error lost: %q", tc.label, got)
		}
		if tc.prefix != "" && !strings.Contains(got, tc.prefix) {
			t.Fatalf("%s: actor label lost: %q", tc.label, got)
		}
	}
}
