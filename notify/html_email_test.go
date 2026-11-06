// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
)

// All content below is ASCII so Hangul or Han in the output can only come from
// a skeleton label left in another language.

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
	for _, want := range []string{"Status change", "Type", "Assets", "Summary", "View details", "View all on the platform"} {
		if !strings.Contains(out, want) {
			t.Errorf("label %q missing:\n%s", want, out)
		}
	}
	// Localized status values render inside the status line.
	if !strings.Contains(out, "Pending → Fixed") {
		t.Errorf("status values not localized:\n%s", out)
	}
}

func TestHTMLBatchIntro(t *testing.T) {
	items := []Item{{Name: "a", Severity: "high"}, {Name: "b", Severity: "low"}}

	withWindow := htmlBatchIntro(Message{Batch: true, WindowMinutes: 30, Items: items})
	if !strings.Contains(withWindow, "Last 30 minutes: 2 new findings") {
		t.Errorf("head = %q", withWindow)
	}
	// The distribution is fixed-order and colored per severity.
	if !strings.Contains(withWindow, " &middot; ") {
		t.Errorf("parts should be joined with the middot entity: %q", withWindow)
	}
	if strings.Index(withWindow, "🟠 High") > strings.Index(withWindow, "🔵 Low") {
		t.Errorf("severity order wrong: %q", withWindow)
	}

	noWindow := htmlBatchIntro(Message{Batch: true, Items: items})
	if strings.Contains(noWindow, "minutes") {
		t.Errorf("windowless head mentions minutes: %q", noWindow)
	}
	if !strings.Contains(noWindow, "2 new findings") {
		t.Errorf("head = %q", noWindow)
	}

	single := htmlBatchIntro(Message{Batch: true, Items: []Item{{Severity: "critical"}}})
	if !strings.Contains(single, "🔴 Critical 1") {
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
	if strings.Contains(got, "<b>Summary</b>") {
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
		{"port range", map[string]any{"host": "h"}, "port"},
		{"no sender", map[string]any{"host": "h", "port": float64(25), "to": []any{"d@e.f"}}, "sender"},
		{"no recipient", map[string]any{"host": "h", "port": float64(25), "from": "a@b.c"}, "recipient"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (emailChannel{}).Validate(tc.cfg)
			if err == nil {
				t.Fatalf("validation passed: %v", tc.cfg)
			}
			if !strings.Contains(err.Error(), tc.substr) {
				t.Errorf("message %q should contain %q", err, tc.substr)
			}
		})
	}
}
