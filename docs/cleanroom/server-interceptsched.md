# server interception, approvals and scheduling: behavior spec

Status: spec written 2026-11-02 from the HTTP surface, the `db`/`guard`/`intercept`
contracts and the existing behavior tests. The implementation is authored from
this document. Every file carries `SPDX-License-Identifier: AGPL-3.0-or-later`.

Tool names, route paths, JSON keys, status codes, exported/unexported helper
names and user-visible messages are fixed because routes, the frontend and
sibling packages depend on them.

## Scope

| file | responsibility |
|---|---|
| `scheduler.go` | trigger tick loop, interval fires, finding/goal/timeout/tool-call/task-create event fires, persisted watermarks |
| `intercept.go` | guard wiring, scope lookup, model fallback reviewer, intercept rule CRUD, approval list/filter/detail/decision, judge configuration and usage |
| `agent_runtime.go` | engagement-owned durable agent registry and operator mailbox routes |
| `intercept_*_test.go`, `agent_runtime_test.go`, `agent/session_header_test.go` | boundary, lifecycle and session-header behavior tests |

`intercept.go` consumes the `db`, `guard`, `intercept`, `llmrec`, `scope` and
`llm` packages unchanged. Handler wiring lives in `server.go` and is not part of
this slice.

## Scheduler

A `Scheduler` owns one `Server`, a store and a tick duration. Production calls
`newScheduler(s)`: it copies `s.m.pg` and uses a five-second tick. `Run(ctx)`:

1. returns immediately without a store;
2. seeds watermarks through `init`;
3. ticks until cancellation, running `s.reconcileConcurrency()` and then one
   `step()` per tick.

`init` seeds a watermark only when its state key is still empty. Seeding reads
the relevant event source at watermark 0 and stores the highest node id (0 when
the read fails or is empty). This ensures only events created after the first
start fire. The keys are:

| key | meaning |
|---|---|
| `last_finding_id` | highest finding node id already observed |
| `fired_goals` | JSON array of goal node ids already consumed |
| `last_timeout_id` | highest timed-out task id already observed |
| `last_toolcall_id` | highest tool-result activity id already observed |
| `last_taskcreate_id` | highest newly created task id already observed |

`step` reads all enabled triggers; a read error or an empty list ends the tick.
It then runs, in order: interval fires, finding fires, goal fires, timeout
fires, tool-call fires, task-create fires.

The scheduler resolves firing through a `start` sink set to
`Server.StartTriggeredRun`; a method fallback calls it when a zero-value
scheduler has no sink.

### Trigger selection

Each event reader selects the triggers whose matching flag is true:
`OnFinding`, `OnGoalMet`, `OnTaskTimeout`, `OnTaskCreate`, and `OnToolCall` with
a non-empty `ToolNames` set. Interval fires need `IntervalSec > 0`. A trigger
may match several event kinds.

### Watermarks

Finding, timeout, tool-call and task-create readers parse the stored decimal
watermark (garbage → 0), read events strictly above it, and advance the
watermark to the highest observed node id **even when no trigger matches**.
This prevents a trigger enabled later from replaying the historical backlog.
The advance happens once per scan, after every event has been considered.

Goals use the fired set instead: every read goal id not in the set is consumed
and stored, whether or not a trigger matches. The set is persisted only when it
changed.

### Firing

Every fire passes a title, a message (trigger-specific text plus a bracketed
context footer) and the task binding `(taskID, mergeable=true, taskDesc,
taskGoal)`; interval fires pass task id 0 and `mergeable=false`.

- Interval: due when `LastFire` is nil or at least `IntervalSec` elapsed.
  `TouchTriggerFire(id)` is called before the fire; errors are ignored. Title
  `Scheduled trigger · HH:MM`; footer `[This run was triggered by the schedule]`
  followed by a leading-space timestamp in ` 2006-01-02 15:04:05 MST` form.
- Finding: title `Finding trigger · task#<id>`; footer
  `[This run was triggered by a task finding]` plus
  `Finding: [<vulnclass>/<severity>] <summary>`.
