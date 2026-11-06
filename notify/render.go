// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"unicode/utf8"
)

const ellipsis = "…"

// TruncateBytes cuts s to at most max bytes, always ending on a rune boundary.
//
// The boundary matters because the WeCom robot markdown limit is 4096 bytes,
// not characters, and a CJK character is 3 bytes. A raw byte slice would split
// a character in half and emit invalid UTF-8, which platforms either reject
// outright or show as replacement squares. The cut position walks back from
// the budget to the nearest rune start (utf8.RuneStart rejects the 0b10xxxxxx
// continuation bytes).
//
// max <= 0 means unlimited. A truncated result gets the ellipsis appended
// unless max is too small to hold it.
func TruncateBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	budget := max - len(ellipsis)
	suffix := ellipsis
	if budget < 0 {
		// max is smaller than the ellipsis: drop the suffix and cut plainly
		// rather than overflowing max.
		budget = max
		suffix = ""
	}
	cut := budget
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

// OneLine flattens multi-line text into one line by collapsing all whitespace
// runs, then truncates by characters. Used for title lines in IM messages:
// summaries carry newlines, and a raw newline breaks table and heading layout.
// max <= 0 means unlimited.
func OneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	return TruncateRunes(s, max)
}

// TruncateRunes cuts s to at most max characters (not bytes), appending the
// ellipsis on overflow. max <= 0 means unlimited.
//
// It coexists with TruncateBytes because the platforms disagree: WeCom caps by
// bytes, Telegram by characters. The wrong choice does not error, it just cuts
// CJK text to a third of the expected length (1 char = 3 bytes), so both must
// exist and each channel picks its own.
func TruncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + ellipsis
}

// TruncateHTML cuts an HTML fragment by characters without leaving a torn tag.
//
// A naive cut produces fragments like `<a href="htt` which parsers either
// reject whole or swallow as attribute noise. The cut happens by characters
// first, then the tail is inspected for an unclosed `<` and the cut backs up
// before it.
//
// Tags are deliberately not balanced (no synthetic </b>): the Telegram parser
// auto-closes unclosed tags, and correct balancing needs attribute quoting,
// comments and self-closing tags, more complexity than the payoff.
func TruncateHTML(s string, max int) string {
	if max <= 0 || len([]rune(s)) <= max {
		return s
	}
	cut := TruncateRunes(s, max)
	// A trailing `<` fragment (a `<` with no later `>`) backs up before it.
	if lt := strings.LastIndex(cut, "<"); lt >= 0 && !strings.Contains(cut[lt:], ">") {
		cut = cut[:lt]
	}
	// A torn HTML entity (`&amp;` cut to `&amp`) backs up too. A parser that
	// honors entities may reject the whole message for one torn fragment, an
	// unacceptable cost for an over-limit digest that is common anyway.
	if amp := strings.LastIndex(cut, "&"); amp >= 0 && !strings.Contains(cut[amp:], ";") {
		cut = cut[:amp]
	}
	return cut
}

// packItemCount counts how many whole items fit in the budget, for digest
// packing.
//
// Whole items, not render-then-truncate: truncating the assembled body would
// silently drop the trailing items while the delivery rows still get marked
// sent, so the findings disappear with no visible trace. Packing whole items
// leaves the rest in the queue as the next batch, and the returned count is
// exactly what this message delivered.
//
// maxSize <= 0 means unlimited. reserve is the allowance for the head and
// tail. size measures (channels disagree: WeCom/DingTalk by bytes, Telegram by
// characters). render produces item idx's actual text; lengths vary with
// content and cannot be estimated.
//
// Always at least 1 while items exist. A single oversized item must still
// ship (the caller's final truncation covers it), otherwise one huge finding
// would wedge the whole batch forever.
func packItemCount(items []Item, maxSize, reserve int, footer string, size func(string) int, render func(Item, int) string) int {
	if maxSize <= 0 {
		return len(items)
	}
	budget := maxSize - reserve - size(footer)
	if budget < 0 {
		budget = 0
	}
	used := 0
	for i, it := range items {
		used += size(render(it, i))
		if used > budget && i > 0 {
			return i
		}
	}
	return len(items)
}

// byteSize and runeSize are packItemCount's two measuring conventions, named
// so call sites never carry a bare func(string) int closure that hides which
// convention is in play.
func byteSize(s string) int { return len(s) }
func runeSize(s string) int { return utf8.RuneCountInString(s) }

// assetLine renders the asset list as one display line, eliding the overflow
// with the total count. One finding can anchor dozens of assets; listing them
// all drowns the message.
func assetLine(assets []string, limit int) string {
	if len(assets) == 0 {
		return ""
	}
	if limit <= 0 || len(assets) <= limit {
		return strings.Join(assets, ", ")
	}
	return strings.Join(assets[:limit], ", ") + " (" + itoa(len(assets)) + " total)"
}

// itoa formats an integer without pulling strconv into render paths.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
