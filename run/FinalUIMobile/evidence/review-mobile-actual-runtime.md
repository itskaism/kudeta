# Mobile actual UI acceptance — canary 127.0.0.1:60777

- Live version: `wsl-runtime-3d6205aafbbf` (`/api/health` -> `{"ok":true,"version":"wsl-runtime-3d6205aafbbf"}`, observed 2026-11-03T16:04:34Z). Image sha from brief: `sha256:5e8b91abe8d90ba2652f989cd1a7f9195cadb24407d27464970bedaf1673c3a8`. The `version` field in `ui-acceptance-private.json` is older and was ignored.
- Task `/function/tasks/detail?id=1` (`release-scope-smoke`): `status=paused`, `paused=true` before and after; no model run touched. Agents `queued` at end: Coordinator, ProbeData, UIProbe, UIAfter, UIAfterMobile (4 queued workers; no agent spawned by this review).
- Review start 2026-11-03T15:43:44Z; evidence captured 15:43–16:05Z; final state check 16:04:34Z (all UTC).
- Reviewer `FinalUIMobile`, read-only. Tabs `fuim-main`, `fuim-aria`, `fuim-axtest` (all closed). Theme per-tab only: `documentElement.classList` + `style.colorScheme`; no localStorage/themeUI writes.
- Evidence directory: `run/FinalUIMobile/evidence/`. All screenshots are at DPR 1.25 (CSS coordinates below, pixel samples converted by 1.25).
- antislop active: during (global preference).

## Findings

**B1 — PASS.** Queued-reply path now works and persists.
- Baseline UIProbe mailbox: 2 queued messages (ids 2, 3), `role=log aria-label="Messages for UIProbe"`.
- Reply to message 2 (`Reply` 40.4x24 at x38 y417.6): banner `Replying to KUDETA: ui-review queued message` appeared (262x24.3); composer `#agent-composer-151` received focus (18/18 descendant textarea; `document.activeElement.id=agent-composer-151`).
- Typed nonce `replynonce-fuim-20261103T1547Z-7f3c`: counter `35/8192`; keyboard Tab from composer reached `Queue message` (24x24, x256 y683), Enter sent. Second path typed `replynonce-fuim-kbd-9a2c` (24/8192) and sent the same way.
- API (`GET /api/tasks/1/agents/151/messages`): row 14 body nonce 1 `reply_to_id=2`; row 15 body nonce 2 `reply_to_id=3`; both `state=queued`. Task still `paused=true`.
- After reload, reselecting UIProbe renders the persisted row with quoted `KUDETA: ui-review queued message` and pending `3` -> `4`.
- 8 KiB counter: live increments 0 -> 35 -> 24; 8200 chars renders `8200/8192` in red and disables `Queue message` (`disabled=true`); clearing returns `0/8192`, still disabled when empty.
- Known residual (parent-owned): after send, focus falls to `BODY` both mouse and keyboard sends (previously known "queue-send focus"). Observed twice, not re-audited.
- Screenshots: `B1-0-…mailbox.png`, `B1-1-…focus.png`, `B1-2-reply-banner-focus.png`, `B1-3-typed-counter.png`, `B1-4-sent.png`, `B1-5-after-refresh.png`, `B1-6-kbd-focus-targets.png`, `B1-8-counter-cleared.png`.

**B2 — PASS (all 5/5 header actions visible at both widths).**
- 320x720: rights `40, 76, 95.8, 211.5, 304`; max right 304, margin 16; `header.scrollWidth=clientWidth=320`; `documentElement.scrollWidth=320`.
- 375x812: max right 359, margin 16; no document scroll (375/375).
- Tabs strip is internally scrollable: `scrollWidth=1004`, `clientWidth=288` (320) / `343` (375); setting `scrollLeft=300` works; focusing `Report` scrolls it into view (`scrollLeft=716` at 320, `661` at 375, `inView=true` both); wheel/scroll changes `scrollLeft`; `documentElement.scrollWidth` stays 320/375.
- Pixel controls: at 320 Resume fill ends at x303, border x303, page background from x304 (16 px margin) in both themes; 375 Resume remains visible. Crops `B2-320-{light,dark}-header.png`, `B2-375-{light,dark}-header.png`.

**S3 — PASS (6/6 measurements >=24 px high at both widths).**
- 320: toggle 227.64x32 (y170), `New` 53.25x32, `Spawn` 65.19x32.
- 375: toggle 282.64x32, `New` 53.25x32, `Spawn` 65.19x32.
- Screenshots `S3-320-light-sessions-open.png`, `S3-375-light-sessions-open.png`.

