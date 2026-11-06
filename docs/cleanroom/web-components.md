# web components: behavior spec

Status: spec written 2026-11-02 from call sites and rendered behavior of
`web/src/components/`. Exports, props and DOM contract are fixed. Files are
client components unless noted and carry `SPDX-License-Identifier: AGPL-3.0-or-later`.
Shared rules: caller props spread through and `cn` lets caller classes win;
icon-only controls have `aria-label`; effects abort/disconnect/clear timers on
cleanup; derived maps/callbacks are stabilized exactly where stated. Visible
text is English unless a translation namespace is named.

## `simple-icon.tsx`

`SimpleIcon({ icon, className, ...props })` renders `<svg viewBox="0 0 24 24"
aria-label={icon.title} aria-hidden="false" focusable="false"
class="size-5 fill-foreground …">` with `<title>` and `<path d={icon.path}>`;
props spread last. `simple-icon.test.tsx` finds the svg by label, then asserts
viewBox and path.

## `copy-button.tsx`

`CopyButton({ text, successMessage = "Copied", label = "Copy", size = "sm",
variant = "outline", className })`: outline button (copy icon → check) disabled
without text. `copyText(text)` success toasts the message and resets after
1500 ms; failure toasts `"Copy failed; select the text manually to copy"`.
The restartable timer is cleared on unmount; label follows the icon.

## `date-range-picker.tsx`

`DateRangePicker({ value?, onChange? })`: popover trigger `Button`
(`variant="outline" id="date"`) labelled `Select date`, formatted `from`, or
`from - to` (`d MMM yyyy`). Content aligns `end`, wraps a two-month range
`Calendar` with `defaultMonth={from}`. Uncontrolled internal range when `value`
is absent; selection always calls `onChange` and assigning the same range
clears it (`undefined`).

## `http-code-block.tsx`

`HttpCodeBlock({ raw })` renders a bordered relative block; value is
`raw || "(empty)"`, CRLF normalized. First line: response `HTTP/<ver> <3-digit>`
(status colored 5xx red/4xx amber/3xx blue/2xx emerald); request
`METHOD SP TARGET SP HTTP/<ver>` (method bold primary, target chart-2). Pre-body
lines are headers (name primary, colon muted, value chart-2; no colon →
plain). JSON tokens (`"…"`, booleans, null, numbers) and `<tags>`/comments are
highlighted; body format derives from first non-space char (`{`/`[` JSON, `<`
markup, else plain); body follows the first blank line. Toolbar: wrap toggle
with `aria-pressed` and Enable/Disable tooltip, and a copy button with 1500 ms
copied state (failure toast `"Copy failed; use Ctrl/Cmd+A then copy"`).

Surface is `role="textbox" aria-label="HTTP message code" aria-multiline
aria-readonly tabIndex={0}`; Ctrl/Cmd+A selects it. Rows are grid lines with a
sticky `data-line` gutter and `<code>`; wrap toggles `break-words
whitespace-pre-wrap` vs `whitespace-pre`; viewport scrolls both axes.

## `markdown.tsx`

`Markdown({ text })` renders `react-markdown` (`remarkGfm`) inside
`min-w-0 space-y-1.5 text-sm [&>*:first-child]:mt-0`, stripping `node`. Styles
headings (divs), paragraphs, disc/decimal lists, bold,
new-tab primary links with `rel="noreferrer"`, rules, muted bordered
blockquotes, scrollable muted `pre`, fenced code keeping its language class in
mono, breakable tinted inline code, and horizontally scrollable bordered tables
with header cells.

## `mention-textarea.tsx`

`MentionTextarea({ value, onValueChange, inputGroup?, ...textareaProps })`
(wrapper `min-w-0 flex-1 self-stretch`; `InputGroupTextarea` when `inputGroup`,
else `Textarea`; default `aria-label="Message, type @ to reference records"`).
Tracks caret on select/change. `activeMention` opens a top popover unless
dismissed/disabled. First stage lists categories from `mentionSearch`; choosing
one inserts `@<label> ` and keeps it open. A typed category+query debounces
180 ms, then `api.chatMentions(kind, query, signal)`.

Results are a listbox of option buttons with `aria-selected`; textarea has
`aria-autocomplete="list" aria-controls aria-expanded aria-activedescendant`.
Choosing inserts `mentionToken(item) + " "` and closes. Loading/error/empty
states are status/alert text. Scrolling within 64 px of the bottom paginates
with request-key guards, id dedupe, retry on page errors and progress text.
Escape dismisses; ArrowUp/Down wrap and fetch more at the tail; Enter/Tab accept
unless Shift/Ctrl/Meta (Tab with nothing loaded dismisses); IME composition is
ignored; option mousedown prevents focus steal; selection is restored next
frame. `selectedMentions` tokens render as removable secondary badges
(`aria-label="Remove reference <label>"`), with the helper "Latest details read
on send · Up to 10 records".

## `side-question-workspace.tsx`

`SideQuestionButton({ side })`: outline small "Side question" with question
icon and `/btw side question` title; null unless enabled.
`SideQuestionWorkspace({ side, label, children, composerLayout = "stacked" })`:
desktop resizable group (main min 35 %; when open/enabled a handle and 38 % side
panel, min 280 px/max 65 %); mobile 85svh drawer with screen-reader-only
heading. The panel is a labelled full-height section.

Header: "Side question /btw", truncated label, clear history (disabled when
empty/busy) and close buttons. A strip shows snapshot model + local capture
time or "Ask anytime after the main agent's first run". The body scrolls and
records pinning within 80 px; new tail text autoscrolls only pinned readers.
Offers earlier-page button, skeleton/empty states, then each exchange:
question bubble, status badge (Answering/Completed/Failed/Stopped/Interrupted),
model, context time, context explanation when token estimates exist, markdown
answer, phase status while running, destructive error alert.

