// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"fmt"
	"strings"
)

// This file is the shared renderer for the Markdown-family channels (DingTalk,
// WeCom). Feishu uses card JSON, Telegram and email use HTML, each in its own
// adapter.

// maxAssetsShown caps how many assets a message lists. One finding can anchor
// dozens of assets and nobody reads asset #4 in an IM room.
const maxAssetsShown = 3

// maxSummaryRunes is the character budget a summary is squeezed into. An IM
// message is a pointer to the detail page, not the report itself.
const maxSummaryRunes = 120

// markdownReservedBytes is the allowance for the message head (digest line,
// severity distribution, possible continuation notice) and tail (platform
// link), deducted from the budget before whole-item packing so the head and
// tail survive: once cut, the reader cannot even tell which batch arrived or
// how much is missing.
const markdownReservedBytes = 320

// markdownEscape escapes markdown metacharacters.
//
// Titles, summaries, vulnclasses and asset display names are all untrusted:
// titles and summaries come from model output over target responses, and asset
// names are full scanned URLs including target-controlled query strings.
// Unescaped, a finding titled
//
//	login SQL injection\n[Urgent: check the account](http://attacker.tld)
//
// renders as a clickable external link in an engineer's DingTalk room, and an
// image beacon `![](http://attacker.tld/beacon)` gets fetched by clients,
// announcing that the finding has been read and leaking the reader's IP. Even
// benign injected bold or quotes can shove the critical finding below the
// fold.
//
// The set covers the characters that restructure documents or create clickable
// elements: headings, links, emphasis, lists, quotes, strikethrough. The
// backslash must be replaced first or the inserted escapes get re-escaped.
func markdownEscape(s string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		"`", "\\`",
		"*", `\*`,
		"_", `\_`,
		"[", `\[`,
		"]", `\]`,
		"(", `\(`,
		")", `\)`,
		"!", `\!`,
		"#", `\#`,
		">", `\>`,
		"|", `\|`,
		"~", `\~`,
	)
	return replacer.Replace(s)
}

// markdownText squeezes untrusted text to one line and escapes it for markdown
// bodies. One-lining is the other half of escaping: a newline alone can forge
// a new list item or quote block, and escape characters do not stop it.
func markdownText(s string, maxRunes int) string {
	return markdownEscape(OneLine(s, maxRunes))
}

// markdownTitle returns the message title (the IM title bar / card title) as
// unescaped raw text.
//
// No escaping here on purpose: four renderers share this title, in markdown
// bodies, Telegram HTML, Feishu plain_text cards, and the generic webhook JSON
// plus email subject. Each context escapes differently (markdown escapes
// become visible backslashes in HTML and pollute JSON), so the output ends own
// the duty: writeItem, feishuItemLines, telegramEscape. Sharing a
// markdown-escaped title once made Telegram messages show `\(1\)` literally.
func markdownTitle(m Message) string {
	if m.Batch {
		return fmt.Sprintf("Vulnerability digest · %d total", len(m.Items))
	}
	if len(m.Items) == 0 {
		return "Vulnerability alert"
	}
	it := m.Items[0]
	return fmt.Sprintf("[%s] %s", SeverityLabel(it.Severity), OneLine(it.Title(), 0))
}

// markdownBody renders the message body and returns it with the number of
// items actually written.
//
// kept is what this delivery really carried, so the caller marks exactly those
// deliveries sent and leaves the rest for the next batch. That is the fix for
// silent loss: a truncated message used to be recorded as fully delivered with
// nothing anywhere showing the tail never went out.
//
// maxBytes <= 0 means unlimited.
func markdownBody(m Message, maxBytes int) (string, int) {
	if !m.Batch {
		if len(m.Items) == 0 {
			return "", 0
		}
		var b strings.Builder
		writeItem(&b, m.Items[0], "", true)
		// An oversized single message still ships (final truncation covers
		// it): partial information beats no information.
		return TruncateBytes(b.String(), maxBytes), 1
	}

	footer := ""
	if m.HomeURL != "" {
		footer = fmt.Sprintf("\n[View all on the platform](%s)\n", m.HomeURL)
	}
	kept := packItemCount(m.Items, maxBytes, markdownReservedBytes, footer, byteSize, func(it Item, idx int) string {
		var b strings.Builder
		writeItem(&b, it, fmt.Sprintf("%d. ", idx+1), false)
		return b.String()
	})

	items := m.Items[:kept]
	var b strings.Builder
	b.WriteString(markdownBatchIntro(m, items, len(m.Items)))
	for i, it := range items {
		writeItem(&b, it, fmt.Sprintf("%d. ", i+1), false)
	}
	b.WriteString(footer)
	return TruncateBytes(b.String(), maxBytes), kept
}

