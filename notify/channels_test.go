// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

// request is what a fake receiver captured for later assertions.
type request struct {
	method string
	path   string
	query  url.Values
	header http.Header
	body   []byte
}

// receiver starts a fake endpoint and records every request. resp is the JSON
// body served; status defaults to 200 when zero.
func receiver(t *testing.T, status int, resp string, seen func(*request)) *httptest.Server {
	t.Helper()
	if status == 0 {
		status = http.StatusOK
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if seen != nil {
			seen(&request{method: r.Method, path: r.URL.Path, query: r.URL.Query(), header: r.Header.Clone(), body: raw})
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// alertMsg is a single push with a quote, a newline and a back-link: the
// characters naive interpolation breaks on plus the ActionCard trigger.
func alertMsg() Message {
	return Message{Items: []Item{{
		FindingID: 42,
		Name:      `로그인 "SQL삽입" 위험`,
		VulnClass: "SQL삽입",
		Severity:  "high",
		Summary:   "파라미터 id\n필터링 없음",
		Assets:    []string{"a.example.com", "b.example.com"},
		DetailURL: "https://panel.example/findings/42",
	}}}
}

// digestMsg builds a batch of n medium findings.
func digestMsg(n int) Message {
	m := Message{Batch: true, WindowMinutes: 30, HomeURL: "https://panel.example/findings"}
	for i := range n {
		m.Items = append(m.Items, Item{
			FindingID: int64(i + 1),
			Name:      "finding-" + itoa(i+1),
			VulnClass: "XSS",
			Severity:  "medium",
			Summary:   "reflected cross-site scripting",
			Assets:    []string{"target.example.com"},
		})
	}
	return m
}

func decodeBody(t *testing.T, req *request) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(req.body, &body); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, req.body)
	}
	return body
}

func TestRegistryIsCompleteAndSorted(t *testing.T) {
	want := []string{KindDingTalk, KindEmail, KindFeishu, KindTelegram, KindWebhook, KindWeCom}
	got := Kinds()
	if len(got) != len(want) {
		t.Fatalf("Kinds() = %v, want %d entries", got, len(want))
	}
	for i, kind := range want {
		if got[i] != kind {
			t.Errorf("Kinds()[%d] = %q, want %q (ascending order)", i, got[i], kind)
		}
		if !ValidKind(kind) {
			t.Errorf("ValidKind(%q) = false", kind)
		}
		ch, ok := Get(kind)
		if !ok {
			t.Fatalf("Get(%q) missed", kind)
		}
		if ch.Kind() != kind {
			t.Errorf("%T.Kind() = %q, want the registry key", ch, ch.Kind())
		}
	}
	if ValidKind("nope") {
		t.Error("unregistered kind accepted")
	}
	if _, ok := Get("nope"); ok {
		t.Error("Get returned a channel for an unregistered kind")
	}
}

func TestPermanentMarker(t *testing.T) {
	sentinel := errors.New("boom")
	err := Permanent(sentinel)
	if err == nil {
		t.Fatal("Permanent(nil error) is nil")
	}
	if !IsPermanent(err) {
		t.Fatal("wrapped error is not recognized")
	}
	if err.Error() != "boom" {
		t.Errorf("message should pass through, got %q", err)
	}
	if !errors.Is(err, sentinel) {
		t.Error("chain should unwrap to the cause")
	}
	// Wrapping keeps the marker visible through another layer.
	if !IsPermanent(errors.Join(errors.New("outer"), err)) {
		t.Error("marker lost through a join")
	}
	if Permanent(nil) != nil {
		t.Error("Permanent(nil) must stay nil")
	}
	if IsPermanent(nil) || IsPermanent(errors.New("plain")) {
		t.Error("plain errors are retryable")
	}
}

