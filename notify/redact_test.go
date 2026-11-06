// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A credential must never appear in error text: it flows into
// notification_deliveries.last_error, the deliveries API (bypassing the config
// mask), server logs and the test-send response body.
const leakToken = "LEAKPROBE0123456789abcdef"

func assertNoLeak(t *testing.T, text, secret string) {
	t.Helper()
	if strings.Contains(text, secret) {
		t.Fatalf("credential %q leaked:\n    %s", secret, text)
	}
}

// Each shape puts the credential in a different URL position, matching the
// real platforms: query (DingTalk, WeCom), path tail (Feishu), path middle
// (Telegram), and a signing secret outside the URL.
func TestChannelSendErrorsNeverLeakCredentials(t *testing.T) {
	cases := map[string]struct {
		ch  Channel
		cfg map[string]any
	}{
		"dingtalk query token": {
			dingTalkChannel{},
			map[string]any{"webhook": "http://127.0.0.1:1/robot/send?access_token=" + leakToken},
		},
		"wecom query key": {
			weComChannel{},
			map[string]any{"webhook": "http://127.0.0.1:1/cgi-bin/webhook/send?key=" + leakToken},
		},
		"feishu path tail": {
			feishuChannel{},
			map[string]any{"webhook": "http://127.0.0.1:1/open-apis/bot/v2/hook/" + leakToken},
		},
		"telegram path middle": {
			telegramChannel{},
			map[string]any{"bot_token": leakToken, "chat_id": "1", "base_url": "http://127.0.0.1:1"},
		},
		"dingtalk signing secret": {
			dingTalkChannel{},
			map[string]any{"webhook": "http://127.0.0.1:1/robot/send", "secret": leakToken},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := tc.ch.Send(context.Background(), tc.cfg, Message{Items: []Item{{Severity: "high", Name: "x"}}})
			if err == nil {
				t.Fatal("unreachable endpoint returned no error")
			}
			assertNoLeak(t, err.Error(), leakToken)
		})
	}
}

// The permanent path (URL validation, business errors) escapes the same way.
func TestChannelValidationErrorsNeverLeakCredentials(t *testing.T) {
	cases := map[string]struct {
		ch  Channel
		cfg map[string]any
	}{
		"dingtalk bad scheme": {dingTalkChannel{}, map[string]any{"webhook": "file:///" + leakToken}},
		"wecom bad scheme":    {weComChannel{}, map[string]any{"webhook": "gopher://" + leakToken}},
		"feishu bad scheme":   {feishuChannel{}, map[string]any{"webhook": "ftp://" + leakToken + "/hook"}},
		"telegram bad base":   {telegramChannel{}, map[string]any{"bot_token": "t", "chat_id": "1", "base_url": "file://" + leakToken}},
		"webhook bad scheme":  {webhookChannel{}, map[string]any{"url": "javascript:" + leakToken}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := tc.ch.Send(context.Background(), tc.cfg, Message{Items: []Item{{Severity: "high"}}})
			if err == nil {
				t.Fatal("invalid config accepted")
			}
			assertNoLeak(t, err.Error(), leakToken)
		})
	}
}

// A signature failure is reported by the platform, not carried in the URL, but
// the address itself must stay out too.
func TestDingTalkSignatureKeepsExistingQuery(t *testing.T) {
	signed, err := dingTalkSignedURL("https://oapi.dingtalk.com/robot/send?access_token="+leakToken, "sec", time.UnixMilli(1700000000000))
	if err != nil {
		t.Fatal(err)
	}
	assertNoLeak(t, signed, "nope") // sanity only
	parsed, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("access_token") != leakToken {
		t.Error("token should survive signing")
	}
	if parsed.Query().Get("sign") == "" || parsed.Query().Get("timestamp") == "" {
		t.Error("signature parameters missing")
	}
}

