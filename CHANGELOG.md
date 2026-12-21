# Changelog

All notable changes to Kudeta are recorded here. The project starts its own
history at 1.0.0.

## Unreleased

- Upgrade `WebFetch`, `web_search`, and isolated browser automation to OMP parity while preserving Kudeta's `authorized_scope` and bubblewrap boundaries: replace raw HTML `WebFetch` with clean full-page Markdown rendering, charset decoding, `extract` HTML recon, `raw` and line-range slicing, per-run origin-partitioned cookie jar, HTTPS-downgrade and cross-origin header stripping, JSON/image/PDF/binary handling, bot-wall detection, and SSRF-fenced public HTTPS fetch for unscoped chat when `web_search` is enabled; replace single-backend search with a multi-provider fallback chain (`brave-free`, `tavily`, `deepseek`, `ddgs`, and parallel keyless `public` meta-search across DuckDuckGo, Startpage, Mojeek, and HN), `StructuredQuery` operator parsing and `recency`, DDG `anomaly-modal` bot-wall detection, 5-minute 429 cooldowns, bounded TTL cache, and unified gateway probe parity; cache full MCP browser tool schemas in PostgreSQL, auto-recycle browser processes on 90s action timeouts, isolate `nodriver` inside bubblewrap with `/opt/kudeta-browser/chrome`, remove stale Chrome/140 UA pinning, add ARIA snapshot compaction, unified deltas, and `inspect_image` screenshot hints, and align `skills/web-browser/SKILL.md` and prompt defaults with the 3-tier research ladder.
- Fix P0/P1 backend, OAuth, SecOps, and console UX defects: eliminate `logSinkT` send-on-closed-channel panic with fixed circular buffer and batched DB inserts, fix `Task.LLMProfileIDs` rotation race, attach `WithAwaitWake` and event-driven runtime wakes across MainAgent/Planner/Workers, persist `TodoStore` across agents (`agent_todos`), add `POST /api/tasks/{id}/agents/{agentID}/control` (`pause`/`stop`/`steer`), keep AI-spawned scope-less tasks paused with suggested allow rules and support `auto_resume` on `PUT /api/tasks/{id}/authorized-scope`, include vision `usage` tokens and per-profile `llm_usage` pricing in budget enforcement and cancel/block `MainAgent` on `budget_exceeded`, add `KUDETA_JWT_KEY` persistence and 2 MiB JSON body caps, fix OAuth refresh-failure and immediate 429 failover with persisted cooldowns, `ForceRefresh` serialization, atomic disconnect, and `VisionClient` + effort-override failover/rate-limit sharing, block Docker control-plane peers (`edge`, `socks`, `postgres`, `impersonate`), fix `deploy/backup.sh` cron syntax and `secret.key` verification, reorder `Dockerfile` binary copy for layer caching, add 1-click scope approval banners and target auto-detection in Chat/Task Detail/CreateTaskSheet, fix Inspector transcript routing/atomic URL tabs/Radix keyboard tabs, Chat draft/attachment/cross-tab races, fail-closed LLM retry policy, light-mode badge contrast, OAuth expiry countdown, frozen Traffic delete targets, responsive mobile pagination, single sidebar `aria-current`, SearchDialog taxonomy, and cut idle polling across task detail and dashboard.

