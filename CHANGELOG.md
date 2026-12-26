# Changelog

All notable changes to Kudeta are recorded here. The project starts its own
history at 1.0.0.

## Unreleased

## [1.1.0] - 2026-12-26

### Security

- **Credential & secret hardening**: pin origin and proxy for stored LLM API keys and OAuth credentials on `/api/llm/models` and `/api/llm/test`, refuse cross-origin redirects, and scrub startup secret environment variables (`server/llm_key_pin.go`). Upgrade secret encryption to row-bound AES-256-GCM AAD (`enc:v2:` across `llm_profiles`, `llm_oauth_accounts`, `llm_oauth_pool_accounts`, and `task_credentials`) with atomic transactional `SaveProfile` and one-shot startup migration (`secrets_aad_upgrade_v2`) from `enc:v1:`.
- **Unified SSRF & egress boundaries**: block IPv6 transition/metadata addresses (6to4 `2002::/16`, Teredo `2001::/32`, SIIT `::ffff:0:0:0/96`, AWS IPv6 IMDS `fd00:ec2::254`, NAT64 `64:ff9b::/96`), CGNAT (`100.64.0.0/10`), and special-use ranges (`0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, `240.0.0.0/4`) uniformly across `egress`, `server/execution_boundary.go`, `server/traffic_replay.go`, and `notify`. Block internal Docker control-plane peers (`edge`, `socks`, `postgres`, `impersonate`, `oob:8443`) and fail-close `OOB_TOKEN` in `deploy/compose.hardened.yml`.
- **Workspace & sandbox confinement**: enforce symlink-safe `os.Root` containment (40-hop dangling symlink resolution in `workspacepath`), case-insensitive fail-closed JSON key confinement in `agent/workspace_guard.go`, `PYTHONSAFEPATH=1` in container images, `kudeta-files --serve` persistent offline NDJSON sandbox daemon, and canonicalized tool names in `intercept` and `guard` with `Monitor` enabled by default.
- **Durable global Emergency Stop**: add persisted `GET/POST /api/system/emergency-stop` and `POST /api/system/emergency-resume` freezing tools, pausing active tasks, cancelling live chats, and gating queued promotions, triggers, retests, traffic replay, and custom tool tests across restarts (`423 Locked`), with global topbar and task-detail controls.
- **Egress-boundary credential expansion & RBAC**: expand `{{KUDETA_CRED:domain/username}}` HTTP headers only at the egress boundary for matching hosts without logging raw secrets; authorize non-admin task owners for `POST /api/traffic/replay`, `GET /api/traffic/passive`, and `POST /api/traffic/diff-identity`; isolate auth rate-limit buckets behind Caddy via trusted `X-Forwarded-For`; require `setup_token` on `/setup` and persist `KUDETA_JWT_KEY`.
- **Supply-chain & dependency upgrades**: require Go `1.26.12` (digest-pinned Docker builder stages), upgrade `golang.org/x/net` (`v0.64.0`) and `x/crypto` (`v0.60.0`) to clear `govulncheck`, move CI and Dockerfiles to Node 24 LTS + GitHub Actions v7/v8, add `npm audit --audit-level=high`, and clear all high-severity npm advisories (including `es-toolkit` `GHSA-mc5p-3gj7-h877`).

### Added

- **Multi-provider LLM auth & OAuth pool (`llmauth/`, `llmpool/`)**: searchable catalog of 99 providers across OAuth 2.0 PKCE, Device-Code, API-key presets, local keyless, and gateway bridges; automatic loopback callback capture; multi-account OAuth pool rotation with session affinity, HTTP 429/401/402 failover, per-account cooldowns, `/api/llm/discover-local`, and per-profile in-flight `max_concurrency` caps.
- **Headless CI scanning & reporting**: add `kudeta scan` CLI subcommand (`cmd/kudeta/scan.go`) with `--fail-on` severity exit gates and direct `--sarif`, `--html`, and `--json` export; add **SARIF 2.1.0** (`report/sarif.go`) and self-contained print-to-PDF **HTML** executive reports (`report/html.go`); add FIRST **CVSS 4.0** Base Score calculator (`web/src/lib/cvss4.ts`) and structured `cvss_vector`/`cvss_score`/`cwe_id` persistence.
- **Traffic workbench & interoperability**: add zero-packet passive scanner (`GET /api/traffic/passive` + `traffic_passive_scan` tool), task-scoped HTTP Repeater (`POST /api/traffic/replay`), side-by-side HTTP Comparer with deterministic cross-identity response diffing (`POST /api/traffic/diff-identity`), HAR 1.2 import and redacted task-scoped export (`?redact=1`), and standalone read-only stdio MCP server (`cmd/kudeta-mcp-server`).
- **Governance, audit & observability**: add persistent bounded `audit_events` (`GET /api/system/audit-events`), non-secret configuration snapshot export/import (`/api/system/config-snapshot`), and Prometheus operational telemetry (`GET /api/system/metrics`, including per-role LLM call and tool execution duration histograms).
- **Multi-agent runtime & continuity**: upgrade `Norma` to `v0.4.14`; add OMP-style peer IRC (`list_agents`, `agent://<name>` addressing, `await_agents` batch barriers, `/api/tasks/{id}/agents/{agentID}/control`), live streaming `Bash` stdout/stderr progress in `Transcript`, built-in `compactor` role and Role model routing matrix, deterministic 0-token auto-checkpoints for exhausted intents, stagnant HTTP loop preemption in both `traffic` and `egress.Gateway`, separate `worker`/`reserved` Browser-MCP slot pools, `proof_bound` vs `baseline_only` evidence tracking with `Proof basis`/`Counterevidence` retest badges, multimodal `inspect_image` vision tool, and per-task USD/token budget caps with cache-hit and per-role spend breakdown (`GET /api/tasks/{id}/usage-breakdown`).
- **Web research & isolated browser automation**: upgrade `WebFetch` (Markdown conversion, HTML recon, cookie jar, PDF/image handling, bot-wall detection), multi-provider `web_search` fallback chain (`brave-free`, `tavily`, `deepseek`, `ddgs`, `searxng`, keyless `public` meta-search), and isolated bubblewrap Chromium/nodriver automation with ARIA compaction.
- **Anti Slop v4.1.6 prose discipline**: enforce runtime prose contract (`antislop_responses`, enabled by default) paired with `skills/antislop/` and bundled `.agents/skills/` contributor skills.

### Changed

- **Unified console workspace & branding**: adopt Sayatan geometric K brand mark across `assets/brand/`, `README.md`, and web console; unify Sessions + Settings workspace with collapsible left navigation, live task SSE (`taskEventHub`), inline artifact/image inspection, `@tanstack/react-virtual` virtualization on Transcript and Traffic, and refreshed populated Console Preview captures (`acme.example`).
- **Whole-stack throughput & storage efficiency**: immutable static system prompts with moving Anthropic prompt-cache breakpoints, streaming egress forwarding (`io.TeeReader` + `Flusher`), async batched SQLite `traffic.db` commits with retention pruning, PostgreSQL hot/covering indexes + `schema_digest`/`catalog_seed_digest` fast boot, memoized Brotli + gzip embedded UI assets, and deduplicated single-Chromium `Dockerfile` + `Dockerfile.slim`.
- **Local developer scripts**: auto-build companion Linux helpers (`kudeta-egress-relay`, `kudeta-files`) and `kudeta-mcp-server` into `.bin/` in `install.sh`, `update.sh`, and `dev.sh`, and expose `.bin/` automatically in `start.sh`.

### Fixed

- Fix `logSinkT` send-on-closed-channel panic, `Task.LLMProfileIDs` rotation race, `await_agents` worker-pool deadlocks, egress `Observe` EOF race, `applyRoleEffort` wrapper unwrapping, `db/asset_dsl.go` `technology!=`/`ILIKE` escaping, true `ContentLength` recording above 1 MiB, positive notification filter ID validation, and startup `PingContext` 15s bound.
- Fix `kudeta scan` pagination, atomic `authorized_scope`, comment-line scope parsing, `paused` fast-fail, `0600` export permissions, and direct `exec` in `start.sh` so CI exit codes propagate cleanly.
- Fix finding detail `CVSS 4.0 Base Score` right-edge grid overflow, Traffic `Passive findings` column text overlap, WCAG AA contrast across light/dark badges, mobile sheet/tab overflows, and stale polling across task detail and dashboard.

## [1.0.0] - 2026-11-06

### Added

- Autonomous engagement engine: planner, named workers, independent retester and reporter over a persistent exploration graph.
- Program-verified scope guard on every network-reaching call, with per-IP resolution checks and a fail-closed executor.
- Evidence-bound findings: SHA-256 request/response snapshots, version CAS, retest lifecycle and a report that refuses stale proof.
- Isolated executor namespaces, durable agent mailboxes with acknowledgements, delegation depth limits and operator ownership.
- Detection export (Sigma, Suricata, ATT&CK layer, MISP) and a 64-binary offensive arsenal.

### Security

- Authorized-scope edits now reach the pinned policy instead of being ignored.
- Loopback transport is admitted, unexpanded shell variables no longer count as hosts, and an explicit `--proxy` no longer costs a denial.
- Workers keep their own write-back tools; requested `Grep`/`Glob` survive tool filtering.
- The relay accepts origin-form requests and falls back once to approved direct egress when the configured proxy is unreachable.
- Direct deployments no longer log a false pool-refresh failure.

### Changed

- Project renamed to Kudeta with its own module path, binaries, environment prefix, image and licence (AGPL-3.0-or-later).
