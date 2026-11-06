# db (graph): behavior spec

Authored 2026-11-01 from package behavior, tests and call sites. Foundation
(`db.go`, `schema.sql`, `constants.go`) is owned elsewhere.

## Scope

| file | responsibility |
|---|---|
| `exploration.go` | graph CRUD, intent lifecycle/cancellation, activity, tokens, sessions |
| `exploration_sources.go`, `intent_admission.go` | inherited read views, open-intent rollback |
| `lessons.go`, `skill_gaps.go`, `skill_usage.go` | lessons, skill misses and call ledger |
| `triggers.go` | triggers, scheduler watermarks, task events |
| `*_test.go` | re-authored integration coverage |

Exported names, struct fields, JSON tags, SQL result shapes and signatures are
kept. Every file starts with `// SPDX-License-Identifier: AGPL-3.0-or-later`.

## Text sanitation

`utf8Clean` replaces invalid UTF-8 with U+FFFD and strips NUL. `jsonbClean`
removes genuine `\u0000` escapes (even backslash parity) so `jsonb` accepts
the payload; literal `\\u0000` survives.

## Graph model

`Node` mirrors one `exploration_nodes` row (kind, payload, priority, state,
origin, owner, blocked_reason, delete_reason, created_at) plus anchors and
read-only provenance tags (`SourceTaskID`, `Inherited`). `Activity` mirrors one
`activity` row; `Detail` is loaded lazily and `MainSeg` is nil for non-main rows.

`CreateExploration(description, goal)` inserts and returns the id. `Root`
returns description (NULL → `""`) and goal. `Exploration(id)` binds a store;
`ID()` returns the bound id.

`AddNode` inserts the payload plus anchors in one transaction (duplicate
anchors ignored). `AddIntent` uses intent/open with origin `planner` when
empty; `AddGoal` uses goal/open at priority 0. `OriginFactID` returns the
origin fact or 0. `Anchor` ignores non-positive ids; anchor and `Link` are
idempotent. `SetNodeState` clears `blocked_reason` and bumps
`content_version`. `UpdateGoalPayload` replaces goal payload and
`DeleteGoal` removes it (same `goal does not exist` error, goal-scoped).
`ClaimIntent` moves open → running with an owner and reports whether it won.

Reads are exploration-scoped. `ListByKind` defaults to 500 newest-first;
`ListByKindPage` defaults to 300, takes an exclusive `< before` cursor and
reports `hasMore` from a `limit+1` fetch. The filtered page/count helpers add
`payload->>'summary' ILIKE '%q%'`. `CountFinishedIntents` counts
`done|blocked|exhausted`; `CountOpenIntents` counts `open`; `GetNode` returns
nil,nil when absent; `Nodes` defaults to 2000 oldest-first.

`NodesPage(filter, page, size)` clamps page ≥1 and size 1..200 (default 20),
filters kind/state sets, ILIKEs payload text or origin, and also matches an
exact id for a numeric or `#`-prefixed query. It returns the page and total,
ordered id ascending when `Asc`, else descending. `NodesByIDs` and
`EdgesTouching` return id-ordered rows; `Edges` defaults to 5000.
`FactsYielded` returns `fact` targets of `yields` edges, oldest first.

`FindingLineage` returns the node, backwards-reached ancestors and their
internal edges (empty for a missing node). `FindingIntents` maps finding to
producing intent; the `...Terminal` variant requires a terminal producer.

`Frontier` returns open intents by priority desc, id asc (default 50).
`HasActiveIntent` matches open/running; `HasOpenGoal` matches an open goal;
`OpenGoalFingerprint` comma-joins sorted open-goal ids. `Stats` counts by kind.

## Intent state machine

Terminal states are `done`, `blocked`, `exhausted`, `stopped`.

- `SetIntentState` writes the state, clears `blocked_reason`, bumps
  `content_version`, and stamps `completed_at` only for terminal states.
  `CompareAndSetIntentState` adds an `expected` predicate and returns whether
  this call won.
- `ReopenIntent` (bool) and `ReopenBlockedIntents` (count) reopen
  blocked/exhausted/stopped or blocked rows and clear completion fields.
  Startup instead uses durable runtime recovery: uncertain running identities
  and legacy intents pause for owner review, not speculative action replay.
- `SoftDeleteIntent` requires open/running/paused (else wraps
  `ErrIntentStateConflict`), locks the row, sets `deleted`/`delete_reason`,
  stamps completion and deletes side sessions in one transaction, returning the
  prior payload summary (`intent not found` when absent).
- `CancelIntent` hard-deletes the intent and the exclusive downward cone:
  goals and origin facts are protected; a descendant joins only if every
  incoming parent is already in the deletion set. `yields`/`derived_from` are
  the downward relations, any relation is a parent edge. For every deleted
  intent it first writes per-UTC-day token rollup rows (`worker='token-ledger'`,
  `kind='result'`, metadata `cancelled_intent_id`/`token_day`/`token_rollup`)
  from `intentTokenRollup`, deletes its activity and side sessions; deleted
  findings lose their `findings` row first. Nodes are deleted individually and
  a count mismatch aborts the transaction (`intent cleanup changed
  concurrently`). The result counts intents, facts, findings and activities.
- `DiscardOpenIntent` deletes activity then the node only when it is still an
  `open` intent; failure to remove exactly one row errors.

`intentTokenRollup` replays `usage`/`result` rows in id order: a result with
usage is authoritative; a result without usage takes the latest cumulative
`usage` frame (result date wins); a trailing usage frame represents an
interrupted run and is booked at its own time. Zero-usage frames are skipped.
Buckets are rounded to UTC midnight and returned in day order.

