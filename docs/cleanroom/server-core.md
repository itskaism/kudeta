# server core — clean-room behavior spec

Status: spec written 2026-11-01 from behavior, call sites and the package's own tests.
Implementation is authored against this document; every file carries
`SPDX-License-Identifier: MIT`. The exported identifiers, HTTP routes, JSON field
names and Korean user-facing literals below are fixed.

## Scope

`server/`: process composition and HTTP surface. This slice is the router and its
middleware, the settings endpoint, the localized error catalogs, task
metadata/credentials/outcome/lessons, task archives and their on-disk package,
ScopeSentry asset sync, external traffic ingest, the background manager
(`manager.go`) and the management API surface in `server_mgmt.go`. Other server
files (auth, engine, findings, assets, chat, notify, LLM plumbing) are separate
slices but are wired from here; their signatures must not change.

## Construction (`New`)

`New(ctx, m, skillDir, dataDir, keyDir)`:

1. Load or create the HS256 key at `keyDir/jwt.key` (falling back to `dataDir`);
   a failure is fatal.
2. Build maps for chat/trigger/profile/task-agent/archive state and the LLM
   health registry, then `bootstrapAuth`.
3. Wire `agent.OpsecEnabled`, start the stealth rotator when opsec is on, write
   the proxy pool, start WARP when the VPN hop is enabled, restore
   `OPSEC_STRICT=1`, and push the persisted retry policy.
4. Install engine resolvers: authoritative planner/worker by task and global
   `Ready` = a global provider is installed.
5. With a database, install prompt/wrap-up/language overrides, the guard scope
   provider, cached output language, agent augmentations, tool catalog, prompt
   seeds, orchestration tools, RSI retester and Python probe, then start the
   evidence GC, scheduler, notifier, MCP discovery and log sink.
6. Apply persisted LLM config, else environment config, else stay idle.
7. `restoreTaskRuntimes`, `reconcileConcurrency`, `startTaskArchiveWorker`,
   `wireInterceptReviewer`.

`Server` fields are grouped by concern (auth, stealth, output language,
concurrency, LLM caches, chat/trigger queues, profile caches, task agents, archive
worker, side questions). All map fields are non-nil after `New`.

## Router (`Handler`)

`Handler` is a `http.ServeMux` with Go 1.22 method+pattern routes. All `/api/*`
routes go through `cors(requireAuth(mux))`; `/` is served by `webuiHandler`
(public). `requireAuth` exempts the auth-status/init/login/change-password/TOTP
routes and answers `401` otherwise. Health, stats and log endpoints sit on the
authenticated API.

Route groups and handlers (unchanged names):

- auth, health/stats/logs; task list/create/delete/category/template/metadata/
  outcome/lessons/credentials/archive and batch control;
- workspace files, task scope/goals/constraints/LLM/control/messages/rerun;
- assets, companies, exploration findings/graphs/activity/tokens;
- audit, GC, traffic CRUD + `POST /api/traffic/ingest`;
- commands, LLM records, settings (`GET`/`PUT /api/settings`), notify channels;
- report, chat, upload, task-chat status/stop;
- admin API: conversations, agents/prompts/triggers/visibility, tool catalog,
  MCP CRUD, skill filesystem, LLM profiles/pool/models, intercept and
  asset-intercept rules, pending decisions, judge config;
- ScopeSentry sync status/datasource/projects/tasks/run.

Patterns are registered once; specific literals precede `{id}` wildcards where
both could match. Handler behaviour for a group stays with that group.

## Middleware and JSON writers

`cors`/`corsWith` reflect only the allowlist (`KUDETA_CORS_ORIGINS` or the
localhost:5173 defaults), emit `Vary: Origin`, allow the standard method/header
set and short-circuit `OPTIONS` with 204. Non-allowlisted origins get no CORS
headers. `writeJSON` sets `application/json; charset=utf-8`, writes the given
status and encodes the value. `writeErr` writes `{"error": trMsg(msg)}` with the
status. Bodies that are not decodable JSON yield `400` with the decoder error.

## Output language (`errmsg_i18n.go`)

