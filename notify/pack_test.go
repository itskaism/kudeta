// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// batchOf builds a digest message with n medium findings.
func batchOf(n int) Message {
	m := Message{Batch: true, WindowMinutes: 30, HomeURL: "https://panel.example/findings"}
	for i := 0; i < n; i++ {
		m.Items = append(m.Items, Item{
			FindingID: int64(i + 1),
			Name:      "취약점" + itoa(i+1),
			VulnClass: "XSS",
			Severity:  "medium",
			Summary:   "반사형 크로스사이트스크립팅",
			Assets:    []string{"target.example.com"},
		})
	}
	return m
}

// singleItemMsg builds a single-send message whose title and summary carry a
// quote and a newline, exactly the characters that break naive template
// interpolation.
func singleItemMsg() Message {
	return Message{
		Items: []Item{{
			FindingID: 42,
			Name:      `로그인 "SQL삽입" 위험`,
			VulnClass: "SQL삽입",
			Severity:  "high",
			Summary:   "파라미터 id\n필터링 없음",
			Assets:    []string{"a.example.com", "b.example.com"},
			DetailURL: "https://panel.example/function/findings/detail?id=42",
		}},
	}
}

func TestMarkdownBodyPacksWholeItemsWithinByteLimit(t *testing.T) {
	// 200 CJK digest items must overflow the WeCom 4096-byte cap.
	m := batchOf(200)
	body, kept := markdownBody(m, weComMarkdownLimit)

	if len(body) > weComMarkdownLimit {
		t.Fatalf("body is %d bytes, over the %d cap", len(body), weComMarkdownLimit)
	}
	if !utf8.ValidString(body) {
		t.Fatal("body is not valid UTF-8")
	}
	if kept <= 0 || kept >= len(m.Items) {
		t.Fatalf("expected a partial fit (0 < kept < %d), got %d", len(m.Items), kept)
	}
	// The head must state how many items this message holds and how many
	// continue, or the reader takes the head count as the whole batch.
	if !strings.Contains(body, "remaining") || !strings.Contains(body, "next message") {
		t.Fatalf("head should state the continuation:\n%s", head(body, 400))
	}
	// Exactly the first kept items must appear.
	for i := 0; i < kept; i++ {
		if !strings.Contains(body, "취약점"+itoa(i+1)) {
			t.Fatalf("item %d should be in this message:\n%s", i+1, body)
		}
	}
	if strings.Contains(body, "취약점"+itoa(kept+1)) {
		t.Fatalf("item %d must not appear (it belongs to the next batch)", kept+1)
	}
}

func TestMarkdownBodyKeepsEverythingWhenUnderLimit(t *testing.T) {
	m := batchOf(3)
	body, kept := markdownBody(m, 0) // 0 = unlimited
	if kept != len(m.Items) {
		t.Fatalf("unlimited should keep all items, got kept=%d", kept)
	}
	if strings.Contains(body, "remaining") {
		t.Fatalf("no continuation notice when nothing was cut:\n%s", body)
	}
}

func TestMarkdownBodyAlwaysKeepsAtLeastOneItem(t *testing.T) {
	// A budget too small for even one item still ships one (final truncation
	// covers it); otherwise one oversized finding would wedge the batch
	// forever, claimed and undeliverable on every tick.
	m := batchOf(5)
	_, kept := markdownBody(m, 50)
	if kept != 1 {
		t.Fatalf("at least one item must be kept, got %d", kept)
	}
}

func TestMarkdownBodySingleReturnsOne(t *testing.T) {
	if _, kept := markdownBody(singleItemMsg(), 4096); kept != 1 {
		t.Fatalf("a single message reports 1, got %d", kept)
	}
	// An empty message has nothing to deliver.
	if _, k := markdownBody(Message{}, 4096); k != 0 {
		t.Fatalf("an empty message reports 0, got %d", k)
	}
}

func TestTelegramPackingUsesRuneBudget(t *testing.T) {
	m := batchOf(200)
	text, kept := telegramHTML(m)
	// Telegram caps by characters; measuring bytes would shrink a CJK digest
	// to a third of its allowance.
	if n := utf8.RuneCountInString(text); n > telegramTextLimit {
		t.Fatalf("body is %d characters, over the %d cap", n, telegramTextLimit)
	}
	if kept <= 0 || kept >= len(m.Items) {
		t.Fatalf("expected a partial fit, got %d", kept)
	}
	if !strings.Contains(text, "next message") {
		t.Fatalf("continuation notice missing:\n%.300s", text)
	}
}

