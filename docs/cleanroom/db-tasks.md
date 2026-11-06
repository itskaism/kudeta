# db (tasks) — clean-room behavior spec

Status: spec written 2026-11-01 from the package's behavior, its tests and its
call sites in `server/` and `agent/`. Implementation is authored against this
document. Foundation (`db.go`, `schema.sql`, `constants.go`, `nkey.go`,
`digest.go`) is already owned and out of scope; this spec covers only the task
lifecycle, task-derived registries, conversations and the tool-execution read
model.

## Scope

| file | responsibility |
|---|---|
| `tasks.go` | task create/list/read/patch, pause/queue/status/timeout, cascade delete with asset/anchor exclusion |
| `task_context.go` | per-task inheritance context, ordered LLM chain and quota-exhaustion cursor, intent block helpers |
| `task_archives.go` | archive lifecycle queue, pack/unpack row helpers, manifest snapshot |
| `task_archives_restore.go` | hot-store compaction, restore, delete-stub and archive stats |
| `task_archive_aggregate_stats.go` | archived aggregate merge helpers |
| `task_categories.go` | reusable category registry and batch assignment |
| `task_templates.go` | reusable task preset registry |
| `task_credentials.go` | per-task test-account registry |
| `task_outcome.go` | per-task production/cost card |
| `conversation.go` | chat thread registry and activity stream |
| `commands.go` | tool-execution list/tally |
| `chat_mentions.go` | cursor-paged mention search |
| `*_test.go` | harness tests re-authored from this spec |
| `customtool_test.go` | custom-tool CRUD coverage (implementation lives in the inherited `tools.go`) |

`Task`, `TaskPatch`, `TaskCreateOptions`, `TaskDeleteResult`,
`TaskDeletePreparation`, `TaskArchive*`, `TaskCategory`, `TaskTemplate`,
`TaskCredential*`, `TaskOutcome*`, `TaskLLMProfile`, `TaskSource`,
`TaskLLMTransition`, `Conversation*`, `ChatMention*`, `CommandRecord`,
`ToolStat`, constants and sentinel errors keep their exported names, fields,
JSON tags and signatures.

## Task lifecycle

`CreateTask(description, goal, llmProfileID, timeoutSeconds,
planHeartbeatSeconds)` is the compatibility entry point: a non-nil profile
becomes a one-entry chain; otherwise it forwards to
`CreateTaskWithOptions(description, goal, TaskCreateOptions{LLMProfileIDs,
TimeoutSeconds, PlanHeartbeatSeconds})`.

`CreateTaskWithOptions` validates **before** opening a transaction:

1. more than `MaxTaskSourceCount` (8) source ids → error `too many source
   tasks: got N, maximum is 8`;
2. `NormalizeTaskCompanyIDs` rejects non-positive ids and >32 unique companies
   with `ErrTaskCompanyIDsInvalid`; duplicates collapse while the first-seen
   order is kept; an empty slice yields nil.

Then, in one transaction:

1. insert `explorations(description, goal)` returning its id;
2. insert the origin node: kind `fact`, `state='origin'`, `origin='system'`,
   priority 0, payload summary `Task origin: <description>; Goal: <goal>` plus
   the two raw strings;
3. a negative timeout becomes 0; the heartbeat is raised to
   `MinPlanHeartbeatSeconds` (600) when below it;
4. `CoverageEnabled` defaults to true when nil;
5. a `CategoryID` ≤ 0 fails with `ErrTaskCategoryInvalid`; a missing category
   row fails with `ErrTaskCategoryNotFound` before the task insert;
6. `LLMProfileID`/`ActiveLLMProfileID` default to the first supplied profile;
   `PlanQuietMode`/`LLMRotate` default to true/false when nil;
7. insert the task row (returning id/status/paused/created_at), then relations,
   company scope + asset snapshot, the ordered LLM chain, and task intercept
   rules (`insertTaskInterceptRules`, see the intercept spec);
8. `LLMFailoverState` is `default` without a chain and `ready` with one.

Any failure rolls the transaction back; no exploration row may leak.