`trMsg(ko)` looks the exact Korean literal up in `errCatalog` and returns the
active-language value (`config.ActiveLanguage()`); a missing key, empty value or
active `ko` returns the Korean source unchanged. Format templates are translated
*before* `fmt.Sprintf`, so catalog verbs must match the source verb order.
`logT(ko)` delegates to `config.T` for console log templates; every `logT` call
site must have en/zh/es entries. `loadOutputLanguage` prefers the
`output_language` setting (normalized), then `config.Language()`. `outputLanguage`
caches that resolution in `s.outputLang`, resolving on first use.

`errCatalog` maps Korean API messages to en/zh/es/ja maps; `ko` is the key and is
not stored. `zz_i18n_consts.go` holds the shared Korean API/log constants; names
and values are referenced by tests and peers and must not drift.

## Settings (`GET`/`PUT /api/settings`)

`settingsPayload` echoes traffic capture, agent binding, LLM record, web-search
(keys reduced to `*_key_set` booleans), global/search proxies, output language,
python interpreter, workers, concurrency switch/limit (default 5 when off),
LLM-pool switches, constraint injection switches, noa compaction, opsec
mode/pool/strict/vpn, notify enabled/base URL/digest minutes (default when
unset), and never the LLM API key.

`PUT` decodes pointer fields and applies only those supplied (partial update):

- `output_language`: normalize; unknown → 400 `errOutputLanguageInvalid`; store
  and refresh the cache.
- opsec switches persist and start/stop stealth or WARP; the pool is trimmed and
  applied; strict sets the env flag.
- constraint switches, noa, notify fields, python interpreter, LLM record:
  persist; notify base URL must be `http(s)` after trailing-slash trimming;
  digest minutes must be 1..1440.
- workers and concurrency validate ranges (400); concurrency reconciles in a
  goroutine.
- LLM pool switches invalidate profile agents; traffic, global proxy and web
  search changes rebuild agents via `applyLLM` when an LLM is configured. A bad
  proxy is a 400.
- Success returns the fresh payload; a translation failure returns `errMsg`.

`POST /api/settings/web-search/test` runs a real probe; empty body is allowed,
stored keys fill blank request keys, DeepSeek borrows the active profile
credentials and gets a 120 s cap. It always answers 200 with
`{ok, error?, count?, backend?}`.

## Task metadata (`task_metadata.go`)

`PATCH /api/tasks/{id}`: unknown task → 404. Body cap
`maxTaskMetadataRequestSize` (16 KiB, overflow → 413 `errTaskMetaRequestTooLarge`).
At least one of `name`/`pinned`/`plan_quiet_mode` is required
(`errTaskMetaNoFields`). `name` is trimmed; empty → `errTaskMetaNameEmpty`;
over `maxTaskNameRunes` (200 runes) → `errTaskMetaNameTooLongFmt`. Applies
`db.TaskPatch` and returns the task DTO with resolved status.

## Task credentials (`task_credentials.go`)

The task must exist (404) and its id must be numeric (500). List returns all
credentials in stable order. Manual add decodes `taskCredentialReq`, stores with
source `user` (empty password allowed = agent-generates) and answers 201 with the
row. Delete validates the credential id (400) and deletes scoped to the task
(foreign id → 404), answering `{"ok":true}`.

## Task outcome (`task_outcome.go`)

Parse a positive numeric path id, else 400. Query `TaskOutcome`; `sql.ErrNoRows`
→ 404, other errors → 500 after logging. Success returns the outcome record
(findings severity/status counts, retest verdicts, result-token totals, tool
calls, skill misses, wall seconds).

## Lessons (`lessons.go`)

`rsiLessonsMode` maps `KUDETA_RSI_LESSONS` case-insensitively to
off/shadow/inject, default off. `wireTaskLessons` selects up to 8 lessons, renders
the 1800-byte block, injects it into worker and planner in inject mode, and always
logs usage. `GET /api/tasks/{id}/lessons` returns mode/lessons/block/count
(unknown task 404, bad id 400). `POST .../lessons/extract` runs the idempotent
extraction and returns the count. Terminal task statuses trigger extraction.

## Task archives (`task_archives.go`, `task_archive_package.go`)

