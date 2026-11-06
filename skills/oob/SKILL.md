---
name: oob
description: Invoke for any blind bug (SSRF, XXE, blind SQLi/RCE, log4shell) where the proof never comes back in the response.
---

# Out-of-band proof

A blind bug without a callback is a guess. One listener per engagement, started
before the first payload.

```
opsec-oob start        # prints a unique hostname, e.g. abc123.oast.pro
opsec-oob url          # the hostname again
opsec-oob poll         # JSON interactions since start (DNS, HTTP, SMTP)
opsec-oob stop         # at the end
```

## Use

- Embed the **unique** hostname (not a shared one) in the payload, and put the
  parameter path in the subdomain or a query string:
  `http://<host>/x?t=ssrf-<param>` so you can tell two payloads apart.
- Start it once and reuse it; each start is a new hostname and breaks earlier
  payloads.
- DNS-only callback proves reachability; HTTP callback adds method/headers. Poll
  both and record the raw JSON in the fact.
- Stop it when the engagement ends; a live listener is a loose end.

## Judgment

- A callback after 10 minutes is still evidence; poll before declaring a dead end.
- Interactsh is public infrastructure: a WAF may allow the DNS but block the HTTP
  fetch. Distinguish "target egressed" from "interactsh unreachable" by calling the
  URL from this box once.
- For a callback that must survive a reboot, note it in the fact with the hostname
  and timestamp — a stopped listener cannot prove the bug again.
