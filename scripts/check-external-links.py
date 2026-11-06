#!/usr/bin/env python3
"""Check that external links (http, https) in tracked Markdown are still alive.

The sibling `check-doc-links.py` only inspects in-repository links and anchors;
external URLs are out of its scope by design because network flakiness does not
belong in a merge gate. This script owns that separate check. External links in
the README, the defense guide and the detections README tell visitors and
defenders where to go (incident reporting at boho.or.kr, privacy.go.kr,
pipc.go.kr and fsec.or.kr, CISA KEV, OWASP, SigmaHQ, Suricata, MITRE, MISP, the
original demo at kudeta-demo.vercel.app, GitHub badges), and they rot silently
when a host moves or closes. Periodic manual runs catch that.

Which URLs are checked
- Every tracked `.md` is scanned, but URLs inside fenced code blocks (``` or
  ~~~) and inline code spans (`` `...` ``) are skipped. Those are command
  examples, setting values or quoted external assets (for example
  `id.redhaze.top` in the side-question validation notes), not references a
  reader follows.
- http and https addresses are collected from Markdown links and images
  (`[text](url)`, `![alt](url)`), autolinks (`<url>`) and bare URLs left in
  prose.
- Reserved and placeholder hosts are excluded: localhost, private and loopback
  IPs (127., 10., 192.168., 169.254., 172.16-31., 0.0.0.0, ::1), RFC 2606/6761
  reservations (example.com/org/net/edu, `*.example.*`, `.test`, `.invalid`,
  `.local`, `.tld`) and dotless non-FQDN names such as `target`.

How liveness is probed (MAINTAINING.md 8.2 in code)
Public agencies and security vendors reject HEAD requests and the default user
agent, or redirect repeatedly, so a naive probe calls healthy links broken. This
script therefore sends a **browser User-Agent, GET, and follows redirects**. It
classifies three ways.
- OK: the final status is 2xx or 3xx. The link is valid.
- RESTRICTED: 401, 403, 405, 429. The host is alive; only the probe method is
  blocked by server policy (bot protection, method rejection, rate limit).
  Reported, but not a failure.
- DOWN: 404, 410, 5xx (after retries), DNS/connect/timeout/SSL errors (after
  retries). Likely really broken.

Network errors, 5xx and 429 are retried with a small delay to separate a blip
from a real outage. Standard library only. The script GETs only reference URLs
that the **public documentation already points to**; it scans no target.

Known exceptions (allowlist)
A URL listed in `scripts/external-links-allowlist.txt` that comes back DOWN is
classified ALLOWED and does not affect the strict exit code. This transparently
records dead links inherited from upstream-preserved files we do not own and
cannot fix, so a periodic strict run does not stay red forever over them and
turns red only for **newly broken** links.

Running
- Default (report, exit 0): `python3 -I scripts/check-external-links.py`
- Periodic/release check, not a merge gate (red on a newly broken link):
  `--strict` (exit 1 when any non-allowlisted DOWN exists). RESTRICTED and
  ALLOWED never fail a strict run.
- Preview the extracted set without network calls: `--list` (prints URLs and
  their sources).
"""
import argparse
import http.client
import os
import re
import socket
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.request
from collections import defaultdict
from urllib.parse import urlsplit

# [text](url) body links (not images) and ![alt](url) images. The path runs to
# whitespace or the closing parenthesis.
MD_LINK = re.compile(r"(?<!\!)\[[^\]]*\]\(([^)\s]+)")
MD_IMAGE = re.compile(r"!\[[^\]]*\]\(([^)\s]+)")
# <https://...> autolinks.
AUTOLINK = re.compile(r"<(https?://[^>\s]+)>")
# Bare URL in prose. Trailing punctuation is stripped below.
BARE_URL = re.compile(r"https?://[^\s)>\]\"'`]+")
# Inline code span `...` (single backtick); blanked before extraction.
INLINE_CODE = re.compile(r"`[^`]*`")
# Punctuation commonly trailing a prose URL.
TRAILING_PUNCT = ".,;:!?\"'»)]}>"

