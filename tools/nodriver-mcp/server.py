#!/usr/bin/env python3
"""nodriver MCP server: a real Chrome driven over CDP for challenge pages.

One browser and one persistent tab per process. The tab is reused for every
``browser_start`` call; navigation happens in place so cookies, storage and the
challenge clearance earned by the first page survive the rest of the run.

No Playwright import: nodriver talks to Chrome directly, so the Playwright
control plane is never part of the fingerprint.

Run as an MCP stdio server, or ``--selftest`` for a headless smoke check.
"""

from __future__ import annotations

import argparse
import asyncio
import json
import os
import random
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

try:  # mcp >= 2.x
    from mcp.server.mcpserver import MCPServer as _MCPServer
except ImportError:  # mcp 1.x
    from mcp.server.fastmcp import FastMCP as _MCPServer

import nodriver as uc
from nodriver import cdp

DEFAULT_CHROME = "/opt/kudeta-browser/chrome"
FALLBACK_CHROME = "/usr/bin/google-chrome"
MAX_TEXT = 60_000
NAV_TIMEOUT = 30.0


class ToolFailure(RuntimeError):
    """A browser operation failed for a reason the caller can act on."""


# --------------------------------------------------------------------------
# paths


def data_root() -> Path:
    """Writable data root: KUDETA_DATA_DIR, the container mount, or the user cache."""
    env = os.environ.get("KUDETA_DATA_DIR")
    if env:
        return Path(env).expanduser()
    if Path("/app/data").is_dir():
        return Path("/app/data")
    return Path.home() / ".local" / "share" / "kudeta"


def resolve_profile(value: str | None, base: Path) -> Path:
    if not value:
        return base / f"{os.getpid()}-{random.randrange(16**6):06x}"
    path = Path(value).expanduser()
    return path if path.is_absolute() else base / path


def chrome_executable() -> str:
    """Resolve Chrome: CHROME_PATH wins, then the stock path, then the bundled one."""
    env = os.environ.get("CHROME_PATH", "").strip()
    if env:
        path = Path(env).expanduser()
        if not (path.is_file() and os.access(path, os.X_OK)):
            raise ToolFailure(f"CHROME_PATH is not executable: {path}")
        return str(path)
    tried = []
    for candidate in (DEFAULT_CHROME, FALLBACK_CHROME):
        path = Path(candidate)
        tried.append(str(path))
        if path.is_file() and os.access(path, os.X_OK):
            return str(path)
    raise ToolFailure("chrome not found; tried: " + ", ".join(tried))


def headless_default() -> bool:
    """Headless unless a display run is requested; DISPLAY alone is unreliable."""
    value = os.environ.get("NODRIVER_HEADLESS", "").strip().lower()
    if value:
        return value in {"1", "true", "yes", "on"}
    return True


def profile_root() -> Path:
    return data_root() / "browser-profiles" / "nodriver"


def shots_root() -> Path:
    out_dir = os.environ.get("KUDETA_BROWSER_OUTPUT_DIR", "").strip()
    if out_dir:
        return Path(out_dir).expanduser()
    return data_root() / "browser-screenshots"


def egress_proxy() -> str:
    """Return the mandatory egress proxy when configured by the sandbox."""
    for key in ("KUDETA_EGRESS_PROXY", "HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"):
        value = os.environ.get(key, "").strip()
        if value:
            return value
    return ""


