# Actual embedded UI review — canary http://127.0.0.1:60777

- Target version string: `wsl-runtime-72ac38bb2833` (footer + `/ui-acceptance-private.json` version).
- Task: `/function/tasks/detail?id=1`, task `release-scope-smoke`, status `paused` before and after review.
- Review start 2026-11-03T14:48:03Z, evidence captured to 2026-11-04T00:20Z (UTC).
- Reviewer: `ActualRuntimeUIReview`, read-only (no source edits, no deletion, task not resumed).
- Browser: single independent tab `uirv-60777`, closed at end.
- Baseline confirmed by API: task `paused`; agent `ProbeData` (id 2, depth 1) state `queued`, one queued operator message (id 1, `owned-mailbox-3d39fecf28a2e04cc95b89e3`).
- Created one harmless named agent `UIProbe` (id 151) through the UI form, brief `paused UI probe, no network`; 2 messages queued to it via the task API (UI has no composer for queued agents). No agent/task resumed; roster ended at 3 agents (Coordinator, ProbeData, UIProbe), 2 workers.
- No production/VPS access. No settings or credential pages screenshotted.

antislop active: during (global preference).

## Findings

Severity: **B = blocks acceptance**, **S = should fix**, **N = note**.

### B1. `Reply` is offered on a queued agent but produces no visible effect; no composer exists
- Steps: Sessions → `UIProbe` → mailbox open → click `Reply to message 2` (mouse and keyboard Enter).
- Observed: `replyBanner=[]` before and after, `composer=false`, focus stays on `Reply to message 2`; no reply target banner because the banner is rendered only inside the `canCompose` branch. Same on `ProbeData`.
- DOM evidence: `{"pre":{"banner":false,"active":"Reply to message 2"},"post":{"banner":false,"active":"Reply to message 2","composer":false}}`.
- Cause: `agent-runtime-panel.tsx:91` (`canCompose` excludes `queued`), reply handler `:184-188`, button `:374-381`, banner gated by `canCompose` at `:403-410`, queued footer text `:486-487`.
- Why it blocks: the core acceptance surface (mailbox reply) has an enabled control with no observable result on this canary state.

### B2. 320 px: task header overflows and clips the Resume button by 12 px
- Measured at 320 light and 320 dark: Resume rect `[248,10,85,28]`; visible width 72 px; `right - innerWidth = +12`; `header.scrollWidth=332`, `clientWidth=320`; `documentElement.scrollWidth=320`, so no horizontal scroll can reveal it.
- Control: 375 light and dark: Resume `right - innerWidth = -16` (16 px margin), `header.scrollWidth=375`.
- Screenshots: `12-mobile320-dark-header-clipped-resume.png` (right edge still button background `rgb(23,23,23)` at x=399), `11a-mobile375-dark-header-resume-fits.png` (right edge page white at x=468); same pair light: `15a...` / `14a...`.
- Source: `page.tsx:359` (`flex items-center gap-2`), uncontrolled fixed-size Resume button `page.tsx:411`, clipped by `layout.tsx:73` (`overflow-x-hidden`).

### S3. Tap targets below 24 x 24 on mobile
- Session-list toggle: **16 px high** (283 px wide at 375, 228 px at 320) (`sessions-tab.tsx:1261-1271`).
- `New` header button: 53 x 19; `Spawn` button: 65 x 19 (`sessions-tab.tsx:1356-1365`, `:1376-1385`).
- Other controls pass (roster item 297 x 47, mailbox toggle 286 x 33, Reply 44 x 24, dialog buttons 32 high).

### S4. Light-theme focus indicator contrast is 1.54:1 (dark passes)
- Focused composer group ring pixels `[208,208,208]` on `[255,255,255]` = **1.54:1**; crop pair `18-composer-blur.png` / `18a-composer-focus.png`, 5,669 changed pixels.
- Session toggle focus vs blur: 1,817 changed pixels, ring `[208..220]` = 1.54:1; `17b-toggle-blur.png` / `16b-toggle-focus.png`.
- Solid token `--ring: oklch(0.708 0 0)` = `#b5b5b5` = 2.05:1 on white; ring is applied at 50% alpha (`input.tsx:12`, `textarea.tsx:14`, `input-group.tsx:19`, `globals.css:75`). Dark `--ring` `oklch(0.556 0 0)` = 5.19:1 on `#171717` (`globals.css:113`) — pass.
- Keyboard order itself works (see coverage); this is strictly visibility.

### S5. Dialog close loses focus to `<body>`; no focus restoration
- Spawn dialog, Escape at 320 and 1365: `dialog=false`, `active=BODY`. Delete alert dialog, Escape and `Back`: `active=BODY`. `aria-expanded` control is not focused after close.
- Cause: controlled `Dialog open={open} onOpenChange` without an internal trigger (`agent-spawn-dialog.tsx:212-213`); delete dialog uses controlled `AlertDialog` (`sessions-tab.tsx:1811-1812`).

