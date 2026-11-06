# db usage — clean-room behavior spec

Status: spec written 2026-11-01 from behavior, existing tests, schema and call
sites in `llmrec/`, `server/` and `db/`. Implementation is authored against this
document. Foundation (`DB`, `settings`, `coordinateWithSchemaMigration`,
`archivedTaskAggregates`, `llm_profiles` columns) is already owned and out of
scope; this spec covers the metering ledger, the retry-policy settings row, the
tool catalog and the two re-authored tests. Every file carries
`SPDX-License-Identifier: MIT`.

## Scope

| file | responsibility |
|---|---|
| `llm_usage.go` | schema bootstrap, one-row insert, token rollups by task/model, profile, day, judge |
| `llmretry.go` | rule types, clamping, layering, global retry policy settings row |
| `tools.go` | built-in seed/reset, agent-binding edits, catalog reads, custom-tool CRUD |
| `llmretry_test.go` | profile override round-trip and global policy behavior |
| `llm_usage_test.go` | insert attribution and every usage rollup shape |
| `tools_test.go` | seed/reset, binding edits, refresh and system protection |
| `activity_page_test.go` | reverse activity paging and intent-list paging contract |

Exported names, struct fields, JSON tags, method signatures and the settings key
are fixed. `ModelTokenStat` and `ProfileUsage`/`ProfileDayUsage` are part of the
wire surface.

## Metering ledger (`llm_usage.go`)

`LLMUsage` is the always-on, content-free metering row. Fields: `TaskID`,
`ExplorationID`, `Worker`, `Model`, `ProfileName`, `LatencyMs`, `InputTokens`,
`OutputTokens`, `CacheRead`, `CacheWrite`, `Status`; JSON tags are the snake_case
field names. It is distinct from `llm_records`: every completion writes one row
on success and on error.

`llmUsageSchema` creates `llm_usage` idempotently:

- `id BIGSERIAL PRIMARY KEY`, `ts TIMESTAMPTZ NOT NULL DEFAULT now()`;
- nullable `task_id`, `exploration_id BIGINT`, `worker`, `model`,
  `profile_name`, `latency_ms`, `status`;
- token counters `input_tokens`, `output_tokens`, `cache_read`, `cache_write`
  are `INTEGER NOT NULL DEFAULT 0`;
- indexes on `task_id`, `(task_id, model)` and `exploration_id`.

`EnsureLLMUsageTable` opens a transaction, takes
`coordinateWithSchemaMigration` (advisory schema lock), executes the schema
script, commits. Rollback runs on every early return.

`InsertLLMUsage` appends one row. Empty `TaskID`/`Worker`/`Model`/`ProfileName`
become SQL NULL via `NULLIF`; `ExplorationID` is stored only when `> 0`
(otherwise NULL); counters and status are written verbatim. No validation and no
retry — callers treat an error as log-and-continue.

`ParseExpID` parses a session's exploration segment as base-10 `int64`; empty,
malformed or negative input yields `0`.

### Rollups

All aggregations read `llm_usage` and never `llm_records`.

`TokenByModel(taskID)` returns one `ModelTokenStat` per `model` for rows whose
`COALESCE(task_id,'')` equals the argument: model (`NULL`/empty collapsed to
`(unknown)`), call count, sum of each token counter (zero when null). Order:
total input+output descending, then model ascending. Missing task → empty,
non-nil slice. `ModelTokenStat` fields: `Model`, `Calls`, `InputTokens`,
`OutputTokens`, `CacheReadTokens`, `CacheWriteTokens` with those JSON tags.

`UsageByProfile` returns global all-time spend per profile name: name, calls,
distinct task count, token sums. Rows for every profile, including the empty
name. After the live query it merges `archivedTaskAggregates()` profile buckets
by name, adding calls/tasks/tokens. Then `applyCostEur` fills `CostEur`; finally
results sort by total tokens descending, then name ascending. Empty result is a
non-nil slice. `ProfileUsage` adds `CostEur *float64` (`omitempty`).

`applyCostEur` reads `name` and all four `price_*_per_m` columns from
`llm_profiles` (zero when null), keeping the **first** row per name. A bucket is
priced only when at least one of that profile's four prices is non-zero. Fresh
input is `InputTokens - CacheReadTokens`, clamped at zero (input includes the
cached subset; charging both double-counts). Cost in EUR per 1M tokens:
`fresh*price_in + output*price_out + cache_read*price_read +
cache_write*price_write`, divided by `1e6`. Unpriced bucket keeps `CostEur=nil`.

`UsageDaily(days)` returns per-(profile, UTC day) buckets for the last `days`
days, defaulting to 365 when `days <= 0`. Live rows bucket through
`to_char(ts AT TIME ZONE 'UTC','YYYY-MM-DD')` under
`ts >= now() - days*interval '1 day'`. Archived `ProfileDayUsage` buckets merge
by (name, date) only when their date is at least
`UTC now - days` formatted `YYYY-MM-DD` (string comparison). Result sorts by
date ascending, then profile name ascending. Buckets carry name, date, input,
output and cache-read tokens; empty result is non-nil.