def chrome_major(executable: str) -> str | None:
    try:
        out = subprocess.run(
            [executable, "--version"], capture_output=True, text=True, timeout=5
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return None
    match = re.search(r"(\d+)\.\d+\.\d+", out)
    return match.group(1) if match else None


def platform_profile() -> tuple[str, str]:
    """(UA platform token, navigator.platform) from NODRIVER_PLATFORM."""
    p = os.environ.get("NODRIVER_PLATFORM", "Win32")
    if p == "MacIntel":
        return "Macintosh; Intel Mac OS X 10_15_7", "MacIntel"
    if p.startswith("Linux"):
        return "X11; Linux x86_64", "Linux x86_64"
    return "Windows NT 10.0; Win64; x64", "Win32"


def user_agent(executable: str) -> str | None:
    """Return a coherent desktop UA; keep a pinned one verbatim."""
    pinned = os.environ.get("NODRIVER_UA")
    if pinned:
        return pinned
    major = chrome_major(executable)
    if not major:
        return None
    plat, _ = platform_profile()
    return f"Mozilla/5.0 ({plat}) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/{major}.0.0.0 Safari/537.36"


def compact(result: dict[str, Any]) -> str:
    return json.dumps(result, separators=(",", ":"), ensure_ascii=False, default=str)


def error_result(exc: BaseException) -> str:
    message = " ".join(str(exc).split())
    if len(message) > 400:
        message = message[:397] + "..."
    return compact({"ok": False, "error": f"{type(exc).__name__}: {message}"})


def text_result(value: Any) -> Any:
    """Unwrap the CDP RemoteObject that newer nodriver versions return."""
    if isinstance(value, (str, int, float, bool, type(None), dict, list)):
        return value
    raw = getattr(value, "value", None)
    if raw is not None:
        return raw
    return getattr(value, "description", None)


def normalized_url(url: str) -> str:
    url = url.strip()
    if not url:
        raise ToolFailure("url is empty")
    if "://" in url or url.startswith(("about:", "data:", "chrome:", "file:")):
        return url
    return "https://" + url


# --------------------------------------------------------------------------
# browser session


class BrowserSession:
    def __init__(self) -> None:
        self.browser: Any = None
        self.tab: Any = None
        self.profile: Path | None = None
        self.headless: bool | None = None
        self.lock = asyncio.Lock()

    async def _launch(self, profile_dir: str | None) -> None:
        executable = chrome_executable()
        base = profile_root()
        profile = resolve_profile(profile_dir, base)
        profile.mkdir(parents=True, exist_ok=True)

        args = [
            "--no-first-run",
            "--no-default-browser-check",
            "--disable-blink-features=AutomationControlled",
            "--disable-dev-shm-usage",
            "--disable-infobars",
            "--window-size=1366,768",
        ]
        proxy = egress_proxy()
        if proxy:
            args.append(f"--proxy-server={proxy}")
        ua = user_agent(executable)
        if ua:
            args.append(f"--user-agent={ua}")

        headless = headless_default()
        if headless:
            # Launch with headless=False + the flag instead of nodriver's headless
            # mode: nodriver's mode appends "HeadlessChrome" to the UA, which is a
            # one-string detector. --headless=new keeps the real Chrome UA.
            args.append("--headless=new")
            # WSL/container headless compositing otherwise stalls captureScreenshot.
            args.append("--disable-gpu")
        try:
            browser = await asyncio.wait_for(
                uc.start(
                    headless=False,
                    browser_executable_path=executable,
                    user_data_dir=str(profile),
                    browser_args=args,
                    sandbox=False,
                    lang="en-US",
                ),
                timeout=60,
            )
        except asyncio.TimeoutError:
            raise ToolFailure("chrome did not come up within 60s") from None
        except Exception as exc:
            raise ToolFailure(f"chrome failed to start: {exc}") from None

        self.browser = browser
        self.executable = executable
        self.profile = profile
        self.headless = headless
        try:
            self.tab = browser.main_tab
        except Exception:
            self.tab = await browser.get("about:blank")
        await enable_page(self.tab)
        # nodriver appends its own --user-agent after browser_args, so the flag is
        # not authoritative. Override on the session as well.
        if ua:
            try:
                await self.tab.send(
                    cdp.network.set_user_agent_override(
                        user_agent=ua, accept_language=os.environ.get("NODRIVER_LANG", "en-US,en;q=0.9"),
                        platform=platform_profile()[1],
                    )
                )
                # Match the clock and language to the pool's region; a UTC/Linux
                # browser behind a foreign proxy is a coherence failure.
                tz = os.environ.get("NODRIVER_TZ", "")
                if tz:
                    await self.tab.send(cdp.emulation.set_timezone_override(timezone_id=tz))
                loc = os.environ.get("NODRIVER_LOCALE", "")
                if loc:
                    await self.tab.send(cdp.emulation.set_locale_override(locale=loc))
            except Exception as exc:  # pragma: no cover - diagnostics only
                if os.environ.get("NODRIVER_DEBUG"):
                    print(f"ua override failed: {exc}", file=sys.stderr)

    async def ensure(self, profile_dir: str | None = None) -> Any:
        if self.browser is not None:
            stopped = self.browser.stopped
            if callable(stopped):
                stopped = stopped()
            if stopped:
                self.browser = None
                self.tab = None
        if self.browser is None:
            await self._launch(profile_dir)
        if self.tab is None:
            try:
                self.tab = self.browser.main_tab
            except Exception:
                self.tab = await self.browser.get("about:blank")
        return self.tab

    async def close(self) -> bool:
        async with self.lock:
            browser = self.browser
            self.browser = None
            self.tab = None
            if browser is None:
                return False
            try:
                browser.stop()
                await asyncio.sleep(0.3)
            except Exception as exc:  # pragma: no cover - diagnostics only
                if os.environ.get("NODRIVER_DEBUG"):
                    print(f"ua override failed: {exc}", file=sys.stderr)
            return True


SESSION = BrowserSession()


async def evaluate(tab: Any, expression: str) -> Any:
    return text_result(await tab.evaluate(expression, return_by_value=True))


async def wait_ready(tab: Any) -> None:
    deadline = asyncio.get_running_loop().time() + NAV_TIMEOUT
    while asyncio.get_running_loop().time() < deadline:
        try:
            state = await evaluate(tab, "document.readyState")
        except Exception:
            state = None
        if state in {"interactive", "complete"}:
            await asyncio.sleep(random.uniform(0.15, 0.35))
            return
        await asyncio.sleep(0.15)
    raise ToolFailure(f"page did not become ready within {NAV_TIMEOUT:.0f}s")


async def navigate(url: str, profile_dir: str | None = None) -> Any:
    """Navigate the persistent tab. The caller holds SESSION.lock."""
    tab = await SESSION.ensure(profile_dir)
    await tab.get(normalized_url(url))
    await wait_ready(tab)
    return SESSION.tab


async def enable_page(tab: Any) -> None:
    """Page.enable is required before captureScreenshot on a fresh target."""
    if getattr(tab, "_mcp_page_enabled", False):
        return
    try:
        await tab.send(cdp.page.enable())
    except Exception:
        return
    try:
        tab._mcp_page_enabled = True
    except Exception:
        pass


async def page_state(tab: Any) -> dict[str, Any]:
    try:
        url = await evaluate(tab, "location.href")
        title = await evaluate(tab, "document.title")
    except Exception:
        url, title = None, None
    return {"url": url, "title": title}


async def select(tab: Any, selector: str, timeout: float = 10) -> Any:
    selector = (selector or "").strip()
    if not selector:
        raise ToolFailure("selector is empty")
    try:
        element = await tab.select(selector, timeout=timeout)
    except Exception:
        element = None
    if element is None:
        raise ToolFailure(f"selector not found: {selector}")
    return element


async def screenshot(tab: Any, path: str | None) -> dict[str, Any]:
    out_dir = os.environ.get("KUDETA_BROWSER_OUTPUT_DIR", "").strip()
    if out_dir:
        root = Path(out_dir).expanduser().resolve()
        if path:
            requested = Path(path).expanduser()
            candidate = (requested if requested.is_absolute() else root / requested).resolve()
            if candidate.is_relative_to(root):
                target = candidate
            else:
                name = requested.name
                if not name or name in {".", ".."}:
                    raise ToolFailure("invalid screenshot path")
                target = root / name
        else:
            target = root / f"{time.time_ns()}.png"
    elif path:
        target = Path(path).expanduser()
        if not target.is_absolute():
            target = Path.cwd() / target
    else:
        target = shots_root() / f"{time.time_ns()}.png"
    fmt = "jpeg" if target.suffix.lower() in {".jpg", ".jpeg"} else "png"
    if not target.suffix:
        target = target.with_suffix(".png")
    target.parent.mkdir(parents=True, exist_ok=True)
    await enable_page(tab)
    saved = await tab.save_screenshot(str(target), format=fmt)
    final = Path(saved) if saved else target
    return {"path": str(final), "bytes": final.stat().st_size if final.is_file() else None}


# --------------------------------------------------------------------------
# MCP server

mcp = _MCPServer(
    "nodriver",
    instructions=(
        "Drive a real Chrome over CDP with nodriver. Use for challenge pages "
        "(Cloudflare, hCaptcha interstitials) where a Playwright control plane is "
        "detected. Call browser_start once; the same tab is reused afterward so "
        "clearance cookies survive navigation."
    ),
)


@mcp.tool()
async def browser_start(url: str, profile_dir: str | None = None) -> str:
    """Open a URL in the persistent tab and return title, url and a screenshot path.

    Starts Chrome (headless by default) on first use; later calls navigate the
    same tab.
    profile_dir pins a Chrome profile (default: a per-process dir under the data
    root), so a stable profile keeps cookies across server restarts.
    """
    try:
        async with SESSION.lock:
            tab = await navigate(url, profile_dir)
            state = await page_state(tab)
            shot: dict[str, Any]
            try:
                shot = await screenshot(tab, None)
            except Exception as exc:
                shot = {"path": None, "error": f"{type(exc).__name__}: {exc}"}
            return compact(
                {
                    "ok": True,
                    "url": state["url"],
                    "title": state["title"],
                    "screenshot": shot.get("path"),
                    "screenshot_bytes": shot.get("bytes"),
                    "screenshot_error": shot.get("error"),
                    "headless": SESSION.headless,
                    "profile": str(SESSION.profile) if SESSION.profile else None,
                }
            )
    except Exception as exc:
        return error_result(exc)


@mcp.tool()
async def browser_text(selector: str | None = None) -> str:
    """Return visible page text, or the text of one CSS selector.

    Without a selector the whole body innerText is returned (capped at 60k
    characters, with a truncated flag).
    """
    try:
        async with SESSION.lock:
            tab = await SESSION.ensure()
            state = await page_state(tab)
            if selector and selector.strip():
                element = await select(tab, selector)
                value = element.text_all or ""
                source = "selector"
            else:
                value = await evaluate(tab, "document.body ? document.body.innerText : ''")
                value = "" if value is None else str(value)
                source = "body"
            truncated = len(value) > MAX_TEXT
            return compact(
                {
                    "ok": True,
                    "source": source,
                    "selector": selector,
                    "url": state["url"],
                    "title": state["title"],
                    "chars": len(value),
                    "truncated": truncated,
                    "text": value[:MAX_TEXT],
                }
            )
    except Exception as exc:
        return error_result(exc)


@mcp.tool()
async def browser_click(selector: str) -> str:
    """Click the first element matching a CSS selector."""
    try:
        async with SESSION.lock:
            tab = await SESSION.ensure()
            element = await select(tab, selector)
            try:
                await element.scroll_into_view()
            except Exception as exc:  # pragma: no cover - diagnostics only
                if os.environ.get("NODRIVER_DEBUG"):
                    print(f"ua override failed: {exc}", file=sys.stderr)
            await asyncio.sleep(random.uniform(0.08, 0.2))
            await element.click()
            await asyncio.sleep(random.uniform(0.2, 0.5))
            state = await page_state(tab)
            return compact(
                {"ok": True, "selector": selector, "url": state["url"], "title": state["title"]}
            )
    except Exception as exc:
        return error_result(exc)


@mcp.tool()
async def browser_fill(selector: str, value: str) -> str:
    """Clear a field and type into it with human per-character delays."""
    try:
        async with SESSION.lock:
            tab = await SESSION.ensure()
            element = await select(tab, selector)
            try:
                await element.scroll_into_view()
            except Exception as exc:  # pragma: no cover - diagnostics only
                if os.environ.get("NODRIVER_DEBUG"):
                    print(f"ua override failed: {exc}", file=sys.stderr)
            await element.clear_input()
            await asyncio.sleep(random.uniform(0.15, 0.35))
            for char in value:
                await element.send_keys(char)
                await asyncio.sleep(random.uniform(0.03, 0.12))
            await asyncio.sleep(random.uniform(0.15, 0.3))
            return compact(
                {"ok": True, "selector": selector, "chars": len(value), "value": value}
            )
    except Exception as exc:
        return error_result(exc)


@mcp.tool()
async def browser_screenshot(path: str | None = None) -> str:
    """Save a screenshot of the current tab and return its path.

    A relative path resolves against the server working directory; the default
    goes to <data root>/browser-screenshots/.
    """
    try:
        async with SESSION.lock:
            tab = await SESSION.ensure()
            shot = await screenshot(tab, path)
            state = await page_state(tab)
            return compact(
                {"ok": True, "path": shot["path"], "bytes": shot["bytes"], "url": state["url"]}
            )
    except Exception as exc:
        return error_result(exc)


@mcp.tool()
async def browser_close() -> str:
    """Close the browser. Safe to call repeatedly; the next start relaunches it."""
    try:
        closed = await SESSION.close()
        return compact({"ok": True, "closed": closed})
    except Exception as exc:
        return error_result(exc)


# --------------------------------------------------------------------------
# entry points


async def serve() -> None:
    try:
        await mcp.run_stdio_async()
    finally:
        await SESSION.close()


async def selftest() -> dict[str, Any]:
    """Exercise the same launch path the MCP tools use, then report the UA."""
    profile = Path(tempfile.mkdtemp(prefix="nodriver-selftest-"))
    try:
        await asyncio.wait_for(SESSION.ensure(str(profile)), timeout=70)
        tab = SESSION.tab
        await asyncio.sleep(0.2)
        webdriver = await evaluate(tab, "navigator.webdriver")
        ua = await evaluate(tab, "navigator.userAgent")
        tz = await evaluate(tab, "Intl.DateTimeFormat().resolvedOptions().timeZone")
        plat = await evaluate(tab, "navigator.platform")
        await enable_page(tab)
        shot = await asyncio.wait_for(
            tab.save_screenshot(str(profile / "selftest.png"), format="png"), 20
        )
        return {
            "ok": webdriver is False and "HeadlessChrome" not in ua,
            "navigator.webdriver": webdriver,
            "user_agent": ua,
            "timezone": tz,
            "platform": plat,
            "chrome": SESSION.executable,
            "url": await evaluate(tab, "location.href"),
            "screenshot": shot,
            "screenshot_bytes": Path(shot).stat().st_size,
        }
    finally:
        await SESSION.close()


def main() -> None:
    parser = argparse.ArgumentParser(description="nodriver MCP server")
    parser.add_argument("--selftest", action="store_true", help="headless smoke check")
    options = parser.parse_args()
    if options.selftest:
        try:
            result = asyncio.run(selftest())
        except Exception as exc:
            print(compact({"ok": False, "error": f"{type(exc).__name__}: {exc}"}))
            sys.stdout.flush()
            os._exit(1)
        print(compact(result))
        sys.stdout.flush()
        os._exit(0 if result["ok"] else 1)
    asyncio.run(serve())


if __name__ == "__main__":
    main()
