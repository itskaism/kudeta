// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
)

// ASCII data keeps the leftover-translation check meaningful: any Hangul or Han
// in the output then comes from a label, not from the content.
func asciiItems(n int) []Item {
	items := make([]Item, 0, n)
	for i := range n {
		items = append(items, Item{
			FindingID: int64(i + 1),
			Name:      "login-flaw",
			VulnClass: "SQLi",
			Severity:  "high",
			Summary:   "SQL injection via q param",
			Assets:    []string{"a.example.com"},
		})
	}
	return items
}

func asciiStatusItem() Item {
	return Item{
		FindingID:  7,
		Name:       "login-flaw",
		VulnClass:  "SQLi",
		Severity:   "high",
		Summary:    "SQL injection via q param",
		Assets:     []string{"a.example.com"},
		DetailURL:  "https://panel.example/finding/7",
		FromStatus: "pending",
		ToStatus:   "fixed",
	}
}

func TestMarkdownTitle(t *testing.T) {
	batch := markdownTitle(Message{Batch: true, Items: asciiItems(3)})
	if batch != "Vulnerability digest · 3 total" {
		t.Errorf("batch title = %q", batch)
	}
	if empty := markdownTitle(Message{}); empty != "Vulnerability alert" {
		t.Errorf("empty title = %q", empty)
	}
	// A single title carries the escaped-free raw text: escaping belongs to the
	// output format.
	single := markdownTitle(Message{Items: []Item{{Severity: "high", Name: "alert(1) *bold*"}}})
	if !strings.Contains(single, "alert(1) *bold*") {
		t.Errorf("title should be raw: %q", single)
	}
	// The label comes from the severity table, not the raw key.
	if !strings.Contains(single, "High") {
		t.Errorf("severity label missing: %q", single)
	}
}

func TestMarkdownBatchIntro(t *testing.T) {
	items := asciiItems(3)

	withWindow := markdownBatchIntro(Message{Batch: true, WindowMinutes: 30}, items, 3)
	if !strings.Contains(withWindow, "Last 30 minutes: 3 new findings") {
		t.Errorf("window line = %q", withWindow)
	}
	if !strings.HasSuffix(withWindow, "\n\n") {
		t.Errorf("head must end with a blank line: %q", withWindow)
	}

	noWindow := markdownBatchIntro(Message{Batch: true}, items, 3)
	if strings.Contains(noWindow, "minutes") {
		t.Errorf("windowless head mentions minutes: %q", noWindow)
	}
	if !strings.Contains(noWindow, "3 new findings") {
		t.Errorf("head = %q", noWindow)
	}

	cut := markdownBatchIntro(Message{Batch: true, WindowMinutes: 30}, items, 5)
	for _, want := range []string{"shows only the first 3", "remaining 2", "next message"} {
		if !strings.Contains(cut, want) {
			t.Errorf("continuation notice lacks %q: %q", want, cut)
		}
	}
}

func TestMarkdownBatchIntroCountsOnlyIncludedItems(t *testing.T) {
	items := []Item{
		{Severity: "critical"},
		{Severity: "low"},
		{Severity: "high"},
		{Severity: "critical"},
	}
	head := markdownBatchIntro(Message{Batch: true}, items[:2], 4)
	// Fixed order critical/high/medium/low, counts from the included slice
	// only, so the line always agrees with the items below it.
	if !strings.Contains(head, "🔴 Critical 1 · 🔵 Low 1") {
		t.Errorf("distribution = %q", head)
	}
	if strings.Contains(head, "🟠 High") {
		t.Errorf("excluded item counted: %q", head)
	}

	unknown := markdownBatchIntro(Message{Batch: true}, []Item{{Severity: "weird"}}, 1)
	if strings.Contains(unknown, "weird 1") {
		t.Errorf("unknown severity is outside the fixed order: %q", unknown)
	}
}