**S4 — LIGHT PASS / DARK 1.87:1 (known failure, parent fixing source).**
- Composer light: ring core pixels `[96,96,96]` on `[255,255,255]` = **6.29:1** (intermediate 111 = 5.02:1, outer edge 144 = 3.19:1). Crop pair `S4-L-composer-blur.png` / `S4-L-composer-focus.png`, 3,222 changed pixels.
- Toggle light: core `[144,144,144]` on `[255,255,255]` = **3.19:1** (min 3.19, passes). Crop pair `S4-L-toggle-blur.png` / `S4-L-toggle-focus.png`, 17,225 changed pixels.
- Prior light evidence `ActualRuntimeUIReview/16b-toggle-focus.png` measured `[208,208,208]` on 255 = 1.54:1; current light is 2.07x better.
- Dark composer and toggle: ring core `[69,69,69]` on `[23,23,23]` = **1.87:1 both**, unchanged token (`--ring: oklch(0.556 0 0)` untouched); below 3:1 and identical on both elements. Crops `S4-D-composer-{blur,focus}.png`, `S4-D-toggle-{blur,focus}.png`, duplicates `S4-D2-composer-*`. Parent reported the same 1.87 value and owns the source correction.
- Source read after the failure only: `web/src/app/globals.css:72-77` sets light `--ring` 0.708 -> 0.25 with a comment "dark stays untouched"; no full re-audit.

**S5 — PASS (3/3 paths restore focus to a visible opener).**
- Spawn dialog Escape at 320: dialog false, `activeElement` = `BUTTON aria="Spawn named worker agent"`, rect x221.8 y327.5 65.2x32, in viewport; `body.pointer-events=auto`. Screenshot `S5-320-light-spawn-escape-focus.png`.
- Delete alert Escape at 320: dialog false, active = `BUTTON aria="Delete this intent (reason required; soft or hard delete)"`, rect x267 y331 24x24, in viewport. Screenshot `S5-320-light-delete-escape-focus.png`.
- Delete alert `Back` at 320: same opener restored, in viewport. Screenshot `S5-320-light-delete-back-focus.png`.

**S7 — PASS at attribute level (1/1 active).**
- Active row `#5 UIProbe` has `aria-current="true"`; 3/3 sampled inactive rows have no attribute. Accessible name includes state/pending: `"#5 UIProbe Queued g0 d1 under Coordinator 4 pending"`.
- Caveat: Chromium 142 `Accessibility.getFullAXTree` exposes only `invalid=false`, `focusable=true` for this button, no `current` property (same result for a control `<button aria-current>` on a data URL); the DOM state itself is correct.
- Screenshot `S7-375-light-active-row-crop.png` (active row), `S7-375-light-roster-active.png`.

**S8 — PASS (4/4 dialog/viewport combinations; 16 px minimum at 320, none clipped at 375).**
- Spawn dialog 320x720: rect x16 y43.2, width 288, height 633.6, margins L16/R16, bottom 676.8 (<720). Title "Spawn named agent".
- Spawn dialog 375x812: x16 y48.7, width 343, margins L16/R16, bottom 763.3 (<812), clipped=false.
- Delete alert 320: x16 y82.5, width 288, height 555, margins L16/R16.
- Delete alert 375: x27.5 y138.5, width 320, height 535, margins L27.5/R27.5, clipped=false.
- Pixel edges at 320 both dialogs: x15 `[227,227,227]` (dimmed page), x16 `[255,255,255]` (dialog surface); right side symmetric by rect. `documentElement.scrollWidth` stays 320 with either dialog open. Screenshots `S8-320-light-spawn.png`, `S8-320-light-delete.png`, `S8-375-light-spawn.png`, `S8-375-light-delete.png`.