func TestRedactRequestTarget(t *testing.T) {
	cases := map[string]string{
		"https://oapi.dingtalk.com/robot/send?access_token=S1":    "https://oapi.dingtalk.com/…",
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=S2": "https://qyapi.weixin.qq.com/…",
		"https://open.feishu.cn/open-apis/bot/v2/hook/S3":         "https://open.feishu.cn/…",
		"https://api.telegram.org/botS4/sendMessage":              "https://api.telegram.org/…",
		"http://10.0.0.5:8080/hook":                               "http://10.0.0.5:8080/…",
		"https://example.com":                                     "https://example.com/…",
	}
	for in, want := range cases {
		got := redactRequestTarget(in)
		if got != want {
			t.Errorf("redactRequestTarget(%q) = %q, want %q", in, got, want)
		}
		if rest := strings.SplitN(strings.SplitN(in, "://", 2)[1], "/", 2); len(rest) == 2 && rest[1] != "" {
			if strings.Contains(got, rest[1]) {
				t.Errorf("path or query survived in %q", got)
			}
		}
	}
	// Unparseable or host-less input yields a fixed placeholder and never the
	// raw string.
	for _, bad := range []string{"", "://", "not a url", "http://", "file:///etc/passwd", "http://[::1"} {
		got := redactRequestTarget(bad)
		if got != "(address cannot be parsed)" {
			t.Errorf("redactRequestTarget(%q) = %q", bad, got)
		}
	}
}

func TestRedactTransportError(t *testing.T) {
	inner := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	got := redactTransportError(&url.Error{
		Op:  "Post",
		URL: "https://api.telegram.org/bot" + leakToken + "/sendMessage",
		Err: inner,
	})
	assertNoLeak(t, got, leakToken)
	if !strings.Contains(got, "api.telegram.org") {
		t.Errorf("host should stay for triage: %q", got)
	}
	if !strings.Contains(got, "connection refused") {
		t.Errorf("cause should stay: %q", got)
	}
	if !strings.Contains(got, "Post") {
		t.Errorf("operation should stay: %q", got)
	}
}

func TestRedactTransportErrorWithoutInner(t *testing.T) {
	got := redactTransportError(&url.Error{Op: "Get", URL: "https://api.example/bot" + leakToken})
	assertNoLeak(t, got, leakToken)
	if !strings.Contains(got, "unknown error") {
		t.Errorf("nil cause should be named: %q", got)
	}
}

func TestRedactTransportErrorFallback(t *testing.T) {
	in := fmt.Sprintf("redirect refused (a.example -> http://b.example/bot%s/send)", leakToken)
	got := redactTransportError(errors.New(in))
	assertNoLeak(t, got, leakToken)
	if !strings.Contains(got, "http://b.example/…") {
		t.Errorf("URL should be redacted: %q", got)
	}
}

func TestRedactURLsInText(t *testing.T) {
	in := `see https://a.example/x?t=` + leakToken + ` and "http://b.example/y" tail`
	got := redactURLsInText(in)
	assertNoLeak(t, got, leakToken)
	if !strings.Contains(got, "https://a.example/…") || !strings.Contains(got, "http://b.example/…") {
		t.Errorf("both URLs should be rewritten: %q", got)
	}
	// The delimiter quote survives, and plain text is untouched.
	if !strings.Contains(got, `" tail`) {
		t.Errorf("delimiter or trailing text damaged: %q", got)
	}
	plain := "dial tcp: connection refused"
	if redactURLsInText(plain) != plain {
		t.Error("URL-free text must pass through unchanged")
	}
	// Non-http prefixes are left alone.
	if got := redactURLsInText("ftp://x/y"); got != "ftp://x/y" {
		t.Errorf("ftp was rewritten: %q", got)
	}
}

// Credentials live in the URL, so following a redirect to another host hands
// them over. Different ports count as different hosts.
func TestCrossHostRedirectIsRefused(t *testing.T) {
	var hit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit = true
		_, _ = io.WriteString(w, `{"errcode":0}`)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/robot/send?access_token="+leakToken, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	_, err := (dingTalkChannel{}).Send(context.Background(),
		map[string]any{"webhook": redirector.URL + "/robot/send?access_token=" + leakToken},
		Message{Items: []Item{{Severity: "high"}}})
	if err == nil {
		t.Fatal("cross-host redirect accepted")
	}
	if hit {
		t.Error("target was contacted, so the credential went out")
	}
	assertNoLeak(t, err.Error(), leakToken)
	if !strings.Contains(err.Error(), "redirects to another host") {
		t.Errorf("message = %v", err)
	}
}

func TestSameHostRedirectIsFollowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robot/send" {
			http.Redirect(w, r, "/robot/send/", http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, `{"errcode":0}`)
	}))
	defer srv.Close()
	if _, err := (dingTalkChannel{}).Send(context.Background(),
		map[string]any{"webhook": srv.URL + "/robot/send"}, Message{Items: []Item{{Severity: "high"}}}); err != nil {
		t.Fatalf("same-host redirect refused: %v", err)
	}
}