Helper semantics inside the same transaction:

- **relations** reject id ≤ 0, a duplicate and the task's own id; each insert
  must affect exactly one live task, else `invalid or duplicate source task id
  %d` / `source task %d not found`.
- **companies** first take `lockCompanyScopeMutation`, then insert one
  `task_scope` row per company (`kind='company'`, `source='manual'`, reason
  `associated with company at task creation`) in request order; fewer inserted
  rows than requested → `ErrTaskCompanyNotFound`. Afterwards the task id is
  appended to `assets.task_ids` for every asset of those companies (which fires
  `sync_task_asset_links`), and `task_asset_links` is upserted with
  `source='company'`, summary `associated with company at task creation: <name>`
  and `source_node_id=NULL`, overwriting only that task/asset pair.
- **LLM profiles** reject id ≤ 0/duplicates and insert with their slice index as
  `position`.

`IsTerminal(status)` is true exactly for `done`, `failed`, `timeout`.

## Task reads and list metadata

`GetTask(id)` returns the alive row (`deleted_at IS NULL`) with hydrated
chain/sources/companies, or `(nil, nil)` when absent. `ListTasks` returns alive
rows pinned first (`pinned_at IS NOT NULL DESC`, `pinned_at DESC NULLS LAST`)
then `id DESC`, and hydrates all rows with three bulk queries (LLM chains,
relations, company scopes). Hydration is one statement per facet; no per-row
query.

Row selection uses `taskCols`: id, name, category id, live category name,
description, goal, exploration id, status, paused, queued, queued_at, queue
mode, legacy profile id, active profile id, parent ref, pinned_at, created_at,
completed_at, timeout seconds, heartbeat, quiet mode, coverage flag, rotate
flag, first_run_at, deadline_at. `Pinned` is derived from `pinned_at`.

`TaskPatch{Name, Pinned, PlanQuietMode}` only touches non-nil flags; re-pinning
keeps the original `pinned_at` (`COALESCE`); unpin clears it. Unknown/deleted
row returns `(nil, nil)`.

`SetParentRef` stores NULL for an empty string.

## Queue, pause, status, timeout

- `SetPaused` writes `paused`.
- `Enqueue(id, mode)` accepts `bootstrap` or `resume`, else
  `invalid queue mode %q`. It sets `queued=true`; `queued_at` keeps an existing
  value while already queued and otherwise takes `now()`; the queue mode becomes
  `bootstrap` when either the stored mode or the requested mode is `bootstrap`,
  otherwise `resume`.
- `Dequeue(id, clearMode)` clears the hold and clears the mode only when asked.
- `SetQueued` maps true→`Enqueue(bootstrap)`, false→`Dequeue(clear=true)`.
- `SetStatus` sets a terminal status and stamps `completed_at` once; a
  non-terminal status clears it.
- `SetTerminalStatusGuarded` only updates a non-terminal row, returns
  `won = rowsAffected > 0`.
- `StampFirstRun` keeps an existing `first_run_at`/`deadline_at`, otherwise
  stamps first run and `deadline = now + timeoutSeconds` when positive (NULL
  when not) and returns the deadline.

## Hydration and LLM chain

A single statement per task (or one bulk statement for a list) reads
`llm_profile_id`, `active_llm_profile_id`, `llm_chain_revision` and the
left-joined chain ordered by position.

`applyTaskLLMContext` fills ids, revision, failover state and reason: `default`
without chain, `ready` when the cursor points at a ready entry, otherwise
`chain_exhausted`; the reason is the `last_error` of the most recently exhausted
entry. A NULL cursor on a non-empty chain is an intentional end-of-chain marker
and is never repaired.

`TaskSourceIDs` and `TaskCompanyIDs` return the stored relations/company scope
ids in creation/row order. `TaskSources` returns live source rows with
task/exploration/description/goal/status. `TaskLLMProfiles` returns the full
ordered chain entries.

