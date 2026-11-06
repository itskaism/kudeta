---
name: arsenal
description: Invoke when a phase needs a fixed recon/vuln pipeline instead of a hand-built command chain.
---

# arsenal — fixed pipelines, JSON results

Run `arsenal doctor` first: it probes every binary these pipelines use and exits
non-zero with the missing names. Actions also preflight their own tools, so a gap
is an error naming the binary instead of a silently skipped stage. `--json` gives
machine-readable doctor output.

Use `arsenal` when the phase is a known shape (ports, web crawl, nuclei, secrets,
binary, APK, AD, cloud, OSINT). It runs a pinned tool chain with per-tool
timeouts, one global rate limiter and a profile, writes artifacts under
`$KUDETA_DATA_DIR/arsenal/<run-id>/`, and prints one JSON summary with
`run_id`, `action`, `target`, `profile`, `out`, per-tool `results` and `scope`
decision. Read the summary and the artifact paths; do not re-run the raw tools.

```
arsenal doctor                     # required before any action; exit 1 lists missing tools
arsenal evade   <url>            # edge fingerprint + tamper chain (run first on a defended target)
arsenal ports   <host>            --profile stealth
arsenal recon-web <url>           --profile normal
arsenal web     <url>             --profile normal
arsenal vuln    <url> [--severity high,critical]
arsenal secrets <url-or-repo>
arsenal binary  <path>
arsenal apk     <path.apk>
arsenal exploit <url> [--cve CVE-...]
arsenal scope   <path-to-scope.yaml>
```

- **Profiles**: `stealth` (6 rps, top-200, randomized 0.4–2 s gaps — the default),
  `safe` (5 rps, top-100), `normal` (25 rps), `aggressive` (100 rps, all ports).
  The ffuf pass shuffles its wordlist, because alphabetical order is a scanner tell.
- **Evasion**: `arsenal evade` runs wafw00f, probes HTTP/2 and, if the URL has a
  parameter, runs sqlmap with a tamper chain chosen from the detected WAF. Plain
  `vuln` uses the sqlmap default.
- **Scope**: pass `--scope scope.yaml` (pscu-style `scope.assets`, `rps`,
  exclusions). Without it the run is marked `unscoped`. The platform guard is the
  hard boundary; arsenal's own check only avoids wasted probes.
- **Rate**: it self-throttles, so a big target does not earn a WAF ban. For a
  second pass raise the profile, do not run two aggressive scans at once.
- **Artifacts**: `nmap.xml`, `katana.jsonl`, `nuclei.jsonl`, `summary.json`.
  Cite the run_id in facts; attach the artifact path as finding evidence.

Do not invent new pipelines inside the skill. If a needed tool is missing from an
action, run it directly with Bash and record why.
