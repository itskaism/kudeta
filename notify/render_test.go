// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TruncateBytes feeds the byte-capped channels (WeCom, DingTalk). Sweeping
// every budget over mixed-width text proves both invariants at once: the
// result never exceeds the budget and never splits a rune.
func TestTruncateBytesStaysValidAndBounded(t *testing.T) {
	inputs := []string{
		"중문테스트",
		"mixed 한글 text",
		"a한b글c테d스e트f",
		"🔴🟠🟡🔵",
		strings.Repeat("취약점", 80),
	}
	for _, in := range inputs {
		for max := 1; max <= len(in)+2; max++ {
			got := TruncateBytes(in, max)
			if !utf8.ValidString(got) {
				t.Fatalf("input %q max=%d: invalid UTF-8 %q", in, max, got)
			}
			if len(got) > max {
				t.Fatalf("input %q max=%d: %d bytes over budget", in, max, len(got))
			}
			if len(in) <= max && got != in {
				t.Fatalf("input %q max=%d: unchanged input must pass through, got %q", in, max, got)
			}
			if len(in) > max && len(got) < len(in) && max > len(ellipsis) {
				if !strings.HasSuffix(got, ellipsis) {
					t.Fatalf("input %q max=%d: truncated result lacks the ellipsis: %q", in, max, got)
				}
			}
		}
	}
}

func TestTruncateBytesUnlimited(t *testing.T) {
	long := strings.Repeat("x", 5000)
	if TruncateBytes(long, 0) != long {
		t.Fatal("max=0 means unlimited")
	}
	if TruncateBytes(long, -1) != long {
		t.Fatal("negative max means unlimited")
	}
	if TruncateBytes("", 3) != "" {
		t.Fatal("empty input stays empty")
	}
}

// A budget smaller than the ellipsis must drop the suffix rather than
// overflow the budget.
func TestTruncateBytesTinyBudget(t *testing.T) {
	for max := 1; max < len(ellipsis); max++ {
		got := TruncateBytes("abcdef", max)
		if len(got) > max {
			t.Fatalf("max=%d: %q is longer than the budget", max, got)
		}
		if strings.Contains(got, ellipsis) {
			t.Fatalf("max=%d: the ellipsis does not fit yet appears in %q", max, got)
		}
	}
}

func TestTruncateRunesCountsRunes(t *testing.T) {
	const s = "일이삼사오육칠팔구십"
	got := TruncateRunes(s, 5)
	if n := utf8.RuneCountInString(got); n != 5 {
		t.Fatalf("want 5 runes, got %d (%q)", n, got)
	}
	if !strings.HasSuffix(got, ellipsis) {
		t.Fatalf("a truncated rune result ends with the ellipsis: %q", got)
	}
	// One-rune budget yields exactly one rune, with no room for the ellipsis.
	if got := TruncateRunes(s, 1); utf8.RuneCountInString(got) != 1 {
		t.Fatalf("max=1 must yield exactly one rune, got %q", got)
	}
	// The byte-measured helper must cut the same input shorter in runes.
	if utf8.RuneCountInString(TruncateBytes(s, 6)) >= 6 {
		t.Fatal("byte budget should yield far fewer runes than the rune budget")
	}
	if TruncateRunes(s, 0) != s || TruncateRunes(s, -3) != s {
		t.Fatal("non-positive max means unlimited")
	}
	if TruncateRunes(s, 100) != s {
		t.Fatal("short input passes through")
	}
}

func TestOneLineFlattensWhitespace(t *testing.T) {
	got := OneLine("first line\n\nsecond\tline   with   gaps", 0)
	if strings.ContainsAny(got, "\n\t") {
		t.Fatalf("whitespace survived: %q", got)
	}
	if strings.Contains(got, "  ") {
		t.Fatalf("runs of spaces survived: %q", got)
	}
	if got != "first line second line with gaps" {
		t.Fatalf("unexpected join: %q", got)
	}
	if got := OneLine("일이삼사오", 3); utf8.RuneCountInString(got) != 3 {
		t.Fatalf("OneLine must truncate by runes: %q", got)
	}
	if got := OneLine("  ", 0); got != "" {
		t.Fatalf("blank input becomes empty, got %q", got)
	}
}

