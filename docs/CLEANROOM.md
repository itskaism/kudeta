# Behavior specifications

The files under `docs/cleanroom/` are per-package behavior specs. Each records
the exported API, semantics, error shapes, wire and file formats, and invariants
of one slice of the backend. They were written from observed behavior, tests and
call sites, and are kept as implementation references.

The directory name comes from the rewrite that produced them. They are
engineering notes, not an independence ledger; SPDX identifiers alone do not
measure how much code is original.

## Specs

| Area | Specs |
|---|---|
| Agent | `agent-finding`, `agent-loop`, `agent-prompt`, `agent-provider`, `agent-tools` |
| Server | `server-assets`, `server-auth`, `server-aux`, `server-chat`, `server-core`, `server-customtool`, `server-engine`, `server-findings`, `server-interceptsched`, `server-llm`, `server-orch` |
| Data | `db-assets-core`, `db-findings`, `db-foundation`, `db-graph`, `db-intercept`, `db-llm-config`, `db-misc`, `db-notify-side`, `db-tasks`, `db-usage` |
| Runtime | `config`, `cmd-main`, `evidence`, `guard`, `intercept`, `llmpool`, `llmrec`, `mcphttp`, `notify`, `report`, `selfupdate`, `sidequestion`, `traffic`, `enrich` |
| Web | `web-analysis`, `web-components`, `web-system` (the UI shell, styles and task views are specified under `web/docs/cleanroom/`) |

Go files carry `SPDX-License-Identifier: AGPL-3.0-or-later`. UI primitives under
`web/src/components/ui/` are vendored shadcn/ui (MIT) with their own headers.
