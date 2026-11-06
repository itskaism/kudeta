# db misc — spec (clean-room)

Behavior contract for the small DB helpers owned by the main thread. No code
transcription; callers and tests define the surface.

## settings.go

Key-value table `settings(key primary key, value, updated_at)`.

- `GetSetting(key) (value, ok, err)`: unset key → `("", false, nil)`; read failure →
  `("", false, err)` — the ok/error split is load-bearing, auth must not read a
  failure as "unset".
- `SetSetting(key, value)`: upsert, updates `updated_at` on conflict.
- `InsertSettingIfAbsent(key, value) (inserted, err)`: insert-only under the primary
  key; conflict → `(false, nil)`; `inserted` is `RowsAffected()>0`. Used for
  first-run-only values (password hash) so a race cannot overwrite.
- `GetBool(key, def)`: missing, unreadable or unparseable → def; accepts `true`/`1`.
- `SetBool`: stores literal `true`/`false`.

## constraints.go (ExplorationStore)

`Constraint{ID,Kind,Text,Origin,CreatedAt}` on `task_constraints`, scoped by
`exploration_id` and cascading with it.

- `ListConstraints`: this exploration only, allow rows first then deny, ascending id
  inside each group (stable prompt/UI order).
- `AddConstraint(kind,text,origin)`: kind must be allow|deny else error; empty
  origin → `system`; returns new id.
- `UpdateConstraint(id,kind,text)`: same kind validation; no row in this exploration →
  `constraint does not exist`; updates `updated_at`.
- `DeleteConstraint(id)`: scoped delete; missing row → same error.

## logs.go

`server_logs(id identity, created_at default now(), level, tag, text)`.

- `InsertLog(level,tag,text)` returns the id.
- `RecentLogs(limit)` and `ListLogsBefore(beforeID,limit)`: newest-first SQL, result
  reversed to oldest-first for the client; beforeID is exclusive; scan errors abort.

## llmhealth.go

Circuit-breaker persistence `llm_profile_health(profile_id pk, fails, trips,
open_until, last_error, last_at)`.

- `LoadLLMHealth`: only rows whose `open_until` is non-null and in the future —
  expired rows are not resurrected after restart; empty `last_error` becomes `""`.
- `SaveLLMHealth`: upsert all mutable fields and stamp `last_at=now()`.
- `ClearLLMHealth`: delete one profile's row.

## tool_usage.go

`tool_usage(tool_key, agent_key, task_id, exploration_id, intent_id, session_id)`.

- `InsertToolUsage`: insert with empty strings → NULL and zero ids → NULL.
- `ToolUsageCounts`: `tool_key → count` over live rows, then add
  `archivedTaskAggregates()` tool counts into the same map; absent keys stay absent.

Invariants: no method changes another table except `ToolUsageCounts` reading
archives; zero-value ids never stored as 0; ordering rules above are exact.