func TestConfigReaders(t *testing.T) {
	cfg := map[string]any{
		"trim":    "  value  ",
		"number":  float64(587),
		"int":     42,
		"numeric": " 25 ",
		"bad":     "x",
		"bools":   " YES ",
		"false":   "no",
		"list":    []any{" a ", "", 7, "b"},
		"single":  " one ",
		"map":     map[string]any{" X-Token ": " v ", "": "dropped", "n": 3},
		"wrong":   true,
	}
	if got := cfgString(cfg, "trim"); got != "value" {
		t.Errorf("cfgString trim = %q", got)
	}
	if got := cfgString(cfg, "number"); got != "" {
		t.Errorf("cfgString non-string = %q", got)
	}
	if got := cfgString(cfg, "missing"); got != "" {
		t.Errorf("cfgString missing = %q", got)
	}
	if got := cfgInt(cfg, "number"); got != 587 {
		t.Errorf("cfgInt float64 = %d", got)
	}
	if got := cfgInt(cfg, "int"); got != 42 {
		t.Errorf("cfgInt int = %d", got)
	}
	if got := cfgInt(cfg, "numeric"); got != 25 {
		t.Errorf("cfgInt numeric string = %d", got)
	}
	if got := cfgInt(cfg, "bad"); got != 0 {
		t.Errorf("cfgInt garbage = %d", got)
	}
	if got := cfgInt(cfg, "wrong"); got != 0 {
		t.Errorf("cfgInt bool = %d", got)
	}
	if !cfgBool(cfg, "bools") {
		t.Error("cfgBool should accept yes case-insensitively")
	}
	if got := cfgBool(cfg, "false"); got {
		t.Error("cfgBool should reject no")
	}
	if got := cfgBool(cfg, "number"); got {
		t.Error("cfgBool should reject non-bool types")
	}
	if got := cfgStrings(cfg, "list"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("cfgStrings = %v", got)
	}
	if got := cfgStrings(cfg, "single"); len(got) != 1 || got[0] != "one" {
		t.Errorf("cfgStrings single string = %v", got)
	}
	if got := cfgStrings(cfg, "wrong"); got != nil {
		t.Errorf("cfgStrings non-list = %v", got)
	}
	if got := cfgMap(cfg, "map"); len(got) != 1 || got["X-Token"] != "v" {
		t.Errorf("cfgMap = %v", got)
	}
	if got := cfgMap(cfg, "wrong"); got != nil {
		t.Errorf("cfgMap non-map = %v", got)
	}
}

func TestValidateRequiredFields(t *testing.T) {
	cases := []struct {
		kind   string
		cfg    map[string]any
		substr string
	}{
		{KindDingTalk, map[string]any{}, "Webhook address is missing"},
		{KindFeishu, map[string]any{}, "Webhook address is missing"},
		{KindWeCom, map[string]any{}, "Webhook address is missing"},
		{KindTelegram, map[string]any{}, "bot token is missing"},
		{KindTelegram, map[string]any{"bot_token": "t"}, "chat ID is missing"},
		{KindWebhook, map[string]any{}, "target URL is missing"},
		{KindEmail, map[string]any{}, "SMTP server address is missing"},
		{KindEmail, map[string]any{"host": "h"}, "SMTP port is invalid"},
		{KindEmail, map[string]any{"host": "h", "port": float64(70000)}, "SMTP port is invalid"},
		{KindEmail, map[string]any{"host": "h", "port": float64(587)}, "sender address is missing"},
		{KindEmail, map[string]any{"host": "h", "port": float64(587), "from": "a@b.c"}, "at least one recipient address is required"},
	}
	for _, tc := range cases {
		ch, _ := Get(tc.kind)
		err := ch.Validate(tc.cfg)
		if err == nil {
			t.Errorf("%s %v: validation passed", tc.kind, tc.cfg)
			continue
		}
		if !strings.Contains(err.Error(), tc.substr) {
			t.Errorf("%s: error %q should contain %q", tc.kind, err, tc.substr)
		}
	}
}

func TestValidateRejectsBadAddresses(t *testing.T) {
	for _, kind := range []string{KindDingTalk, KindFeishu, KindWeCom} {
		ch, _ := Get(kind)
		if err := ch.Validate(map[string]any{"webhook": "ftp://example.com/hook"}); err == nil {
			t.Errorf("%s accepted ftp", kind)
		} else if !strings.Contains(err.Error(), "Webhook address is invalid") {
			t.Errorf("%s wrong message: %v", kind, err)
		}
	}
	if err := (telegramChannel{}).Validate(map[string]any{"bot_token": "t", "chat_id": "1", "base_url": "ftp://x"}); err == nil {
		t.Error("telegram accepted a bad base_url")
	} else if !strings.Contains(err.Error(), "API address is invalid") {
		t.Errorf("telegram wrong message: %v", err)
	}
	if err := (webhookChannel{}).Validate(map[string]any{"url": "ftp://x"}); err == nil {
		t.Error("webhook accepted a bad url")
	} else if !strings.Contains(err.Error(), "target URL is invalid") {
		t.Errorf("webhook wrong message: %v", err)
	}
}

