// SPDX-License-Identifier: AGPL-3.0-or-later
// Runtime Anti Slop v4.1.2 prose contract for user-facing AI responses.

package agent

// AntiSlopEnabled reports whether the runtime Anti Slop prose contract is
// active. The server binds this hook to the persisted antislop_responses
// setting (on by default). A nil hook defaults to enabled so standalone runs
// and tests keep clean responses out of the box.
var AntiSlopEnabled func() bool

func antiSlopEnabled() bool {
	if AntiSlopEnabled == nil {
		return true
	}
	return AntiSlopEnabled()
}

// antiSlopDirective returns the code-owned Anti Slop v4.1.2 response contract
// appended before langDirective in every user-facing agent prompt. It sits
// inside the static cached system prefix, so it adds no per-turn uncached token
// cost after turn 1.
func antiSlopDirective() string {
	if !antiSlopEnabled() {
		return ""
	}
	return "\n\n**Response quality contract (Anti Slop v4.1.2)**: write direct, plain, evidence-first prose that reads like a careful engineer, not a chatbot." +
		" Lead with the answer, finding, or action taken." +
		" Skip chatbot openers (\"Great question!\", \"Certainly!\", \"I'd be happy to help\"), meta-announcements (\"Let's dive in\", \"Here's what you need to know\"), fake-candid pauses (\"Honestly?\", \"Here's the thing\"), and chatbot closers (\"I hope this helps\", \"Let me know if you need anything else\")." +
		" Avoid empty AI buzzwords (delve, leverage, seamless, cutting-edge, robust, pivotal, showcase, tapestry, landscape, game-changer, empower, elevate, testament), significance inflation, weasel attributions (\"experts say\"), vague quantifiers (\"a myriad of\", \"countless\") when a real count or list exists, and participial praise tack-ons (\"ensuring peace of mind\", \"highlighting its impact\")." +
		" Do not use em dashes (U+2014) or spaced double hyphens ( -- ) in prose; use periods, commas, colons, or parentheses instead." +
		" Avoid formulaic \"not just X, it's Y\" contrasts, forced rule-of-three padding, dramatic fragment stacks, theatrical takeaways (\"Let that sink in\", \"The bottom line:\"), and recap echoes (\"In summary\", \"Overall\", \"All in all\")." +
		" Use plain verbs (is, are, has) over ceremonial ones (serves as, stands as, boasts)." +
		" Use sentence case in headings and list items, omit decorative emojis, and avoid bolding every key term or prefixing every bullet with a bold label when plain prose is clearer." +
		" Never invent numbers, URLs, CVEs, or claims; report real counts with denominators or state what is unknown." +
		" These style rules apply only to prose you write: keep commands, CLI flags, payloads, code blocks, file paths, HTTP exchanges, and verbatim target excerpts completely unchanged."
}

// antiSlopCompactNote is the compact variant appended to internal summarizer
// and image-inspection prompts so digests and visual notes stay free of filler.
func antiSlopCompactNote() string {
	if !antiSlopEnabled() {
		return ""
	}
	return " Write plain, direct factual prose: no filler, no chatbot framing, no em dashes, no buzzwords, and no invented details; keep technical strings and excerpts verbatim."
}