Composer has a one-row textarea (`aria-label="Side question"`, 4000 max,
disabled while busy); Enter sends unless Shift/IME. Addon is `block-end` in
stacked layout with helper text, else `inline-end`; running shows stop
(`aria-label="Stop the side answer"`), else send disabled when busy/blank/no
snapshot. A destructive alert shows `side.error` or snapshot reason. Clear
opens a confirmation dialog; confirm calls `side.clear()`.

## `status-badge.tsx`

`StatusBadge({ domain, value, dot?, className })` resolves `statusMeta`, uses
`t.has("status.<domain>.<value>") ? t(key) : value`, and renders a nowrap tone
pill; `dot` adds a tone dot. `ToneDot({ tone })` renders the 2 px dot.
## `table-pagination.tsx`

`TablePagination({ page, pageSize, total, onPageChange, onPageSizeChange,
pageSizeOptions = [10,20,50] })`. Clamps page into range and reports mismatch
through a ref-held callback in an effect. Footer has page-size select, `per
page`, and `from/to / total total` (or `0 total`). With multiple pages: labelled
previous/next ghost buttons and page buttons (current is outline,
`aria-current="page"`). Window is all pages ≤7, else first/last plus current
±1 with ellipses.

## `task-llm-profile-chain.tsx`

`TaskLLMProfileChain({ profiles, value, onValueChange, activeProfileId?,
onActiveProfileChange?, disabled?, inputId?, portalContainer? })`. Memoized id
map/list; labels `"<name> <model>"` else `Profile #<id>`; current is
`activeProfileId` when present in the chain, else first.

Multiple combobox of chips (name or `#id`), chips input (placeholder by
availability, disabled when disabled/empty), portal content with empty state
and options (name/model, active marker, disabled when missing). Changes forward
the value and reset the active profile when it disappears. Empty chain shows the
inheritance note; otherwise a numbered list with role badges (`Current`,
`Skipped` with title, `Fallback <n>`) and up/down/remove buttons (up disabled
first, down last). Removing the active advances to the new head. With a change
handler, a "Current profile" select offers chain entries only.

## `task-template-controls.tsx`

`TaskTemplateControls({ description, goal, categoryID?, interceptRules?,
selectedTemplateID, onSelectedTemplateIDChange, onApply, portalContainer? })`.
Loads templates on mount. Header actions open the manager (seeded by the current
form when description and goal are both non-blank). A clearable searchable
combobox selects a template; applying conflicting content asks "Overwrite and
use"; cancel restores prior picker text.

The manager is a full-height sheet: template list (create, empty state, rows),
form (name max 120, description, goal, category select, intercept rule editor)
and footer delete/close/save. Save trims text/rules, requires all three texts,
creates or updates, and reports through callbacks. Delete confirms, then selects
the next template or starts a new draft. First open seeds a new draft, else
selects the first template; busy states disable and spin.

## `todo-popover.tsx`
`TodoPopover({ seq, fetchDetail })`: disabled trigger when seq is null.
While open it fetches detail, slices from the first `{`, parses `todos` only
when an array, and renders glyph-marked rows (struck when completed). Parse
failure shows "Failed to parse todos". Refetches every open; loader memoized.

## `transcript.tsx`

`Transcript({ activity, live?, taskId?, chat?, fetchDetail?, focusedSeq? })`
renders a grouped replay and a live three-dot "Live streaming…" footer. Groups:
round separators, user/intent bubbles, answers, tool pairs, intercepts, message
coalescing; `usage` skipped; tool results bind by `tool_use_id` (orphans still
render); lane chips only with multiple workers; default detail
`api.activityDetail(seq, taskId)`.

`useInView` latches near-viewport (400 px) via IntersectionObserver rooted at
`[data-slot="scroll-area-viewport"]`, eager without it; bubbles/answers defer
detail until seen. User bodies parse `{text,attachments}` defensively and show
attachment name/size/path chips plus pre-wrap text; errors render plain, others
markdown. Tool/message rows are collapsed toggles with chevron, icon, chip,
title and truncated summary; expanding lazy-loads all segment details keyed by
their seqs (late results refetch) into a scrollable pre. Tool rows show status
(Running…/✓/✕ Failed); Bash JSON `command` is extracted/unescaped with a
truncated fallback. `focusedSeq` opens/marks the block and centers it with a
temporary ResizeObserver, cancelled by interaction or after 2 s. Intercepts
parse pending id/tool from the summary, load detail and live status, offer
Allow/Deny, read-only inherited badge or decided chip, and expand to
`ApprovalDetail` with retry. Transcript pads half the viewport height when
focused and observes resizes. `ActivityTime` emits ISO time, local title and
`MM-DD HH:mm` (zh-CN), suppressing hydration warnings.

## `calendar/event-calendar-views.tsx`

`EventCalendarViewProps = CalendarOptions &
Required<Pick<CalendarOptions, "popoverCloseContent">>`; `EventCalendarViews`
forwards `height` and spreads options into FullCalendar. It supplies class
options for events (short height 50, primary colors, focus/drag outlines),
backgrounds, list/block/row/column events including hover and touch resizers,
more-links, day headers/cells with today text parts, popovers, lanes, slots,
list days, single-month headers, tables, week numbers, highlight,
non-business hours and now indicator. Shared day-row options merge into
`dayGrid`, `multiMonth`, `timeGrid` and `list`; caller `views` entries override.
`skeleton.css` is imported for side effects.