`JudgeUsageStats(days)` scopes to `worker='judge'`. Totals (calls and all four
token sums, all-time) come from one `COUNT/SUM` scan; the daily series covers
the last `days` days (default 30 when `days <= 0`) as date, calls, input and
output, ascending by date. The default bounds only the series. Empty series is
non-nil.

## Retry policy (`llmretry.go`)

Settings key `llm_retry_policy` holds one JSON object. A missing key, empty
value, read error or malformed JSON all read as the zero policy (every layer on
its built-in default).

`RetryRule{Attempts, IntervalMS}` JSON `attempts`/`interval_ms`: attempts `0` =
unset/default, `-1` = explicitly disabled, `>0` = literal; interval `0` = keep
the caller's ladder, `>0` = fixed milliseconds.

- `Interval()` returns `0` for `IntervalMS <= 0`, else the millisecond duration.
- `Or(fallback)`: each zero field is filled from the same field of `fallback`,
  non-zero fields win; used to layer a profile override over the global policy.
- `Clamped()`: attempts below `-1` become `-1`, above `20` become `20`;
  interval below `0` becomes `0`, above `3_600_000` becomes `3_600_000`.

`RetryOverride` has `Connect`, `Empty`, `Stream` (`RetryRule`). Its `Clamped`
clamps the three rules.

`LLMRetryPolicy` has `Connect`, `Empty`, `Stream`, `Breaker`, `Intent` with those
JSON tags. `Clamped` clamps all five.

`(*DB).LLMRetryPolicy()`: nil receiver → zero policy. Otherwise `GetSetting`;
error, missing or empty → zero policy; unmarshal success returns the clamped
value. It does not write.

`(*DB).SetLLMRetryPolicy(p)` marshals `p.Clamped()` and upserts the settings
value through `SetSetting`.

## Tool catalog (`tools.go`)

`Tool` fields/tags are fixed: `Key` (`key`), `System` (`system`),
`Description`, `Schema` (`json.RawMessage`), `Agents []string`, `Enabled`,
`Kind`, `Exec`, `Deferred`, plus `Calls` — a runtime ledger aggregate that is
never stored in `tools`. `toolCols` is the nine read columns in struct order.

Empty `schema` defaults to `{}`; empty `agents` to `[]` on every write.
`scanTool` scans the nine columns, decodes agents JSON best-effort (bad JSON
leaves the slice empty) and normalizes nil to `[]string{}`.

- `SeedTool`: insert with `system=true`, `enabled=true`; `ON CONFLICT (key) DO
  NOTHING` so page edits survive restarts.
- `AddAgentToToolBinding(agentKey, keys)`: for each key, append the agent only
  when not already a member (`agents ? $1`); sequential, first error wins.
- `RemoveAgentFromToolBindings(agentKey)`: strip the agent from every array
  containing it.
- `RemoveAgentFromTool(agentKey, toolKey)`: the single-row form.
- `UpsertToolForce`: insert or overwrite description/schema/agents, always
  `system=true`, `enabled=true` (explicit reset).
- `RefreshToolDefaults`: update description/schema and `updated_at=now()` for
  `system` rows only; custom/unknown keys are no-ops.
- `ListTools`: all rows ordered by key. `GetTool`: one row, `(nil,nil)` when
  absent.
- `CreateCustomTool`: insert `system=false` with desc/schema/agents/enabled/
  kind/exec/deferred; duplicate key is an error.
- `UpdateCustomTool`: update the same fields on `system=false` rows only.
- `DeleteCustomTool`: delete `system=false` rows only.
- `ListCustomTools`: `system=false` rows ordered by key.
- `UpdateTool(key,desc,schema,agents,enabled)`: update the page-editable fields
  for any row; the key itself never changes.

## Activity paging contract (test surface)

`ActivityPage(filter, before, limit)` reads newest-first with an exclusive
`id < before` cursor, trims to `limit` (default 200), reports `hasMore` when a
`limit+1` row existed, and reverses the page to ascending id order.
`ActivitySessionFilter` selects by node id, main segment (0 includes legacy
NULL), worker, or nothing. `ActivityMaxID` returns the task-wide max id.
`ListByKindPage(kind, before, limit)` is the same reverse contract for
exploration nodes (default limit 300, newest-first within a page).

`activity_page_test.go` proves, against a live database: interleaved sessions
are selected by predicate rather than id range; every page is ascending and
overlap-free; paging backward reconstructs exactly the session; `hasMore` stays
true until the oldest page; the first page contains the newest row; the
snapshot cursor is at least every session max. `ListByKindPage` covers more than
three 10-row pages without gaps or duplicates and stops with `hasMore=false`.

## Invariants

- Rollups are deterministic for equal totals (name/date tiebreakers).
- Archive merge is additive and keyed by name (and date); no row is dropped.
- Token counters never shrink during merge; empty collections are non-nil.
- Clock windows are UTC and inclusive of the boundary day.
- Tool writes default empty JSON and never mutate `system` except
  `SeedTool`/`UpsertToolForce` (`true`) and `CreateCustomTool` (`false`).
- Clamping happens before persistence and after parsing; stored values never
  violate `llm_profiles_retry_check`.
