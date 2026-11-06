# db/intercept, task assets, task scope — clean-room behavior spec

Status: written 2026-11-01 from inherited behavior, its tests and call sites in
`server/`, `agent/` and `intercept/`. Implemented from this document. Exported
identifiers, signatures, struct fields and JSON tags are fixed.

| file | responsibility |
|---|---|
| `asset_intercept.go` | global asset blocklist CRUD (`asset_intercept_rules`) |
| `asset_intercept_match.go` | candidate extraction, matching, block-then-allow gate, persisted-asset check |
| `intercept.go` | tool-call rule CRUD, pending/decided insert, approval reads and filtering |
| `intercept_detail.go` | audit payload, detail read, CAS decision and result completion |
| `intercept_execution.go` | original-call navigation for an approval |
| `task_assets.go` | task↔asset provenance: attach, detach, source update, scope registration, intent assets |
| `task_assets_context.go` | scope, coverage and hosts extended to direct source tasks |
| `task_intercept.go` | per-task block/allow rules and task-creation insert |
| `task_scope.go` | scope rows, coverage counters, coverage graph |

Store methods run on `s.tx` when non-nil, otherwise on `s.db`. Matching is pure.

## Asset intercept rules
`AssetInterceptRule`: `ID`, `Enabled`, `Kind`, `Pattern`, `Note`, `Builtin`,
`Action` (`action,omitempty`), `CreatedAt`, `UpdatedAt`. Global rows leave
`Action` empty (block); task rows use `block`/`allow`.
`ListAssetInterceptRules` orders `builtin DESC, id DESC`. `Create…(kind,
pattern, note, enabled)` inserts with `builtin=false` and returns the row.
`Update…(id, …)` replaces enabled/kind/pattern/note and returns the row.
`Delete…`/`Toggle…` are bare statements.
`AssetInterceptKindLabel` maps the seven kinds to `Domain (exact)`, `IP
(exact)`, `URL (exact)`, `Domain (fuzzy)`, `IP (fuzzy)`, `URL (fuzzy)`, `CIDR
range`; unknown kinds pass through. `Reason()` is
`Matched asset interception rule [<label>: <trimmed pattern>]` plus ` (<note>)`
when the trimmed note is non-blank.

## Matching
`matchOne` trims the pattern (empty misses) and by kind: exact domain/IP/URL
compares a trimmed candidate (domain case-insensitively); fuzzy domain/URL
lowercases both and uses `Contains`; fuzzy IP uses `Contains` raw; CIDR parses
the pattern and tests parsed IPs, failing to parse misses. Returns the matched
candidate. `MatchAssetInterceptRules` skips disabled rules and returns the first
hit; else zero rule, `""`, false.
`(*Asset).interceptCandidates()` collects trimmed non-empty `Domain`,
`RootDomain`, `BoundDomains`, `IP`, `URL`; a URL host is split out into `ips`
when it parses as an IP, else `domains`. `InterceptLabel()` is
`Asset #<id>[<type>] <domain|url|ip|#id>`.
`EvaluateAssetGate`: a block hit rejects with `Reason()`; else a non-empty
enabled allow set that does not match rejects with `Not in the task's allowed
(whitelist) scope; testing is not permitted`; else allow. No enabled allow rules
makes the allow gate inert.
`(*AssetStore).CheckAssetsIntercept(taskID, ids)`: no ids → nothing. Loads
global rules; for `taskID > 0` appends task block rules and takes allow rules
(rule read error fails). No block rules and no enabled allow rule → nothing.
Loads assets via unfiltered `GetByIDs`, gates each and returns
`AssetInterceptHit{Asset, Reason}` rejects. `Describe()` is `<label> → <reason>`.
`ListAssetInterceptRules` delegates to `*DB`.