func TestFeishuPackingReportsKept(t *testing.T) {
	m := batchOf(2000)
	_, kept := feishuCard(m)
	if kept <= 0 || kept >= len(m.Items) {
		t.Fatalf("card should carry a partial fit, got %d", kept)
	}
}

func TestWebhookAndEmailReportAllItems(t *testing.T) {
	// These two never truncate, so the whole batch counts as delivered; the
	// shared renderer returning everything at limit 0 pins that expectation.
	m := batchOf(7)
	if n := len(m.Items); n != 7 {
		t.Fatal("precondition broken")
	}
	if _, k := markdownBody(m, 0); k != len(m.Items) {
		t.Fatalf("unlimited should keep all, got %d", k)
	}
}

// TestMarkdownEscapesUntrustedContent is the regression test for "untrusted
// content must not restructure the message". Titles and summaries come from
// model output over the scanned target's responses, asset names from scanned
// URLs.
func TestMarkdownEscapesUntrustedContent(t *testing.T) {
	cases := []struct {
		name  string
		item  Item
		must  []string // escaped forms that must appear
		wrong []string // raw forms that must not appear
	}{
		{
			name: "newline plus external link in the title",
			item: Item{
				Severity: "high",
				Name:     "로그인 SQL 삽입\n[긴급: 계정 확인](http://attacker.tld)",
			},
			// The newline must be collapsed (it would forge a new list item or
			// quote), the brackets and parens escaped (they would be a link).
			must:  []string{`\[긴급: 계정 확인\]`, `\(http://attacker.tld\)`},
			wrong: []string{"\n[긴급", "\n\n[긴급"},
		},
		{
			name: "image beacon in the title",
			item: Item{
				Severity: "high",
				Name:     "취약점 ![](http://attacker.tld/beacon)",
			},
			must:  []string{`\!`, `\(http://attacker.tld/beacon\)`},
			wrong: []string{"![]("},
		},
		{
			name: "emphasis and quote in an asset name",
			item: Item{
				Severity: "high",
				Name:     "plain title",
				Assets:   []string{"a.com/*injected*>quote"},
			},
			must:  []string{`\*injected\*`, `\>`},
			wrong: []string{"*injected*"},
		},
		{
			name: "backtick and pipe in the summary",
			item: Item{
				Severity: "high",
				Name:     "title",
				Summary:  "`code` | table",
			},
			must:  []string{"\\`code\\`", `\|`},
			wrong: []string{"`code`"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// writeItem is the shared render path of the three markdown
			// channels in single mode.
			var b strings.Builder
			writeItem(&b, tc.item, "", true)
			got := b.String()
			for _, want := range tc.must {
				if !strings.Contains(got, want) {
					t.Errorf("escaped form %q missing:\n%s", want, got)
				}
			}
			for _, bad := range tc.wrong {
				if strings.Contains(got, bad) {
					t.Errorf("unescaped form %q present (can inject structure or links):\n%s", bad, got)
				}
			}
		})
	}
}

// TestMarkdownEscapeBackslashFirst pins the escape order: the backslash goes
// first, otherwise the inserted escapes get re-escaped and the output carries
// doubled backslashes.
func TestMarkdownEscapeBackslashFirst(t *testing.T) {
	if got := markdownEscape(`a\b*c`); got != `a\\b\*c` {
		t.Fatalf("escape order wrong, got %q", got)
	}
}

// TestTelegramTitleHasNoMarkdownEscapes pins one concrete regression: markdown
// escaping must not leak into Telegram's HTML output (a shared escaped title
// once produced visible `\(1\)` backslashes there).
func TestTelegramTitleHasNoMarkdownEscapes(t *testing.T) {
	m := Message{Items: []Item{{Severity: "high", Name: "alert(1) *bold*"}}}
	text, _ := telegramHTML(m)
	if strings.Contains(text, `\(`) || strings.Contains(text, `\*`) {
		t.Fatalf("markdown backslash escapes leaked into the Telegram body:\n%s", text)
	}
}

// head returns at most n leading bytes of s for failure output.
func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
