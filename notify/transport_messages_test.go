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
// user-visible text; each renderer branch is pinned here. Data is ASCII so
// Hangul or Han can only come from a label left in another language.

func TestTelegramItemLabels(t *testing.T) {
	m := Message{Items: []Item{asciiStatusItem()}}
	out, kept := telegramHTML(m)
	if kept != 1 {
		t.Fatalf("kept = %d", kept)
	}
	for _, want := range []string{"Status change", "Type", "Assets", "Summary", "View details"} {
		if !strings.Contains(out, want) {
			t.Errorf("label %q missing:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "Pending → Fixed") {
		t.Errorf("status values not localized:\n%s", out)
	}
}

func TestTelegramBatchTitle(t *testing.T) {
	items := []Item{{Name: "a", Severity: "high"}, {Name: "b", Severity: "low"}}

	over := telegramBatchTitle(Message{WindowMinutes: 30}, items, 5)
	for _, want := range []string{"Last 30 minutes · Vulnerability digest · 5 total", "showing the first 2", "remaining 3", "next message"} {
		if !strings.Contains(over, want) {
			t.Errorf("missing %q: %q", want, over)
		}
	}

	full := telegramBatchTitle(Message{}, items, 2)
	if strings.Contains(full, "next message") {
		t.Errorf("no continuation expected: %q", full)
	}
	if !strings.Contains(full, "Vulnerability digest · 2 total") {
		t.Errorf("title = %q", full)
	}
}

func TestTelegramValidateMessages(t *testing.T) {
	err := (telegramChannel{}).Validate(map[string]any{})
	if err == nil {
		t.Fatal("missing token passed")
	}
	if !strings.Contains(err.Error(), "bot token") {
		t.Errorf("message = %v", err)
	}

	err = (telegramChannel{}).Validate(map[string]any{"bot_token": "t"})
	if err == nil {
		t.Fatal("missing chat id passed")
	}
	if !strings.Contains(err.Error(), "chat ID") {
		t.Errorf("message = %v", err)
	}

	err = (telegramChannel{}).Validate(map[string]any{"bot_token": "t", "chat_id": "1", "base_url": "ftp://x"})
	if err == nil {
		t.Fatal("bad base_url passed")
	}
	if !strings.Contains(err.Error(), "API address is invalid") {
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
	if !strings.Contains(err.Error(), "Telegram rate limit hit") {
		t.Errorf("message = %v", err)
	}

	blocked := receiver(t, 0, `{"ok":false,"error_code":403,"description":"bot was blocked"}`, nil)
	cfg["base_url"] = blocked.URL
	_, err = (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil {
		t.Fatal("403 recorded as success")
	}
	if !strings.Contains(err.Error(), "Telegram response error 403") {
		t.Errorf("message = %v", err)
	}
}

func TestWebhookValidateMessages(t *testing.T) {
	err := (webhookChannel{}).Validate(map[string]any{})
	if err == nil {
		t.Fatal("missing url passed")
	}
	if !strings.Contains(err.Error(), "target URL") {
		t.Errorf("message = %v", err)
	}

	err = (webhookChannel{}).Validate(map[string]any{"url": "https://example.com/hook", "method": "DELETE"})
	if err == nil {
		t.Fatal("DELETE passed")
	}
	if !strings.Contains(err.Error(), "GET/POST/PUT/PATCH") {
		t.Errorf("allowed set missing: %v", err)
	}

	err = (webhookChannel{}).Validate(map[string]any{"url": "https://example.com/hook", "body_template": "{{"})
	if err == nil {
		t.Fatal("broken template passed")
	}
	if !strings.Contains(err.Error(), "template") {
		t.Errorf("message = %v", err)
	}
}

func TestValidateHTTPURLMessages(t *testing.T) {
	err := validateHTTPURL("ftp://example.com/x")
	if err == nil {
		t.Fatal("ftp passed")
	}
	if !strings.Contains(err.Error(), "http") {
		t.Errorf("supported schemes missing: %v", err)
	}

	err = validateHTTPURL("http://")
	if err == nil {
		t.Fatal("host-less URL passed")
	}
}

func TestBlockedLocalMessage(t *testing.T) {
	t.Setenv(AllowLocalTargetsEnv, "")
	err := blockInternalDial("tcp", "127.0.0.1:25", nil)
	if err == nil {
		t.Fatal("loopback passed")
	}
	if !strings.Contains(err.Error(), AllowLocalTargetsEnv) {
		t.Errorf("opt-in missing from message: %v", err)
	}
}

func TestRedactionPlaceholders(t *testing.T) {
	if got := redactRequestTarget(""); !strings.Contains(got, "cannot be parsed") {
		t.Errorf("placeholder = %q", got)
	}
	if got := redactRequestTarget("http://[::1"); !strings.Contains(got, "cannot be parsed") {
		t.Errorf("placeholder = %q", got)
	}
	// The nil-cause branch of a transport error.
	got := redactTransportError(&url.Error{Op: "Get", URL: "http://api.example"})
	if !strings.Contains(got, "unknown error") {
		t.Errorf("text = %q", got)
	}
}

func TestHTTPStatusMessages(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusForbidden, "rejected the request"},
		{http.StatusInternalServerError, "returned an error"},
		{http.StatusTooManyRequests, "rate-limited"},
	}
	for _, tc := range cases {
		srv := reply(t, tc.status, "body")
		_, err := doJSON(context.Background(), http.MethodPost, srv.URL, nil, map[string]any{"a": 1})
		if err == nil {
			t.Fatalf("%d recorded as success", tc.status)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d: message = %v", tc.status, err)
		}
	}
}
