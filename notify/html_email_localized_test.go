// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
)

// All content below is ASCII so a Han character in the output can only come
// from a skeleton label that regressed to Chinese.

func TestHTMLItemLabels(t *testing.T) {
	m := Message{
		HomeURL: "https://panel.example",
		Items: []Item{{
			Name:       "sqli-login",
			VulnClass:  "injection",
			Severity:   "high",
			Summary:    "login form is injectable",
			Assets:     []string{"host-a.example.com"},
			DetailURL:  "https://panel.example/f/1",
			FromStatus: "pending",
			ToStatus:   "fixed",
		}},
	}
	out := htmlBody(m, 0)
	if hasHan(out) {
		t.Errorf("Han characters in the mail body:\n%s", out)
	}
	for _, want := range []string{"상태 변경", "유형", "자산", "개요", "상세 보기", "플랫폼에서 전체 보기"} {
		if !strings.Contains(out, want) {
			t.Errorf("label %q missing:\n%s", want, out)
		}
	}
	// Localized status values render inside the status line.
	if !strings.Contains(out, "처리 대기 → 수정됨") {
		t.Errorf("status values not localized:\n%s", out)
	}
}

func TestHTMLBatchIntro(t *testing.T) {
	items := []Item{{Name: "a", Severity: "high"}, {Name: "b", Severity: "low"}}

	withWindow := htmlBatchIntro(Message{Batch: true, WindowMinutes: 30, Items: items})
	assertKorean(t, "htmlBatchIntro(window)", withWindow)
	if !strings.Contains(withWindow, "최근 30분간 신규 취약점 2건") {
		t.Errorf("head = %q", withWindow)
	}
	// The distribution is fixed-order and colored per severity.
	if !strings.Contains(withWindow, " &middot; ") {
		t.Errorf("parts should be joined with the middot entity: %q", withWindow)
	}
	if strings.Index(withWindow, "🟠 높음") > strings.Index(withWindow, "🔵 낮음") {
		t.Errorf("severity order wrong: %q", withWindow)
	}

	noWindow := htmlBatchIntro(Message{Batch: true, Items: items})
	if strings.Contains(noWindow, "분간") {
		t.Errorf("windowless head mentions minutes: %q", noWindow)
	}
	if !strings.Contains(noWindow, "신규 취약점 2건") {
		t.Errorf("head = %q", noWindow)
	}

	single := htmlBatchIntro(Message{Batch: true, Items: []Item{{Severity: "critical"}}})
	if !strings.Contains(single, "🔴 심각 1") {
		t.Errorf("single-severity distribution = %q", single)
	}
}

func TestHTMLCompactItem(t *testing.T) {
	got := htmlItem(Item{Severity: "medium", Name: "t", Summary: "s", Assets: []string{"h"}}, false)
	if !strings.Contains(got, "border-left:3px solid") || !strings.Contains(got, "padding:4px 0 4px 10px") {
		t.Errorf("compact border missing:\n%s", got)
	}
	if !strings.Contains(got, "h &middot; s") {
		t.Errorf("extras row = %q", got)
	}
	if strings.Contains(got, "<b>개요</b>") {
		t.Error("compact rows carry no labeled fields")
	}
}

func TestHTMLEmptyMessageAndTruncation(t *testing.T) {
	empty := htmlBody(Message{}, 0)
	if strings.Contains(empty, "&middot;") {
		t.Errorf("empty body has stray markup: %q", empty)
	}
	// maxRunes <= 0 means unlimited, a positive one is honoured.
	if got := htmlBody(alertMsg(), 40); len([]rune(got)) > 40 {
		t.Errorf("truncation ignored: %d runes", len([]rune(got)))
	}
}

func TestEmailValidateMessages(t *testing.T) {
	cases := []struct {
		name   string
		cfg    map[string]any
		substr string
	}{
		{"no server", map[string]any{"port": float64(25), "from": "a@b.c", "to": []any{"d@e.f"}}, "SMTP"},
		{"port range", map[string]any{"host": "h"}, "포트"},
		{"no sender", map[string]any{"host": "h", "port": float64(25), "to": []any{"d@e.f"}}, "발신자"},
		{"no recipient", map[string]any{"host": "h", "port": float64(25), "from": "a@b.c"}, "수신자"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (emailChannel{}).Validate(tc.cfg)
			if err == nil {
				t.Fatalf("validation passed: %v", tc.cfg)
			}
			assertKorean(t, "Validate", err.Error())
			if !strings.Contains(err.Error(), tc.substr) {
				t.Errorf("message %q should contain %q", err, tc.substr)
			}
		})
	}
}
