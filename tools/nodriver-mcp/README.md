# nodriver MCP

A small MCP stdio server that drives a real Chrome through the DevTools
protocol with [nodriver](https://github.com/ultrafunkamsterdam/nodriver). It
exists for challenge pages — Cloudflare, hCaptcha interstitials, cookie walls —
where the Playwright control plane itself is the tell. There is no Playwright
dependency and no `playwright` import: the browser is started directly and
piloted over CDP.

One Chrome and one tab live for the lifetime of the process. Every
`browser_start` navigates that same tab, so the clearance cookie earned on the
first page survives the rest of the run. Calls are serialized so two tools
cannot steer the tab at once.

## Requirements

- Python 3.12
- `pip install nodriver mcp`
- Google Chrome. Resolution order:
  1. `CHROME_PATH`
  2. `/usr/bin/google-chrome`
  3. `/root/.cache/ms-playwright/chromium-1248/chrome-linux64/chrome`

  If `CHROME_PATH` is set but not executable the server fails instead of
  silently using another binary.

## Run

```bash
python3 tools/nodriver-mcp/server.py
```

Register it as a stdio MCP server (same shape as the built-in browser server):

```json
{
  "mcpServers": {
    "nodriver": {
      "command": "python3",
      "args": ["/app/tools/nodriver-mcp/server.py"],
      "env": {}
    }
  }
}
```

A skill at `skills/nodriver/SKILL.md` gates the tools behind its `mcps:
nodriver` field.

## Tools

| Tool | Result |
|---|---|
| `browser_start(url, profile_dir?)` | Opens the URL in the persistent tab; returns `title`, `url`, screenshot `path` |
| `browser_text(selector?)` | Body innerText, or the text of one CSS selector (capped at 60k chars) |
| `browser_click(selector)` | Scrolls the element into view and clicks it |
| `browser_fill(selector, value)` | Clears the field and types with 30–120 ms per-character delays |
| `browser_screenshot(path?)` | Saves the viewport; default path under the screenshot directory |
| `browser_close()` | Stops Chrome; safe to call repeatedly |

All results are one compact JSON object. A failed call returns
`{"ok":false,"error":"..."}` rather than a traceback.

## Paths and environment

| Variable | Meaning |
|---|---|
| `KUDETA_DATA_DIR` | Data root; profiles at `$KUDETA_DATA_DIR/browser-profiles/nodriver/`, screenshots at `$KUDETA_DATA_DIR/browser-screenshots/` |
| `CHROME_PATH` | Chrome binary override |
| `NODRIVER_HEADLESS` | `1`/`0`; headless by default, `0` shows a window on a working display |
| `NODRIVER_UA` | User-Agent override; by default a headless run replaces the `HeadlessChrome` token with the real Chrome version |

The default profile is a per-process directory under the profile root. Pass
`profile_dir` to `browser_start` when a stable profile (login, saved cookies)
must outlive the process. Without `KUDETA_DATA_DIR`, data lands in `/app/data`
when that mount exists, otherwise `~/.local/share/kudeta`.

## Selftest

`--selftest` starts headless Chrome on `about:blank`, reads
`navigator.webdriver`, captures a screenshot, prints one JSON line and exits 0
when the flag is `false`:

```console
$ python3 tools/nodriver-mcp/server.py --selftest
{"ok":true,"navigator.webdriver":false,"user_agent":"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/148.0.0.0 Safari/537.36","chrome":"/usr/bin/google-chrome","url":"about:blank","screenshot":"/tmp/nodriver-selftest-kefu90yh/selftest.png","screenshot_bytes":2137}
$ echo $?
0
```

nodriver's launch log goes to stderr; the JSON line and the exit code are the
contract.

## Notes

- `browser_start` accepts a bare host and assumes `https://`; `about:`, `data:`
  and `file:` URLs are passed through.
- Relative screenshot paths resolve against the server's working directory.
- A challenge that is still resolving should be read with `browser_text()`
  first; do not navigate again until its text shows the final page, because a
  second navigation can reset the interstitial.
- `navigator.webdriver` is `false`, but headless Chrome still differs from a
  desktop in other ways. For the hardest targets run with a display
  (`NODRIVER_HEADLESS=0`) and a pinned `profile_dir`.