- Fix P0/P1 runtime, auth, coordination, and UX defects and optimize database/frontend efficiency: wire `CredentialPool.WrapTransport` for real HTTP 429/402 multi-account OAuth failover with per-account `APIEndpoint` rewriting and race-safe clock reads; isolate `effortProviderCache` per profile while preserving `llmrec.Wrap` and custom OAuth `client_id` refresh; detect Docker loopback OAuth limits cleanly; fix non-admin `GET /api/sessions` RBAC and conversation scoping; replace per-tab SSE polling with a shared per-task `taskEventHub` plus cached `runtimeToolCatalogue`, `ReadAt`+SHA-256-cached artifact slicing, partial PG indexes, and slim session metrics; eliminate `await_agent`/`await_agents` worker-pool deadlocks, out-of-order receipt cursor skips, and missed `idle`/`Stop`/`MainAgent` wakes; normalize `chatUpload` `active` task IDs and wire workspace-aware `inspect_image` with usage billing; fix host `opsec-pool-refresh` offline env, date-precision `nowStr()` prompt cache stability, and `Compactor.major` digest ordering; unify `/chat` and task workspace framing, add `authorized_scope` to `CreateTaskSheet`, merge Inspector agent controls (`Open transcript`, pause, `/btw`) with `@container` responsive grids, lazy-load Inspector tabs, surface inline pending question/approval banners, show `gateway_bridge` setup guidance and OAuth poll retry recovery, make mobile hub nav horizontally scrollable, stop background/duplicate polling and idle re-renders, and remove 19 dead UI files plus unused `simple-icons`.
- Complete real-time workspace telemetry, artifact/attachment inspection, and newbie-friendly console polish: add live task SSE (`GET /api/tasks/{id}/events`), symlink-safe paginated spilled-artifact reading (`GET /api/tasks/{id}/artifacts/{name}`), MIME-safe chat attachment serving (`GET /api/chat/attachment`), per-task budget and cache hit-rate controls (`TaskBudgetCard`), inline artifact/image preview (`ArtifactViewerSheet`, `AttachmentThumb`), automatic loopback OAuth callback polling and multi-account OAuth pool management UI, LRU in-memory session drafts cleared on sign-out, auto-selected chat default agent with onboarding guidance, progressive-disclosure task creation, and modular Go splits across `server/` and `agent/`.
- Unify the console into an OMP-style single workspace: collapse primary navigation to `Sessions` + `Settings` (with secondary `All records` and 4-group `Settings` sub-nav preserving all 25 URLs), unify standalone conversations and tasks in one left rail (`GET /api/sessions`), replace the 11-tab task wall with a calm conversation stage + collapsible right Inspector (live Agent Hub, chronological task-wide IRC timeline via `GET /api/tasks/{id}/messages`, Evidence, and Context), isolate drafts per owner/chapter, and surface missing `authorized_scope` inline.
- Upgrade multi-agent collaboration to OMP-style peer IRC and delegation: add `list_agents`, name/prefix/broadcast addressing (`agent://<name>`, `all`) on `send_agent_message` and `await_agent`/`await_agents`, grant `MainAgent` a durable `RuntimeActor` identity with direct `spawn_agent`/mailbox/await tools, stop wrapping KUDETA's own platform control refusals as untrusted target content, enrich `get_task_graph` with scope/question/paused-worker status, and rate-limit/back off `workerLoop` claims on slot caps.
- Enforce Anti Slop v4.1.2 prose discipline across Kudeta's AI runtime (`agent/antislop.go`, `sidequestion/`, compaction, and image inspection; on by default via `antislop_responses` in System -> Settings), ship the built-in `skills/antislop/` runtime skill enabled by default for all built-in and newly created agents, and bundle the Anti Slop v4.1.2 contributor skill suite under `.agents/skills/` with root `AGENTS.md`.
- Upgrade all GitHub Actions workflows to official Node 24 releases (`checkout@v7`, `setup-go@v7`, `setup-node@v7`, `setup-python@v7`, `upload-artifact@v7`, `download-artifact@v8`, `docker/*`, `action-gh-release@v3`, `sbom-action@v0.24.4`), move Dockerfiles and CI off EOL Node 20 to Node 24 LTS, convert `web/vitest.config.mts` to native ESM, add `npm audit --audit-level=high` to CI, and patch all 26 npm vulnerabilities in `web/`.
- Adopt the Sayatan geometric K brand mark across `assets/brand/`, `README.md` (light/dark lockups), `web/src/app/icon.svg`, `favicon.ico`, the console sidebar, and `/login`.
- Harden console UI/UX across all 28 routes and 11 task tabs: eliminate cross-context state leaks (`CreateTaskSheet`, Skills/Workspace editors, Operators tokens, Findings by-asset), replace false empty/default states on load errors with inline retry, consolidate task detail polling onto one visibility-aware snapshot, preserve Logs events across pause/history loads, fix keyboard and mobile sheet overflows, bring all presets and status tokens to WCAG >= 4.5:1 contrast, split mock/XYFlow/Recharts bundles, expose honest local fonts, and give every route a unique title.
- Add loopback OAuth auto-callback capture, multi-account OAuth credential pool failover with session affinity and per-account rate-limit cooldown (`llm_oauth_pool_accounts`), and per-task USD/token budget caps with automatic `budget_exceeded` pause and prompt-cache hit-rate telemetry (`GET/PUT /api/tasks/{id}/budget`).
- Add multimodal image inspection (`agent.VisionClient` and read-only `inspect_image` tool) across Anthropic, OpenAI, Ollama, and OpenAI Responses wire formats with magic-byte, 5 MiB, and `os.Root` workspace containment checks.
- Add pooled HTTP gzip compression (with SSE pass-through), immutable cache headers and ETags for embedded frontend assets, HTTP server idle/header timeouts, PostgreSQL startup `schema_digest` fast path, deduplicated single-Chromium `Dockerfile` + lightweight `Dockerfile.slim`, CI coverage for Biome/Vitest/English/race/Python, and fix the last skipped issue-#9 scope overview test.
- Add multi-provider LLM authentication (`llmauth/`): searchable catalog of 99 providers, native OAuth 2.0 PKCE and Device-Code login flows (Anthropic Pro/Max, OpenAI Codex, GitHub Copilot, OpenRouter, Kimi Code, xAI Grok, Z.AI, GitLab Duo, Factory Droid, Muse Code, Stencil, BYO Google OAuth), AES-256-GCM encrypted token storage (`llm_oauth_accounts`), and single-flight automatic token refresh with per-provider wire headers.
- Require Go 1.26.12 (with digest-pinned Docker builder stages) and upgrade `golang.org/x/net` to v0.64.0 (`x/crypto` v0.60.0) to clear all source and binary `govulncheck` findings.