### S6. Form validation does not focus or bind the invalid field; server errors are generic
- Empty submit: error `Name is required.`, both fields `aria-invalid=true`, focus stays on the submit `BUTTON` (not the name field). Name filled / brief empty: `Brief is required…`, focus stays `BUTTON`.
- Server name-conflict (`UIProbe` duplicate): error text on the footer `role=alert`, but `name` keeps `aria-invalid=false`; no field association (`aria-describedby` absent).
- Source: `agent-spawn-dialog.tsx:159-181`, generic error placement `:456`.

### S7. Active session is not exposed to assistive tech
- Active roster item has only background styling; no `aria-current`, `aria-pressed`, or `aria-selected` on any of the 4 session buttons (`session-parts.tsx:55-74`). Aria snapshot shows plain buttons; only the avatar/state text distinguishes them.

### S8. Alert dialogs are edge-to-edge at 320 px
- Delete dialog rect at 320: `left=0, right=320, width=320`; at 375: `[28,348]`, width 320. Screenshot pair `23-mobile320-light-delete-dialog.png` (edge pixel is the dialog surface, `255,255,255`) vs `23a-mobile375-light-delete-dialog.png` (edge pixel is the dimmed page, `229,229,229`).
- Cause: override `max-w-[min(32rem,calc(100vw-2rem))]` (`sessions-tab.tsx:1821`, `:1895`) loses to `data-[size=default]:max-w-xs` (`alert-dialog.tsx:63`); no side margin at 320.

### N9. Desktop session-list toggle is focusable but visually inert
- At 1365 the toggle keeps `aria-expanded` and keyboard focus but `pointer-events:none`; Enter flips expanded `true→false`, grid class changes, rendered grid height stays 692 px, list remains visible (`sessions-tab.tsx:1266-1271`).
- ARIA state says collapsed while the desktop list is still displayed.

### N10. One-off: body retained `style="pointer-events:none"` after closing the delete dialog
- Observed once after Escape with the dialog open across a viewport change: body stayed non-interactive (`bodyPE=none`) until reload; 8 subsequent open/Escape cycles all returned `auto`, and a later reproduction attempt also returned `auto`. Recorded as non-reproducible (1 observation, no exact repro).

### N11. Theme control is absent on the task detail route
- Theme can only be cycled from `/function/tasks/`; on `/function/tasks/detail?id=1` no control matching `theme` exists. Theme persists across navigation, so review was still able to cover both themes.

## Positive, exercised behaviour

- Roster exposes name, state, generation, depth, parent and pending count; accessible names are complete, e.g. `#4 ProbeData Queued g0 d1 under Coordinator 1 pending` (aria snapshot + `tab.observe`).
- Per-agent mailbox navigation works: selecting `ProbeData` vs `UIProbe` swaps header (`Mailbox | 1 pending | Queued` vs `2 pending`), `aria-controls="agent-mailbox-<id>"`, region `role=log aria-live=polite aria-label="Messages for <agent>"`, and the correct message bodies. No cross-agent leakage.
- Spawn form: every field label has a matching `for`/control (`Name`, `Brief`, `Parent`, `Context`, `Context nodes`, `Max turns`; `Tool subset` is a group heading); dialog has title/description; focus trap held for 45 Tab presses with 0 escapes; Escape closes; empty name, empty brief and duplicate-name branches all show errors; name/brief `aria-invalid` set client-side.
- Created `UIProbe` end-to-end: form fill → submit → toast `Agent "UIProbe" created` → roster row appended → auto-selected; no task/model activation.
- Mailbox empty state, `Loading mailbox…`, refresh error (`Failed to fetch` + `Retry`) and registry error (`Agent registry: Failed to fetch` + `Retry`, Spawn disabled) all render; both recovered automatically when interception stopped. Error screenshot `19-desktop1365-dark-mailbox-error.png`, registry `21-desktop1365-dark-roster-error.png`.
- Task tabs are a horizontally scrollable strip (`scrollWidth=1004`, `clientWidth=288` at 320) with no page scroll; focusing `Report` scrolled it into view (`scrollLeft=716`, `inView=true`).
- No document-level horizontal scroll at 1365 (1365/1365) or 375 (375/375), light and dark. Text contrast passed: muted `#737373` on `#ffffff` = 4.74:1; muted `#a1a1a1` on `#171717` = 6.94:1; blue pending `#1447e6` on white = 6.83:1; blue `#8ec5ff` on `#171717` = 9.89:1.
- No page errors or console warnings after a clean reload; only a benign `HEAD …net::ERR_ABORTED` entry. HTML horizontal document width never exceeded the viewport.

## Coverage

Viewport/theme matrix (all screenshotted, 6 of 6):
| viewport | light | dark | doc h-scroll |
|---|---|---|---|
| 1365 x 900 | `01-…light-main.png` | `06-…dark-main.png` | none (1365) |
| 375 x 812 | `14-…light-main.png` | `08-…dark-collapsed.png`, `09-…list-open.png`, `10-…uiprobe-mailbox.png` | none (375); Resume margin 16 px |
| 320 x 720 | `15-…light-main.png`, `22-…light-spawn-dialog.png` | `11-…dark-uiprobe.png`, `13-…dark-spawn-dialog.png` | none, but header clipped 12 px |

