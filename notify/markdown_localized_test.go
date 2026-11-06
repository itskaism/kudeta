// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
)

// ASCII data keeps the Han check meaningful: any Han in the output then comes
// from a skeleton label that fell back to Chinese, not from the content.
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
	assertKorean(t, "markdownTitle(batch)", batch)
	if batch != "취약점 요약 · 총 3건" {
		t.Errorf("batch title = %q", batch)
	}
	if empty := markdownTitle(Message{}); empty != "취약점 알림" {
		t.Errorf("empty title = %q", empty)
	}
	// A single title carries the escaped-free raw text: escaping belongs to the
	// output format.
	single := markdownTitle(Message{Items: []Item{{Severity: "high", Name: "alert(1) *bold*"}}})
	assertKorean(t, "markdownTitle(single)", single)
	if !strings.Contains(single, "alert(1) *bold*") {
		t.Errorf("title should be raw: %q", single)
	}
	// The label comes from the severity table, not the raw key.
	if !strings.Contains(single, "높음") {
		t.Errorf("severity label missing: %q", single)
	}
}

func TestMarkdownBatchIntro(t *testing.T) {
	items := asciiItems(3)

	withWindow := markdownBatchIntro(Message{Batch: true, WindowMinutes: 30}, items, 3)
	assertKorean(t, "markdownBatchIntro(window)", withWindow)
	if !strings.Contains(withWindow, "최근 30분간 신규 취약점 3건") {
		t.Errorf("window line = %q", withWindow)
	}
	if !strings.HasSuffix(withWindow, "\n\n") {
		t.Errorf("head must end with a blank line: %q", withWindow)
	}

	noWindow := markdownBatchIntro(Message{Batch: true}, items, 3)
	if strings.Contains(noWindow, "분간") {
		t.Errorf("windowless head mentions minutes: %q", noWindow)
	}
	if !strings.Contains(noWindow, "신규 취약점 3건") {
		t.Errorf("head = %q", noWindow)
	}

	cut := markdownBatchIntro(Message{Batch: true, WindowMinutes: 30}, items, 5)
	assertKorean(t, "markdownBatchIntro(continuation)", cut)
	for _, want := range []string{"이 메시지에는 앞 3건만 표시", "나머지 2건", "다음 메시지에서"} {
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
	if !strings.Contains(head, "🔴 심각 1 · 🔵 낮음 1") {
		t.Errorf("distribution = %q", head)
	}
	if strings.Contains(head, "🟠 높음") {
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
	assertKorean(t, "writeItem(single)", got)
	for _, want := range []string{
		"**🟠 높음 · login-flaw**",
		"**상태 변경**: 처리 대기 → 수정됨",
		"**유형**: SQLi",
		"**자산**: a.example.com",
		"**개요**: SQL injection via q param",
		"[상세 보기](https://panel.example/finding/7)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

func TestWriteItemSingleSuppressesNoise(t *testing.T) {
	// When the vulnclass is the title, repeating it as 유형 is noise.
	var b strings.Builder
	writeItem(&b, Item{Severity: "low", VulnClass: "XSS"}, "", true)
	if strings.Contains(b.String(), "**유형**") {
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
	if !strings.HasPrefix(got, "3. **🟠 높음 · title") {
		t.Errorf("prefix/title wrong: %q", got)
	}
	for _, want := range []string{"\\*with\\*", `\[link\]`, "a.example.com", " — ", "summary \\`code\\`"} {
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
	if !strings.Contains(body, "[플랫폼에서 전체 보기](https://panel.example)") {
		t.Errorf("footer missing:\n%s", body)
	}
	m.HomeURL = ""
	without, _ := markdownBody(m, 0)
	if strings.Contains(without, "플랫폼에서 전체 보기") {
		t.Errorf("footer present without HomeURL:\n%s", without)
	}
}

func TestFeishuItemLines(t *testing.T) {
	got := feishuItemLines(asciiStatusItem())
	assertKorean(t, "feishuItemLines", got)
	for _, want := range []string{
		"**🟠 높음 · login-flaw**",
		"\n**상태 변경**: 처리 대기 → 수정됨",
		"\n**유형**: SQLi",
		"\n**자산**: a.example.com",
		"\n**개요**: SQL injection via q param",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	// The detail link is the button's job in a card.
	if strings.Contains(got, "상세 보기") {
		t.Errorf("link text belongs to the button: %s", got)
	}
}

func TestFeishuBatchLine(t *testing.T) {
	line := feishuBatchLine(Item{Severity: "medium", Name: "a*b", Assets: []string{"h.example"}}, 2)
	if !strings.HasPrefix(line, "**2. 🟡 중간 · a\\*b**") {
		t.Errorf("line = %q", line)
	}
	if !strings.HasSuffix(line, " — h.example") {
		t.Errorf("asset line missing: %q", line)
	}
	if noAssets := feishuBatchLine(Item{Severity: "low", Name: "x"}, 1); strings.Contains(noAssets, "—") {
		t.Errorf("separator without assets: %q", noAssets)
	}
}

func TestFeishuButtonLabels(t *testing.T) {
	btn := feishuButton("상세 보기", "https://panel.example/7")
	assertKorean(t, "feishuButton label", btn["actions"].([]any)[0].(map[string]any)["text"].(map[string]any)["content"].(string))
	action := btn["actions"].([]any)[0].(map[string]any)
	if action["tag"] != "button" || action["type"] != "primary" || action["url"] != "https://panel.example/7" {
		t.Errorf("button = %#v", action)
	}
}
