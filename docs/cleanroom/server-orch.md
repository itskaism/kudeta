# server orchestration: behavior spec

Status: spec written 2026-11-01 from the HTTP surface, call sites in `server/`,
the DB/agent contracts, and the existing behavior tests. Implementation is
authored against this document. Every file carries
`SPDX-License-Identifier: AGPL-3.0-or-later`. Tool names, JSON keys, exported/unexported
helper names, struct fields, DTO tags and user-visible English messages are
fixed because sibling files and the frontend depend on them.

This slice owns the host-side cross-task tools, agent runtime assembly, platform
operation tools, trigger CRUD, task-template CRUD, goal admission/decomposition
and the goal ambiguity gate. It does not own the stores, the engine internals or
the task model; signatures from those packages are consumed unchanged.

## Scope

| file | responsibility |
|---|---|
| `orchestration.go` | host/orchestration tool set, seeding and one-time migrations, reporter agent |
| `assembly.go` | skill/MCP augmentation, prompt and tool seeding, DB tool resolver |
| `dto.go` | API-only serialization shapes |
| `platform_tools.go` | platform operation tools (assets/skills/custom tools/MCP) |
| `triggers.go` | custom-agent trigger CRUD |
| `task_templates.go` | task-template CRUD and body decoding |
| `goals.go` | task launch, concurrency admission/FIFO, goal decomposition |
| `goal_gate.go` | goal ambiguity gate |
| `goals_api.go` | human goal CRUD |
| `*_test.go` | re-authored behavior tests for the above |

## Shared result helpers (`orchestration.go`)

`jsonResult(v)` marshals `v` into a text result; a marshal error becomes an
error result and never a transport error. `strParam(desc)` is a string property.
`objSchema(props, required...)` builds an object schema and emits `required` only
when non-empty. `parseProfileID(raw)` accepts a JSON integer or numeric string
and yields 0 for absent/garbage.

`roTool(name, desc, schema, run)` builds a tool that is read-only, concurrency
safe and always permission-allowed. `wrTool` is the same without the read-only
and concurrency flags. Both adapt `run(ctx, raw)` to the tool signature and
ignore `ToolContext`.

## Host and orchestration tool sets

`hostTools()` returns, in order, Manager host tools, orchestration tools, finding
retest tools, platform tools and custom tools. A custom-tool load failure is
logged and the rest is still returned. It also returns a map of enabled,
deferred custom-tool keys to their bound agent keys.

`orchestrationTools()` returns, in order: `list_tasks`, `list_llm_profiles`,
`spawn_task`, `pause_task`, `get_task_graph`, `list_task_findings`,
`add_task_hint`, `get_task_worker_trace`, `list_task_worker_traces`,
`search_task_worker_traces`, `get_task_node_detail`, `update_finding_report`,
`get_finding_traffic`, `bind_finding_traffic`.

`delegateToTask(ctx, in, pick)` requires non-empty `task_id`, resolves the task,
removes `task_id`, builds an orchestrator `ToolSet` on that task's store, wires
the asset store when available, notification and hint callbacks, and calls
`pick(ts).Call` with the remaining arguments. Missing task/field answer tool
errors.

`list_tasks` emits id, description, goal, derived status, run seconds (now minus
created while running; last activity minus created otherwise, floored at 0),
optional parent ref and the pinned profile name (`(active profile)` when nil,
`#id(deleted)` when unknown). Status derivation is terminal status first, then
paused (persisted or engine), then running (ready and started), else created.

`list_llm_profiles` emits profiles with id/name/model/format/is_active, no keys.
`spawn_task` requires a goal, defaults an empty description to `Unnamed task`,
rejects negative timeout, caps/dedupes/validates source ids against
`db.MaxTaskSourceCount` and task existence, resolves the profile id (explicit,
else parent pin) through `loadProfileConfig`, creates the task with source ids,
profile, timeout and heartbeat, sets the parent ref, then runs `launchTask` with
description+goal and the seed flag; result is `task created: <id>`.
`pause_task` resolves the task and applies `pause` with
`agent.AbortPausedByOrchestrator`; result is `task paused: <id>`.

`get_task_graph`, `list_task_findings`, `add_task_hint`,
`get_task_worker_trace`, `list_task_worker_traces`,
`search_task_worker_traces` and `get_task_node_detail` delegate to the
corresponding `ToolSet` accessor. Their schemas use the documented argument
names, with `task_id` required everywhere and the tool-specific required fields.

