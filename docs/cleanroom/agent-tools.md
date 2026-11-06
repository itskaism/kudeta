# agent tools — clean-room behavior spec

Status: spec written 2026-11-01 from the package's call sites, tests, and observed
runtime contracts. Implementation is authored against this document. Every file
in scope carries `SPDX-License-Identifier: MIT`; exported identifiers, struct
field names used by sibling files, tool names, JSON keys, and result shapes are
fixed.

## Scope

| file | responsibility |
|---|---|
| `tools.go` | ToolSet state, overview snapshot, intent/goal/hint/constraint writes, traces, per-agent tool lists |
| `tools_insert.go` | asset insertion, company/task scope, asset and company queries |
| `tools_digest.go` | cold-digest folding and `expand_digest` |
| `tools_creds.go` | task credential tools and their overview block |
| `toolcatalog.go` | seed catalog, DB-override decoration, default injection, name aliases |
| `assembly.go` | agent augmentation, resolver ordering, panic fence |
| `deferred.go` | deferred system-prompt block and history unlock replay |
| `deferred_test.go`, `toolalias_test.go`, `toolcatalog_test.go`, `tools_nil_store_test.go`, `tools_overview_test.go`, `insert_assets_test.go` | re-authored behavior tests |

The package is `agent`. Store types come from `db`; tool primitives come from
`actool`. Nothing here owns the stores' SQL.

## ToolSet

`ToolSet` is per run and mutable. Fields (names are contract):
- `findingRecorder FindingRecorder` — optional atomic finding writer.
- `as *db.AssetStore`, `cs *db.CompanyStore` — optional asset/company stores;
  nil makes their tools answer a tool error, never panic.
- `ts *db.ExplorationStore` — optional exploration graph; nil makes
  exploration tools answer a refusal naming the missing task context.
- `worker string` — origin label written into nodes.
- `taskID int64` — 0 means "no task".
- `coverageDisabled` is inverted so the zero value means coverage enabled.
- `ownerNode int64` — lineage anchor for asset writes; 0 = none.
- `GoalMet bool`, `Reason string`, `writes WriteCounts` — run outcome counters.
- `killWork func(int64) error`, `steerWork func(int64, string) error`,
  `enrich EnrichTrigger`.
- `notify func()`, `notifyFinding func(int64, string)`,
  `notifyGoal func([]string)`, `notifyHint func([]string)`,
  `resumeTask func()`.
Constructors/setters: `NewToolSet(ts, worker)`; `SetTaskID`,
`SetCoverageEnabled`, `SetAssetStore`, `SetEnrich`, `SetOwnerNode`,
`SetNotify*`, `SetResumeTask`. `Writes` returns the counters; `WriteCounts`
has `Facts/Assets/Findings`, `Total`, and `String` (`facts=%d assets=%d
findings=%d`).
`anchorOwner` links owner→asset only when both are positive and a store exists.
Domain tools are built with `readTool`/`writeTool` (permission = allow;
read tools also report read-only + concurrency-safe). `readExpTool`/
`writeExpTool` wrap the handler with `needExploration`, which answers a tool
error (not a transport error) when `ts` is nil. `jsonResult` marshals a value,
turning a marshal failure into a tool error.

`pid` accepts a JSON number or numeric string and returns 0 otherwise;
`pidList` keeps only positive entries. `obj(props, required...)` builds an
object schema; `str`/`intp`/`idp` build scalar properties.

## Overview snapshot

`graphOverviewData` builds the distilled map consumed by the tool and by
planner/worker prompts:

- `goals` (`id,state,text`, ≤100), `hints` (`id,state,text`, ≤50, plus
  `traffic_refs` when traffic binding is on).
- Edges (≤5000): `derived_from`/`spawns` become `parents`, `yields` become
  `yields` and `from_intent`.
- `open_intents` = frontier ≤30; `running_intents`, `recent_done_intents`
  (≤12) via `compactIntents`.
- `done_intents_total`, `frontier_open` (falls back to shown count),
  `findings_total`, `facts`.
- `stagnation_warning` when ≥3 finished intents share a normalized direction
  and no finding is newer than the first attempt (≤3 directions; instruction
  string included).
- `finding_list` (≤10: id, summary, from_intent?), `recent_facts` (≤20
  non-folded; compact node + from_intent + confidence).
- `cold_digests` (≤15) and overflow ids in `cold_digests_more`.
- `task` (`description,goal`) from `Root`, `related_tasks`.
- `coverage` only with asset store + task id: `host_count` always; when
  coverage is enabled also `denominator/tested/by_type/pct/status/note`
  from `TaskCoverageWithSources` (0 denominator → `pct=nil`,
  `status="scope not anchored"`).
