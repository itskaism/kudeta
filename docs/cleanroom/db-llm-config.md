# db llm config — spec (clean-room)

Behavior contract for `db/config.go` plus the LLM record-table migration it is
gated with. Authored from the call sites and the pinned behavior tests; the
implementation is then written against this document. Exported names, struct
shapes, JSON tags and error values are stable.

## Scope

One module area owns three persisted configuration domains:

- LLM profiles (`llm_profiles`) with their retry overrides, cost-ledger prices,
  active-default invariant and failover-pool ordering.
- Agents, prompt versions and prompt-variable catalogs
  (`agents`, `agent_prompts`, `agent_prompt_vars`).
- MCP servers and tool cache (`mcp_servers`, `mcp_tools_cache`), skill
  visibility (`agent_skill_visibility`) and resource visibility
  (`agent_visibility`).

All timestamps are database-side (`now()` / triggers). No method writes a table
outside its own domain, except where noted.

## Shared rules

- Empty optional text is stored as SQL `NULL` (`NULLIF`) and read back as `""`.
- `api_key` is never JSON-serialized; only the masked hint is.
- A profile's secret is trimmed of surrounding whitespace before any write.
- Reads expose defaults for legacy rows (`COALESCE`), so a NULL column can
  never fail a scan.
- Writes that change rows stamp `updated_at` through the table trigger; the
  code does not set it.

## LLM profile type

`LLMProfile` fields, in this order (`type name json-tag`):
`ID int64 id`, `Name string name`, `Format string format`,
`BaseURL string base_url,omitempty`, `Proxy string proxy,omitempty`,
`Model string model`, `APIKey string -`, `APIKeyHint string api_key_hint,omitempty`,
`RatePerSecond float64 rate_per_second`, `RatePerMinute float64 rate_per_minute`,
`ContextWindowK int context_window_k`, `ThinkingType string thinking_type`,
`ReasoningEffort string reasoning_effort`, `IsDefault bool is_default`,
`Priority int priority`, `PoolExclude bool pool_exclude`, `Streaming bool streaming`,
`MaxTokens int max_tokens`, `MaxTokensField string max_tokens_field`,
`SessionHeaderKey string session_header_key`,
`PriceInputPerM float64 price_input_per_m,omitempty`,
`PriceOutputPerM float64 price_output_per_m,omitempty`,
`PriceCacheReadPerM float64 price_cache_read_per_m,omitempty`,
`PriceCacheWritePerM float64 price_cache_write_per_m,omitempty`,
`Retry RetryOverride retry`.

`RetryOverride{Connect, Empty, Stream RetryRule}` (declared in `llmretry.go`)
with JSON tags `connect`/`empty`/`stream`. The retry clamp comes from
`RetryRule.Clamped` / `RetryOverride.Clamped` (attempts in `[-1,20]`, interval
in `[0,1h]`).

### Read column lists

Two projections exist and MUST stay aligned; both end with the six retry
columns followed by the four price columns:

- `profileCols`: the 7th column is `COALESCE(api_key_hint,'')`; used by
  `ListProfiles`.
- `profileColsKey`: the 7th column is `COALESCE(api_key,'')`; used by
  `ActiveProfile`, `ProfileByID` and `PoolProfiles`.

Order: id, name, format, base_url, proxy, model, <hint|key>, rate_per_second,
rate_per_minute, context_window_k, reasoning_effort, is_default, priority,
pool_exclude, thinking_type, streaming, max_tokens, max_tokens_field,
session_header_key, retry_connect_attempts, retry_connect_interval_ms,
retry_empty_attempts, retry_empty_interval_ms, retry_stream_attempts,
retry_stream_interval_ms, price_input_per_m, price_output_per_m,
price_cache_read_per_m, price_cache_write_per_m.

Text NULLs become `""`; boolean/float/int NULLs become false/0.

### Reads

- `ListProfiles`: all rows by ascending id, hints only.
- `ActiveProfile`: the row with `is_default`, key included, or `(nil, nil)`.
- `ProfileByID(id)`: one row by id, key included, or `(nil, nil)`.
- `PoolProfiles`: failover chain, keys included. A row qualifies when it has a
  key or `format='ollama'`, and is either active or not `pool_exclude`. Order:
  `is_default DESC, priority DESC, id ASC`.

### Save