`update_finding_report` accepts `finding_id` (number or numeric string),
`report` and optional `evidence_version`, calls
`SetFindingReportVersionByNodeID`, and answers a tool error for an invalid id or
when no row matched; success reports the character count.

## Seeding and migrations (`orchestration.go`)

`seedOrchestrationTools` first-inserts every orchestration and platform tool
through `SeedTool`: orchestration tools bind to `auto` except
`bind_finding_traffic` → `reporter`; `mcp_status` binds
`auto,worker,pentest`; `ask_operator` binds `worker,pentest`; other platform
tools bind `auto`. It then invokes, in order: `refreshBuiltinToolSchemas`,
`seedAutoDefaultBindings`, `seedPlannerDefaultBindings`,
`seedPlannerListAssetsBinding`, `seedCompanyScopeRebind`,
`seedWorkerReadToolsUnbind`, `seedWorkerReadbackRebind`,
`seedTaskCredentialBindings`, `seedAutoReportFindingBinding`,
`unbindGoalMetDefault`, the four prompt reseeds, `seedReporterAgent`,
`upgradeReporterTriggerMessage`, `seedFindingTrafficTools`,
`seedFindingWorkflowTools`.

Each migration is guarded by its own settings flag and is a one-shot. Schema
refresh also refreshes `goal_met`, `insert_assets` and `list_facts` from
`agent.BuiltinToolSeeds` and preserves bindings/enabled state. Prompt reseeds
append a default version only when the current prompt differs, unless the agent
row does not exist or the template is empty. Reporter seed creates the
`reporter` agent with the English name/description constants, seeds its prompt,
sets `parallel`/`none`/5, binds its seven read/report tools and creates a
`report_finding` tool-call trigger with `reporterToolCallMessage`. The upgrade
rewrites only triggers whose message is exactly `reporterToolCallMessageV1`.

## Runtime assembly (`assembly.go`)

`wireAgentAugment(pg, skillDir, hostTools)` installs `agent.ToolAugment`. For an
unknown agent it returns nothing. Otherwise it loads only the agent's visible
skills (matched by skill directory base name) into a registry, derives
skill-gated MCP server names, then connects enabled MCP servers that are either
directly visible or skill-gated. Successful connections report health ok and
decorate each tool description with `mcpUntrustedNote`; failures report health
down and are skipped. Directly visible, non-gated tools are globally unlocked;
gated tools stay locked until their skill is invoked. The Skill meta-tool is
metered and its `OnInvoke` unlocks the skill's servers and renders the deferred
list of newly available names. Host tools are appended, and deferred custom-tool
names bound to this agent are advertised and unlocked. The returned cleanup
closes MCP clients. `DeferredInfo` carries `Deferred`, `GlobalNames`, `Unlock`
and `UnlockSkill`.

`seedPrompts` writes `agent.BuiltinPromptSeeds` through `SeedPromptIfEmpty`,
logging a missing agent or write failure. `wireTools` installs the traffic
binding predicate, seeds every builtin tool and every `traffic.SeedToolMetas`
entry (traffic defaults to worker), then installs `agent.ToolResolve`: it reads
the tools table, decorates and meters kept rows, drops disabled/unbound tools,
injects enabled domain tools bound to the agent but absent from the input,
appends shell-kind environment hints to Bash, and, when interactive shell is
enabled for the agent, appends the shell session tools and the Bash note.
Unknown/host tools pass through untouched. `buildDomainReg(nil)` is nil;
otherwise it builds a task-less `ToolSet` over the asset store and records
`AllDomainTools` by name. `contains`, `jsonStrSlice` and `jsonStrMap` are small
helpers; the `mcpUntrustedNote` text is fixed.

## Platform tools (`platform_tools.go`)

`platformTools()` returns `mcp_status`, `ask_operator`, `create_skill`,
`update_skill_file`, `create_custom_tool`, `update_custom_tool`, `create_mcp`,
`update_mcp`, `delete_assets_by_host`. `platformToolKeys` lists the seven
skill/custom/MCP/asset writers (not the two read/operator tools).

`delete_assets_by_host` trims and requires a host, calls `DeleteByHost`, and
returns host, total deleted and per-type counts. Skill create requires a valid
name (lowercase start, alphanumerics/hyphens, ≤64) and description, refuses an
existing directory, writes a front-matter `SKILL.md` (or a numbered skeleton)
and removes the directory on write failure. Skill update validates the name,
requires an existing skill, defaults the file to `SKILL.md`, validates the
relative path, creates parent dirs and writes. Custom tools expose key,
description, kind (shell/command/script/http), exec, schema, agents, deferred,
enabled; HTTP requires a schema with properties; create refuses an existing key,
update only accepts `!System` rows. MCP status renders every server with name,
transport, enabled word, cached count and last connection outcome. MCP create
requires name/transport; update requires id. `coalesceStr`/`enabledWord` are
display helpers.