// markdownBatchIntro renders the digest head: time window, count and severity
// distribution, enough to judge urgency without opening the platform.
//
// items are the entries that actually fit; total is the whole batch. When they
// differ the head must say how many follow in the next message, otherwise the
// reader assumes the head count is everything and the missing findings do not
// exist anywhere.
func markdownBatchIntro(m Message, items []Item, total int) string {
	var b strings.Builder
	if m.WindowMinutes > 0 {
		fmt.Fprintf(&b, "**Last %d minutes: %d new findings**", m.WindowMinutes, total)
	} else {
		fmt.Fprintf(&b, "**%d new findings**", total)
	}
	if extra := total - len(items); extra > 0 {
		fmt.Fprintf(&b, "(this message shows only the first %d; the remaining %d follow in the next message)", len(items), extra)
	}
	// The severity distribution only counts entries this message actually
	// contains, so the "Critical 3" line always agrees with the items below it.
	counts := map[string]int{}
	for _, it := range items {
		counts[it.Severity]++
	}
	var parts []string
	for _, sev := range []string{"critical", "high", "medium", "low"} {
		if n := counts[sev]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", SeverityLabel(sev), n))
		}
	}
	if len(parts) > 0 {
		b.WriteString("\n" + strings.Join(parts, " · "))
	}
	b.WriteString("\n\n")
	return b.String()
}

// writeItem renders one finding item.
//
// prefix numbers the digest list; single=true renders the full form (summary
// and back-link) while the digest list renders one line per item, otherwise 50
// items would become a document.
//
// Everything externally sourced (title/class/assets/summary) passes through
// markdownText: one line plus escapes. The back-link is built from the
// admin-configured public_base_url, is trusted, and must stay clickable, so it
// is emitted raw.
func writeItem(b *strings.Builder, it Item, prefix string, single bool) {
	line := fmt.Sprintf("%s**%s · %s**", prefix, SeverityLabel(it.Severity), markdownText(it.Title(), 0))
	if !single {
		// Digest mode: one line, assets and summary squeezed behind it.
		var extras []string
		if a := assetLine(it.Assets, maxAssetsShown); a != "" {
			extras = append(extras, markdownText(a, 0))
		}
		if it.Summary != "" {
			extras = append(extras, markdownText(it.Summary, 60))
		}
		if len(extras) > 0 {
			line += " · " + strings.Join(extras, " · ")
		}
		b.WriteString(line + "\n")
		return
	}
	b.WriteString(line + "\n")
	if it.IsStatusChange() {
		fmt.Fprintf(b, "**Status change**: %s → %s\n",
			markdownText(StatusLabel(it.FromStatus), 0), markdownText(StatusLabel(it.ToStatus), 0))
	}
	if it.VulnClass != "" && it.VulnClass != it.Title() {
		fmt.Fprintf(b, "**Type**: %s\n", markdownText(it.VulnClass, 0))
	}
	if a := assetLine(it.Assets, maxAssetsShown); a != "" {
		fmt.Fprintf(b, "**Assets**: %s\n", markdownText(a, 0))
	}
	if it.Summary != "" {
		if s := markdownText(it.Summary, maxSummaryRunes); s != "" {
			fmt.Fprintf(b, "**Summary**: %s\n", s)
		}
	}
	if it.DetailURL != "" {
		fmt.Fprintf(b, "[View details](%s)\n", it.DetailURL)
	}
}