# Private/loopback/link-local IPv4 ranges (172.16-31. is a separate pattern).
PRIVATE_IPV4 = re.compile(r"^(127\.|10\.|192\.168\.|169\.254\.|0\.0\.0\.0$)")
PRIVATE_IPV4_172 = re.compile(r"^172\.(1[6-9]|2\d|3[01])\.")

BROWSER_UA = (
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36"
)

# Status codes meaning the host is alive but the probe method is blocked.
RESTRICTED_CODES = {401, 403, 405, 429}

ALLOWLIST_PATH = os.path.join("scripts", "external-links-allowlist.txt")


def load_allowlist(root: str) -> set:
    """Read known DOWN URLs we cannot fix (empty set when absent).

    One URL per line. `#` starts a comment; blank and comment-only lines are
    ignored.
    """
    path = os.path.join(root, ALLOWLIST_PATH)
    allow = set()
    if not os.path.exists(path):
        return allow
    with open(path, encoding="utf-8") as fh:
        for line in fh:
            line = line.split("#", 1)[0].strip()
            if line:
                allow.add(line)
    return allow


def strip_code(line: str) -> str:
    """Blank inline code spans outside fences (their URLs are not references)."""
    return INLINE_CODE.sub(" ", line)


def is_checkable(url: str) -> bool:
    """Drop reserved and placeholder hosts, keeping real external URLs."""
    parts = urlsplit(url)
    if parts.scheme not in ("http", "https"):
        return False
    host = parts.hostname
    if not host:
        return False
    host = host.lower()
    if host == "localhost" or host.endswith(".localhost"):
        return False
    if host == "::1":
        return False
    if PRIVATE_IPV4.match(host) or PRIVATE_IPV4_172.match(host):
        return False
    if host in ("example.com", "example.org", "example.net", "example.edu"):
        return False
    if host.endswith((".example.com", ".example.org", ".example.net", ".example")):
        return False
    if host.endswith((".test", ".invalid", ".local", ".localdomain", ".tld")):
        return False
    if "." not in host:  # dotless name, not an FQDN (for example target)
        return False
    return True


def extract(root: str, md_files: list) -> dict:
    """Build a dictionary of checkable external URL -> [(file, line), ...]."""
    found = defaultdict(list)
    for md in md_files:
        with open(os.path.join(root, md), encoding="utf-8", errors="ignore") as fh:
            lines = fh.readlines()
        in_fence = False
        for lineno, raw in enumerate(lines, 1):
            stripped = raw.lstrip()
            if stripped.startswith("```") or stripped.startswith("~~~"):
                in_fence = not in_fence
                continue
            if in_fence:
                continue
            line = strip_code(raw)
            candidates = []
            for pattern in (MD_LINK, MD_IMAGE, AUTOLINK):
                candidates.extend(m.group(1) for m in pattern.finditer(line))
            for m in BARE_URL.finditer(line):
                candidates.append(m.group(0).rstrip(TRAILING_PUNCT))
            for url in candidates:
                url = url.strip().rstrip(TRAILING_PUNCT)
                if is_checkable(url):
                    where = (md, lineno)
                    if where not in found[url]:
                        found[url].append(where)
    return found