- `task_credentials` plus a fixed explanatory note.
`detectStagnation` groups finished intents by `normalizeDirection` (lowercase,
whitespace collapsed, digit runs → `#`), ignores blanks, and returns up to
three `{direction,repeats,since}` for groups of ≥3 whose first id has no newer
finding. `compactIntents` emits `id,summary,state`, inheritance provenance,
`asset_ids` from `asset_ids`→`target_ids`→`target_id`, plus `parents`/`yields`.
`compactNode` emits `id,state,summary` (+ provenance); `compactFinding` adds
`vulnclass`/`severity`; `compactFact` caps the summary at 160 runes and sets
`summary_truncated`. `inheritedMap` sets `source_task_id` +
`inherited=true`.

`relatedTaskOverviews` reads up to `db.MaxTaskSourceCount` direct sources,
never recursively. Per source it budgets text
(`relatedOverviewTotalTextRunes` / sources, capped at
`relatedOverviewMaxTextPerSource`; source count clamped) and emits task
description/goal ≤800, goals ≤8, hints ≤6, facts/findings, terminal intent
results ≤8 with ≤20 activities, the source's own folded cold region ≤6,
`node_stats`, and scope/coverage when an asset store exists. Facts and intents
folded by the source are omitted; `summary_truncated=true` when a budget or
count cap cuts content. `overviewTextBudget.take` truncates by runes, keeps
UTF-8 valid, appends `…`, drains `remaining`, and marks `truncated`.

## Exploration writes and reads

`addOneIntent` requires a non-empty summary; every parent must resolve through
`GetNodeWithSources` to a fact/finding. Missing/invalid parents fail before
any node is created. Priority defaults to 5. Asset anchors are interception
checked (`CheckAssetsIntercept`) and the call fails with a multi-line refusal
listing each hit. Payload is `{summary}` plus `asset_ids` when present; the
node is added with origin `planner`, parents are linked `derived_from`, and a
parentless intent links the origin fact when one exists. `add_intent` supports
`intents[]` (preferred) or top-level single mode; returns
`{ids,errors?}` (batch) or `intent created: N` / error (single), and fires
`resumeTask` once when anything was created.

`recordOneFact` requires a summary, builds optional detail/evidence/confidence,
defaults a missing intent to `defaultIntent`, rejects an intent id that is not
a local intent, adds a confirmed fact, links intent→`yields`, and increments
`writes.Facts`. `record_fact` supports `facts[]` or single; batch items fall
back to the top-level intent; same id/error result shape as `add_intent`.

`addOneHint` requires text; traffic refs are rejected while binding is off;
refs are normalized; payload is `{text,traffic_refs?}`; node origin `human`
with asset anchors. `add_hint` returns ids or `hint added: N`, and fires
`notifyHint` (fallback `notify`) once with added texts.

`addOneGoal` requires text, writes `{text,vulnclass?}` as an open goal with
origin `worker` or `system`, links the origin fact via `spawns`, but never
wakes by itself. `set_goals` batch/single; on any success it fires `notifyGoal`
(fallback `notify`) once with texts and `resumeTask` when wired; result shape
`goal added: N` / `{ids,errors?}`. `set_goals`/`set_constraints` answer their
own "not enabled" error for nil stores.

`addOneConstraint` requires text, normalizes type to lowercase, defaults to
deny, accepts only allow/deny, and calls `AddConstraint`. `set_constraints`
uses the same batch/single and result shape (`constraint added: N`).

`prove_goal` requires both ids; the goal must be a local goal and evidence a
fact/finding from this or a direct source task; links `proves` and marks the
goal met. If every goal is met it sets `GoalMet` with an explanatory `Reason`
and returns the auto-complete text; otherwise the simple confirmation.
`goal_met` has no store guard: it records `GoalMet/Reason` and acknowledges.

`list_findings` reads findings with sources, fills traffic ids and producing
intents, and emits `task_id` (source id when inherited) and finding ids for
standalone records. `list_facts` pages facts with sources (limit default 20,
max 100, `before`, `q`), returns `{facts,total,has_more,next_before?}`.
`node_detail` parses a number/string id, reads with sources, fills traffic ids,
and returns the full node or a refusal that distinguishes asset ids.
`list_goals` returns goal nodes.

`report_finding` accepts vulnclass/severity/summary plus optional name,
intent_id, asset_ids, evidence, traffic_refs, evidence_hint_id. With binding off
it ignores the traffic fields. An invalid non-zero hint id fails; refs are
merged from the hint; recording goes through `FindingRecorder` when set (nil
recorder + refs is a failure, nil recorder + no refs uses
`ExplorationStore.RecordFinding`). Success notifies `notifyFinding` (fallback
`notify`), counts a finding, strips snapshot heads, and returns
`finding recorded: <node id>\n<json>`; JSON carries `evidence_status` bound or
not_bound plus the off/none notes. Nil store gets a handoff-specific refusal.

