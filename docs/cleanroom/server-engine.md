# server (engine) — clean-room behavior spec

Status: spec written 2026-11-01 from observed behavior, call sites and tests.
Implementation is authored against this document. The area owns the scheduler,
work control, task timeout settlement, lifecycle bookkeeping and task/intent
control. It does not own the manager, `goals.go` admission, the agent runtime or
the DB.

## Scope

| file | responsibility |
|---|---|
| `engine.go` | scheduler state and loops, exec/work contexts, steering hooks, activity persistence |
| `engine_timeout.go` | settle gate, in-flight accounting, deadlines, timeout settlement |
| `task_control.go` | HTTP task/intent control and batch control |
| `engine_*_test.go`, `task_*_test.go`, `manager_*_test.go` | behavior coverage for the above, delete/admission regressions, metrics, localization |

Identifiers listed below keep their names and signatures so callers compile
unchanged. User-facing errors are Korean, using `zz_i18n_consts.go` where a
constant exists. Log lines stay diagnostic English.

## Engine state

`NewEngine(m)` sets an 800 ms debounce, a broadcaster and all maps.
`started`, `lastAct`, `llmCalls`, `goalFP`, `paused`, `deleting`, `dropCnt`,
`plannerRound`, `settling`, `deadline`, `stamped`, `inflight`, `coordStarted`
are task-keyed `sync.Map`s; peers also write `deleting`, `started`, `settling`,
`deadline`, `stamped` and `coordStarted`. `deleteMu` serializes the delete
barrier with admission. `runtimeMu`/`runtimes` own the task runtime (ctx,
cancel, wg). `execMu`/`execCtx`/`execCancel` own the recreatable task exec
context. `workMu`/`work` map an intent id to its `workExecution` (cancel, one
buffered done error, winning action). `steerMu`/`steerBox` queue steering.
`resolve`, `resolveAuthoritative` and `readiness` are installed after
construction; a nil resolver yields `(nil, nil)`.

## Cancellation causes

Every cancellation carries an `*agent.AbortCause`: user/orchestrator pause, the
paused race guard, delete, goal met, settle drain timeout, planner kill, user
work pause/cancel. Detach uses `AbortWorkFinished`.

`taskExecutionPaused` is true only for `paused_by_user`,
`paused_by_orchestrator`, `paused_on_reload`, `paused_race_guard`,
`queued_for_admission`, `llm_unavailable_queued` and `task_deleted`; other
causes, notably `goal_met`, are terminal.

## Task lifecycle

`Pause(id,cause)` sets the pause flag and cancels the exec context.
`BeginDelete` takes `deleteMu`, wins once, installs the barrier and a temporary
pause, then cancels with `AbortTaskDeleted`. `AbortDelete(id,keepPaused)` is a
no-op without a barrier, always clears the barrier, keeps the pause only when
asked, then notifies. `Resume(t)` reads under `deleteMu` and returns early for
nil/deleting tasks; otherwise it clears the pause and notifies.
`registerTaskRoutines` creates/reuses the runtime and counts `n` routines;
`runTaskRoutine` runs under it and releases one slot. `StopTask` installs the
barrier, cancels exec and runtime, waits, deletes runtime/exec/per-task state
and clears the barrier.

`execContextFor` returns a cancelled `AbortPausedRaceGuard` context while
paused, else reuses a live context or creates a cause-cancellable one.
`cancelExec` cancels the current one if present.

`beginTaskOperation` reads under `deleteMu`, rejects a deleting task and
increments the atomic in-flight slot. `decInflight`/`inflightCount` adjust and
read it; delete can wait for zero safely.

## LLM-call accounting

`BeginLLMCall`/`EndLLMCall`/`ActiveLLMCalls` keep a per-task atomic gauge;
`EndLLMCall` clamps at zero. `touch` stores the current unix second.

## Scheduling

`Run` is idempotent: it refuses a deleting task, registers `1+Workers()`
routines, starts the planner and named workers (`work#N`), starts the
coordinator and kicks a round only without active intents. A duplicate call
notifies.

The planner loop uses `plannerHeartbeatInterval` (floor
`db.MinPlanHeartbeatSeconds`) and one debounced round per `edge`/`heartbeat`
wake. It skips a missing planner, paused, deleting, terminal, settling,
goalless and quiet-duplicate states. A goalless task with no active intent
settles `done` via `SetTaskStatusGuarded` and emits `goallessTaskDoneSummary`;
otherwise it drains triggers without an LLM call. Quiet mode skips an unchanged
goal fingerprint while work is active, failing open on store errors.

A real round re-arms the heartbeat, admits an operation, stamps the first run,
emits `plannerRoundSummaryFmt`, drains triggers, counts the LLM call, runs
`planner.Plan` under a clock context and routes error or completion (persist
`done`, `cancelExec(AbortGoalMet)`). The post-round fingerprint is stored.

Workers poll with 1.5 s sleeps, skip paused/deleting/settling/terminal tasks,
admit one operation and call `runWorkerStep`; 800 ms sleep follows an empty
claim. `runWorkerStep` claims from `Frontier(20)` through `claimNext` and calls
`runIntent`.

## One intent execution

`runIntent` assumes a `running` intent and one held operation. It pins a rotated
profile when `LLMRotate` is set, stamps/touches, and rolls `running → open` when
the clock context is already cancelled or deletion started. It then derives a
cause-cancellable work context, registers the handle, wraps emit/intercept
contexts, and builds `steerHooks` with the nudge counter and limit. The worker
runs, replaying `model_error` up to the policy count with backoff while both
contexts live and the task is not paused or settling.