def probe(url: str, timeout: float, retries: int, delay: float):
    """GET `url` with a browser UA and return (verdict, detail).

    The verdict is "OK", "RESTRICTED" or "DOWN". Network errors, 5xx and 429 are
    retried.
    """
    req = urllib.request.Request(
        url,
        method="GET",
        headers={
            "User-Agent": BROWSER_UA,
            "Accept": "*/*",
            "Accept-Language": "en-US,en;q=0.9",
        },
    )
    last = ""
    for attempt in range(retries + 1):
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                code = resp.getcode()
                if code in RESTRICTED_CODES:
                    return "RESTRICTED", f"HTTP {code}"
                return "OK", f"HTTP {code}"
        except urllib.error.HTTPError as exc:
            code = exc.code
            if code in RESTRICTED_CODES:
                return "RESTRICTED", f"HTTP {code}"
            if code >= 500 or code == 408:
                last = f"HTTP {code}"  # may be transient; retry
            else:
                return "DOWN", f"HTTP {code}"  # 404, 410: definitive
        except (
            urllib.error.URLError,
            http.client.HTTPException,
            ssl.SSLError,
            socket.timeout,
            ConnectionError,
            TimeoutError,
            OSError,
        ) as exc:
            reason = getattr(exc, "reason", exc)
            last = f"{type(exc).__name__}: {reason}"
        if attempt < retries:
            time.sleep(delay * (attempt + 1))
    return "DOWN", last


def main() -> int:
    ap = argparse.ArgumentParser(description="Check external links in tracked Markdown")
    ap.add_argument("--strict", action="store_true",
                    help="exit 1 on any DOWN (periodic/release check)")
    ap.add_argument("--list", action="store_true",
                    help="print the target URLs and sources without network calls")
    ap.add_argument("--timeout", type=float, default=15.0, help="request timeout in seconds")
    ap.add_argument("--retries", type=int, default=2, help="retries for network errors, 5xx and 429")
    ap.add_argument("--delay", type=float, default=0.5, help="base delay between calls and retries (seconds)")
    args = ap.parse_args()

    root = subprocess.check_output(
        ["git", "rev-parse", "--show-toplevel"], text=True
    ).strip()
    tracked = subprocess.check_output(["git", "ls-files"], cwd=root, text=True).splitlines()
    md_files = [
        f for f in tracked
        if f.endswith(".md") and os.path.exists(os.path.join(root, f))
    ]

    allow = load_allowlist(root)
    found = extract(root, md_files)
    urls = sorted(found)
    print(f"collected {len(urls)} external URLs to check from {len(md_files)} tracked Markdown files")

    if args.list:
        for url in urls:
            where = ", ".join(f"{f}:{ln}" for f, ln in found[url])
            tag = " [allowlist]" if url in allow else ""
            print(f"  {url}{tag}  ({where})")
        return 0

    results = {"OK": [], "RESTRICTED": [], "ALLOWED": [], "DOWN": []}
    for i, url in enumerate(urls):
        if i:
            time.sleep(args.delay)  # small gap between calls (sandbox throttling)
        verdict, detail = probe(url, args.timeout, args.retries, args.delay)
        if verdict == "DOWN" and url in allow:
            verdict = "ALLOWED"  # known inherited DOWN we cannot fix
        results[verdict].append((url, detail))
        print(f"  [{verdict:10}] {url} — {detail}")

    print(
        f"\nsummary: OK {len(results['OK'])} · RESTRICTED {len(results['RESTRICTED'])} · "
        f"ALLOWED {len(results['ALLOWED'])} · DOWN {len(results['DOWN'])}"
    )
    if results["RESTRICTED"]:
        print("RESTRICTED (host alive, probe blocked: not a broken link):")
        for url, detail in results["RESTRICTED"]:
            print(f"  {url} — {detail}")
    if results["ALLOWED"]:
        print("ALLOWED (known DOWN from the allowlist, excluded from strict):")
        for url, detail in results["ALLOWED"]:
            where = ", ".join(f"{f}:{ln}" for f, ln in found[url])
            print(f"  {url} — {detail}  (referenced by: {where})")
    if results["DOWN"]:
        print("DOWN (likely broken, verify):")
        for url, detail in results["DOWN"]:
            where = ", ".join(f"{f}:{ln}" for f, ln in found[url])
            print(f"  {url} — {detail}  (referenced by: {where})")

    if args.strict and results["DOWN"]:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