## Tool-call intercept rules
`InterceptRule` keeps schema fields plus timestamps. List orders
`priority DESC, id`. Create/update take `(name, matchTarget, matchType, pattern,
action, message, priority, enabled, timeoutEnabled, timeoutSeconds,
timeoutAction)`; update replaces every editable column. Delete/toggle are bare.
`InterceptPending`: nullable `rule_id`, `conversation_id`, text `task_id`,
agent/tool/input, status, `decision_source`, reason, `DecidedAt`, `CreatedAt`.
`CreateInterceptPending(ruleID, convID, taskID, agentName, toolName, input,
reason, audits...)` / `CreateDecidedIntercept(…, status, reason, audits...)`
insert; empty input becomes `{}`; zero rule/conv and empty task become NULL.
Source: rule id → `rule`; else reason prefixed `[Model]` → `model`; else
`unknown`. Only the first non-nil audit is stored (JSON; marshal failure NULL).
The decided variant stamps status and `decided_at = now()`.
`DecideInterceptPending` sets status and `decided_at`.
`ListPendingIntercepts` returns pending rows newest first. `GetInterceptPending`
returns nil when absent. `InterceptApprovalRow` adds `conv_title`,
`conv_agent_key`, `rule_name` (COALESCEd empty) via LEFT JOINs; a blank stored
source falls back to the same derivation.
`ListAllIntercepts(limit)` and `ListTaskIntercepts(taskID)` read newest first.
Shared paging: page < 1 → 1, size ≤ 0 → 20, size > 100 → 100; exact filters on
task id, status and derived source as SQL parameters; count then read
`created_at DESC, id DESC`, returning a non-nil empty slice and the count.

## Audit
`InterceptContextEntry` JSON: `kind`, `tool,omitempty`, `tool_use_id,omitempty`,
`text`, `is_error,omitempty`, `truncated,omitempty`.
`InterceptAudit` JSON: `run_id,omitempty`, `tool_use_id,omitempty`,
`correlation` (`exact|ambiguous|unavailable`), `input_digest`, `user_message`,
`user_truncated,omitempty`, `context`, `context_truncated,omitempty`,
`captured_at`, `model_fallback,omitempty`, `model_input,omitempty`,
`model_input_digest,omitempty`, `initial_action`, `initial_reason`,
`effective_action,omitempty`, `decision_reason,omitempty`, `rule_name,omitempty`,
`config_digest,omitempty`, `profile_id,omitempty`, `execution_status`,
`output,omitempty`, `output_truncated,omitempty`, `execution_ended_at,omitempty`.
`GetInterceptDetail` (with the approval row) leaves a NULL audit nil and returns
nil for a missing id.
`ResolveIntercept(id, status, action, reason)` updates only a pending row:
status/decided_at plus merged `effective_action`, `decision_reason`,
`execution_status` (`awaiting_result` for `allow`, else `not_executed`); for
`allow` with correlation other than `exact` (NULL included) it becomes
`unknown`. Reports whether one row updated.
`CompleteIntercept(id, runID, toolUseID, status, output, truncated)` patches
execution status, output, output flag and UTC `execution_ended_at` only when the
audit matches both ids, is `allow` and is `awaiting_result`; never overwrites a
result.

## Execution navigation
`GetInterceptExecution`: missing approval → nil; non-`exact` audit, no tool-use
id, or no conversation and no positive task id → `ErrInterceptExecutionUnavailable`.
Conversations use `conversation_activities`; tasks require a live non-archived
task (else `ErrInterceptTaskDeleted`) and use the exploration `activity`. Up to
three rows with the id and kind `tool_use|tool_result` are read by id.
Zero rows → `ErrInterceptSessionDeleted`; more than two → unavailable. Row one
must be a `tool_use` with the approved tool. Row two must be a `tool_result`
with equal worker/tool (empty allowed)/node (NULL-equal)/main segment; else
unavailable. `Seq` is the call id. Task session: `main:<seg>` (`mainagent`,
NULL = 0), `plan` (`planner`), `intent:<node>`; else unavailable. Conversation
sessions leave `Session` empty.

## Task asset provenance
Sentinels: `ErrTaskAssetInvalid`, `ErrTaskAssetTaskNotFound`,
`ErrTaskAssetAssetNotFound`. Limits: 100 ids, 500 summary runes.
`normalizeTaskAssetIDs` requires a list, rejects non-positive ids, collapses
duplicates keeping first order, rejects overflow. `normalizeTaskAssetSource`
lowercases/trims the source (default `system`), trims the summary, rejects
over-long summaries.
`SetTaskAssetSource` requires positive ids, updates the link for a live task
still listing the asset, upserts source/summary/node (nil node keeps the stored
one); zero rows → invalid.
`AttachAssetsToTask` requires a live task, non-blank summary and every asset to
exist. It appends the task id to `task_ids` first (trigger writes generic
links), then upserts `manual` provenance so the operator summary wins. Returns
requested/attached/existing; already linked counts as existing.
`DetachAssetFromTask` removes only the `task_ids` element and reports a change.
`hydrateTaskAssetSources` fills `TaskSource`, `TaskSourceSummary`,
`TaskSourceNodeID` from `task_asset_links`.
`IntentAssets` reads intents of the task and its direct live sources that
anchor assets, with type labels/fallbacks, provenance defaults (`anchor`,
`intent anchored this asset on the blackboard`) and source-node id. Inherited
intents appear only in `done`, `blocked`, `exhausted`, `stopped`. Order: local
before inherited, intent id desc, asset id.