func TestWriteItemSingle(t *testing.T) {
	var b strings.Builder
	writeItem(&b, asciiStatusItem(), "", true)
	got := b.String()
	for _, want := range []string{
		"**🟠 High · login-flaw**",
		"**Status change**: Pending → Fixed",
		"**Type**: SQLi",
		"**Assets**: a.example.com",
		"**Summary**: SQL injection via q param",
		"[View details](https://panel.example/finding/7)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

func TestWriteItemSingleSuppressesNoise(t *testing.T) {
	// When the vulnclass is the title, repeating it as Type is noise.
	var b strings.Builder
	writeItem(&b, Item{Severity: "low", VulnClass: "XSS"}, "", true)
	if strings.Contains(b.String(), "**Type**") {
		t.Errorf("duplicate class line:\n%s", b.String())
	}
	// Empty optional fields render no lines at all.
	var empty strings.Builder
	writeItem(&empty, Item{Severity: "low", Name: "x"}, "", true)
	if strings.Count(empty.String(), "\n") != 1 {
		t.Errorf("expected the title line only:\n%s", empty.String())
	}
}

func TestWriteItemBatchIsOneEscapedLine(t *testing.T) {
	it := Item{
		Severity: "high",
		Name:     "title *with* newline\n[link](http://x)",
		Summary:  "summary `code`",
		Assets:   []string{"a.example.com"},
	}
	var b strings.Builder
	writeItem(&b, it, "3. ", false)
	got := b.String()
	if strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, "\n") {
		t.Fatalf("digest item must be one line: %q", got)
	}
	if !strings.HasPrefix(got, "3. **🟠 High · title") {
		t.Errorf("prefix/title wrong: %q", got)
	}
	for _, want := range []string{"\\*with\\*", `\[link\]`, "a.example.com", " · ", "summary \\`code\\`"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "\n[link]") {
		t.Error("title newline not collapsed")
	}
}

func TestMarkdownBodyFooter(t *testing.T) {
	m := Message{Batch: true, HomeURL: "https://panel.example", Items: asciiItems(2)}
	body, kept := markdownBody(m, 0)
	if kept != 2 {
		t.Fatalf("kept = %d", kept)
	}
	if !strings.Contains(body, "[View all on the platform](https://panel.example)") {
		t.Errorf("footer missing:\n%s", body)
	}
	m.HomeURL = ""
	without, _ := markdownBody(m, 0)
	if strings.Contains(without, "View all on the platform") {
		t.Errorf("footer present without HomeURL:\n%s", without)
	}
}

func TestFeishuItemLines(t *testing.T) {
	got := feishuItemLines(asciiStatusItem())
	for _, want := range []string{
		"**🟠 High · login-flaw**",
		"\n**Status change**: Pending → Fixed",
		"\n**Type**: SQLi",
		"\n**Assets**: a.example.com",
		"\n**Summary**: SQL injection via q param",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	// The detail link is the button's job in a card.
	if strings.Contains(got, "View details") {
		t.Errorf("link text belongs to the button: %s", got)
	}
}

func TestFeishuBatchLine(t *testing.T) {
	line := feishuBatchLine(Item{Severity: "medium", Name: "a*b", Assets: []string{"h.example"}}, 2)
	if !strings.HasPrefix(line, "**2. 🟡 Medium · a\\*b**") {
		t.Errorf("line = %q", line)
	}
	if !strings.HasSuffix(line, " · h.example") {
		t.Errorf("asset line missing: %q", line)
	}
	if noAssets := feishuBatchLine(Item{Severity: "low", Name: "x"}, 1); strings.Count(noAssets, " · ") != 1 {
		t.Errorf("expected only the severity separator: %q", noAssets)
	}
}

func TestFeishuButtonLabels(t *testing.T) {
	btn := feishuButton("View details", "https://panel.example/7")
	action := btn["actions"].([]any)[0].(map[string]any)
	if action["tag"] != "button" || action["type"] != "primary" || action["url"] != "https://panel.example/7" {
		t.Errorf("button = %#v", action)
	}
}
