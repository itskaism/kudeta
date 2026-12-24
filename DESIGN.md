# KUDETA design direction

## Decision and reference

The console follows the **calm console** direction informed by the [shadcn/ui reference](https://ui.shadcn.com/) from [Style](https://style.ai.id/ui-components). The reference informs component restraint, not a copied dashboard, financial demo content, or new library dependency. [Antislop](https://antislop.ai.id/) (`v4.1.6`, bundled under [`.agents/skills/antislop/`](.agents/skills/antislop/SKILL.md) and linked in [`AGENTS.md`](AGENTS.md)) is the quality gate; this file supplies Kudeta's project-specific direction.

Design Read: an operator needs to identify a task, understand its current state, inspect evidence, and respond without losing context. **ENERGY 1 / RHYTHM 2 / MOTION 1.** Quiet surfaces; a strong working section followed by smaller supporting sections; motion only for direct interaction and genuine loading.

## Composition

- Dashboard: recent tasks are the first working section. A compact summary is context, not five competing hero cards. On narrow screens, put the task list before the summary so the operator reaches real work first. Usage analysis and event history remain supporting information below.
- Tasks: a clear title, creation action, persistent filter labels, then the operational table. Preserve sorting, categories, selection, archives, pagination, and all existing actions. Below 1024px, keep the action column inside the named horizontal scroll region instead of pinning it over task identifiers and names; show a short scrolling hint.
- Chat: the conversation is the main surface; the conversation list is navigation. Keep the list beside the conversation on desktop and in a keyboard-accessible drawer below 1024px. Selecting a conversation closes the drawer; Escape returns focus to its trigger. Keep the labeled composer anchored with a full-width message field on narrow screens. On short screens, allow the conversation panel to scroll rather than clip the composer or model picker. The empty state names the selected agent without an illustrated robot hero.
- Preserve navigation destinations, authorization, and saved layout/theme/font preferences. Do not change backend behavior, model routing, task state, or agent permissions for a visual redesign.
- Navigation search has a visible input label. Keep its palette inside the viewport, including short screens, with a scrollable result list.
- The repeated motif is a flat record surface: aligned identifiers, fine row dividers, readable state labels, and a strong ink-colored action. Task IDs, timestamps, tool receipts, and operator questions supply the identity, not background grids or invented branding.

## Color and surfaces

Default palette: neutral canvas, white/graphite panels, high-contrast ink. Light and dark modes are equal supported modes; preserve the user's choice. Existing optional appearance presets remain user overrides, not additional defaults.

- Light: slightly off-white canvas, white card surface, near-black primary text, opaque muted text.
- Dark: near-black canvas, graphite card surface, off-white primary text, opaque muted text.
- The deliberate accent is solid ink on the primary action or selected control. Status colors are semantic exceptions, always paired with text. Amber means attention, red failure/severity, green completion, blue active/informational state. Never imply completion from a running tool or zero pending requests.
- Normal text must reach 4.5:1, large text 3:1; focus indicators must remain visible against their surroundings. Do not reduce text contrast with opacity to indicate missing data.
- Panels sit flat, separated by a subtle border. Shadows belong to overlays, not every card. No glass, gradients, glows, decorative grids, or marketing pills.
- Radius hierarchy: approximately 4px for compact labels, 6px controls, 8px panels, 12px overlays. Avoid making all controls capsules.

## Typography and spacing

Keep the installed Geist family: its compact letterforms support long task descriptions and dense console controls. Geist Mono is for identifiers, commands, and exact technical values, never a display headline. Respect explicit user font overrides.

- Page title: 24px, semibold, tight tracking. Section title: 14px, semibold. Body/control text: 14px. Supporting dashboard text: at least 12px.
- Sentence/title case, not wide-tracked uppercase table labels.
- Use tabular numerals for comparable values and times. Keep long identifiers selectable; wrap descriptions or provide local scrolling for genuinely two-dimensional data.
- Use the existing 4px spacing scale. Separate major sections by 24px, related controls by 8px, panel content by 16px. Whitespace separates decisions, not decorative empty cards.
- Existing Lucide icons remain functional cues for navigation, filtering, attachment, and status. Do not add generic sparkle/robot/lightning illustrations. Arrows are only useful when navigation direction needs explanation.

## Interaction and resilience

- Use native links, buttons, labels, and existing accessible primitives. Give filters visible labels and controls accessible names. Selected toggles expose their state.
- Keyboard users must reach navigation, primary actions, filters, tables, and the composer with visible focus; Escape closes overlays and returns focus.
- Disabled, loading, empty, stale/error, and populated states must be distinguishable. Do not display zero as a substitute for an unloaded counter. Preserve already-loaded data on polling failure and disclose stale/unavailable sections.
- Retain dense desktop controls. Narrow/touch layouts need at least 44px primary tap targets and intentional wrapping/stacking. Tab lists grow to contain touch-sized triggers rather than letting them escape a fixed-height track. Tables may scroll inside a named region; the document must not overflow horizontally.
- Respect reduced motion. Do not pulse a static status forever. No gratuitous entrance animation or layout shifting when data arrives.
- English UI copy: direct action names and observed state. No fabricated activity, metrics, security claims, or sample customers.

## Delivery checks

Verify the built application, not screenshots of a separate mockup. Cover dashboard, task list, and chat at 320, 375, 768, 1024, and 1440 CSS pixels; both themes; keyboard navigation; meaningful loading/error/empty states; filter and navigation interactions. Measure actual rendered contrast and overflow. Record the scoped Antislop Delivery Gate with evidence and explicit non-applicable items.

Other existing screens inherit shared tokens and primitives. Do not claim a full application accessibility audit from these three screen checks. Existing appearance presets need separate certification before making the same contrast claim for them.