`SaveProfile(p) (int64, error)` inserts when `ID==0`, else updates that row:

1. Trim `p.APIKey`. Recompute `p.APIKeyHint`; only when the trimmed key is at
   least 4 characters set it to `"…"` plus its last four characters, otherwise
   keep the supplied hint. For a new row with no key, persist NULL.
2. Clamp `p.Retry`.
3. Insert/update all profile columns except prices and `is_default` (activation
   is separate). A blank key on update selects the "keep stored secret" UPDATE,
   which leaves `api_key` and `api_key_hint` untouched.
4. After a successful main write, store the four price columns with a second
   UPDATE. A price failure is returned even though the row already exists.

Return the profile id (the new id on insert).

### Delete

Sentinels:

- `ErrActiveLLMProfileDelete` — active row may not be deleted.
- `ErrLLMProfileReferencesChanged` — retry budget exhausted.
- `ErrLLMProfileNotFound` — no such profile.

`DeleteProfile(id)` delegates to `DeleteProfileContext(ctx, id)`.

`DeleteProfileContext` wraps the caller context in a 15s timeout and makes at
most 8 attempts. Before each attempt a cancelled context returns its error.
When `deleteProfile` reports "retry", the loop repeats; after exhaustion it
returns `ErrLLMProfileReferencesChanged` wrapping the id. Any other error is
returned as is.

One attempt is one transaction:

1. Lock, with `FOR UPDATE`, every referencing task (direct chain, active cursor
   or membership), ordered by id; then every referencing agent and conversation,
   ordered by id. A helper returns the locked ids per kind.
2. Lock the profile row. Missing → `ErrLLMProfileNotFound`. Active →
   `ErrActiveLLMProfileDelete`.
3. Re-list references in kind/id order. Any reference not in the task/agent/
   conversation lock sets → roll back and report retry (no new child lock may
   be taken while holding the profile lock).
4. Re-read the member rows `(task_id, position, task.active_llm_profile_id=id)`
   of the deleted profile, then delete the profile.
5. For each affected task: if it was not the active cursor, bump
   `llm_chain_revision`. If it was, select the nearest later `ready` member and
   either move the active + chain pointers to it, or (none) clear the whole
   chain and both profile pointers. Every branch bumps the revision.
6. Commit.

Agent/conversation bindings and task memberships clear themselves through
`ON DELETE SET NULL` / foreign keys, keeping the child-first lock order.

### Activation

`SetActiveProfile(id)` in one transaction clears `is_default` on all rows then
sets it on `id`. A zero affected count → `ErrLLMProfileNotFound`. Commit.
The partial unique index keeps at most one active row; a caller changing the
default concurrently may see the transaction blocked, never a second default.

## Agents

`Agent` fields/JSON tags: `ID id`, `Key key`, `Name name`,
`Description description`, `Role role`, `Builtin builtin`, `Enabled enabled`,
`LLMProfileID *int64 llm_profile_id`, `MaxTurns max_turns`,
`RunSecs run_seconds`, `WebSearch web_search`, `InteractiveShell
interactive_shell`, `WrapupPrompt wrapup_prompt`, `WrapupMaxTurns
wrapup_max_turns`, `TaskTimeoutWrapupPrompt task_timeout_wrapup_prompt`,
`TaskTimeoutWrapupMaxTurns task_timeout_wrapup_max_turns`, `TriggerRunMode
trigger_run_mode`, `TriggerMergeMode trigger_merge_mode`, `TriggerMaxParallel
trigger_max_parallel`.

Column order: id, key, name, description, role, builtin, enabled, max_turns,
run_seconds, web_search, interactive_shell, wrapup_prompt, wrapup_max_turns,
task_timeout_wrapup_prompt, task_timeout_wrapup_max_turns, trigger_run_mode,
trigger_merge_mode, trigger_max_parallel, llm_profile_id. Missing text →
`""`; missing numbers → 0 / 600 / 5 as encoded in the projection; nullable
`llm_profile_id` maps to nil.

- `ListAgents`: ascending id.
- `GetAgentByKey`: one row or `(nil, nil)`.
- `AgentBindingCounts`: grouped, no N+1. Returns enabled MCP visibility counts
  per agent id, enabled skill-visibility counts per agent id, and tool-binding
  counts per agent key from the `tools.agents` JSON array. All three maps are
  non-nil and empty on absence.