func TestValidateAcceptsGoodConfig(t *testing.T) {
	cases := []struct {
		kind string
		cfg  map[string]any
	}{
		{KindDingTalk, map[string]any{"webhook": "https://example.com/hook"}},
		{KindFeishu, map[string]any{"webhook": "https://example.com/hook"}},
		{KindWeCom, map[string]any{"webhook": "https://example.com/hook"}},
		{KindTelegram, map[string]any{"bot_token": "t", "chat_id": "1"}},
		{KindTelegram, map[string]any{"bot_token": "t", "chat_id": "1", "base_url": "https://proxy.example"}},
		{KindWebhook, map[string]any{"url": "https://example.com/hook"}},
		{KindWebhook, map[string]any{"url": "https://example.com/hook", "method": "patch"}},
		{KindWebhook, map[string]any{"url": "https://example.com/hook", "body_template": `{"n":{{.Count}}}`}},
		{KindEmail, map[string]any{"host": "h", "port": "587", "from": "a@b.c", "to": "d@e.f"}},
	}
	for _, tc := range cases {
		ch, _ := Get(tc.kind)
		if err := ch.Validate(tc.cfg); err != nil {
			t.Errorf("%s rejected %v: %v", tc.kind, tc.cfg, err)
		}
	}
}

func TestWebhookMethodValidation(t *testing.T) {
	err := (webhookChannel{}).Validate(map[string]any{"url": "https://example.com/hook", "method": "delete"})
	if err == nil {
		t.Fatal("DELETE accepted")
	}
	if !strings.Contains(err.Error(), "DELETE") || !strings.Contains(err.Error(), "GET/POST/PUT/PATCH") {
		t.Errorf("message should quote the method and the allowed set: %v", err)
	}
}

func TestDefaultRates(t *testing.T) {
	want := map[string]int{
		KindDingTalk: 20, KindFeishu: 100, KindWeCom: 20,
		KindTelegram: 20, KindWebhook: 0, KindEmail: 60,
	}
	for kind, rate := range want {
		ch, _ := Get(kind)
		if got := ch.DefaultRatePerMin(); got != rate {
			t.Errorf("%s rate = %d, want %d", kind, got, rate)
		}
	}
}