func TestTruncateHTMLNeverLeavesTornMarkup(t *testing.T) {
	s := `<b>제목</b>본문&middot;본문<a href="https://example.com/very/long">상세</a>`
	for max := 1; max <= utf8.RuneCountInString(s)+2; max++ {
		got := TruncateHTML(s, max)
		if n := utf8.RuneCountInString(got); n > max {
			t.Fatalf("max=%d: %d runes over budget", max, n)
		}
		if lt := strings.LastIndex(got, "<"); lt >= 0 && !strings.Contains(got[lt:], ">") {
			t.Fatalf("max=%d: dangling tag fragment %q", max, got[lt:])
		}
		if amp := strings.LastIndex(got, "&"); amp >= 0 && !strings.Contains(got[amp:], ";") {
			t.Fatalf("max=%d: dangling entity fragment %q", max, got[amp:])
		}
	}
}

// Tags are not balanced: the Telegram parser auto-closes, so a synthetic
// closing tag is not expected.
func TestTruncateHTMLDoesNotBalanceTags(t *testing.T) {
	got := TruncateHTML("<b>bold text that will be cut", 10)
	if strings.Contains(got, "</b>") {
		t.Fatalf("no synthetic closing tag expected: %q", got)
	}
	if TruncateHTML("<b>x</b>", 0) != "<b>x</b>" {
		t.Fatal("max=0 means unlimited")
	}
}

func TestPackItemCount(t *testing.T) {
	items := []Item{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	render := func(it Item, idx int) string { return it.Name }
	if got := packItemCount(items, 0, 100, "", byteSize, render); got != 3 {
		t.Fatalf("unlimited budget keeps everything, got %d", got)
	}
	if got := packItemCount(nil, 10, 0, "", byteSize, render); got != 0 {
		t.Fatalf("no items yields 0, got %d", got)
	}
	// Reserve and footer are deducted before the first item is measured.
	if got := packItemCount(items, 2, 1, "", byteSize, render); got != 1 {
		t.Fatalf("reserve should force a single item, got %d", got)
	}
	if got := packItemCount(items, 3, 0, "x", byteSize, render); got != 2 {
		t.Fatalf("footer should shrink the budget by its own size, got %d", got)
	}
	// An item larger than the whole budget still ships alone.
	if got := packItemCount([]Item{{Name: "oversized-item"}}, 1, 0, "", byteSize, render); got != 1 {
		t.Fatalf("an oversized item must not stall the batch, got %d", got)
	}
	if got := packItemCount(items, 3, 0, "", runeSize, render); got != 3 {
		t.Fatalf("exact fit keeps all, got %d", got)
	}
}

func TestAssetLine(t *testing.T) {
	if got := assetLine(nil, 3); got != "" {
		t.Fatalf("no assets yields empty, got %q", got)
	}
	if got := assetLine([]string{"a", "b"}, 3); got != "a, b" {
		t.Fatalf("within the limit all assets are listed, got %q", got)
	}
	if got := assetLine([]string{"a", "b", "c"}, 0); got != "a, b, c" {
		t.Fatalf("limit 0 means no limit, got %q", got)
	}
	if got := assetLine([]string{"a", "b", "c"}, -1); got != "a, b, c" {
		t.Fatalf("negative limit means no limit, got %q", got)
	}
	got := assetLine([]string{"a", "b", "c", "d", "e"}, 2)
	if !strings.HasPrefix(got, "a, b ") {
		t.Fatalf("limit items come first, got %q", got)
	}
	// The overflow notice counts the full list, not the shown prefix.
	if !strings.Contains(got, "등 5개") {
		t.Fatalf("overflow count must be the total, got %q", got)
	}
	if strings.Contains(got, "c") {
		t.Fatalf("assets beyond the limit must be elided, got %q", got)
	}
}

func TestSizeHelpers(t *testing.T) {
	if got := byteSize("가a"); got != 4 {
		t.Fatalf("byteSize = %d, want 4", got)
	}
	if got := runeSize("가a"); got != 2 {
		t.Fatalf("runeSize = %d, want 2", got)
	}
}

func TestItoa(t *testing.T) {
	cases := map[int]string{0: "0", 1: "1", 42: "42", -7: "-7", 1000000: "1000000"}
	for in, want := range cases {
		if got := itoa(in); got != want {
			t.Errorf("itoa(%d) = %q, want %q", in, got, want)
		}
	}
}
