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
		if missing.Error() != "Webhook address is missing" {
			t.Errorf("%s: message = %q", kind, missing)
		}

		bad := ch.Validate(map[string]any{"webhook": "ftp://x"})
		if bad == nil {
			t.Fatalf("%s: ftp config passed", kind)
		}
		if !strings.HasPrefix(bad.Error(), "Webhook address is invalid") {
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
		{KindDingTalk, `{"errcode":310000,"errmsg":"keyword not matched"}`, true, []string{"DingTalk returned an error", "310000"}},
		{KindDingTalk, `{"errcode":301000,"errmsg":"sign mismatch"}`, true, []string{"DingTalk returned an error", "301000"}},
		{KindFeishu, `{"code":19021,"msg":"sign error"}`, true, []string{"Feishu returned an error", "19021"}},
		{KindWeCom, `{"errcode":45009,"errmsg":"freq out of limit"}`, false, []string{"WeCom rate limit hit", "45009"}},
		{KindWeCom, `{"errcode":93000,"errmsg":"invalid webhook"}`, true, []string{"WeCom returned an error", "93000"}},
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
		KindDingTalk: "could not parse the DingTalk response",
		KindFeishu:   "could not parse the Feishu response",
		KindWeCom:    "could not parse the WeCom response",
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
	}
}

func TestDingTalkActionCardButtonLabel(t *testing.T) {
	var got *request
	srv := receiver(t, 0, `{"errcode":0,"errmsg":"ok"}`, func(r *request) { got = r })
	if _, err := (dingTalkChannel{}).Send(context.Background(), map[string]any{"webhook": srv.URL}, alertMsg()); err != nil {
		t.Fatalf("send: %v", err)
	}
	card, _ := decodeBody(t, got)["actionCard"].(map[string]any)
	if card["singleTitle"] != "View details" {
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
	if !strings.Contains(singleJSON, "View details") {
		t.Errorf("detail button missing:\n%s", singleJSON)
	}

	batch, _ := feishuCard(Message{Batch: true, HomeURL: "https://panel.example", Items: asciiItems(2)})
	batchJSON := marshal(t, batch)
	if !strings.Contains(batchJSON, "View all on the platform") {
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