- Goal: title `Goal trigger · task#<id>`; footer
  `[This run was triggered by a task goal completion]` plus `Goal met: <summary>`.
- Timeout: title `Timeout trigger · task#<id>`; footer
  `[This run was triggered by a task timeout]`.
- Task create: title `Task-create trigger · task#<id>`; footer
  `[This run was triggered by a task creation]`.
- Tool call: title `Tool trigger · <tool> · task#<id>`; footer
  `[This run was triggered by a tool call]`, then `Tool:`, `Input:` and
  `Output:` lines. Input and output are capped at 1500 runes by `trunc`. A
  failing `report_finding` call (no committed finding) is skipped for every
  trigger. Trigger tool names are matched case-insensitively by
  `containsFold`; non-listed tool names are skipped.

`trunc` returns the input unchanged at or below the limit; otherwise it keeps
the first `max` runes and appends `…(truncated, <total> chars in total)` where
the total counts runes before truncation.

### Store boundary

The scheduler depends on a narrow store interface: listing enabled triggers,
the five event readers, `TouchTriggerFire`, and get/set of scheduler state.
`*db.DB` satisfies it. Reads that back watermarks and fired goals are made
through `mustState`, which drops errors and yields the empty string.

`GetSchedState`/`SetSchedState` are the only persistence for scheduler state.
`SetSchedState` failures during event scans are ignored; a fired-goal save
failure is logged with the `[scheduler]` prefix.

## Intercept wiring (`intercept.go`)

### Guard and scope

`chatGuard` builds `guard.NewWithInterceptor(s.m.interceptor)` and installs
`s.scopeForContext` on it. It is called for every chat agent apply so a fresh
guard is always paired with the current interceptor.

`scopeForContext` resolves the task id from the intercept context. Missing
task context, manager or store → no policy. It loads the task by decimal id, its
pinned scope source/digest, and compiles/caches the policy by digest in a
process-wide `sync.Map`. Empty source or a compile error → no policy.

### Model fallback reviewer

`wireInterceptReviewer` installs one reviewer closure:

1. profile id 0 resolves through `ActiveProfile`; a still-zero id is an error
   (`no usable judge model is configured`).
2. `providerForProfile` must succeed (`judge model profile %d is unavailable`);
   a failure still returns the resolved profile id.
3. the context is tagged with `llmrec.WithWorker(ctx, judgeWorkerLane)` where
   `judgeWorkerLane = "judge"`, so usage is attributed to the judge lane.
4. `reviewCompletion` sends one JSON-encoded `ReviewInput` as the single user
   message against the supplied system prompt.
5. `intercept.ParseVerdict` must yield an action; otherwise the error is
   `invalid model verdict format: it must contain the decision, actual action, consequence if successful, and matched rule`.
6. success returns an `intercept.Decision` with action, reason text and profile
   id.

`streamCollectText` issues one completion with thinking disabled, temperature
0, `MaxTokens = 1024`, collects text deltas and returns the text. Stream errors
abort.

### Rule CRUD

All rule handlers first require a store (`s.pg`, 503 without one) and call
`interceptor.Invalidate()` after a successful mutation.

- List: 500 on error; `nil` becomes `[]`; body `{"rules":[…]}`.
- Create: decode and validate; 400 on either failure; create with all request
  fields; 200 with the row.
- Update/delete/toggle: `id` path integer, 400 `bad rule id` when unparseable.
  Update validates the body like create. Delete answers `{"deleted": id}`.
  Toggle decodes `{"enabled":bool}` and answers `{"ok":true,"enabled":…}`
  (500 body errors for delete/toggle/create/update).

`interceptRuleReq` carries name, enabled, priority, match target/type/pattern,
action, message and the timeout triple. `validateInterceptRuleReq` returns the
first failure: empty name; match target outside `tool_name|tool_input`; match
type outside `string|regex`; empty pattern; action outside `allow|deny|ask`;
and, for a regex, a compile error. Messages are English and stable.

### Approval lists