`ReplaceTaskLLMProfiles(taskID, profileIDs, activeID)` locks the task row first
(the shared task→profile order), replaces the chain, and rejects a non-positive
active id outside the chain with `active LLM profile %d is not in the task
chain`. `activeID=0` selects the first entry; an empty chain clears both
profile columns. Every replacement or cursor advance increments
`llm_chain_revision` and mirrors the cursor into the legacy
`llm_profile_id`. Terminal tasks may edit the chain.

`MarkTaskLLMProfileQuotaExhausted(taskID, profileID, reason)` and its
`AtRevision` variant lock the task, then:

- `AtRevision` with a differing revision returns `Stale=true` and commits
  without changes;
- a profile missing from the chain returns a zero transition without error;
- a NULL cursor returns `ChainExhausted=true` (idempotent late failure);
- the reason is trimmed, made valid UTF-8 and truncated to 1000 bytes;
- the entry becomes `quota_exhausted` with `last_error`/`exhausted_at` when not
  already so;
- when the failing profile is not the cursor, the transition reports the current
  cursor as `NextProfileID` without advancing;
- from the cursor, the next `ready` entry at a higher position is selected and
  reported with `Advanced=true`; without one the cursor is cleared,
  `Advanced`/`ChainExhausted` are set and the revision is bumped.

Concurrency: two requests that both see the last cursor entry must produce
exactly one `Advanced=true`; the loser reports `ChainExhausted=true`.

`truncateUTF8(s, max)`: `""` for max ≤ 0, replacement of invalid bytes with
U+FFFD, byte-prefix reduced until the result is valid UTF-8.

`ExplorationStore.SetIntentBlockedReason` sets an intent to `blocked` with the
trimmed-to-NULL reason and `completed_at=now()`; `ReopenIntentsByBlockedReason`
reopens matching intents and returns the count.

## Cascade delete

`DeleteTask(id)` is `DeleteTaskCascade(id, false, false)`. `DeleteTaskCascade`
forwards an optional fifth `deleteLLMRecords` flag to
`DeleteTaskCascadePrepared`.

`DeleteTaskCascadePrepared` opens a transaction and locks the task
(`SELECT exploration_id ... FOR UPDATE`); a missing row returns the zero result
and no error.

When assets are deleted or a prepare callback is supplied, it locks `assets`
and `exploration_anchors` in `SHARE ROW EXCLUSIVE` so no writer can add a
phantom asset row or new ownership/anchor reference until commit. With a
prepare callback it resolves exclusive traffic hosts and invokes the callback
before any mutation.

With `deleteAssets`:

- **deletable** assets are those in `task_ids` or anchored by this exploration,
  minus every asset still referenced by another live task through either
  `task_ids` or an anchor; they are deleted and counted in `AssetsDeleted`;
- every remaining asset carrying this task id is updated to remove it and
  counted in `AssetsDetached`.

With `deleteFindings`, findings of the task are deleted and counted. With
`deleteLLMRecords`, `llm_records` rows whose `task_id` casts to the task id are
deleted and counted. `llm_usage` is always retained.

Finally the task and its exploration are deleted and the transaction commits.
Rows for `explorations`/graph children cascade; errors roll back.

## Task archives

Format versions: legacy 1, current 3; `IsTaskArchiveFormatSupported` accepts
`[1,3]`. Streamed LLM records live at `database/llm_records.ndjson`.

States: `archive_queued`, `archiving`, `archive_failed`, `ready`,
`restore_queued`, `restoring`, `restore_failed`, `delete_queued`, `deleting`,
`delete_failed` (constants `ArchiveQueued`, `Archiving`, `ArchiveFailed`,
`ArchiveReady`, `RestoreQueued`, `Restoring`, `RestoreFailed`, `DeleteQueued`,
`Deleting`, `DeleteFailed`).

Sentinel errors: `ErrTaskArchiveNotFound`, `ErrTaskArchiveIneligible`,
`ErrTaskArchiveQueued`, `ErrTaskArchiveDependent`, `ErrTaskArchiveState`,
`ErrTaskArchiveDeleteBlocked`, `ErrTaskArchiveFormatMismatch`.

