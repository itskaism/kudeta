---
name: nodriver
description: "Drive real Chrome over CDP through the nodriver MCP server when a page is blocked at the control plane - Cloudflare/hCaptcha interstitials, bot gates, or any target where Playwright is fingerprinted. Invoke before falling back to curl or the Playwright browser MCP on a defended page."
mcps: nodriver
---

# nodriver: challenge-page Chrome

The `nodriver` MCP server runs a real Chrome and pilots it over CDP without
Playwright. Its tools appear as `mcp__nodriver__<tool>` after this skill loads.
Use it when a page presents a challenge that plain HTTP cannot pass and the
Playwright control plane is part of the problem.

## When to use

- A response is a Cloudflare/HCaptcha/Akamai interstitial or an endless
  "checking your browser" page.
- A login or form sits behind a bot gate and the Playwright MCP returns 403,
  the challenge loops, or `navigator.webdriver` is `true`.
- You need the post-challenge DOM, not the initial HTML.

Use `curl-impersonate`/ARSENAL first for static traffic. Use the Playwright MCP
for ordinary scripted UI work with a stable API. Come here when the browser
control plane itself is detected.

## Tools

| Tool | Use |
|---|---|
| `browser_start(url, profile_dir?)` | Open the target. First call launches Chrome; later calls reuse the tab. Returns title, url, screenshot path |
| `browser_text(selector?)` | Read visible text: whole body, or one selector |
| `browser_click(selector)` | Scroll into view, then click |
| `browser_fill(selector, value)` | Clear and type with human delays |
| `browser_screenshot(path?)` | Save the current viewport as evidence |
| `browser_close()` | Stop Chrome when the task is done |

Results are compact JSON. On `{"ok":false,...}`, read `error`; a missing
selector is not fatal: check the text first.

## Challenge protocol

1. `browser_start` the URL once. Do not open a new tab per step.
2. Poll `browser_text()` with the default (body) form until a passive JS
   interstitial resolves to the real page. Wait a few seconds between reads; a
   page that is still loading will otherwise look empty.
3. If an interactive verification challenge, CAPTCHA, or checkbox gate appears
   in the text or screenshot, stop immediately and call `ask_operator` so the
   operator can complete it or provide clearance. Never automate solving
   CAPTCHAs or interactive anti-bot challenges.
4. Only after the real application page loads, extract fields, endpoints, or
   the final DOM.
5. `browser_screenshot` at the decisive step and ship the path as finding
   evidence.

Never call `browser_start` again while a challenge is mid-flight: a fresh
navigation can restart the interstitial and discard the clearance.

## Profiles

Cookies and storage survive navigation inside one server process. To keep a
logged-in or already-cleared session across processes, pass a fixed
`profile_dir` (for example `/app/data/browser-profiles/target-x`) and reuse it.
Profiles are disposable; delete the directory to reset the identity. Without
`profile_dir` a per-process directory is used, so nothing leaks into the next
run.

## Selectors and input

- Use CSS selectors (`#login`, `input[name=email]`, `button[type=submit]`).
- Read the page first when the markup is unknown: `browser_text()` shows the
  rendered labels and lets you derive a selector.
- `browser_fill` types character by character; expect roughly 0.1 s per
  character. Do not fill a 400-character token unless the field requires it.
- After a click that navigates, re-read `browser_text()` rather than assuming
  the old DOM.

## Environment

| Variable | Effect |
|---|---|
| `CHROME_PATH` | Chrome binary; defaults to `/usr/bin/google-chrome`, then the bundled Playwright Chromium |
| `NODRIVER_HEADLESS` | `0` to show a window on a working display; headless is the default |
| `NODRIVER_UA` | Pin the User-Agent (headless otherwise uses the real Chrome version, not `HeadlessChrome`) |
| `KUDETA_DATA_DIR` | Root for profiles and screenshots |

When a target rejects headless, set `NODRIVER_HEADLESS=0` and pin a
`profile_dir`. A displayed Chrome with a persistent profile is the strongest
configuration this server offers.

## Limits

- One browser and one tab per MCP process; calls are serialized.
- No iframe API: click through frames by selector or screenshot coordinates via
  the page's own UI.
- No Playwright auto-wait. `browser_text` is the wait primitive; select with
  `browser_click`/`browser_fill` only after the element appears.
- Raster screenshots only; there is no PDF or HAR export.