`interceptListPending` answers `{"pending":[…]}` (500 on error, `nil` → `[]`).
`interceptGetOne` parses `id` (400 `bad pending id`), 500 on error, 404 `not found`
when absent.

`interceptFilterParams` accepts status `""|pending|allowed|denied|timeout` and
decision source `""|model|rule|unknown`, returning the typed filter or a 400
message naming the allowed values. `interceptPageParams` defaults page/size to
1/20, floors page at 1, floors size at 1 and caps it at 100.

`interceptListTaskItems` and `interceptHistory` share the same shape. Without a
`taskID` the task variant answers 400 `bad task id`. When neither page nor size
is present and the filter is empty, they use the unpaged readers
(`ListTaskIntercepts`/`ListAllIntercepts(200)`) and report `total` as the row
count. Otherwise they use the paged readers with the parsed page/size/filter and
also return `page` and `page_size`. Errors are 500. `nil` rows become `[]`.

### Approval detail and execution navigation

`interceptDetail` requires a positive numeric id (400 `bad approval id`),
500 on error, 404 `not found`, else 200 with the detail (audit included).

`interceptExecution` requires a positive id. Deleted task/session errors answer
410 Gone; `ErrInterceptExecutionUnavailable` answers 409; other errors 500.
`nil` target: when a positive `conversation` query id names a missing
conversation, answer 410 with `The conversation has been deleted`; a lookup
error is 500; otherwise 404 `The approval record has been deleted or does not exist`.
Success returns conversation id, task id, session, sequence and the activity DTO
items.

### Decision

`interceptDecide` parses a positive-less id as an integer (400 `bad pending id`),
decodes `{"decision":"allowed"|"denied"}` (400), then calls
`interceptor.Decide(id, allowed)`. `intercept.ErrAlreadyDecided` → 409, other
errors 500, success `{"ok":true}`.

### Tool configuration

`interceptGetToolConfig` returns `{"enabled_tools":[…]}` (500 on error).
`interceptSetToolConfig` decodes `{"enabled_tools":[…]}` (400), replaces a nil
list with `[]`, persists and answers `{"ok":true}` (500 on error). No explicit
invalidation is needed because the setter invalidates.

### Judge configuration and usage

`interceptGetJudgeConfig` returns the resolved configuration. The setter
decodes an `intercept.JudgeConfig`, requires fail action in `allow|ask|deny` and
ask timeout action in `allow|deny` (400 with messages naming the values),
persists (500) and answers `{"ok":true}`.

`interceptJudgeUsage` uses `s.m.PG()` rather than the handler store helper: with
no store it answers 200 with empty totals and an empty daily slice. Otherwise
`days` defaults to 30 and `JudgeUsageStats` errors are 500.

## Durable agent messages (`agent_runtime.go`)

`POST /api/tasks/{id}/agents/{agentID}/messages` admits operator mail to a
task-owned runtime identity. The actor comes from authentication, never JSON
sender fields. Referenced findings must belong to the route task; expanded
snapshots remain bounded and visibly mark truncation.

The committed message is the inbox/outbox record. Identical sender/client-id
retries return the same row; changed payloads conflict. Body size is measured in
UTF-8 bytes (8192), with engagement message and reply-depth limits. The GET route
pages the durable mailbox by message id. Delivery and acknowledgment are
separate transitions; merely listing history does not acknowledge model mail.

Queued agents can receive messages before claiming work. Sending ordinary mail
does not resume a paused engagement. Explicit agent resume is generation- and
quota-checked, and a paused engagement still requires owner resume. The graph
scheduler claims the real intent; no detached, unpersisted message execution
path remains. Uncertain running work pauses after restart rather than replaying
external actions.


## Tests

Tests are re-authored from this document:

- pure tests cover filter/page/rule validation, judge usage without a store,
  scheduler rune helpers, scheduler watermark/firing with a fake store and
  session-header injection;
- PostgreSQL-backed tests skip when no test database is configured: approval
  filter/paging, detail/execution, judge usage aggregation, finding watermark
  integration;
- the live reviewer test skips unless `KUDETA_REVIEW_LIVE_CONFIG` names an
  external model config.