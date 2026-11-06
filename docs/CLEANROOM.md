# Clean-room independence ledger

Goal: replace every AGPL-inherited file with an original KUDETA implementation, so
the repository can ship under `LICENSE` (MIT-style) alone.

This is not a cosmetic rewrite. Method per package:

1. **Spec first** — `docs/cleanroom/<pkg>.md` states the exported API, semantics,
   error shapes, wire/file formats and invariants. Written by reading behavior
   (tests and call sites), not by transcribing comments.
2. **Fresh implementation** — code authored against the spec, exported identifiers
   kept stable so callers do not change. New files carry
   `SPDX-License-Identifier: MIT`.
3. **Behavior tests** — tests re-authored from the spec, not copied.
4. **Gate** — `go build ./...` plus package tests green; old code deleted.

Clean-room is honest only if the order holds. A file that was "edited" stays in
the inherited column until it is rewritten this way.

## Baseline (2026-11-01)

- Total Go files: 454. Written for KUDETA before this effort: 10 (2.2%) —
  `scope/`, `stealth/`, `agent/untrusted*`, `server/auth_totp*`,
  `server/task_scope_api*`, `guard/scope_test.go`.
- Everything else: inherited from the KUDETA forks and **not** independent yet.
- Non-Go own assets are already clear: `deploy/opsec/*`, `deploy/arsenal/*`,
  `deploy/c2/*`, `tools/nodriver-mcp/*`, `deploy/impersonate/*`, skills we wrote.

## Ledger

| Package | Files | State |
|---|---:|---|
| scope, stealth, agent/untrusted, server/auth_totp, server/task_scope_api | 10 | owned |
| guard, intercept | 13 | **done** |
| report, mcphttp | 6 | **done** |
| evidence, llmrec | 8 | **done** |
| config, selfupdate | 12 | **done** |
| enrich | 1 | **done** |
| llmpool | 6 | **done** |
| sidequestion | 7 | **done** |
| notify | 32 | in progress |
| traffic | 12 | **done** |
| db | 100 | **done** |
| cmd/kudeta | 2 | **done** |
| agent | 50 | wave 3 |
| server | 100+ | wave 3 |
| web (UI) | 200+ | wave 4 |

Percentages move only when a row lands green with old files deleted. Current: computed by `scripts/cleanroom-status.sh`.
| web | 214 | **done** |

UI primitives under `web/src/components/ui/` are stock shadcn/ui (MIT) with an SPDX header added; they are vendored, not KUDETA-derived.