`TaskArchive` is the retained compact record; `TaskArchiveSnapshot` is the
on-disk manifest. `scanTaskArchive` normalizes a JSON `source_task_ids` text
column, and empty warnings/data_counts/aggregate_stats to `[]`, `{}`, `{}`.

### Queue state machine

- `QueueTaskArchive(taskID)` locks the task. Missing → not found; `queued` →
  `ErrTaskArchiveQueued`; neither paused nor terminal → `ErrTaskArchiveIneligible`.
  A live direct dependent that is not already queued/archiving →
  `ErrTaskArchiveDependent: task N`; when it passes, source ids and the
  remaining timeout (only when paused and deadline-bearing, clamped at 0) are
  snapshotted into an upsert. An existing `archive_failed` row is re-queued and
  reset; any other existing state survives. The returned row must end in
  `archive_queued`/`archive_failed`.
- `TaskArchiveBlockers` returns the lowest live dependent id per source, ignoring
  dependents already queued/archiving.
- `QueueTaskArchiveRestore(id)` moves `ready`/`restore_failed` to
  `restore_queued`, clearing phase/progress/error, else `ErrTaskArchiveState`.
- `QueueTaskArchiveDelete(id)` locks a `ready`/`delete_failed` row, refuses when
  another archive outside the delete queue lists the task as a source
  (`ErrTaskArchiveDeleteBlocked: task N`) and moves it to `delete_queued`.
- `RecoverTaskArchiveJobs` maps `archiving`→`archive_failed` with phase
  `interrupted` and a manual-retry error, `restoring`→`restore_queued`,
  `deleting`→`delete_queued`.
- `ClaimTaskArchiveJob(ctx)` selects the oldest queued row with
  `FOR UPDATE SKIP LOCKED`, flips it to the matching active state, phase
  `starting`, progress 1, and returns it (nil when empty).
- `UpdateTaskArchiveProgress` clamps percentage to 0..100.
  `AppendTaskArchiveWarning` ignores blank warnings and appends JSONB text.
  `FailTaskArchiveJob` maps the active state to its failed state and stores the
  cause text (generic when nil); an unknown active state is an error.
- `IsTaskArchiveRestored` reports a live, non-archived task for the archive;
  missing archive → `ErrTaskArchiveNotFound`.
- `CompleteTaskArchiveRestore` deletes the archive row only for a live restored
  task, else `ErrTaskArchiveState`.

### Snapshot

`SnapshotTaskArchive` and `SnapshotTaskArchiveWithLLMRecords` (nil writer
rejected) run in a read-only repeatable-read transaction coordinated with the
schema migration lock. A missing live task → `ErrTaskArchiveNotFound`.

The snapshot reads, in order: tasks, explorations, exploration nodes, edges,
anchors, task constraints, activity, task relations, task_asset_links,
task_llm_profiles, task_scope, findings, finding traffic bindings and their
snapshots, llm_records (streamed to the writer as one JSON object per line when
requested, else in-memory `[]`), llm_usage, skill_usage, tool_usage,
intercept_pending, side-question sessions/requests, and the union of all asset
ids reached through task ids, links, anchors and finding `asset_ids`.

Rows are serialized one row at a time with `row_to_json` so no single JSONB
array exceeds PostgreSQL limits. `encodeArchiveRows` emits `[...]`;
`writeArchiveRows` emits newline-delimited objects and verifies short writes.
`queryArchiveRows`/`streamArchiveRows` wrap the inner select.

Asset metadata derivation collects lowercase hosts (domain, ip, URL hostname)
and exclusive asset ids: assets with no company and no other live task
ownership/anchor. `taskArchiveAggregates` records token totals, per-profile and
per-day tokens, found/missing skill counts, tool counts, finding severity counts
and a finding summary.

### Complete (archive)

`CompleteTaskArchive(archiveID, snapshot, path, sha256, originalSize,
compressedSize)` requires the current format, marshals counts/stats, and in one
transaction coordinated with migration:

1. lock archive+task; state must be `archiving` and both ids must match;
2. refuse a live dependent;
3. lock assets/anchors `SHARE ROW EXCLUSIVE`;
4. delete pending intercept approvals, LLM records, LLM usage, skill/tool usage,
   side-question sessions, findings, relation/asset-link/chain/scope rows,
   constraints, activity and nodes;