- Add automatic artifact spilling and head/signal/tail output shaping for oversized untrusted tool outputs under Norma's 30 KB limit; fence registered custom external tools uniformly.
- Add batch `await_agents` (`all`/`any` barrier) over one shared mailbox scan, surface mailbox read errors truthfully, and persist planner `TodoStore` scratchpads in PostgreSQL across restarts.
- Support per-subagent `effort` overrides (`low`/`medium`/`high`/`max`) on `spawn_agent` with cached derived providers in task LLM routing.
- Always set positive Anthropic prompt-cache boundaries on static system prompts, bound per-turn execution-job queries to 10 rows, reject stale cold-graph digests when members change or revive, and extract settings handlers from `server/server.go`.
- Isolate browser stdio MCP discovery inside the offline bubblewrap sandbox with stripped host environment, enforce host run deadlines on jobs and Stop waits, require validated HTTPS for keyed web search, and fix operator question CAS reconciliation and non-regular file handling.
- Add required `setup_token` input and UTF-8 byte validation on `/setup`, trim 17 unused web dependencies and 6 dead wrappers, remove 4 discarded dashboard requests per cycle, and fix polling/SSE races in chat, tasks, transcript, operator questions, and update status.
- Establish the operator-selected calm console direction in DESIGN.md; flatten shared panels, strengthen text contrast, and keep light/dark modes and saved appearance preferences.

- Put recent tasks ahead of usage analysis, label task filters, pagination, agent selection and the message composer, and give narrow-screen chat a keyboard-accessible conversation drawer.
- Distinguish loading and failed refreshes from empty task, dashboard, and conversation data; retain previously received records.
- Restore current-page navigation markers on static-export URLs, name combobox icon controls, make the account menu a native button, and correct Recharts 3 axis-label and transcript-status contrast.
- Keep narrow-screen task actions inside the scrollable table so they cannot cover task identifiers and names; preserve desktop pinning and keyboard scrolling.
- Label navigation search and keep its palette within short viewports; allow the chat panel to scroll when needed so the composer and model picker remain reachable.
- Let tab tracks grow around touch-sized controls instead of allowing mobile triggers to overflow their fixed-height container.
- Deliver run-bound operator choices, notes and screenshot review through the transcript, with explicit decline, expiry and stale-run rejection.
- Retain sandbox job statuses and SHA-256 output artifacts; enforce background deadlines, process-group cancellation and completion notification without treating exit zero as a task verdict.
- Keep private data-directory permissions intact when sandboxing workspaces beneath a different host owner, using a process-private mount alias.
- Add revision- and generation-fenced context checkpoints, fresh canonical scope after compaction, and archive/restore support for decisions, process receipts and handoffs.
- Restore agent web search before catalog and delegated-tool filtering; restrict provider requests and redirects to the configured search endpoint.
- Run the browser MCP in a per-run Linux namespace with nonroot Chromium, its renderer sandbox, a private profile and the authorized task gateway.
- Repair the shipped browser arguments without overwriting custom launchers, environment, enablement or proxy settings.
- Add an OMP-style web workflow: static reads first, observed element references, explicit state checks, owned tabs and screenshot evidence.
- Make browser tools requestable by delegated workers and refresh task-bound search settings even without a global model profile.
- Use Kudeta identity in the console, CLI banner, assets, and deployment configuration.
- Ship one English interface; remove language selection, translation catalogs, and translated documentation.
- Replace README images with captures from the running English console.
- Keep mobile navigation usable: close the sidebar on navigation and omit the secondary version label on narrow screens.
- Retain required third-party attribution and Unicode input coverage.
- Install bubblewrap with a per-executable AppArmor namespace policy in CI and verify network isolation without disabling global restrictions.
- Verify the downloaded gitleaks archive under its original filename.
- Require Go 1.26.10 and update compression and network dependencies to address vulnerability-scan findings.
- Scan the compiled backend as well as source in CI; update Brotli and x/crypto to clear artifact findings.
- Make skill and MCP controls keyboard-accessible, focus terms for keyboard reading, and show resource-load failures.
- Stack skill navigation above the editor on narrow screens.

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
