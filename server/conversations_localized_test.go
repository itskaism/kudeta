// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The conversation API answers Korean throughout; these tests pin each response
// constant and the request-to-response wiring for the body-size branch.

func TestConversationErrorConstantsLocalized(t *testing.T) {
	for _, tc := range []struct{ label, message string }{
		{"request_too_large", convErrRequestTooLarge},
		{"agent_key_empty", convErrAgentKeyEmpty},
		{"agent_key_too_long", fmt.Sprintf(convErrAgentKeyTooLong, maxConversationAgentKeyRunes)},
		{"agent_not_found", convErrAgentNotFound},
		{"llm_profile", convErrLLMProfile},
		{"title_too_long", fmt.Sprintf(convErrTitleTooLong, maxConversationTitleRunes)},
		{"title_or_pinned", convErrTitleOrPinned},
		{"title_empty", convErrTitleEmpty},
		{"bad_conv_id", convErrBadConvID},
		{"ids_count", fmt.Sprintf(convErrIDsCount, maxConversationDeleteBatch)},
		{"message_empty", convErrMessageEmpty},
		{"busy", convErrBusy},
	} {
		assertKoreanError(t, tc.label, tc.message)
	}
}

func TestDecodeConversationRequestTooLargeLocalized(t *testing.T) {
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
	var response struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v (%q)", err, rec.Body.String())
	}
	if response.Error != convErrRequestTooLarge {
		t.Fatalf("error = %q, want %q", response.Error, convErrRequestTooLarge)
	}
	assertKoreanError(t, "too_large.response", response.Error)
}

func TestConversationDefaultTitlesLocalized(t *testing.T) {
	assertKoreanError(t, "default_title", convDefaultTitle)
	assertKoreanError(t, "attachment_title", convAttachmentTitle)
	if convDefaultTitle == convAttachmentTitle {
		t.Fatalf("default and attachment titles must differ: %q", convDefaultTitle)
	}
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

func TestConversationRetestReasonsLocalized(t *testing.T) {
	for label, message := range map[string]string{
		"failed_to_start":     convRetestFailedToStart,
		"status_read_failed":  convRetestStatusReadFailed,
		"stopped_or_shutdown": convRetestStoppedOrClosed,
	} {
		assertKoreanError(t, label, message)
	}
}

func TestTranscriptErrorSummaryLocalized(t *testing.T) {
	for _, tc := range []struct{ label, prefix, want string }{
		{"chat_turn", "", "(오류: connection reset)"},
		{"main_agent", "메인 에이전트", "(메인 에이전트 오류: connection reset)"},
	} {
		got := transcriptErrorSummary(tc.prefix, "connection reset")
		if got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.label, got, tc.want)
		}
		if !strings.Contains(got, "connection reset") {
			t.Fatalf("%s: original error lost: %q", tc.label, got)
		}
		if strings.ContainsAny(got, "（）：") {
			t.Fatalf("%s: full-width punctuation survived: %q", tc.label, got)
		}
		assertKoreanError(t, tc.label+".wrapper", strings.ReplaceAll(got, "connection reset", ""))
	}
}