## Task scope
`TaskScope` JSON: `id`, `task_id`, `kind`, `company_id,omitempty`,
`company_name,omitempty`, `domain,omitempty`, `net,omitempty`, `value,omitempty`,
`source`, `reason,omitempty`.
`stripHostPort` returns `SplitHostPort`'s host for host:port, else the trimmed
value. `ipToHostCIDR` returns `ip/32`/`ip/128`, empty when unparseable.
`upsertTaskScopeResult` no-ops for non-positive task or empty kind, defaults
source `auto`, inserts `ON CONFLICT DO NOTHING` and reports insertion;
`upsertTaskScope` drops the boolean.
`AddAutoScope`: no-op for non-positive task; root_domain/subdomain use
`DomainKey`; service/endpoint use the domain, else URL host, else an IP host
CIDR when the host is an IP or absent; ip uses its host CIDR.
`AddAgentScope`: source defaults `agent`; task and value required. `company`
resolves by id or name (error when the store is unset or the row missing);
`root_domain` uses `DomainKey` then `RootDomain`; `subdomain` uses `DomainKey`;
`ip`/`cidr` strip the port, expand a bare IP and require a valid CIDR;
`icp`/`keyword` go through `ParseScopeInput`; other kinds error. Upserts and
returns the row.
`DeleteTaskScope` deletes by id scoped to the task. `ListTaskScope` lists a
task's rows by id with company names.
`CoverageAsset` (`id`,`type`,`label`) and `CoverageByType` (`type`,`total`,
`tested`) feed `Coverage` (`enabled`, `scope_rows`, `denominator`, `tested`,
nullable `pct`, `by_type`). `CoverageEnabled` reads
`COALESCE(coverage_enabled,true)`; non-positive id or error → true.
`TaskCoverage(taskID, expID)` counts scope rows, groups in-scope assets per type
with a tested count over `expID` fact anchors, sums totals and sets `pct` when
the denominator is positive. `ListUntestedAssets` returns in-scope assets
without such an anchor (optional type, limit default 10, non-negative offset),
id-ordered, plus the total.

## Coverage graph
`CoverageGraphNode` JSON: `key`, `kind`, `label`, `tested`, `in_scope`,
`asset_id,omitempty`, `company_id,omitempty`, `domain,omitempty`,
`root_domain,omitempty`, `ip,omitempty`, `url,omitempty`, `port,omitempty`,
`service_type,omitempty`, `app_name,omitempty`, `page_title,omitempty`,
`status_code,omitempty`. `CoverageGraphEdge` is `{src,dst}` child→parent;
`CoverageGraphData` is nodes+edges (non-nil).
Keys: asset `a:<id>`, company `c:<id>`, synthetic root `r:<domain>`.
`hostPortOf` prefers domain, else URL host (deriving a missing port), else IP.
`coverageNodeLabel` prefers URL for service/endpoint, app name for app, then
URL/domain/ip/app/root, else key.
`BuildCoverageGraph(taskID, _)` returns an empty graph for a non-positive task.
It reads every in-scope asset and tested flag, adds in-scope nodes, remembers
parents and company ids, adds a real or synthetic connector root per missing
subdomain root, a node per resolvable company, and edges: subdomain→root,
root/app/ip→company, service→subdomain/IP/root, endpoint→same host:port service
→same host service→subdomain→IP→root. A parent must exist and differ from the
child. Connectors are `InScope=false`.

## Task intercept rules
`TaskInterceptRuleInput` JSON `enabled`, `action`, `kind`, `pattern`, `note`.
`normalizeRuleAction` maps only `allow` to itself, else `block`.
`ListTaskInterceptRules` returns nothing for non-positive ids, else rows ordered
`action, id`. `TaskInterceptRulesSplit` partitions by action. Create/update
normalize the action and are scoped by task. Delete reports removal.
`insertTaskInterceptRules(tx, taskID, rules)` inserts in order, wrapping errors
with the pattern.