One archive worker polls every 2 s and on a coalesced wake channel. Jobs are
claimed from the database and dispatched by state (archiving/restoring/deleting);
a failure records it and the worker continues.

Archive: take the delete barrier, cancel task chat, wait for quiescence and side
questions, stage workspace/transcript files (journal replay), snapshot the
database plus streamed LLM records, export traffic/evidence, write a
zstd-compressed tar package with SHA-256 and a manifest, compact the hot rows,
then stop runtimes and forget the task. Restore verifies the path and checksum,
extracts, validates format/version, installs evidence and files, restores rows,
consumes the package and reloads the task runtime. Delete stages the package,
deletes the metadata stub and then the package, restoring the rename on failure.
Path validation confines packages to `dataDir/archives/tasks`. Startup recovery
rolls forward staging/restore/delete journals.

Batch endpoints accept ≤100 ids, deduplicate, and topologically order
source→dependent for restore and dependent→source for archive/delete; invalid
items get per-item errors. Queue endpoints answer 202. Errors map not-found to
404, the known eligibility/state conflicts to 409 and everything else to 500.

## ScopeSentry sync (`sync_scopesentry.go`)

Uses the `ScopeSentry` HTTP MCP row (URL + API-key header). Status reports
existence/configured/enabled/reachable and tools; datasource creates or updates
that row and enables it only when a URL and key exist, then discovers tools.
Projects/tasks proxy `list_projects_data`/`list_tasks` with page, size and search.
Run validates dimension (`project|task`) and non-empty targets, defaults asset
types, pages `list_assets` up to `syncMaxPerType`, maps subdomain/app/service JSON
onto asset upserts (IPs alongside subdomains; http services vs other services),
optionally upserts a company with the project's root scopes, and returns
`{synced, companies, warnings, errors}`. Fetch/parse failures are warnings or
errors, never abort the whole run. All user-facing strings are Korean.

## Traffic ingest (`traffic_ingest.go`)

Authenticated `POST /api/traffic/ingest` decodes at most 50 external exchanges
(32 MiB body). Empty batch and oversize batch are 400; each body is truncated at
`maxIngestBodySize` with a truncation suffix. Each entry is recorded via
`RecordExternal`; failures are counted, not fatal. Answers
`{ingested, failed}`.

## Manager (`manager.go`)

`NewManager` resolves an absolute data dir, opens PostgreSQL (required), recovers
retests, ensures LLM record/usage tables, builds the asset store and interceptor
and — with a proxy address — opens the traffic store, recovers host-delete
staging and starts the recording proxy. Settings are read into memory and an
invalid global proxy is logged and ignored; the enrichment engine is built and
the browser MCP proxy reconciled.

Task handles carry lifecycle/LLM locks; mutations go through
`updateLifecycle`/`setLLMState` snapshots. The manager owns the task map, active
task, settings accessors, create/load/rename/category operations, admission
queue transitions, guarded status changes, lesson extraction and
`DeleteTask`. Delete stages files and traffic, runs the prepared cascade, then
commits both stages; database failure rolls both back, a commit with a failed
final purge returns `taskDeleteCommittedError`. `forgetTask` drops the handle,
prunes source ids and picks a new active task. Task lifecycle statuses are
terminal for done/failed/timeout.

## Management API (`server_mgmt.go`)

PostgreSQL-backed CRUD for agents, prompts/versions/preview/variables, visibility,
tools and custom tools, MCP, skills (filesystem with zip upload), LLM profiles and
pool, task delete, plus the template renderer (`globalPromptVars`,
`validateTemplate`, `renderPrompt`, `templateFields`). Every handler first
resolves `pg` (503 `errMgmtPGUnavailable` when absent); names/keys are validated;
built-ins reject metadata edits/deletion; delete barriers and reference counts are
honoured; all messages are Korean constants from `zz_i18n_consts.go`.

## Error shapes

All handlers use `writeErr`; successful writes use `writeJSON`. Validation is
400, missing rows 404, unavailable data source 503, conflicts 409 (archives) and
unexpected failures 500. Path helpers (`pathInt`, `canonicalTaskID`) reject
non-positive/non-numeric ids before any store call.