**N10 — PASS, 10/10 explicit cycles, no manual reset.**
- Every cycle: open delete alert -> verify open -> change viewport while open -> close with Escape (5) or `Back` (5) -> verify. Pairs: 320->375 E, 375->320 B, 320->1365 E, 1365->320 B, 320->375 B, 375->320 E, 320->1365 B, 1365->320 E, 320->375 B, 375->320 E.
- Dialog stayed open across every viewport change (10/10 `dialog=true` mid-cycle).
- After every close: `body` computed `pointer-events=auto`, `style` attribute empty, `data-scroll-locked` absent, no dialog.
- Body interaction after every close: `elementFromPoint` centre of the session-list toggle returned the toggle and an actual coordinate click flipped `aria-expanded` (10/10); `pointer-events` remained `auto` after that click.
- Focus was back on a visible element 10/10 (opener for Escape; for Back the checked element was visible, and a dedicated Back probe confirmed the delete opener: rect x267 y331.75, 24x24, in view).
- One-off N10 from the prior report did not reproduce: 10/10 cycles clean. Caused by actual UI cycles only; no source cleanup was assumed.
- Screenshots `N10b-cycle-1.png` … `N10b-cycle-10.png`.

## Main matrix (4/4 screenshotted)

| viewport | light | dark | document h-scroll |
|---|---|---|---|
| 320x720 | `M1-320-light-main.png` | `M2-320-dark-main.png` | none (320/320) |
| 375x812 | `M3-375-light-main.png` | `M4-375-dark-main.png` | none (375/375) |

Corner pixels: light 255, dark 9/10; header `scrollWidth=clientWidth` in all four cells; `Paused` text visible in all four. The task remained paused in the API after the matrix.

## Denominators

- Matrix cells: 4/4.
- Header actions visible: 5/5 at 320 and 5/5 at 375.
- Tap-target elements: 3/3 at 320, 3/3 at 375.
- Focus elements measured: composer pass light, toggle pass light; 2/2 dark measured 1.87 (fail target).
- Focus-restore paths: 3/3.
- Active/inactive aria rows: 1 active + 3 inactive.
- Dialog/viewport geometry: 4/4.
- Pointer cycles: 10/10, with 10/10 post-close clicks.
- Reply paths: 2/2 sent, 2/2 persisted with `reply_to_id`; counter states 3 (empty, 35, 24, 8200).
- Screenshots: 55 files, 10 N10 cycle frames plus the 10 main/crop groups.

## Unexercised / limits

- Desktop 1365 full matrix not re-shot; 1365 used only as cycle viewport.
- Dark dialog geometry not separately shot; dialogs measured in light only.
- Delete confirmation not performed (task untouched as required).
- No model execution, delivery transitions, 404/429 limits, 200% zoom, credential pages.
- Spawn dialog was opened/closed 3 times; no agent created.
- Anchor-dropdowns in the header (LLM config, archive) were measured but not opened.

## Reproduction (key steps)

- Login token from `ui-acceptance-private.json` -> `POST /api/auth/login` used only for API reads; never printed.
- Matrix/theme: `Emulation.setDeviceMetricsOverride` 320x720 or 375x812, `documentElement.classList.toggle('dark')` + `style.colorScheme`; screenshot with `scale:"css"`.
- B1: open Sessions -> UIProbe -> `Reply` on message 2 -> read banner + `activeElement.id`; type nonce; Tab to `aria-label="Queue message"`; Enter.
- B2: read every header `button/a` `getBoundingClientRect().right`, `header.scrollWidth/clientWidth`, `documentElement.scrollWidth`; focus `Report` in the `.no-scrollbar.overflow-x-auto` strip and read `scrollLeft`.
- S8: open `Spawn` / `aria-label^="Delete this intent"`, read dialog rect and edge pixels.
- N10: 10 x [{viewport open} -> {other viewport} -> Escape/Back], then `getComputedStyle(body).pointerEvents`, `body.getAttribute('style')`, `elementFromPoint` + click on the toggle.

## Gate summary (applicable items)

- R-03 mobile overflow: **PASS** (no document h-scroll at either width; all header actions and dialogs inside 16 px margins; tabs scroll internally).
- R-25 contrast: text not re-measured beyond prior pass; **focus light PASS 3.19–6.29**, dark **FAIL 1.87** (known, parent-owned).
- R-26 dead controls: **PASS** for `Reply` on queued agents and for the 24x24 Queue control; no dead target in the exercised set.
- R-27 states: not re-exercised beyond reply/banner; prior error states unchanged.
- R-32 keyboard/focus: **PASS** for focus restore and visible focus; focus ring dark contrast remains the failure above; post-send focus falls to BODY (known).
- R-34 both themes: **PASS** visually at all four cells; focus ring dark caveat as above.
- R-35 click-through: **PASS** for the exercised set; remaining branches listed under Unexercised.
- Not applicable: R-02, R-17, R-18, R-23, R-24, R-28, R-33, R-36, R-37, R-38.