`kill_work`/`steer_work` require an intent of this task and a wired callback;
`steer_work` also requires a message. Success texts name the intent.
`get_worker_output` validates intent with sources, takes the last `result`
activity (else last `text`), reads its detail (fallback summary), and returns
`intent_id,final_text,summary,is_error` with provenance when inherited.
`get_worker_trace` offers summary stream, keyword search, or ≤5 step-id detail
deduped and capped (overflow in `omitted_step_ids` + notice), all with
provenance. `search_all_worker_traces` requires `q`, excludes the caller's
owner node, and emits hit rows. `list_worker_traces` lists executed intents
(not inherited-running), optional `q`, default limit 50, as `works`.

`expand_digest` resolves a digest in this task or a direct source; missing →
`{error}`; returns `{id,state,body,members}` with per-member compact entries,
and provenance for inherited digests/members. `coldDigestsRecent` orders
active digests by freshest member descending, splits shown vs overflow ids at
the cap. `hiddenMembersFor` folds covered members that remain cold.
`digestMemberEntry` marks missing nodes and adds state/confidence.

`taskCredentialOverview` is nil without store/task; otherwise lists
`{domain,username,source,note?,password}` and replaces an empty password with
the registration instruction.

`PlannerTools`, `WorkerTools`, `MainAgentTools` return the fixed per-role
lists; `AllDomainTools` concatenates main/planner/worker and dedupes by name in
that order. `DropCoverageTools` removes `list_untested_assets` when coverage is
off. Cross-task accessors expose overview, findings, traces, node detail, hint.

## Asset tools

`insert_assets` accepts an assets array. Each item is gate-checked against
global+task block rules and task allow rules using domain/IP/URL candidates
(a URL host is classified); blocked items go to `errors` and skip all side
effects. Valid types map to the corresponding `AssetStore` upsert; HTTP service
uses `url` (IP fallback `service_ip`→`ip`), other service uses
`service_name+port`, app accepts an optional company. Missing stores answer a
tool error. Per-item failure never aborts the batch. Successes append
`{index,id,type}`, count assets, anchor the owner, record task provenance and
auto-scope. Returns `{results,errors}` (both may be empty).

`add_company_scope` requires company+scope, upserts the company, adds split
scope lines with the reason, and returns counts plus errors when any.
`add_task_scope` requires asset store and task id; batch/single `{kind,value}`
with reason; returns `{added,errors?}` of added scope rows.
`list_untested_assets` requires asset store + task id, defaults page 1/size 10,
returns `{assets,total,page,page_size}`. `list_assets` requires asset store,
uses id, ids, or non-empty DSL (else refusal), and returns `{count,assets}`.
`list_companies` requires company store, optional case-insensitive search,
returns `{count,companies}` with scope raws.

## Catalog, overrides, aliases

`ToolSeed{Key,Desc,Schema,Agents}`. `BuiltinToolSeeds` builds nil-store tools
for the fixed agent order mainagent/goals/planner/worker/auto/pentest, merges
duplicate names with a union of agents, preserves first-seen order, and forces
`defaultUnbound` keys to an empty (non-nil) binding. SDK default tools and
MCP/host tools are never seeded. `ToolResolve` is the optional server hook. `DecorateTool` replaces description
and schema (empty values fall back to the wrapped tool) and injects scalar
defaults on Call; array/object defaults are skipped. `injectDefaults` only
touches omitted/empty/null keys and non-object input passes through unchanged.
`scalarDefaults` accepts string/integer/number/boolean defaults only.

`camelToSnake` inserts `_` at case boundaries, including before the last cap of
an acronym run, and lowercases; lowercase names yield no aliases.
`toolAliasNames` returns lowercase, snake, and upper spellings, deduped and
without the original. `addToolAliases` appends alias tools and defers them,
skipping names already taken by tools or deferred names. `aliasTool` overrides
only `Name`.

## Assembly and deferral
`AugmentTools` calls `ToolAugment` (if any), appends extra tools, runs
`ToolResolve` (if any), applies finding workflow, registers aliases, then wraps
every tool with untrusted fencing and `guardPanic`, returning def and cleanup.
`guardPanic` converts a panic into an error result naming the tool.
`DeferredInfo` carries `FindingGuidance`, `Deferred`, `GlobalNames`, `Unlock`,
`UnlockSkill`.

`deferredSystem` appends `FindingGuidance`; when `GlobalNames` render,
appends an `<available-deferred-tools>` segment last and sets the boundary to
the segment count; otherwise one segment and boundary 0. Skill-gated names are
not in the block. `seedUnlockFromHistory` replays `Skill` tool uses' `name`
through `unlockSkill`; nil is a no-op.

## Tests
Tests re-derive these contracts: seed/merge/binding, decorate defaults, alias
spellings/delegation/no-shadowing, deferred segment/gating/history replay,
nil-store refusals, panic fence, overview budget/UTF-8, digest folding, and the
Postgres insert-asset side effects. Database tests skip without PG and clean up.
