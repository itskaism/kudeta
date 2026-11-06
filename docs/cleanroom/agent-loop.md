# agent loop: behavior spec

Status: spec written 2026-11-01 from behavior, call sites in `server/`, the
existing tests and the harness API. Implementation is authored against this
document. Every file carries `SPDX-License-Identifier: AGPL-3.0-or-later`.

This slice is the agent run loop: the four LLM roles (planner, worker, main
agent, chat agent), round-0 goal decomposition, and the context plumbing that
carries deadlines, cancellation causes and run attribution. The graph, tool and
prompt layers are separate slices; this document only fixes how the loop drives
them.

## Scope

| file | responsibility |
|---|---|
| `planner.go` | event-driven planning round, trigger rendering, shared plan todos |
| `worker.go` | one-intent execution, resume/message turns, proxy env, run dirs |
| `mainagent.go` | human chat that observes and steers the task |
| `chat.go` | generic task-independent conversation runner |
| `goals.go` | round-0 goal/constraint/scope decomposition |
| `taskclock.go` | task deadline on the context and budget clamping |
| `terminalreason.go` | terminal-state and interruption-cause rendering |
| `cancelcause.go` | named abort causes and context lookup |
| `runinfo.go` | per-run attribution on the context |
| `worker_intervention_test.go` | worker session/message identity |
| `terminalreason_test.go` | reason coverage, cause propagation, rendering |
| `stagnation_test.go` | repeated-direction detection contract |

Exported names, signatures, struct fields and JSON tags are fixed. Unexported
helpers named here (`plannerSystem`, `workerSystem`, `chatSystem`, `proxyEnv`,
`ensureRunDir`, `terminalText`, `runTrace`, `clampMaxDuration`) are also part of
the package's test surface.

## Shared run context (`runinfo.go`, `taskclock.go`)

`RunInfo` carries `TaskID`, `ExplorationID`, `IntentID` and `SessionID`.
`WithRunInfo` stores it; `RunInfoFrom` returns the zero value when absent.
`explorationID(ts)` returns 0 for a nil store. A planner/main/chat run has
`IntentID` 0; only workers set it. Chat sets only `SessionID`. Tool assembly
reads this before wiring per-run closures; consumers treat every field as
optional.