## Activity stream

`AppendActivity` stores an activity row with empty strings as NULL, sanitized
text, default `{}` metadata, and returns the new id. `ActivityList(nodeID,
sinceID, limit)` (default 300) returns rows after the cursor plus the new max
cursor, optionally node-scoped. `...ForTerminalIntent` joins the intent and
requires a terminal state while excluding `thinking`/`usage`.

`ActivitySessionFilter.cond` selects one node id, main segment (0 also matches
legacy NULL), worker, or nothing. `ActivityPage` reads newest-first (default
200), trims, reports `hasMore`, and reverses to ascending order; the terminal
variant applies the same boundary. `ActivityMaxID` returns the max id (0 when
empty); `ActivityDetail` returns the detail or `""`. `CurrentMainSeg` = max seq
(0 when none); `ListMainSessions` appends implicit segment 0; `NewMainSession`
inserts max(seq)+1.

`ActivityTrace*` methods select summaries, skip `thinking`/`usage`, default to
500 (100 for searches), and ILIKE `summary OR detail`; a nil node limits to
rows with a node id. `ActivityTraceSearchExcluding` excludes one node
(non-positive → plain search). `ActivityByIDs` returns details in id order and
skips `thinking`; its terminal variant also skips `usage` and requires a
terminal intent. `AssetRefs` returns anchored intent/fact/finding refs newest
first, using payload `summary` then `text`. `AddStandaloneFinding` and
`TaskScope` delegate to `AddFinding`/`GetTaskScope`.

## Token and list aggregates

`TokenDailyAll(days)` (default 30) sums result tokens per UTC day; `TokenTotal`
sums one exploration; `TokenTotalsAll`, `LastActivityAll` and `GoalCountsAll`
group globally. `TaskListMetricsAll` returns per-live-task tokens, latest
activity, goal total/met, running intents and severity buckets via laterals.
`TokenStatsByWorker` groups by worker. `TokenStatsBySession` keys mainagent as
`main:<seg>`, planner as `plan`, local intents as `intent:<id>`, excluding
other kinds and foreign nodes.

## Direct-source inheritance

`DirectSourceStores` resolves live direct relations in relation order; `TaskID`
returns the live bound task or 0. Inherited views append source rows and tag
them `SourceTaskID`/`Inherited`; live source intents are hidden by the
`inheritedIntentTerminal` gate. `ListByKindPageWithSources` merges one
`limit+1` page per owner (default 20), trims and totals. `GetNodeWithSources`
and the `Activity*WithSources` reads resolve the owner and use terminal
boundaries; the "all" search merges ascending ids and caps at the limit.
`ActivityDetailWithSources` falls back to `ActivityByIDsWithSources`, which
orders local and source details by id. `AssetRefsWithSources` tags and sorts
refs, hiding live source intents.

## Lessons

Lessons are evidence-gated and deterministic. `lessonText` replaces control
characters with spaces, collapses whitespace and truncates (cue 160, action
320, detail 200). `lessonDedupeKey` is SHA-256 over
`kind|category|company|lower(cue)|lower(action)`.

`ExtractLessonsForTask` requires the live task row, derives cue (vulnclass,
then name, then `finding`) and label (summary, then name, then `a confirmed
issue`) per finding, and writes:

- `confirmed|resolved|fixed` → `Confirmed <cue>: <label>`; a latest
  `reproduced` retest adds a positive retest lesson;
- `false_positive|duplicate|ignored|risk_accepted` → `Do not re-report without
  new mechanics: <label> (prior <status>)`;
- latest retest `fixed|inconclusive` → `Recheck before reporting <cue>: a prior
  retest was <verdict>`.

Each lesson needs cue, action and source id; evidence is
`ON CONFLICT DO NOTHING`; the dedupe key upserts and refreshes `updated_at`;
the count of distinct touched lessons is returned. `TaskLessons` ranks scope
matches, then positive < negative < caution, then support/id (default 8);
support is evidence count. `LogLessonUsage` accepts only `shadow`/`inject`.
`RenderLessons` writes the "not instructions" header and one flattened line
per lesson (`- [kind, N evidence] cue: action`, ≤4 evidence items), stopping
before `maxChars`; empty input renders `""`.

## Skill metering

`InsertSkillUsage` NULLs empty keys and zero ids. `SkillGaps` groups misses by
skill/agent/category, keeps ≥1-miss groups, orders misses desc, last seen
desc, skill (default 50). `SkillStats` groups resolved calls with distinct
tasks/agents and last use, then merges cold archives; `MissingSkillStats`
(default 20, max 200) does the same for misses. `RecentSkillCalls` (default 50,
max 200) is newest-first; `SkillCallsByTask` groups by task. Archive merges add
counts, union agents and keep the latest timestamp.

## Triggers and scheduler

`AgentTrigger` carries six conditions, messages and a JSON-text tool list
(empty → `""`). `CreateTrigger` inserts and returns the row; `UpdateTrigger`
rewrites all fields except `last_fire`; deletes remove rows. List reads order
by id, NULL-check the timestamp and tolerate malformed JSON. `TouchTriggerFire`
stamps `now()`. `GetSchedState` returns `""` for a missing key; `SetSchedState`
upserts. Event reads share `TaskEvent`:

- `NewFindingsSince` returns finding nodes/payload for live tasks above the
  watermark; `NewToolCallsSince` returns `tool_result` rows with paired
  `tool_use` detail; `MetGoals` returns met-goal payload text/summary;
- `TimedOutTasksSince` and `NewTasksSince` return live tasks above the
  watermark (task id doubles as node id; summary = goal).

All event reads ascend by watermark and exclude deleted tasks.