## Trigger API (`triggers.go`)

`triggerReq` carries enabled, interval, all six condition flags and their
messages plus `tool_names`. `validateTrigger` returns
`errTriggerNoCondition` when no condition is set and `errTriggerToolSetEmpty`
when tool-call is on with no names, else empty. List requires an agent; create
requires a custom agent and rejects builtins with `errTriggerCustomOnly`; update
and delete take a path id. Negative intervals clamp to zero. Unknown body,
missing ids and DB errors map to 400/500. Success returns the trigger, `{ok}`
or `{deleted}`.

## Task templates (`task_templates.go`)

Bodies are limited to `maxTaskTemplateRequestBytes`. Decoding returns the set of
top-level keys so PATCH can distinguish omitted from explicit null; oversize is
413 with `errTaskTemplateRequestTooLarge`, other decode failures 400. Validation
caps name (collapse whitespace) and text fields by rune limits with
`errTaskTemplateFieldTooLongFmt`. Error mapping: invalid → 400, conflict → 409
with `errTaskTemplateNameConflict`, missing → 404, else 500. Create builds
intercept rules and returns 201. PATCH requires at least one managed field and
only rebuilds rules/category when present, mapping `errTaskTemplateNoFields`;
success returns the patched row. Delete returns `{deleted}` or 404.
`stringValue` dereferences an optional string.

## Goals, admission and gate (`goals.go`, `goal_gate.go`)

`launchTask` returns early when the task deletion barrier is held, then seeds the
task, optionally seeds the first intent, releases the bootstrap inflight count,
and admits it in `bootstrap` mode. `startTaskEngine` emits round 0, decomposes
goals, emits one text activity per goal (prefixing vulnclass) and starts the
engine, aborting whenever the context is dead or the task is being deleted.

`occupiesConcurrencySlot` excludes nil, queued, paused and terminal tasks, keeps
deleting tasks, then accepts unpaused tasks that are ready or have live LLM
calls. `runningTaskCount` counts the other listed tasks occupying a slot.
`admitTask`/`admitPausedTask` call `admitTaskWhen`; resume requires a paused,
non-terminal task under the scheduler lock. Admission re-resolves the live task
under `concMu`, installs the operation barrier, and either wakes an already
running task, queues it (no readiness, ready backlog, or capacity), or starts
it. Terminal rows flip to running; queued rows preserve `bootstrap` mode.
Queued admissions install a pause cause and emit a localized summary once.
Commit failures restore the prior engine pause state.

`startAdmittedTask` bootstraps on a goroutine after clearing a queue pause,
otherwise runs/resumes the engine and ensures the deadline coordinator.
`reconcileConcurrency` queues tasks that lost LLM readiness, then promotes FIFO
by `QueuedAt` (creation time then numeric id fallback) into free slots,
skipping paused/unready entries. `reviveTask` admits in resume mode. `createGoals`
uses the task LLM runtime to decompose goals, keeps non-blank specs, and on an
empty/error result falls back to the raw goal as one goal linked under the
origin fact.

The gate uses a minimum length of 80 bytes, accepts an earlier `[targetless]`
marker, and then requires at least one of: URL, domain, IPv4, `localhost:port`,
or absolute path. Failures return the two English messages; success is nil.

## Goals API (`goals_api.go`)

List returns `{goals:[...]}`. Add/edit/delete resolve the task, take the
deletion barrier (409 with the per-action English constant), parse the goal id
(path) and body. Add requires text, stores `text`/optional `vulnclass` as a
human goal, links it under the origin fact, notifies the goal callback, revives
the task and returns the written goal. Edit also requires the node to exist and
be a goal, updates the payload, notifies old/new text, revives and returns the
updated goal. Delete notifies the deleted text but does not revive. Read-back
failures use the two per-action English constants.

## Tests

Re-authored tests pin: tool/schema wiring and delegation, seed idempotence and
binding rules, platform tool file effects, trigger validation and CRUD status
mapping, template decode/validation/CRUD, goal gate acceptance/rejection,
admission lifecycle, goal CRUD responses and English constants, reporter labels,
prompt-var dedup and trigger merge header behavior. DB-backed tests skip when
Postgres is unavailable; pure tests always run.