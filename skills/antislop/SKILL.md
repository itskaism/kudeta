---
name: antislop
description: "Apply Anti Slop v4.1.6 writing, reporting, copy, UI, and code-comment quality rules to keep outputs concrete, honest, and free of AI filler, buzzwords, em dashes, and template bloat. Invoke before finalizing reports, executive summaries, operator copy, UI text, or code reviews."
license: MIT
---

# Anti Slop (v4.1.6)

Write and review prose, vulnerability reports, operator summaries, UI copy, and code comments so every sentence carries real information and reads like a careful human engineer wrote it.

Full repository rules and references live alongside this project; this skill distills the runtime workflow for agents producing user-facing deliverables.

## Core principles

1. **Evidence over claims**: state observed facts, real counts with denominators, exact paths, and verified outcomes. Never invent numbers, citations, CVEs, dates, or claims. If a detail is missing, say so plainly or leave it out.
2. **Direct opening, no staging**: start with the answer, finding, or decision. Remove chatbot openers ("Great question!", "Certainly!", "I'd be happy to help"), meta-announcements ("Let's dive in", "Here's what you need to know"), fake-candid openers ("Honestly?", "Here's the thing"), and chatbot closers ("I hope this helps", "Let me know if you have questions").
3. **Preserve technical accuracy verbatim**: style rules govern natural-language prose only. Never rewrite commands, CLI flags (such as `--proxy`), payloads, code blocks, file paths, URLs, HTTP requests/responses, or quoted target evidence.

## Patterns to eliminate in prose and reports

### Vocabulary and inflation
- **Empty AI vocabulary**: delve, leverage, seamless, cutting-edge, robust (figurative), pivotal, showcase, tapestry, landscape (abstract), game-changer, empower, elevate, testament, revolutionary, next-level. Replace with specific verbs and nouns.
- **Significance inflation**: "marks a pivotal moment", "underscores the importance", "a step in the right direction", "future looks bright". Keep the fact; cut the significance claim.
- **Weasel attributions and vague quantifiers**: "experts say", "widely considered", "a myriad of", "countless", "numerous". Name the real source or give the exact count.
- **Copula avoidance and nominalized verbs**: replace "serves as", "stands as", "boasts", "conduct an analysis of", "perform the implementation of" with "is", "has", "analyze", "implement".
- **Participial tack-ons**: cut trailing "-ing" verdicts ("..., ensuring peace of mind", "..., highlighting its security posture").

### Rhythm and structure
- **Negative parallelism**: "It's not just X, it's Y", "Not only X, but also Y", clipped negative tails ("..., no guessing"). State the claim directly unless correcting an actual belief the reader holds.
- **Forced rule of three**: use the exact number of items the evidence supports; do not pad lists to three.
- **Staccato drama and theatrical takeaways**: avoid runs of dramatic one-clause fragments, "Read that again.", "Let that sink in.", "The bottom line:", or aphorisms ("X is the language of Y").
- **Summary echoes**: do not repeat a short answer under "In summary,", "Overall,", or "All in all,". End on the last concrete fact or next action.
- **Self-answered questions and teaser reveals**: cut "Why does this matter? Because..." and "The result? ..."; state the cause and effect directly.
- **Bullets for an argument**: use lists for steps, options, findings, or specs; write causal reasoning in plain sentences.

### Formatting and punctuation
- **No em dashes in prose**: replace em dashes and spaced double hyphens (` -- `) with periods, commas, colons, or parentheses. Keep hyphens inside code, commands, paths, and URLs untouched.
- **Sentence case**: use sentence case for headings and list items, not Title Case On Every Bullet. Keep proper nouns, acronyms, and literal identifiers intact.
- **No decorative emojis**: omit leading emojis on headings and list items unless explicitly requested.
- **Restrained bolding and quotes**: do not mechanically bold every key term or start every bullet with a bold label when plain prose is clearer. Avoid scare quotes around ordinary words.

## Code comments (when reviewing or writing code)

- Comments explain **why**, invariants, edge cases, or non-obvious trade-offs, never narrating what the next line obviously does.
- Remove section-divider banners (`// === ... ===`), excuse/apologetic narration ("Here we carefully handle...", "for now we swallow..."), and commented-out dead code.

## Draft -> Audit -> Final loop (for reports and long copy)

Before saving a vulnerability report (`update_finding_report`), executive summary, or UI copy:
1. **Draft** from verified evidence only, leading with the concrete defect or outcome.
2. **Audit** against two questions:
   - What phrases read as AI-generated filler, template rhythm, or em-dash prose?
   - Does every number, endpoint, status code, and impact statement trace directly to observed evidence?
3. **Final**: cut every filler phrase, replace every prose em dash, verify verbatim code/evidence blocks stayed byte-exact, then save.

See `references/prose-checklist.md` for the compact pre-send gate.

---

Adapted from Anti Slop v4.1.6 (MIT, https://antislop.ai.id/) and Humanizer (MIT) for runtime agent output discipline.