After execution the work cause is captured, `killed` is computed, and the
handle is detached; a released HTTP reservation falls back to the cause-named
action. `pause`/`cancel` persist `running → paused` and return the persistence
error; cleanup is the handler's job. A cancelled task context rolls to `open`
for a pause, `exhausted` while settling, or `stopped` for a terminal task. A
planner kill marks `stopped` and notifies. Other results map to `done`,
`blocked` or `exhausted` (`max_turns`, `timeout`); an exhausted chain stores
`IntentBlockedLLMQuota` instead of a transition. Finish with `NotifyDone`.

Named execution claims a generation-fenced runtime identity before the worker
turn. Completion persists the real receipt and result attribution. Operator and
peer messages enter the durable task-owned mailbox; in-memory notifications only
wake scheduling. A message is not acknowledged on a failed pre-turn path.
Explicit agent resume checks state and reserved concurrency; an engagement
pause still needs owner resume. There is no detached human-message run path.

## Work control

`registerWork`/`detachWork` add and remove the handle; detach cancels with
`AbortWorkFinished`, drops steering, and returns the action plus a completion
callback that sends the final error on the done channel.

`ControlWork` accepts `pause|cancel`. Missing work wraps
`errWorkControlConflict` in Korean; a second action uses
`errWorkControlBusyFmt`. The first caller records the action, cancels with the
matching cause, and waits on done, the caller context or 30 s. Abandoning the
wait uses `errWorkControlWaitFmt` and releases only that reservation; the cause
still settles the intent.

`SteerWork` requires live work and non-blank text, then appends FIFO;
`drainSteer` pops the oldest. `KillWork` cancels with `AbortKilledByPlanner`.
Both report missing work as an English tool error.

`steerHooks.PreToolUse` drains steering and blocks the call with an instruction,
else delegates. `PostToolUse` delegates. `Stop` honors an inner prevent or
blocking decision, then reruns a thinking-only turn up to `limit` total nudges;
`limit<=0` or a nil counter disables it. `isThinkingOnlyTurn` inspects the
latest assistant message and requires no text and no tool use; no such message
is false.

## Activity persistence

`emitActivity` appends through `appendActivity` (three attempts, 25 ms linear
sleeps). Failure increments the drop counter and logs reason class, count,
preview, tool identity and an `ExplorationDiag` probe for FK violations.
Dropped rows are not published; stored rows get id/time, publish and touch.
`dropReason` maps 23503/23505/other, `preview` flattens and rune-truncates,
`isFKViolation` detects 23503.

## Resolvers

`SetReadiness` installs the global predicate; `Ready` is false without one. A
plain resolver is non-authoritative; the authoritative variant makes a nil
result final. `snapshotFor` returns the pair honoring authority; `ReadyFor`
requires both non-nil.

## Task timeout

Constants: drain grace 90 s, poll 2 s, maximum sleep 30 s.

`isSettling`/`markSettling` are the one-shot gate. `taskDeadline` prefers the
in-process value and seeds it from the handle. `resetTimeoutRevival` clears
settling/deadline/stamped/coordinator state. `stampFirstRun` is once per
process, clears its stamp on failure and stores the returned deadline.
`clockCtx` adds an `agent.TaskClock` (`final` for the terminal round); without
a deadline a non-final context is unchanged.

`startDeadlineCoordinator` is idempotent, skips nil/no-timeout/deleting tasks
and runs `deadlineCoordinator`, which polls to terminal, naps at most 30 s and
settles once. `settleTask` marks settling, drains in-flight work up to the
grace, hard-cancels with `AbortSettleDrainTimeout` plus 3 s, runs the final
round and writes a guarded `done`/`timeout`. `runFinalPlannerRound` waits for a
planner, uses an independent final clock, admits, emits
`timeoutFinalRoundSummaryFmt`, plans with drained triggers and reports whether
the goal was met.

## Task control API

`maxBatchControlIDs` is 100. `taskControlResult`, `intentControlResult` and
`batchControlItem` keep their JSON wire form.

`normalizeBatchTaskIDs` trims, canonicalizes and de-duplicates in order; raw
invalid text stays visible as `valid=false` and canonical duplicates collapse.

`applyTaskControl` delegates with `AbortPausedByUser`. Pause runs under
`concMu`, re-resolves the handle, rejects stale/deleting, admits, rejects
terminal and paused (`errTaskCtrlTerminalPause`, `errTaskCtrlAlreadyPaused`),
pauses, persists, compensates on failure unless already paused/queued, then
cancels the task chat and reconciles. Resume uses `admitPausedTask`.

`applyIntentControl` loads the node, detects inherited read-only intents,
requires an intent kind, then: pause needs `running` and `ControlWork(pause)`;
resume needs `paused`, CASes to `open` and notifies; cancel accepts
open/running/paused, requires a trimmed reason (`errIntentCtrlReasonRequired`),
stops running work, hard-deletes via `CancelIntent` or soft-deletes via
`SoftDeleteIntent`, cancels the worker side and notifies with the pre-delete
summary and reason.

`controlTasksBatch` caps the body at 256 KiB, decodes `task_ids`/`action`,
accepts pause/resume, enforces 1..100 normalized ids
(`errTaskCtrlBatchSizeFmt`) and reports per-item results in a 200 response.

## Invariants

- One live run per intent, one control action per work.
- A barrier stops new operations; admitted ones drain.
- A paused task never receives a live context; resume never clears a barrier.
- Failed controls compensate installed state.
- Terminal tasks neither re-plan nor hold a slot.
- Every counted LLM call is decremented.