func TestDingTalkSend(t *testing.T) {
	t.Run("single with link uses an action card", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"errcode":0,"errmsg":"ok"}`, func(r *request) { got = r })
		kept, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if kept != 1 {
			t.Errorf("kept = %d, want 1", kept)
		}
		body := decodeBody(t, got)
		if body["msgtype"] != "actionCard" {
			t.Fatalf("msgtype = %v", body["msgtype"])
		}
		card, _ := body["actionCard"].(map[string]any)
		if card["singleTitle"] != "View details" {
			t.Errorf("singleTitle = %v", card["singleTitle"])
		}
		if card["singleURL"] != "https://panel.example/findings/42" {
			t.Errorf("singleURL = %v", card["singleURL"])
		}
		if card["btnOrientation"] != "0" {
			t.Errorf("btnOrientation = %v", card["btnOrientation"])
		}
		if card["title"] == "" {
			t.Error("card title missing")
		}
	})
	t.Run("batch and linkless single use markdown", func(t *testing.T) {
		for name, m := range map[string]Message{
			"batch":   digestMsg(3),
			"no link": {Items: []Item{{Severity: "low", Name: "x"}}},
		} {
			var got *request
			srv := receiver(t, 0, `{"errcode":0,"errmsg":"ok"}`, func(r *request) { got = r })
			if _, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, m); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			body := decodeBody(t, got)
			if body["msgtype"] != "markdown" {
				t.Errorf("%s: msgtype = %v", name, body["msgtype"])
			}
			md, _ := body["markdown"].(map[string]any)
			if md["title"] == "" {
				t.Errorf("%s: markdown title missing", name)
			}
			if name == "batch" && !strings.Contains(md["text"].(string), "Last 30 minutes") {
				t.Errorf("batch body lacks the window: %v", md["text"])
			}
		}
	})
	t.Run("business error is permanent", func(t *testing.T) {
		srv := receiver(t, 0, `{"errcode":310000,"errmsg":"keywords not in content"}`, nil)
		_, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !IsPermanent(err) {
			t.Fatalf("want a permanent error, got %v", err)
		}
		if !strings.Contains(err.Error(), "310000") {
			t.Errorf("code missing: %v", err)
		}
	})
	t.Run("unparseable response", func(t *testing.T) {
		srv := receiver(t, 0, `not-json`, nil)
		_, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !strings.Contains(err.Error(), "could not parse the DingTalk response") {
			t.Fatalf("want the parse error, got %v", err)
		}
	})
	t.Run("invalid config is permanent", func(t *testing.T) {
		if _, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{}, alertMsg()); err == nil || !IsPermanent(err) {
			t.Fatalf("want a permanent validation error, got %v", err)
		}
	})
}

func TestWeComSend(t *testing.T) {
	t.Run("long CJK digest is cut inside the byte cap", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"errcode":0,"errmsg":"ok"}`, func(r *request) { got = r })
		kept, err := (weComChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, digestMsg(200))
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		body := decodeBody(t, got)
		md, _ := body["markdown"].(map[string]any)
		content, _ := md["content"].(string)
		if len(content) > weComMarkdownLimit {
			t.Fatalf("content is %d bytes over the %d cap", len(content), weComMarkdownLimit)
		}
		if !utf8.ValidString(content) || content == "" {
			t.Fatal("content must be non-empty valid UTF-8")
		}
		if kept <= 0 || kept >= 200 {
			t.Fatalf("kept = %d, want a partial fit", kept)
		}
	})
	t.Run("rate window is retryable", func(t *testing.T) {
		srv := receiver(t, 0, `{"errcode":45009,"errmsg":"freq out of limit"}`, nil)
		_, err := (weComChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || IsPermanent(err) {
			t.Fatalf("45009 must be retryable, got %v", err)
		}
		if !strings.Contains(err.Error(), "45009") {
			t.Errorf("code missing: %v", err)
		}
	})
	t.Run("bad key is permanent", func(t *testing.T) {
		srv := receiver(t, 0, `{"errcode":93000,"errmsg":"invalid webhook"}`, nil)
		_, err := (weComChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !IsPermanent(err) {
			t.Fatalf("93000 must be permanent, got %v", err)
		}
	})
	t.Run("unparseable response", func(t *testing.T) {
		srv := receiver(t, 0, `nope`, nil)
		_, err := (weComChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !strings.Contains(err.Error(), "could not parse the WeCom response") {
			t.Fatalf("want the parse error, got %v", err)
		}
	})
}

func TestFeishuSend(t *testing.T) {
	t.Run("card carries the finding and a detail button", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"code":0,"msg":"ok"}`, func(r *request) { got = r })
		if _, err := (feishuChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg()); err != nil {
			t.Fatalf("send: %v", err)
		}
		body := decodeBody(t, got)
		if body["msg_type"] != "interactive" {
			t.Fatalf("msg_type = %v", body["msg_type"])
		}
		if body["sign"] != nil || body["timestamp"] != nil {
			t.Error("no secret configured, so no signature parameters")
		}
		card, _ := body["card"].(map[string]any)
		header, _ := card["header"].(map[string]any)
		if header["template"] != "orange" {
			t.Errorf("high severity template = %v, want orange", header["template"])
		}
		title, _ := header["title"].(map[string]any)
		if title["tag"] != "plain_text" || !strings.Contains(title["content"].(string), "SQL삽입") {
			t.Errorf("header title = %#v", title)
		}
		cfg, _ := card["config"].(map[string]any)
		if cfg["wide_screen_mode"] != true {
			t.Errorf("config = %#v", cfg)
		}
		found := false
		for _, e := range card["elements"].([]any) {
			em, _ := e.(map[string]any)
			for _, a := range asSlice(em["actions"]) {
				if am, _ := a.(map[string]any); am["url"] == "https://panel.example/findings/42" {
					found = true
				}
			}
		}
		if !found {
			t.Error("detail button missing")
		}
	})
	t.Run("batch links the panel", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"code":0,"msg":"ok"}`, func(r *request) { got = r })
		if _, err := (feishuChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, digestMsg(2)); err != nil {
			t.Fatalf("send: %v", err)
		}
		card, _ := decodeBody(t, got)["card"].(map[string]any)
		found := false
		for _, e := range card["elements"].([]any) {
			em, _ := e.(map[string]any)
			for _, a := range asSlice(em["actions"]) {
				am, _ := a.(map[string]any)
				if am["url"] == "https://panel.example/findings" {
					found = true
				}
				if tm, _ := am["text"].(map[string]any); tm["content"] != "View all on the platform" {
					t.Errorf("button label = %v", tm["content"])
				}
			}
		}
		if !found {
			t.Error("panel button missing")
		}
	})
	t.Run("signature fields appear with a secret", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"code":0,"msg":"ok"}`, func(r *request) { got = r })
		cfg := map[string]any{"webhook": srv.URL, "secret": "SEC1"}
		if _, err := (feishuChannel{}).Send(context.Background(), cfg, alertMsg()); err != nil {
			t.Fatalf("send: %v", err)
		}
		body := decodeBody(t, got)
		if body["sign"] == nil || body["timestamp"] == nil {
			t.Errorf("signature parameters missing: %v", body)
		}
		if _, err := base64.StdEncoding.DecodeString(body["sign"].(string)); err != nil {
			t.Errorf("sign is not base64: %v", err)
		}
	})
	t.Run("business error is permanent", func(t *testing.T) {
		srv := receiver(t, 0, `{"code":19021,"msg":"sign error"}`, nil)
		_, err := (feishuChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "19021") {
			t.Fatalf("want a permanent coded error, got %v", err)
		}
	})
	t.Run("status code field is accepted", func(t *testing.T) {
		srv := receiver(t, 0, `{"StatusCode":9499,"StatusMessage":"bad"}`, nil)
		_, err := (feishuChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "9499") {
			t.Fatalf("want a permanent coded error, got %v", err)
		}
	})
	t.Run("unparseable response", func(t *testing.T) {
		srv := receiver(t, 0, `<>`, nil)
		_, err := (feishuChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil || !strings.Contains(err.Error(), "could not parse the Feishu response") {
			t.Fatalf("want the parse error, got %v", err)
		}
	})
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func TestFeishuCardEmptyMessage(t *testing.T) {
	card, kept := feishuCard(Message{})
	if kept != 0 {
		t.Fatalf("kept = %d", kept)
	}
	header, _ := card["header"].(map[string]any)
	if _, ok := header["template"]; ok {
		t.Error("no items means no template key")
	}
	if header["title"].(map[string]any)["content"] != "Vulnerability alert" {
		t.Errorf("title = %v", header["title"])
	}
	if elements := card["elements"].([]any); len(elements) != 0 {
		t.Errorf("elements = %v", elements)
	}
}

func TestTelegramSend(t *testing.T) {
	t.Run("payload and HTML parse mode", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"ok":true}`, func(r *request) { got = r })
		cfg := map[string]any{"bot_token": "TOK", "chat_id": "-100", "base_url": srv.URL + "/"}
		kept, err := (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if kept != 1 {
			t.Errorf("kept = %d", kept)
		}
		if got.path != "/botTOK/sendMessage" {
			t.Errorf("path = %q (base trailing slash must be trimmed)", got.path)
		}
		body := decodeBody(t, got)
		if body["chat_id"] != "-100" || body["parse_mode"] != "HTML" {
			t.Errorf("payload = %v", body)
		}
		if body["disable_web_page_preview"] != false {
			t.Errorf("preview flag = %v", body["disable_web_page_preview"])
		}
		text := body["text"].(string)
		if strings.Contains(text, "<script>") {
			t.Errorf("unescaped markup: %q", text)
		}
	})
	t.Run("default endpoint is the official API", func(t *testing.T) {
		ep, err := telegramEndpoint(map[string]any{"bot_token": "T"})
		if err != nil {
			t.Fatal(err)
		}
		if ep != "https://api.telegram.org/botT/sendMessage" {
			t.Errorf("endpoint = %q", ep)
		}
	})
	t.Run("content is escaped", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"ok":true}`, func(r *request) { got = r })
		m := Message{Items: []Item{{Severity: "high", Name: `<b>&x</b>`, Summary: "a & b < c"}}}
		cfg := map[string]any{"bot_token": "t", "chat_id": "1", "base_url": srv.URL}
		if _, err := (telegramChannel{}).Send(context.Background(), cfg, m); err != nil {
			t.Fatalf("send: %v", err)
		}
		text := decodeBody(t, got)["text"].(string)
		if !strings.Contains(text, "&lt;b&gt;&amp;x&lt;/b&gt;") {
			t.Errorf("title not escaped: %q", text)
		}
		if !strings.Contains(text, "a &amp; b &lt; c") {
			t.Errorf("summary not escaped: %q", text)
		}
	})
	t.Run("429 is retryable", func(t *testing.T) {
		srv := receiver(t, 0, `{"ok":false,"error_code":429,"description":"Too Many Requests"}`, nil)
		cfg := map[string]any{"bot_token": "t", "chat_id": "1", "base_url": srv.URL}
		_, err := (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
		if err == nil || IsPermanent(err) {
			t.Fatalf("want a retryable error, got %v", err)
		}
	})
	t.Run("403 is permanent", func(t *testing.T) {
		srv := receiver(t, 0, `{"ok":false,"error_code":403,"description":"blocked"}`, nil)
		cfg := map[string]any{"bot_token": "t", "chat_id": "1", "base_url": srv.URL}
		_, err := (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
		if err == nil || !IsPermanent(err) {
			t.Fatalf("want a permanent error, got %v", err)
		}
	})
	t.Run("unparseable response", func(t *testing.T) {
		srv := receiver(t, 0, `?`, nil)
		cfg := map[string]any{"bot_token": "t", "chat_id": "1", "base_url": srv.URL}
		_, err := (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
		if err == nil || !strings.Contains(err.Error(), "could not parse the Telegram response") {
			t.Fatalf("want the parse error, got %v", err)
		}
	})
	t.Run("empty message yields no text", func(t *testing.T) {
		text, kept := telegramHTML(Message{})
		if kept != 0 || !strings.Contains(text, "<b>Vulnerability alert</b>") {
			t.Fatalf("text = %q, kept = %d", text, kept)
		}
	})
}

func TestWebhookSend(t *testing.T) {
	t.Run("default template is valid JSON with exact content", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"ok":true}`, func(r *request) { got = r })
		kept, err := (webhookChannel{}).Send(context.Background(), map[string]any{"url": srv.URL}, alertMsg())
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if kept != 1 {
			t.Errorf("kept = %d", kept)
		}
		if got.method != http.MethodPost {
			t.Errorf("method = %q, want POST", got.method)
		}
		body := decodeBody(t, got)
		if body["title"] != `[🟠 High] 로그인 "SQL삽입" 위험` {
			t.Errorf("title = %v", body["title"])
		}
		if body["batch"] != false || body["count"] != float64(1) {
			t.Errorf("envelope = %v", body)
		}
		items := body["items"].([]any)
		item := items[0].(map[string]any)
		if item["summary"] != "파라미터 id\n필터링 없음" {
			t.Errorf("summary = %v", item["summary"])
		}
		if _, ok := item["finding_id"].(float64); !ok {
			t.Errorf("finding_id should be a JSON number, got %T", item["finding_id"])
		}
		if item["detail_url"] != "https://panel.example/findings/42" {
			t.Errorf("detail_url = %v", item["detail_url"])
		}
	})
	t.Run("custom template, headers and content type", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"ok":true}`, func(r *request) { got = r })
		cfg := map[string]any{
			"url":           srv.URL,
			"method":        "put",
			"headers":       map[string]any{"X-Token": "s3cret", "Content-Type": "text/plain"},
			"content_type":  "application/vnd.custom+json",
			"body_template": `{"n":{{.Count}},"first":{{json (index .Items 0).Name}}}`,
		}
		if _, err := (webhookChannel{}).Send(context.Background(), cfg, digestMsg(3)); err != nil {
			t.Fatalf("send: %v", err)
		}
		if got.method != http.MethodPut {
			t.Errorf("method = %q", got.method)
		}
		if got.header.Get("X-Token") != "s3cret" {
			t.Error("custom header missing")
		}
		if got.header.Get("Content-Type") != "application/vnd.custom+json" {
			t.Errorf("content_type should win, got %q", got.header.Get("Content-Type"))
		}
		body := decodeBody(t, got)
		if body["n"] != float64(3) || body["first"] != "finding-1" {
			t.Errorf("body = %v", body)
		}
	})
	t.Run("GET sends no body and no content type", func(t *testing.T) {
		var got *request
		srv := receiver(t, 0, `{"ok":true}`, func(r *request) { got = r })
		if _, err := (webhookChannel{}).Send(context.Background(), map[string]any{"url": srv.URL, "method": "GET"}, alertMsg()); err != nil {
			t.Fatalf("send: %v", err)
		}
		if got.method != http.MethodGet {
			t.Errorf("method = %q", got.method)
		}
		if len(got.body) != 0 {
			t.Errorf("GET body = %q", got.body)
		}
		if ct := got.header.Get("Content-Type"); ct != "" {
			t.Errorf("GET Content-Type = %q", ct)
		}
	})
	t.Run("all items count as delivered", func(t *testing.T) {
		srv := receiver(t, 0, `{"ok":true}`, nil)
		kept, err := (webhookChannel{}).Send(context.Background(), map[string]any{"url": srv.URL}, digestMsg(9))
		if err != nil || kept != 9 {
			t.Fatalf("kept = %d, err = %v", kept, err)
		}
	})
	t.Run("non-JSON render result is permanent", func(t *testing.T) {
		cfg := map[string]any{"url": "https://example.com/hook", "body_template": `plain text`}
		_, err := (webhookChannel{}).Send(context.Background(), cfg, alertMsg())
		if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "not valid JSON") {
			t.Fatalf("want a permanent JSON error, got %v", err)
		}
	})
}

func TestBuildEmailMessage(t *testing.T) {
	msg, err := buildEmailMessage("from@example.com", []string{"a@example.com", "b@example.com"}, alertMsg())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.HasPrefix(msg, "From: from@example.com\r\n") {
		t.Fatalf("From header wrong:\n%s", msg)
	}
	if !strings.Contains(msg, "To: a@example.com, b@example.com\r\n") {
		t.Fatalf("To header wrong:\n%s", msg)
	}
	if !strings.Contains(msg, "Subject: =?utf-8?") {
		t.Fatalf("subject is not RFC 2047 encoded:\n%s", msg)
	}
	subject := headerLine(t, msg, "Subject")
	if dec, err := new(mime.WordDecoder).DecodeHeader(subject); err != nil {
		t.Fatalf("subject decode: %v", err)
	} else if !strings.Contains(dec, "SQL삽입") {
		t.Fatalf("decoded subject = %q", dec)
	}
	for _, h := range []string{"MIME-Version: 1.0", `Content-Type: text/html; charset="UTF-8"`, "Content-Transfer-Encoding: base64"} {
		if !strings.Contains(msg, h+"\r\n") {
			t.Errorf("missing header %q", h)
		}
	}
	parts := strings.SplitN(msg, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatal("header/body separator missing")
	}
	for _, line := range strings.Split(strings.TrimRight(parts[1], "\r\n"), "\r\n") {
		if len(line) > 76 {
			t.Errorf("base64 line is %d bytes, over the 76 wrap", len(line))
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimRight(parts[1], "\r\n"), "\r\n", ""))
	if err != nil {
		t.Fatalf("body base64: %v", err)
	}
	if got, want := string(decoded), htmlBody(alertMsg(), 0); got != want {
		t.Errorf("body is not htmlBody(m, 0)")
	}
}

func headerLine(t *testing.T, msg, name string) string {
	t.Helper()
	for _, line := range strings.Split(msg, "\r\n") {
		if strings.HasPrefix(line, name+": ") {
			return strings.TrimPrefix(line, name+": ")
		}
	}
	t.Fatalf("%s header missing", name)
	return ""
}

func TestHTMLRendering(t *testing.T) {
	colors := map[string]string{"critical": "#d32029", "high": "#e8830c", "medium": "#d4b106", "low": "#1677ff", "other": "#8c8c8c"}
	for sev, want := range colors {
		if got := htmlSeverityColor(sev); got != want {
			t.Errorf("color(%q) = %q, want %q", sev, got, want)
		}
	}

	singleMsg := alertMsg()
	singleMsg.Items[0].FromStatus = "pending"
	singleMsg.Items[0].ToStatus = "fixed"
	single := htmlBody(singleMsg, 0)
	for _, want := range []string{"<div", "border-left:4px solid #e8830c", "<b>Status change</b>", "<b>Type</b>", "<b>Assets</b>", "<b>Summary</b>", "View details"} {
		if !strings.Contains(single, want) {
			t.Errorf("single body missing %q:\n%s", want, single)
		}
	}

	strung := alertMsg()
	strung.Items[0].FromStatus = "pending"
	strung.Items[0].ToStatus = "fixed"
	strung.HomeURL = "https://panel.example"
	withStatus := htmlBody(strung, 0)
	if !strings.Contains(withStatus, "Pending → Fixed") {
		t.Errorf("status labels missing:\n%s", withStatus)
	}
	if !strings.Contains(withStatus, "View all on the platform") {
		t.Errorf("panel link missing:\n%s", withStatus)
	}

	batch := htmlBody(digestMsg(3), 0)
	if !strings.Contains(batch, "Last 30 minutes: 3 new findings") {
		t.Errorf("batch head missing:\n%s", batch)
	}
	if !strings.Contains(batch, `border-left:3px solid`) {
		t.Errorf("batch items should use compact borders:\n%s", batch)
	}
	if !strings.Contains(batch, "🟡 Medium 3") {
		t.Errorf("severity distribution missing:\n%s", batch)
	}

	empty := htmlBody(Message{}, 0)
	if !strings.HasPrefix(empty, "<div") || !strings.HasSuffix(empty, "</div>") {
		t.Errorf("empty body should still be wrapped: %q", empty)
	}

	if got := htmlBody(alertMsg(), 60); utf8.RuneCountInString(got) > 60 {
		t.Errorf("truncation ignored: %d runes", utf8.RuneCountInString(got))
	}
}

func TestHTMLEscaping(t *testing.T) {
	m := Message{Items: []Item{{
		Severity:  "high",
		Name:      `<script>alert(1)</script>`,
		Summary:   "a & b > c",
		DetailURL: `https://panel/x?a="onmouseover=alert(1)`,
	}}}
	body := htmlBody(m, 0)
	if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("title markup not escaped:\n%s", body)
	}
	if !strings.Contains(body, "a &amp; b &gt; c") {
		t.Errorf("summary not escaped:\n%s", body)
	}
	if !strings.Contains(body, "&quot;onmouseover=alert(1)") {
		t.Errorf("href quote not escaped:\n%s", body)
	}
	if got := htmlEscapeAttr(`a"b`); got != "a&quot;b" {
		t.Errorf("htmlEscapeAttr = %q", got)
	}
}

