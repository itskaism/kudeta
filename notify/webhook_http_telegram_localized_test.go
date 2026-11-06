// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Telegram skeletons, webhook validation and the shared HTTP layer all surface
// user-visible Korean text; each locale-sensitive branch is pinned here. Data
// is ASCII so a Han character can only come from a skeleton label.

func TestTelegramItemLabels(t *testing.T) {
	m := Message{Items: []Item{asciiStatusItem()}}
	out, kept := telegramHTML(m)
	if kept != 1 {
		t.Fatalf("kept = %d", kept)
	}
	if hasHan(out) {
		t.Errorf("Han in Telegram body:\n%s", out)
	}
	for _, want := range []string{"상태 변경", "유형", "자산", "개요", "상세 보기"} {
		if !strings.Contains(out, want) {
			t.Errorf("label %q missing:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "처리 대기 → 수정됨") {
		t.Errorf("status values not localized:\n%s", out)
	}
}

func TestTelegramBatchTitle(t *testing.T) {
	items := []Item{{Name: "a", Severity: "high"}, {Name: "b", Severity: "low"}}

	over := telegramBatchTitle(Message{WindowMinutes: 30}, items, 5)
	assertKorean(t, "telegramBatchTitle(overflow)", over)
	for _, want := range []string{"최근 30분간 · 취약점 요약 · 총 5건", "앞 2건만 표시", "나머지 3건", "다음 메시지"} {
		if !strings.Contains(over, want) {
			t.Errorf("missing %q: %q", want, over)
		}
	}

	full := telegramBatchTitle(Message{}, items, 2)
	assertKorean(t, "telegramBatchTitle(full)", full)
	if strings.Contains(full, "다음 메시지") {
		t.Errorf("no continuation expected: %q", full)
	}
	if !strings.Contains(full, "취약점 요약 · 총 2건") {
		t.Errorf("title = %q", full)
	}
}

func TestTelegramValidateMessages(t *testing.T) {
	err := (telegramChannel{}).Validate(map[string]any{})
	if err == nil {
		t.Fatal("missing token passed")
	}
	assertKorean(t, "Validate(bot_token)", err.Error())
	if !strings.Contains(err.Error(), "Bot Token") {
		t.Errorf("message = %v", err)
	}

	err = (telegramChannel{}).Validate(map[string]any{"bot_token": "t"})
	if err == nil {
		t.Fatal("missing chat id passed")
	}
	assertKorean(t, "Validate(chat_id)", err.Error())
	if !strings.Contains(err.Error(), "Chat ID") {
		t.Errorf("message = %v", err)
	}

	err = (telegramChannel{}).Validate(map[string]any{"bot_token": "t", "chat_id": "1", "base_url": "ftp://x"})
	if err == nil {
		t.Fatal("bad base_url passed")
	}
	if !strings.Contains(err.Error(), "API 주소가 올바르지 않습니다") {
		t.Errorf("message = %v", err)
	}
}

func TestTelegramSendErrorMessages(t *testing.T) {
	limited := receiver(t, 0, `{"ok":false,"error_code":429,"description":"Too Many Requests"}`, nil)
	cfg := map[string]any{"bot_token": "t", "chat_id": "1", "base_url": limited.URL}
	_, err := (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil {
		t.Fatal("429 recorded as success")
	}
	assertKorean(t, "429", err.Error())
	if !strings.Contains(err.Error(), "Telegram 요청 제한에 걸렸습니다") {
		t.Errorf("message = %v", err)
	}

	blocked := receiver(t, 0, `{"ok":false,"error_code":403,"description":"bot was blocked"}`, nil)
	cfg["base_url"] = blocked.URL
	_, err = (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil {
		t.Fatal("403 recorded as success")
	}
	assertKorean(t, "403", err.Error())
	if !strings.Contains(err.Error(), "Telegram 응답 오류 403") {
		t.Errorf("message = %v", err)
	}
}

func TestWebhookValidateMessages(t *testing.T) {
	err := (webhookChannel{}).Validate(map[string]any{})
	if err == nil {
		t.Fatal("missing url passed")
	}
	assertKorean(t, "Validate(url)", err.Error())
	if !strings.Contains(err.Error(), "대상 URL") {
		t.Errorf("message = %v", err)
	}

	err = (webhookChannel{}).Validate(map[string]any{"url": "https://example.com/hook", "method": "DELETE"})
	if err == nil {
		t.Fatal("DELETE passed")
	}
	assertKorean(t, "Validate(method)", err.Error())
	if !strings.Contains(err.Error(), "GET/POST/PUT/PATCH") {
		t.Errorf("allowed set missing: %v", err)
	}

	err = (webhookChannel{}).Validate(map[string]any{"url": "https://example.com/hook", "body_template": "{{"})
	if err == nil {
		t.Fatal("broken template passed")
	}
	assertKorean(t, "Validate(template)", err.Error())
	if !strings.Contains(err.Error(), "템플릿") {
		t.Errorf("message = %v", err)
	}
}

func TestValidateHTTPURLMessages(t *testing.T) {
	err := validateHTTPURL("ftp://example.com/x")
	if err == nil {
		t.Fatal("ftp passed")
	}
	assertKorean(t, "validateHTTPURL(scheme)", err.Error())
	if !strings.Contains(err.Error(), "http") {
		t.Errorf("supported schemes missing: %v", err)
	}

	err = validateHTTPURL("http://")
	if err == nil {
		t.Fatal("host-less URL passed")
	}
	assertKorean(t, "validateHTTPURL(host)", err.Error())
}

func TestBlockedLocalMessage(t *testing.T) {
	t.Setenv(AllowLocalTargetsEnv, "")
	err := blockInternalDial("tcp", "127.0.0.1:25", nil)
	if err == nil {
		t.Fatal("loopback passed")
	}
	assertKorean(t, "blockInternalDial", err.Error())
	if !strings.Contains(err.Error(), AllowLocalTargetsEnv) {
		t.Errorf("opt-in missing from message: %v", err)
	}
}

func TestRedactionPlaceholders(t *testing.T) {
	if got := redactRequestTarget(""); !strings.Contains(got, "해석할 수 없") {
		t.Errorf("placeholder = %q", got)
	}
	if got := redactRequestTarget("http://[::1"); !strings.Contains(got, "해석할 수 없") {
		t.Errorf("placeholder = %q", got)
	}
	// The nil-cause branch of a transport error.
	got := redactTransportError(&url.Error{Op: "Get", URL: "http://api.example"})
	if hasHan(got) {
		t.Errorf("Han in transport text: %q", got)
	}
	if !strings.Contains(got, "알 수 없는 오류") {
		t.Errorf("text = %q", got)
	}
}

func TestHTTPStatusMessages(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusForbidden, "요청을 거부했습니다"},
		{http.StatusInternalServerError, "오류가 발생했습니다"},
		{http.StatusTooManyRequests, "요청을 제한하거나"},
	}
	for _, tc := range cases {
		srv := reply(t, tc.status, "body")
		_, err := doJSON(context.Background(), http.MethodPost, srv.URL, nil, map[string]any{"a": 1})
		if err == nil {
			t.Fatalf("%d recorded as success", tc.status)
		}
		assertKorean(t, "doJSON", err.Error())
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d: message = %v", tc.status, err)
		}
	}
}
