// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Templates are the only place a user-supplied string is evaluated, so the
// exposed surface is pinned: pure data, two serialization helpers, nothing
// that could read a file, open a socket or run a command.

func TestTemplateContextTypesHaveNoMethods(t *testing.T) {
	// text/template invokes exported methods reachable from the context, so a
	// single method would silently extend what a template can do.
	for _, v := range []any{webhookTemplateData{}, webhookItem{}} {
		typ := reflect.TypeOf(v)
		var names []string
		for i := range typ.NumMethod() {
			names = append(names, typ.Method(i).Name)
		}
		if len(names) > 0 {
			t.Fatalf("%s exposes methods (%s); templates can call them", typ.Name(), strings.Join(names, ", "))
		}
	}
}

func TestTemplateFuncsAreExactlyJSONAndJSONS(t *testing.T) {
	var got []string
	for name := range webhookTemplateFuncs {
		got = append(got, name)
	}
	sort.Strings(got)
	if want := []string{"json", "jsons"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("func map = %v, want %v", got, want)
	}
}

func TestJSONFuncProducesAFragment(t *testing.T) {
	tpl, err := parseWebhookTemplate(`{"t":{{json .Title}},"n":{{json .Count}}}`)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if err := tpl.Execute(&buf, newWebhookTemplateData(alertMsg())); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(buf.String()), &out); err != nil {
		t.Fatalf("rendered %q is not JSON: %v", buf.String(), err)
	}
	if out["n"] != float64(1) {
		t.Errorf("count = %v", out["n"])
	}
	if !strings.Contains(out["t"].(string), `"SQL삽입"`) {
		t.Errorf("quotes should survive as text, got %v", out["t"])
	}
}

func TestJSONSFuncEmbedsJSONInsideAString(t *testing.T) {
	tpl, err := parseWebhookTemplate(`{"s":"{{jsons .Items}}"}`)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if err := tpl.Execute(&buf, newWebhookTemplateData(alertMsg())); err != nil {
		t.Fatal(err)
	}
	var out struct {
		S string `json:"s"`
	}
	if err := json.Unmarshal([]byte(buf.String()), &out); err != nil {
		t.Fatalf("rendered %q is not JSON: %v", buf.String(), err)
	}
	if !strings.HasPrefix(out.S, "[{") || !strings.Contains(out.S, `"FindingID"`) {
		t.Fatalf("inner document should be a JSON array, got %q", out.S)
	}
	// Inside the outer string the newline stays escaped as two characters.
	if !strings.Contains(out.S, `\n`) {
		t.Errorf("newline should stay escaped inside the embedded document: %q", out.S)
	}
}