- `CreateAgent(key,name,desc)`: insert role `assistant`, `builtin=false`,
  `enabled=true`, empty description → NULL, return the row.
- `UpdateAgentMeta` / `DeleteAgent`: only rows with `builtin=false`.
  Prompt rows and visibility cascade.
- `SetAgentMaxTurns` / `SetAgentRunSeconds`: negative → 0.
- `SetAgentLLMProfile(key, id)`: unknown key is a no-op commit. Otherwise lock
  the agent row, then the profile row `FOR KEY SHARE` (nil skips), then write
  the binding (nil clears). Missing profile → `ErrLLMProfileNotFound`.
- `SetAgentWebSearch`, `SetAgentInteractiveShell`, `SetAgentWrapupPrompt`,
  `SetAgentWrapupMaxTurns`, `SetAgentTaskTimeoutWrapup`: direct single-column
  writes.
- `SetAgentTriggerBehavior`: runMode whitelist `serial|parallel` else
  `serial`; mergeMode whitelist `by_task|all|none` else `by_task`; negative
  maxParallel → 0.

### Prompts

- `PromptVars(agentID)`: by `var_name`, never nil.
- `CurrentPrompt(agentID)`: current version text; none → `("", nil)`.
- `SeedPromptIfEmpty`: no-op when `current_prompt_id` is non-NULL, else save
  the template as version 1 with note `built-in default`.
- `SavePrompt(agentID, template, note, by)`: transaction; next version is
  `max(version)+1`; insert the version (`NULLIF` note/by), point
  `current_prompt_id` at it, return the version.
- `ResetPromptToDefault`: `SavePrompt` with note
  `restore to built-in default`.
- `ListPromptVersions`: newest version first.

### MCP servers

`MCPServer` fields/JSON tags: ID, Name, Transport, Command (`omitempty`), Args
(`json.RawMessage`), Env (`json.RawMessage`), URL (`omitempty`), Enabled,
Insecure, TimeoutSeconds, LastConnectAt/OK/Err (pointers, `omitempty`), Tools
(`[]string`, `omitempty`).

- `ListMCP`: ascending id; NULL text → `""`; timeout NULL → 120; raw JSON
  bytes preserved; cached tool names attached per row after the row cursor is
  closed (tool-cache failures ignored).
- `MCPToolNames` / `MCPToolsDetailed`: cached rows by `tool_name`.
- `SaveMCPTools`: transaction; delete the server's cache, then upsert each
  supplied tool (descriptions update on conflict).
- `UpdateMCPHealth`: stamp time/ok/error (`NULLIF`); the WHERE skips the write
  when ok and error are unchanged and a timestamp already exists.
- `SaveMCP`: empty args → `[]`, empty env → `{}`, timeout `<=0` → 120; insert
  when ID==0, else full update.
- `DeleteMCP`: transaction; delete its MCP visibility rows then the row.

### Skill / resource visibility

- `AgentSkillNames`: enabled names for an agent, ascending.
- `SkillAgents`: agent ids with an enabled row for the name.
- `SetAgentSkillVisibility`: transaction; delete all rows for the agent, then
  upsert the supplied names enabled.
- `ToggleSkillVisibility`: on = upsert enabled; off = delete the pair.
- `DeleteSkillVisibility`: delete all rows for the name.
- `AgentVisible` / `ResourceAgents`: enabled rows by agent+kind or kind+id.
- `SetAgentVisibilityKind`: transaction; delete the agent's kind, then upsert
  each id enabled.
- `ToggleVisibility`: same upsert/delete shape for one triple.

## LLM record migration

`llmRecordsSchema` creates `llm_records` and its two indexes if absent.
`llmRecordsMigrate` idempotently adds `task_id`, `worker`, `profile_name`,
`raw_request`, `raw_response`. `EnsureLLMRecordsTable` runs both inside one
transaction that first joins the schema-migration advisory lock, then commits.
Running the migration repeatedly is a no-op; inserting raw bodies into a
migrated table round-trips them.

## Invariants

- At most one `is_default` row; activation is the only writer of it.
- Profile deletion preserves the task failover cursor and takes child locks
  before the profile lock.
- `api_key` never leaves via JSON and never appears in list results.
- Retry values reaching SQL are clamped.
- Optional empty text is never stored as `""`.