Sessions/agents: 4 of 4 session entries reviewed (Main, Coordinator, ProbeData, UIProbe); 2 of 2 non-main mailboxes opened; 2 of 2 mailbox messages for `UIProbe` and 1 of 1 for `ProbeData` rendered.

Controls exercised: roster select (mouse + keyboard), session-list collapse/expand (mouse + keyboard), mailbox collapse/expand (mouse + keyboard), `Reply` (mouse + keyboard), main composer focus + disabled send, spawn open/fill/validate/submit/duplicate/Escape, delete-dialog open/mode switch/reason/Escape/Back, theme cycle, tab-strip keyboard scroll. Not every control in other tabs (Overview, Broadcast, Findings, etc.) was clicked.

Error branches visible: mailbox load failure, roster load failure, client name/brief validation, server name conflict. Error branches not exercised: 404/429 message limits, 8192-byte message cap, context-byte cap, max-turns bounds, delete confirmation.

## Unexercised branches (state, not effort)

- Paused **agent** affordance: every agent on this paused task is `queued`, so `Paused · send resumes`, the amber paused banner, `Pause`, composer, reply banner, send/resume and byte counter never render. `AgentRuntimePanel` renders only the queued read-only note (`agent-runtime-panel.tsx:486-487`). The paused branch at `:403-410` and composer at `:426-483` are source-reviewed only.
- Delivery transitions `queued → delivered → acknowledged`, idempotent resend message, stop/terminal receipts, model execution.
- Delete confirmation (no deletion performed).
- 200% browser zoom.

## Evidence index (all under `run/ActualRuntimeUIReview/evidence/`)

`01-desktop1365-light-main.png`, `02-desktop1365-light-probedata-mailbox.png`, `03-desktop1365-light-spawn-empty.png`, `04-desktop1365-light-spawn-errors.png`, `05-desktop1365-light-spawn-filled.png`, `06-desktop1365-dark-main.png`, `07-desktop1365-dark-probedata-mailbox.png`, `08-mobile375-dark-collapsed.png`, `09-mobile375-dark-list-open.png`, `10-mobile375-dark-uiprobe-mailbox.png`, `11-mobile320-dark-uiprobe.png`, `11a-mobile375-dark-header-resume-fits.png`, `12-mobile320-dark-header-clipped-resume.png`, `13-mobile320-dark-spawn-dialog.png`, `14-mobile375-light-main.png`, `14a-mobile375-light-header-resume-fits.png`, `15-mobile320-light-main.png`, `15a-mobile320-light-header-clipped-resume.png`, `16b-toggle-focus.png`, `17b-toggle-blur.png`, `18-composer-blur.png`, `18a-composer-focus.png`, `19-desktop1365-dark-mailbox-error.png`, `20-desktop1365-dark-spawn-server-error.png`, `21-desktop1365-dark-roster-error.png`, `22-mobile320-light-spawn-dialog.png`, `23-mobile320-light-delete-dialog.png`, `23a-mobile375-light-delete-dialog.png`.

## Method / reproduction

- Browser tab opened at the base URL, already authenticated via the shared profile; credentials file was read but not screenshotted.
- Measurements via `tab.run`/Puppeteer `page.screenshot({path, clip, scale:"css"})`; geometry via `getBoundingClientRect`, contrast via `antislop-human/contrast-check.py` and raw PNG channel values with Pillow.
- Header clip reproduction: emulate 320 x 720, read Resume `getBoundingClientRect().right`, `header.scrollWidth`; control at 375. Dialog-width reproduction: open `Delete this intent`, read alertdialog rect at 320 vs 375, sample PNG edge pixels at mid-height.
- Reply reproduction: open `UIProbe`, click or Enter on `Reply to message 2`, compare `innerText` for `Replying to`, composer presence and `document.activeElement`.
- Focus reproduction: open/close each dialog with Escape and `Back`, read `document.activeElement.tagName` and body `pointer-events`.
- Raw DOM/geometry outputs are quoted inline above; no build, lint, or Go test was run.

## Gate summary (applicable items only)

- R-03 mobile overflow: **FAIL** (B2, 12 px Resume clip at 320).
- R-25 contrast: PASS for text, **FAIL** for focus indicator (S4).
- R-26 dead controls: **FAIL** (`Reply` inert on queued agents, B1; desktop toggle no-op, N9).
- R-27 empty/loading/error states: PASS for mailbox and registry, with named Retry actions.
- R-32 keyboard/focus: partial — tab order, labels, trap and Enter/Space activation pass; focus visibility is 1.54:1 and focus is lost after dialog close (S4, S5, S7).
- R-34 both themes: PASS — light and dark render at all three widths, text contrast passes in both.
- R-35 click-through: partial — recorded above with explicit unexercised list; not claimed as full.
- Not applicable: R-02, R-17, R-18, R-23, R-24 (other routes), R-28, R-33, R-36, R-37, R-38, and landing-page gates.