// The default template must survive the characters that break naive
// interpolation: a quote and a newline in the title and summary.
func TestDefaultTemplateSurvivesQuotesAndNewlines(t *testing.T) {
	body, err := renderWebhookBody("", alertMsg())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !json.Valid([]byte(body)) {
		t.Fatalf("default body is not valid JSON:\n%s", body)
	}
	var out struct {
		Title string           `json:"title"`
		Batch bool             `json:"batch"`
		Count int              `json:"count"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Title, `"SQL삽입"`) {
		t.Errorf("title lost its quotes: %q", out.Title)
	}
	if out.Batch || out.Count != 1 || len(out.Items) != 1 {
		t.Errorf("envelope = %+v", out)
	}
	keys := make([]string, 0, len(out.Items[0]))
	for k := range out.Items[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"assets", "detail_url", "finding_id", "name", "severity", "summary", "vulnclass"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("item keys = %v, want %v", keys, want)
	}
	if out.Items[0]["summary"] != "파라미터 id\n필터링 없음" {
		t.Errorf("summary = %v", out.Items[0]["summary"])
	}
	if assets := out.Items[0]["assets"].([]any); len(assets) != 2 {
		t.Errorf("assets = %v", assets)
	}
}

func TestDefaultTemplateHandlesEmptyMessage(t *testing.T) {
	body, err := renderWebhookBody("  ", Message{})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !json.Valid([]byte(body)) {
		t.Fatalf("body invalid:\n%s", body)
	}
	if !strings.Contains(body, `"count": 0`) {
		t.Errorf("count should be zero:\n%s", body)
	}
	var out struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Items == nil || len(out.Items) != 0 {
		t.Errorf("items should be an empty array:\n%s", body)
	}
}

func TestTemplateUnknownFieldFails(t *testing.T) {
	_, err := renderWebhookBody(`{"x":{{.Environment}}}`, alertMsg())
	if err == nil {
		t.Fatal("unknown field accepted")
	}
	// The failure text must not drag message content along.
	for _, leak := range []string{"SQL삽입", "필터링"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error leaks %q: %v", leak, err)
		}
	}
}

func TestBrokenTemplateIsPermanent(t *testing.T) {
	cfg := map[string]any{"url": "https://example.com/hook", "body_template": `{{.Items.`}
	if err := (webhookChannel{}).Validate(cfg); err == nil {
		t.Fatal("syntax error accepted at save time")
	}
	if _, err := (webhookChannel{}).Send(context.Background(), cfg, alertMsg()); err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent error, got %v", err)
	}
}

func TestTemplateMustRenderJSON(t *testing.T) {
	ok := map[string]any{"url": "https://example.com/hook", "body_template": `{"t":{{json .Title}}}`}
	if err := (webhookChannel{}).Validate(ok); err != nil {
		t.Fatalf("valid template rejected: %v", err)
	}
	bad := map[string]any{"url": "https://example.com/hook", "body_template": `count={{.Count}}`}
	_, err := (webhookChannel{}).Send(context.Background(), bad, alertMsg())
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent error, got %v", err)
	}
	if !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("message should name the JSON problem: %v", err)
	}
}

func TestWebhookItemStatusLabel(t *testing.T) {
	m := alertMsg()
	m.Items[0].FromStatus = "pending"
	m.Items[0].ToStatus = "fixed"
	data := newWebhookTemplateData(m)
	if got := data.Items[0].StatusLabel; got != "Pending → Fixed" {
		t.Errorf("status label = %q", got)
	}
	if data.Items[0].FromStatus != "pending" || data.Items[0].ToStatus != "fixed" {
		t.Error("raw statuses should be kept beside the label")
	}
	plain := newWebhookTemplateData(alertMsg())
	if plain.Items[0].StatusLabel != "" {
		t.Errorf("non-status-change label = %q", plain.Items[0].StatusLabel)
	}
}

func TestWebhookTemplateDataCopiesAssets(t *testing.T) {
	m := alertMsg()
	data := newWebhookTemplateData(m)
	data.Items[0].Assets[0] = "changed"
	if m.Items[0].Assets[0] != "a.example.com" {
		t.Error("assets slice should be a copy")
	}
}

func TestTemplateRenderErrorIsPermanent(t *testing.T) {
	// The template parses but indexes past the only item.
	cfg := map[string]any{"url": "https://example.com/hook", "body_template": `{"x":{{index .Items 9}}}`}
	if err := (webhookChannel{}).Validate(cfg); err != nil {
		t.Fatalf("parse-time validation should pass: %v", err)
	}
	_, err := (webhookChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent render error, got %v", err)
	}
	if !strings.Contains(err.Error(), "render the request body template") {
		t.Errorf("message = %v", err)
	}
}

func TestRenderWebhookBodyParseError(t *testing.T) {
	if _, err := renderWebhookBody("{{", alertMsg()); err == nil {
		t.Fatal("broken template accepted")
	} else if !strings.Contains(err.Error(), "template syntax is invalid") {
		t.Errorf("message = %v", err)
	}
}

func TestTemplateFuncsRejectUnmarshallableValues(t *testing.T) {
	bad := make(chan int)
	for _, name := range []string{"json", "jsons"} {
		if _, err := webhookTemplateFuncs[name].(func(any) (string, error))(bad); err == nil {
			t.Errorf("%s accepted a channel", name)
		}
	}
}

func TestWebhookContentTypeWithoutCustomHeaders(t *testing.T) {
	var got *request
	srv := receiver(t, 0, `{"ok":true}`, func(r *request) { got = r })
	cfg := map[string]any{"url": srv.URL, "content_type": "application/xml"}
	if _, err := (webhookChannel{}).Send(context.Background(), cfg, alertMsg()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if ct := got.header.Get("Content-Type"); ct != "application/xml" {
		t.Errorf("content type = %q", ct)
	}
}

func TestWebhookPropagatesHTTPFailures(t *testing.T) {
	srv := receiver(t, http.StatusInternalServerError, "boom", nil)
	_, err := (webhookChannel{}).Send(context.Background(), map[string]any{"url": srv.URL}, alertMsg())
	if err == nil || IsPermanent(err) {
		t.Fatalf("5xx should stay retryable, got %v", err)
	}
}