func TestTelegramHTMLRendering(t *testing.T) {
	m := Message{Batch: true, WindowMinutes: 15, HomeURL: `https://panel.example/?a="b`}
	m.Items = append(m.Items, Item{Severity: "low", Name: "first", Assets: []string{"host.example"}})
	m.Items = append(m.Items, Item{Severity: "low", Name: "second"})
	text, kept := telegramHTML(m)
	if kept != 2 {
		t.Fatalf("kept = %d", kept)
	}
	if !strings.HasPrefix(text, "<b>") {
		t.Fatalf("body should open with a bold title: %q", text)
	}
	if !strings.Contains(text, "Last 15 minutes · Vulnerability digest · 2 total") {
		t.Errorf("batch title wrong: %q", text)
	}
	if !strings.Contains(text, "\n1. 🔵 Low · first · host.example") {
		t.Errorf("batch line wrong: %q", text)
	}
	if !strings.Contains(text, `href="https://panel.example/?a=&quot;b"`) {
		t.Errorf("home URL not attribute-escaped: %q", text)
	}
}

func TestTelegramEndpointComposition(t *testing.T) {
	// A malformed token makes the assembled address unparseable even though
	// validation only checks for a non-empty value.
	cfg := map[string]any{"bot_token": "bad%zz", "chat_id": "1"}
	_, err := (telegramChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent error, got %v", err)
	}
	if !strings.Contains(err.Error(), "could not build the API address") {
		t.Errorf("message = %v", err)
	}
}