`TaskClock` carries `DeadlineUnix` (0 = no task timeout) and `Final` (the
coordinator's terminal planner round). `WithTaskClock`/`taskClockFrom` follow
the same context-value pattern.

`clampMaxDuration(deadlineUnix, ownBudget)` returns `(eff, clamped)`:

- no deadline → `(ownBudget, false)`, unchanged;
- with a deadline → `eff = max(1s, until(deadline))`, capped at a positive
  `ownBudget`; `clamped` is true when the deadline binds (`ownBudget <= 0` or
  remaining ≤ ownBudget).

The effective value is never ≤ 0 because the harness reads ≤ 0 as unlimited.

## Cancellation causes (`cancelcause.go`)

`AbortCause{Code, Short, Text}` implements `error` through `Text`. `cause` and
`Causef` build one. Every cancellation site attaches a registered cause so the
trace names the initiator. The registry is fixed and groups task-level causes,
per-work causes, chat causes and process causes; codes are unique, short labels
stay ≤ 40 runes, and detail text is longer than the label.

`AbortReason(ctx)` reads `context.Cause`:

- live context → `ok=false`;
- `*AbortCause` (checked with `errors.As`) → its code/short/text, `ok=true`;
- `context.DeadlineExceeded` → `deadline_exceeded` plus an explanatory text;
- `context.Canceled` without a cause → `canceled_no_cause`;
- anything else → `other` with a one-line description.

## Terminal rendering (`terminalreason.go`)

`runTrace` holds the latest tool call (`startedAt`, `id`, `name`, `input`,
`at`, `pending`). `start` records a pending call; `done` clears pending only
for the matching id.

`reasonHint` maps every `harness.TerminalReason` to an operator-facing
explanation. `terminalReasonLabel` renders the empty reason as
`context_canceled`; `terminalReasonHint` handles unknown reasons.

`terminalText(ctx, term, trace)` returns a one-line summary and a Markdown
detail block. Cancellation reasons (`aborted_streaming`, `aborted_tools`) or an
empty reason with a cancelled context render as interrupted, name the cause via
`AbortReason` (or say it is unavailable), and report the stage. Budget reasons
(`max_turns`, `timeout`) report the cap and wrap-up. Other reasons report the
terminal label and hint. Detail also carries the underlying error, partial
output for aborts, turn count, duration, token totals and the last tool, a
pending tool is marked "no result returned"; a completed one is not blamed.
`roundDur` rounds under a minute to 100 ms, under an hour to a second, else to
a minute.

## Planner (`planner.go`)

`Planner` holds the provider, model, transcript store, context window, turn
cap, kill/steer callbacks, proxy, web search, work dir, optional compactor,
lessons block and a per-exploration todo map guarded by a mutex.

Constructors and setters: `NewPlanner`, `SetCompactionWindowResolver`,
`SetCompactor`, `SetNonStreaming`, `SetNoaEnabled`, `SetMaxTokens`, `SetProxy`,
`SetWebSearch`, `SetConstraintInject`, `SetLessonsBlock`, `SetKillWork`,
`SetSteerWork`. nil constraint resolver means inject. `maxTokens` returns 0
without a resolver; `compactionWindow` prefers the resolver.

`todoFor` lazily creates one `actool.TodoStore` per exploration. `renderPlannerTodos`
is empty with no items and otherwise lists status marks with the "advance
accordingly" instruction.

`TriggerEvent` kinds: `done`, `finding`, `goal`, `hint`, `goal_deleted`,
`goal_edited`, `cancelled`. `renderTriggers` is empty without events or a store
and otherwise emits one bullet per event; cancelled prefers the captured
summary, done includes the truncated worker output and produced fact ids.
`factIDsYielded` formats ids as `#n`; `intentSummary` returns `?` on a miss;
`workerOutput` picks the last `result` (else the first `text`) activity and
truncates detail at 800 runes via `truncOutput`.

`renderGraphOverview` marshals the snapshot; a marshal error falls back to an
empty string so the model can call the tool.

`Plan`:

1. advance the compactor; build a planner `ToolSet` with recorder, assets, task
   id, coverage gate, kill/steer callbacks and the task-root owner;
2. take planner tools minus coverage tools plus the default tools, attach
   `RunInfo`, call `AugmentTools` and defer cleanup;
3. compose situational text from triggers plus the graph overview; on `Final`
   append the task-timeout planner instruction;
4. create the task dir, attach the review context, render the system prompt
   (lessons, optional constraints/scope/opsec), build the deferred boundary;
5. clamp the duration to the task clock, choose the per-run or task-timeout
   settlement, and build `agentcore.Options` with bypass permissions, web fetch
   through the proxy, search options, proxy Bash env, task dir/tool output dir,
   shared todos and optional transcript session `exp<id>-planner` plus noa;
6. choose the opener: triggers → point at changes; heartbeat → patrol wording;
   heartbeat with no active intent → "must dispatch";
7. run `captureRun`, tag emitted activities `worker="planner"`, and return the
   tool set's `GoalMet`/`Reason`.

## Worker (`worker.go`)

`WebSearchOpts` is the shared search selection (`Enabled`, `Backend`,
`BraveKey`, `TavilyKey`, `Proxy`, DeepSeek coordinates). `Worker` additionally
holds the finding recorder, run timeout, extra tools and the per-run resolvers.

`WorkerSessionID(explorationID, intentID)` is `exp<e>-worker-i<i>`.
`workerChatMarker(requestID)` wraps the id in `<!-- KUDETA_WORKER_CHAT:… -->`;
`hasWorkerChatMessage` matches only user turns containing that marker.

Setters mirror the planner plus `SetRunTimeout`; `settleWrapUpPrompt` tells a
budget-exhausted worker to persist everything and end with one plain sentence.

`defaultToolsExcept` removes tools by name from the defaults. `proxyEnv(addr,
ca)` returns nil without an address and otherwise sets upper/lower HTTP(S)
proxy, `ALL_PROXY`/`all_proxy` and `NODE_USE_ENV_PROXY`; with a CA it also sets
`SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `GIT_SSL_CAINFO` and
`NODE_EXTRA_CA_CERTS`.

`ensureRunDir(base, taskID, intentID)` returns (and best-effort creates)
`<base>/tasks/<taskID>`, adding `/i<intentID>` for intentID > 0. `cmdOutDir`
appends `cmd-output`.

Prompt assembly: `workerSystem` renders the editable body plus the traffic
block only when a CA (recording) is present, plus the per-intent artifact
spec. `intentAssetIDs` reads `asset_ids`; a malformed or missing payload yields
nil. `renderIntentTask` embeds the raw payload and intent id. `renderWorkerGraphOverview`
removes `coverage`, marshals, and adds the "digressing is good" framing; a
marshal error gives "".

`Execute` and `ExecuteWithMessage` (trimmed request id/message) delegate to
`execute`. That function:

1. builds the `ToolSet` (recorder, task, coverage, assets, intent owner,
   enrich, finding notification), appends worker tools plus host tools plus the
   defaults minus MultiEdit/Glob/Grep, attaches `RunInfo` with the intent and
   augments tools;
2. creates the intent dir, attaches the review context, renders the system
   prompt with lessons and constraints, appends the intent block, the intent's
   concrete assets (registering them in scope when coverage is on), and the
   launch sentence;
3. clamps the task clock against the run timeout, picks settlement, builds
   options (bypass, proxy web fetch/Bash, search, run dir, `MaxTurns`,
   `MaxDuration`, `ToolOutputDir`, compaction, scratch todos, optional hooks,
   transcript session from `WorkerSessionID`, noa) and the intent-tagged emit;
4. uses the overview as the launch message (falling back to a sentence), then
   resumes the transcript, re-unlocks skills and composes the chat message with
   the marker; an already-recorded request id becomes "Continue";
5. runs `captureRunSession` and returns its reason, `tsx.Writes()` and error.

## Main agent (`mainagent.go`)

`MainAgent` serves human chat. `Chat` builds a `human` tool set with recorder,
assets, task, coverage, notify/resume/goal/hint callbacks and the steer
callback; adds main tools plus defaults; attaches `RunInfo`; creates the task
dir and review working directory; renders the prompt plus artifact tail; and
runs one session with proxy/search settings, turn cap, compaction, scratch
todos, main-agent settlement, optional transcript (`exp<id>-main`, segment
suffix `-s<n>` beyond zero) and noa. The transcript is resumed first and skills
re-unlocked. Emitted activities are tagged `worker="mainagent"`; the returned
text is the assistant reply.

## Chat agent (`chat.go`)

`ChatAgent` is a pure assistant running on `DefaultTools` only. `SetGuard`
wires optional hooks. `Chat` derives `<workDir>/sessions/<sessionID>`, gates
the configured search options by the per-turn flag, attaches `RunInfo` with the
session id, augments tools, renders `chatSystem` (stored/default body plus work
dir notice), and runs one session with the caller's turn/duration budgets, the
session work dir and output dir, compaction, settlement and optional
transcript. History is resumed and skills re-unlocked before the run. Emits are
tagged with the agent key.

## Goal decomposition (`goals.go`)

`GoalSpec` is `{text, vulnclass}`. `DecomposeGoals` delegates to
`DecomposeGoalsWithProvider` with streaming and no cap; a nil provider returns
nil.

The provider variant attaches a stable `exp<id>-goals` transcript session id
(when a store exists), builds a `goals` tool set, renders the decomposer prompt,
always exposes `set_goals` + `set_constraints`, and exposes `add_task_scope`
plus the scope tail only with a store and positive task id. The description
rides in the user message. It runs at most 8 turns with background tasks off,
emits steps as `worker="planner"`, then reads goal nodes back and returns
non-blank specs. A nil store returns nil after the run.

## Tests

Tests are re-authored from this document:

- session ids are stable and chat markers match only their own user turn;
- every terminal reason has a hint, abort causes are well formed, causes cross
  the context chain, fallbacks distinguish live/cancel/deadline, rendering
  keeps causes and partial output, and a completed tool is not called
  in-flight;
- repeated directions below the threshold stay quiet, reach it after three
  normalized matches, and are disarmed by a later finding.

## Invariants

- Every run exits through `captureRun`/`captureRunSession`; activities are
  tagged with the role before emit.
- Working directories are created before any session starts.
- Task deadlines only tighten budgets; without one, behavior is unchanged.
- Cancellation text always comes from `AbortReason`, never from a guess.