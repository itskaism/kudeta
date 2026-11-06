# Final UI desktop review - canary http://127.0.0.1:60777

- Live version, `/api/health` at 2026-11-03T15:59:59Z and 16:02:24Z: `wsl-runtime-3d6205aafbbf`.
- Task `/function/tasks/detail?id=1`: `paused=true` before and after, checked via same-session `GET /api/tasks/1` at 15:52Z and 16:01Z.
- Review window 2026-11-03T15:44Z to 16:02Z. Reviewer `FinalUIDesktop`, read-only. No resume, no scope/settings/provider changes, no credential page opened.
- Viewport 1365x900 CSS, DPR 1.25, plus one 375x812 sequence. Screenshot pixels are device pixels (1706x1125 for 1365x900); focus crops use Puppeteer `scale:"css"` and still render at 1.25x.
- Theme set per tab only: `documentElement.classList` `dark` plus `style.colorScheme`; no localStorage and no theme UI control used.
- One independent tab `finalui-desk-1`, closed after evidence capture.

## Findings

No blocker found. One residual contrast failure and two focus-placement notes.

### S4 residual - dark focus indicator is below 3:1 (should fix; light now passes)

- Composer focus ring, adjacent page pixels: light `#909090` on `#ffffff` = **3.19:1**; dark `#454545` on `#171717` = **1.87:1**. Dark focus also paints a 1 px inner border, peak pixel `#5e5e5e`, **2.86:1**. Both are below the 3:1 non-text threshold. Light inner border is near-black and passes.
- The ring exists in all four pairs: composer changed 3,089 pixels (light) and 3,083 (dark); session toggle changed 14,256 (light) and 14,246 (dark) against blur controls.
- Evidence: composer `28/29` (light blur/focus), `30/31` (dark blur/focus), `52` (dark border probe); toggle `33/32` (light blur/focus), `35/34` (dark blur/focus).
- Source supplement only: `web/src/app/globals.css:115` (`--ring: oklch(0.556 0 0)`), applied at 50% alpha by `web/src/components/ui/input.tsx:12` and `web/src/components/ui/textarea.tsx:14` (`ring-ring/50`).
- This is a visibility defect, not an absent indicator.

### N1 - mobile selection alone leaves focus on BODY; the close step restores it

- 375 light: open Sessions, select UIAfter. The list auto-collapses (`#session-list-panel` display `none`, toggle `aria-expanded=false`) and `document.activeElement` becomes `BODY`.
- Close the mailbox with keyboard Enter: focus lands on the visible Mailbox button (`tag=BUTTON`, `expanded=false`, box `[17,782.7,341,33.3]` inside the 812 px viewport, `:focus-visible=true`). Toggling the list closed with the mouse also leaves focus on the visible `Sessions · UIAfter` toggle.
- Evidence: `26` (post-selection, BODY), `42`/`44` (post-close, focused Mailbox header), `27` (post-toggle close). The required selection+close sequence passes; only the intermediate selection state is BODY.

### N2 - queueing a message drops focus to BODY

- UIAfter mailbox, type and click Queue message: message is queued and the pending count becomes 1, but `document.activeElement` becomes `BODY`. The textarea remains enabled. Evidence: `15` (typed, focus TEXTAREA), `16` (after send, BODY).

## Passing cases, with denominators

### S5 - Escape/Cancel restores the visible original opener: 6/6

Cases: spawn dialog Escape and Cancel in light and dark at 1365, plus mobile 375 Escape, plus keyboard Enter on Cancel in dark. Every close left `dialog=false`, `body.pointerEvents` computed `auto`, and focus on the visible Spawn button `[501.8,447.5,65.2,32]`; Escape and keyboard Cancel cases had `:focus-visible=true`.

- Screenshots: `03` Escape light, `04` Cancel light, `05` Escape dark, `06` Cancel dark, `45` Escape 375, `56` Cancel keyboard dark.
- After successful UIAfter creation, the dialog closed with focus on the visible Spawn button, not BODY. At 375 the same success flow also restored focus to Spawn (visible, list still open) with `current=#22 UIAfterMobile`; screenshot `57`.

### Keyboard trap: 42/42 Tab presses inside, 0 escapes

- 30 forward Tabs from the name field (light) and 12 reverse Shift+Tabs (dark). 0 landed outside `[role=dialog]` or on BODY. Focus stayed on fields, selects and tool checkboxes, then wrapped.
- Cancel via keyboard Enter while Cancel focused still restored Spawn and body `auto`.

### S6 - invalid and duplicate-name focus binding: 6/6

Each case repeated in light and dark: empty name, name filled with empty brief, duplicate name `UIProbe` with valid brief.

| Case | Focus after submit | `aria-invalid` | `aria-describedby` | Footer alerts |
|---|---|---|---|---|
| empty name, light/dark | `INPUT#agent-spawn-name` | name `true`, brief `true` | name `agent-spawn-name-error agent-spawn-name-desc`; brief likewise | Name and Brief required |
| empty brief, light/dark | `TEXTAREA#agent-spawn-brief` | name `false`, brief `true` | brief includes `agent-spawn-brief-error`; name only `-desc` | Brief required only |
| duplicate 409, light/dark | `INPUT#agent-spawn-name` (text selected) | name `true`, brief `false` | name includes error id; brief only `-desc` | `name "UIProbe" is taken` only |

