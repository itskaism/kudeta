// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The three China-hosted platforms share validation skeletons, so their
// messages and business-error phrases are pinned together.

func TestChinaPlatformValidateMessages(t *testing.T) {
	for _, kind := range []string{KindDingTalk, KindFeishu, KindWeCom} {
		ch, ok := Get(kind)
		if !ok {
			t.Fatalf("%s not registered", kind)
		}
		missing := ch.Validate(map[string]any{})
		if missing == nil {
			t.Fatalf("%s: empty config passed", kind)
		}
		assertKorean(t, kind+" missing webhook", missing.Error())
		if missing.Error() != "Webhook 주소가 없습니다" {
			t.Errorf("%s: message = %q", kind, missing)
		}

		bad := ch.Validate(map[string]any{"webhook": "ftp://x"})
		if bad == nil {
			t.Fatalf("%s: ftp config passed", kind)
		}
		if hasHan(bad.Error()) {
			t.Errorf("%s: Han in message: %q", kind, bad)
		}
		if !strings.HasPrefix(bad.Error(), "Webhook 주소가 올바르지 않습니다") {
			t.Errorf("%s: message = %q", kind, bad)
		}
	}
}

func TestChinaPlatformBusinessErrors(t *testing.T) {
	cases := []struct {
		kind      string
		resp      string
		permanent bool
		want      []string
	}{
		{KindDingTalk, `{"errcode":310000,"errmsg":"keyword not matched"}`, true, []string{"DingTalk에서 오류가 발생했습니다", "310000"}},
		{KindDingTalk, `{"errcode":301000,"errmsg":"sign mismatch"}`, true, []string{"DingTalk에서 오류가 발생했습니다", "301000"}},
		{KindFeishu, `{"code":19021,"msg":"sign error"}`, true, []string{"Feishu에서 오류가 발생했습니다", "19021"}},
		{KindWeCom, `{"errcode":45009,"errmsg":"freq out of limit"}`, false, []string{"WeCom 요청이 제한되었습니다", "45009"}},
		{KindWeCom, `{"errcode":93000,"errmsg":"invalid webhook"}`, true, []string{"WeCom에서 오류가 발생했습니다", "93000"}},
	}
	for _, tc := range cases {
		t.Run(tc.kind+" "+tc.want[1], func(t *testing.T) {
			srv := receiver(t, 0, tc.resp, nil)
			ch, _ := Get(tc.kind)
			_, err := ch.Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
			if err == nil {
				t.Fatal("business error recorded as success")
			}
			if got := IsPermanent(err); got != tc.permanent {
				t.Fatalf("permanent = %v, want %v (%v)", got, tc.permanent, err)
			}
			if hasHan(err.Error()) {
				t.Errorf("Han in message: %q", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q: %v", want, err)
				}
			}
		})
	}
}

func TestChinaPlatformParseErrors(t *testing.T) {
	cases := map[string]string{
		KindDingTalk: "DingTalk 응답을 해석하지 못했습니다",
		KindFeishu:   "Feishu 응답을 해석하지 못했습니다",
		KindWeCom:    "WeCom 응답을 해석하지 못했습니다",
	}
	for kind, want := range cases {
		srv := receiver(t, 0, `<not json>`, nil)
		ch, _ := Get(kind)
		_, err := ch.Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg())
		if err == nil {
			t.Fatalf("%s: non-JSON response accepted", kind)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: message = %v", kind, err)
		}
		if hasHan(err.Error()) {
			t.Errorf("%s: Han in message: %q", kind, err)
		}
	}
}

func TestDingTalkActionCardButtonLabel(t *testing.T) {
	var got *request
	srv := receiver(t, 0, `{"errcode":0,"errmsg":"ok"}`, func(r *request) { got = r })
	if _, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg()); err != nil {
		t.Fatalf("send: %v", err)
	}
	card, _ := decodeBody(t, got)["actionCard"].(map[string]any)
	if card["singleTitle"] != "상세 보기" {
		t.Errorf("singleTitle = %v", card["singleTitle"])
	}
}

func TestFeishuCardButtonLabels(t *testing.T) {
	marshal := func(t *testing.T, v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	single, _ := feishuCard(Message{Items: []Item{asciiStatusItem()}})
	singleJSON := marshal(t, single)
	if hasHan(singleJSON) {
		t.Errorf("Han in single card:\n%s", singleJSON)
	}
	if !strings.Contains(singleJSON, "상세 보기") {
		t.Errorf("detail button missing:\n%s", singleJSON)
	}

	batch, _ := feishuCard(Message{Batch: true, HomeURL: "https://panel.example", Items: asciiItems(2)})
	batchJSON := marshal(t, batch)
	if hasHan(batchJSON) {
		t.Errorf("Han in batch card:\n%s", batchJSON)
	}
	if !strings.Contains(batchJSON, "플랫폼에서 전체 보기") {
		t.Errorf("panel button missing:\n%s", batchJSON)
	}
}

func TestFeishuSeverityTemplate(t *testing.T) {
	cases := map[string]string{
		"critical": "red", "high": "orange", "medium": "yellow", "low": "blue",
		"weird": "grey", "": "grey",
	}
	for sev, want := range cases {
		if got := feishuSeverityTemplate(sev); got != want {
			t.Errorf("template(%q) = %q, want %q", sev, got, want)
		}
	}
	// Unknown must never be blue, or it becomes indistinguishable from low.
	if feishuSeverityTemplate("weird") == feishuSeverityTemplate("low") {
		t.Error("unknown severity collides with low")
	}
}

func TestChinaPlatformRenderingHasNoHan(t *testing.T) {
	// The rendered skeleton of each platform, with ASCII content, contains no
	// Han character: everything user-visible was translated.
	body, _ := markdownBody(Message{Items: []Item{asciiStatusItem()}}, 0)
	if hasHan(body) {
		t.Errorf("markdown body:\n%s", body)
	}
	if got := feishuItemLines(asciiStatusItem()); hasHan(got) {
		t.Errorf("feishu body:\n%s", got)
	}
	card, _ := feishuCard(Message{Batch: true, Items: asciiItems(1)})
	raw, _ := json.Marshal(card)
	if hasHan(string(raw)) {
		t.Errorf("feishu card:\n%s", raw)
	}
	// Sanity: an HTTP request under the online path works with ASCII content.
	srv := receiver(t, 0, `{"errcode":0,"errmsg":"ok"}`, nil)
	if _, err := (weComChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, Message{Items: []Item{asciiStatusItem()}}); err != nil {
		t.Fatalf("send: %v", err)
	}
}