5. detach the task id from assets and delete the still-exclusive archived asset
   ids (same exclusion predicate as cascade delete);
6. blank the exploration and the task row (archive stub: paused, no queue, no
   profiles/company/parent, blank text, timeout 0, coverage true, no pins/run
   times, `archived_at`/`deleted_at = now()`, revision +1);
7. mark the archive `ready`, progress 100, path/checksum/sizes/counts/stats.

### Restore

`RestoreTaskArchive` / `...WithLLMRecords` accept formats 1..3. Streamed-table
metadata must be version ≥2, at most one entry and exactly
`llm_records`→the canonical path; a streamed manifest needs a reader.

The transaction (coordinated with migration) locks archive+task, requires state
`restoring` and matching ids, then:

1. restores assets by natural key: an existing natural asset is reused and the
   task id appended; a row whose old id is taken receives a fresh sequence id
   with a warning; company references to deleted companies are nulled with
   `company_source='explicit'`; every asset row gets the task id merged in;
2. the archived task row is the template; deleted category/company/profile
   references are nulled with warnings;
3. exploration and task stubs are restored (queue cleared; a paused restore
   re-bases the deadline from `remainingTimeoutSeconds` when positive);
4. asset references in anchors, asset links, node payloads and finding
   `asset_ids` are remapped; finding versions are normalized;
5. graph rows insert in FK order; relations with dead sources are skipped with
   a warning; side-question rows, scopes with dead companies, LLM chain entries
   with dead profiles are restored/skipped with warnings; asset links and
   findings insert; traffic bindings restore; streamed LLM records insert and
   must match the manifest count; usage tables and intercept rows restore
   (pending approvals become timed-out denials, `awaiting_result` becomes
   `unknown`, missing `decision_source` is inferred);
6. warnings are stored and phase becomes `database_restored`/85.

`DeleteTaskArchiveStub` requires `deleting`, rechecks dependents, and deletes
the archived task and exploration. `ArchivedAggregateStats` returns the raw
aggregate JSON of every archived task.

### Archived aggregate merge

`archivedTaskAggregates` decodes all stored aggregates.
`mergeArchivedSkillStats(live, archived, missing)` adds archived calls/tasks and
merges agent keys (deduplicated, empty dropped) and the latest timestamp,
falling back to the v1 call-count map when no per-skill stats exist, and returns
entries sorted by calls descending then skill name.

## Categories

Name normalization collapses whitespace and rejects empty or >80-rune names with
`ErrTaskCategoryInvalid`; the natural key is the lowercased name.

- `CreateTaskCategory` returns `ErrTaskCategoryNameConflict` on an existing nkey.
- `ListTaskCategories` is name-ordered and carries the live task count.
- `GetTaskCategory` returns nil when absent.
- `RenameTaskCategory` maps missing → `ErrTaskCategoryNotFound`, duplicate →
  `ErrTaskCategoryNameConflict`, and returns the refreshed count.
- `DeleteTaskCategory` reports whether a row was removed; the FK nulls tasks.
- `SetTaskCategory(taskID, nil)` clears; a positive category must exist; missing
  task → `ErrTaskCategoryTaskNotFound`, missing category →
  `ErrTaskCategoryNotFound`.
- `SetTasksCategory` requires 1..`MaxTaskCategoryBatchSize` (100) positive ids,
  checks the category inside the transaction, updates only live tasks, returns
  those ids and the refreshed category (nil for uncategorized), all atomic.

## Templates

Limits: name 120 runes, description/goal 16000 runes; names collapse whitespace,
texts are trimmed, nkey is the lowercased name. Errors:
`ErrTaskTemplateInvalid`, `ErrTaskTemplateNameConflict`,
`ErrTaskTemplateNotFound`.

