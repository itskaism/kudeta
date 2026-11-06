---
name: opsec-evasive
description: Invoke before touching a defended target, or when requests start getting 403/429/challenges.
---

# OPSEC and evasion

Detectors score four things: **identity consistency**, **transport**, **cadence**
and **path choice**. The platform already handles identity (sticky per host) and
transport (browser TLS via curl-impersonate); this skill is about not breaking them.

## Rules

1. **One identity per host.** `curl` is a shim: it assigns the UA, `Accept-Language`
   and, if a proxy pool is set, a **sticky proxy by host hash**. Do not override
   `-A` unless you have a reason. Do not mix `curl` and `wget` and Playwright on the
   same host in the same minute.
2. **JS-heavy target → patched browser.** If the response has a challenge or the app is
   a SPA, stop curling and use Playwright (`@playwright/mcp`), which is a patched
   Chromium (no `navigator.webdriver`, fewer CDP tells) with a desktop viewport and
   a timezone/locale set to match the pool region, not the container's UTC.
3. **Speak HTTP the way the browser would.** `--http2` unless the edge rejects it;
   keep `Accept`, `Referer` on follow-ups, do not send `X-Forwarded-For` or
   scanner headers nobody asked for.
4. **Cadence.** Small jitter is automatic; still avoid tight loops. A confirmed path
   may take 3 requests, not 300. Between phases let a pause pass.
5. **Path choice.** Hit `/`, then links the app itself publishes, then `robots.txt`,
   `sitemap.xml`, `/.well-known/`, before any wordlist. Fuzz with `--profile stealth`,
   which shuffles the list (alphabetical order is a scanner tell).
6. **Error reading.** WAF 403 with an HTML body ≠ missing path ≠ app 403. Check the
   `Server`/`cf-ray`/cookie names before concluding the route is dead.

## Burn and canary

- A 403/429 with edge markers makes the shim **burn that egress for the host for
  30 minutes** and the next call takes the next pool slot. Do not re-hit the same
  address; if the whole pool is burned, go browser or wait.
- `arsenal canary` shows what the target's edge will actually see (JA3/JA4, exit
  IP, headers). Run it once per engagement and after any pool change.

## Free pool

No budget? `opsec-pool-refresh --socks-only` builds one from public lists and keeps
only proxies that answer with a different exit IP. Refresh before each engagement;
they die within hours and are datacenter ASN — good for plain rate limits, not for
bot management.

The platform also refreshes the stored pool itself every
`opsec_pool_refresh_hours` (default 6, `0` disables) and re-applies it; keep the
cron only if you already own one. Every pool line becomes part of a `random_chain`
with two hops (one when the pool holds a single line), so keep the list populated —
a one-line pool is a single point of failure.

`opsec-check` fetches an IP echo direct and through every pool entry and fails any
proxy that returns the direct address. Run it once per engagement, and again after
touching the pool. Strict mode means a public host with no proxy is refused, not
sent direct — and it covers the scanner wrappers, not just `curl`:
`nmap`, `masscan`, `subfinder`, `katana`, `gobuster`, `netexec`, `nxc`,
`whatweb`, `dnsrecon`, `wafw00f` and `impacket-smbclient` exit 7 with a
`strict egress, no proxy pool configured` message before they run. If
`proxychains4` is missing they keep the same fail-closed behavior instead of
falling back to direct; set `OPSEC_STRICT=0` only when a direct address is
acceptable.

## Verify the egress first

`opsec-check` fetches an IP echo direct and through every pool entry and fails any
proxy that returns the direct address. Run it once per engagement, and again after
touching the pool. Strict mode refuses a public host with no proxy at all: the
`curl` shim and the scanner wrappers exit 7 before touching the network.

## When challenged

- Detect the edge once: `arsenal evade <url>` (wafw00f + transport probe, then the
  tamper chain it selected).
- Cloudflare/Imperva: browser first, then same-session curl. IP reputation is
  probably the cause; switch proxy pool before switching payloads.
- 429: honour `Retry-After`, then halve the rate rather than retrying immediately.
- CAPTCHA: `ask_operator` — do not burn turns guessing.

## Do not

- Do not enable the `aggressive` profile against a WAF'd target on a first pass.
- Do not rotate UA mid-session to "look random"; consistency beats variety.
- Do not blind-fuzz extensions you have not seen in the stack.

## Scanner notes

- Under the pool, nmap must run a TCP connect scan (`-sT`); raw SYN leaves the hook.
- Non-curl tools retry dead exits up to `OPSEC_TRIES` (default 3), each attempt on a fresh random hop. `opsec_chain_len` is 1 by default because free-list members die; raise it only on a validated pool.