- The 409 kept the dialog open and the brief value; it did not falsely mark brief invalid. Screenshots `07`-`12`.

### UIAfter creation and queued state

- Created through the real dialog: fill, submit, toast `Agent "UIAfter" created`, roster row `#21 UIAfter Queued g0 d1 under Coordinator`, auto-selected `aria-current=true`. Screenshot `13`.
- API after review: `UIAfter` id 21 state `queued`, 1 queued message; task `paused=true`.
- Auxiliary state delta: `UIAfterMobile` id 22 was also created (queued, 0 messages) to exercise 375 post-success focus. Accidental `S6TemUIProbe` id 19 was sent one message and soft-deleted to obtain a stopped mailbox with history. Final roster: 4 queued workers (ProbeData, UIProbe, UIAfter, UIAfterMobile), 3 stopped deleted probes, task still paused.

### B1 - queued composes, stopped is read-only: pass

- New queued UIAfter mailbox: textarea enabled, placeholder `Message this agent; delivery waits for a claim...`; Queue message disabled at empty, enabled after typing, send produced log `You -> UIAfter Waiting ... focus review probe`, pending count 1. Reply to message 12 was enabled (`disabled=false`, `pointer-events:auto`). Screenshots `15`, `16`, `51`.
- Stopped mailbox with message 16 (S6TemUIProbe): no textarea; Reply button `disabled=true`, `pointer-events:none`, footer `This agent is stopped and cannot receive messages. Its mailbox and delivery record stay readable.` Screenshots `49`, expanded `50`.
- Both other stopped mailboxes were empty and read-only: `Read only`, 0 textarea, 0 Reply. Screenshots `17`-`20`, `38`.
- Denominator: 1 queued mailbox composed, 3 stopped mailboxes read-only, 1 stopped Reply control disabled.

### S7 - active aria-current: 12/12

Selected Main, Coordinator, System events, UIAfter, UIAfterMobile, S6TemUIProbe, FourthSlotProbe, DepthTwoProbe, UIProbe, ProbeData in dark (9) and UIProbe, UIAfter, Main in light (3). Every selection left exactly one `button[aria-current=true]`, on the selected row. Screenshots `21`, `22`, `41`.

### N9 - desktop session toggle collapse/expand: 4/4 states

1365 light and dark, mouse and keyboard. `aria-expanded` and layout agree in every direction: panel height 621 -> 0 -> 621, display `block` -> `none` -> `block`, roster visible -> hidden -> visible; toggle retained focus. Screenshots `23`, `24`, `39`, `40`.

### Layout and errors

- 375 light: `innerWidth=scrollWidth=375`, Resume right edge 16 px inside the viewport (`overflow=-16`); no horizontal document scroll. Screenshot `53`.
- Console: 0 entries after a clean reload and after the full run. Page error log: only 1 benign `HEAD /function/tasks/: net::ERR_ABORTED` per load (2 loads), no JS/page error.
- `body.pointer-events` computed `auto` after all six dialog closes and at final state.
- Both desktop variants captured with task paused and UIAfter selected: `54`/`55`, final `58`/`59`.

## Unexercised

- Reply button was confirmed enabled on a queued message but the Reply action itself was not submitted.
- Mobile was 375 light only; no 320 rerun. Success-focus at 375 was exercised; an actual auto-collapse between success and focus restore was not reproduced because the list stayed open.
- No build, test, or lint command was run. Source lines are supplementary to DOM/screenshot observations.
- 200% zoom and other tabs were not reviewed.

## Method

Same-session Puppeteer through the eval browser: real mouse clicks, keyboard Tab/Shift+Tab/Enter/Escape, and form typing. Focus read from `document.activeElement` plus `matches(':focus-visible')`; geometry from `getBoundingClientRect`; contrast from raw PNG channels with the WCAG relative-luminance formula. Ring pairs were captured focus vs blur at identical clips, then diff-counted with Pillow. Task state and agent states were read with authenticated same-session `fetch` against `/api/tasks/1` and `/api/tasks/1/agents`.

## Evidence index (all under `run/FinalUIDesktop/evidence/`)

`00-open.png`, `01`/`02` baseline 1365 light/dark, `03`-`06` S5 restores, `07`-`12` S6 six cases, `13` success, `14`-`20` B1 dark, `21`/`22` S7 dark, `23`/`24` N9 dark, `25`-`27` 375 selection/close, `28`-`35` focus pairs, `36`-`41` B1/S5/S7 light, `42`-`45` 375 close/escape, `46`/`47` desktop variants, `48`-`51` stopped/queued Reply, `52` dark border, `53` 375 header, `54`/`55` and `58`/`59` final variants, `56` keyboard Cancel restore, `57` 375 spawn success.

## Gate status (applicable items)

- R-03 mobile overflow: PASS at 375 (document width 375, Resume margin 16 px); 320 not rerun.
- R-25 text contrast: not re-measured; focus indicator measured separately below.
- R-26 dead controls: PASS, queued Reply enabled and stopped Reply explicitly disabled.
- R-27 empty/loading/error states: PASS in the touched mailbox and form branches; shared effects not rerun.
- R-32 keyboard/focus: PASS for trap, restoration, invalid-field focus and active state; **partial for dark focus contrast (S4, 1.87:1)**.
- R-34 both themes: PASS, every surface rendered light and dark without layout break.
- R-35 click-through: partial, scope limited to the task-1 surfaces above.