Create/update validate all required fields; create conflicts on nkey. Patch
touches only set fields (pointer for text, explicit flags for category/rules),
requires at least one field, and maps unique violation to the conflict error.
Rules marshal to a JSON array even when nil and decode to an empty slice. List
orders `updated_at DESC, id DESC`; delete reports existence.

## Credentials

`TaskCredentialInput.normalize` trims every field, coerces source to `user`
unless it is exactly `agent`, requires domain and username
(`ErrTaskCredentialInvalid`), and requires a password for agent records.

`UpsertTaskCredential` upserts on `(task_id, domain, username)`, replaces
password/source, keeps the stored note when the incoming note is empty, and
bumps `updated_at`. `TaskCredentials` lists by id. `DeleteTaskCredential` is
scoped by task and returns `credential not found` when nothing matched. The
`ExplorationStore` wrappers delegate.

## Outcome

`TaskOutcome` returns the card for one live task; `sql.ErrNoRows` when absent.
Findings split into total, confirmed/resolved/fixed, open, false positive,
duplicate and confirmed severities; retest verdicts split reproduced/fixed/
inconclusive; result-activity token sums, tool-call count, skill misses and
wall seconds (`completed_at|now - first_run_at|created_at`, clamped at 0).

## Conversations

`Conversation` fields and `ConversationPatch{Title, Pinned}` are fixed.

`CreateConversation` inserts the row without profile, locks the referenced
profile (`lockLLMProfileForReference`), then sets the profile, all atomic.
`UpdateConversationProfile` locks the conversation, treats a missing row as a
no-op, locks the profile, and updates.

`ListConversations` orders pinned first by `pinned_at DESC NULLS LAST`, then
`updated_at DESC, id DESC`. `GetConversation` returns nil when absent.
`UpdateConversation` applies non-nil fields and preserves an existing pin time.
`RenameConversation` delegates to title patch; `TouchConversation` bumps
`updated_at`; `DeleteConversation` deletes; `DeleteConversations` deletes the
given ids in one statement and returns the present ones (empty input → empty
slice).

`AppendConvActivity` inserts sanitized activity fields with NULL for empty
strings; `ConvActivityList` pages forward after `sinceID` (default limit 500)
and returns the max id cursor; `ConvActivityPage` pages newest-first before
`before` (default limit 200), fetches one extra to compute `hasMore`, and
returns the window ascending; `ConvActivityDetail` returns the detail or `""`
for a missing row.

`ConversationTokenSummaries` returns per-conversation result-token sums with
profile and created_at text.

## Commands

`ListCommands(expID, q, page, size)` lists `tool_use` rows joined to their
`tool_result` by `tool_use_id`; q matches tool or detail with ILIKE; optional
exploration filter; newest id first. Defaults: size 50, page 0. Returns rows and
the filtered total.

`ToolStats` groups the same filter by tool (blank → `-`) with total and error
counts, ordered by total descending then tool.

## Mentions

`ValidChatMentionKind` accepts finding, company, asset, endpoint, ip, app,
root_domain, subdomain, service. An unsupported kind is `unsupported mention
kind`.

Search escapes `\`, `%`, `_` and ILIKEs label/description fields per kind;
exact id matches sort first. Results carry kind, id, label (≤160) and
description (≤240) and are paged by the last `(id, kind)` key encoded as an
unpadded base64url JSON cursor with kind/query/scope; a cursor over 2048 bytes,
undecodable, invalid kind, mismatched scope/query, or non-positive id is
`ErrInvalidChatMentionCursor`. A page holds at most 20 rows plus a next cursor
when a 21st exists.

## Invariants

- Nothing leaks on a failed create: exploration, origin node, relations,
  companies, chain and rules are one transaction.
- Queue ordering is FIFO by `queued_at`, then id; repeating an enqueue while
  queued never moves the task.
- List hydration is bounded (three queries regardless of task count).
- The task row is always locked before profile rows for chain mutations.
- Asset deletion never removes an asset still owned or anchored by another live
  task.
- Archive snapshot reads one repeatable snapshot; compact/restore/delete are
  transactional and state-guarded.
- Archive restore is idempotent for accounting/traffic retries and reports
  non-recreatable global objects as warnings.
