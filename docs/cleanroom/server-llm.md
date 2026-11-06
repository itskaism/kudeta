# server LLM — spec (clean-room)

Behavior contract for `server/task_llm.go`, `server/llmpool.go`,
`server/llmretry.go` and `server/task_resolution.go`. Authored from the pinned
call sites and tests; the implementation is written from this document. Package
identifiers named here are the wire into `server.go`, `server_mgmt.go` and
`engine.go` and MUST keep their shape.

## Scope

This area owns everything that turns a stored LLM profile into a provider for a
task and keeps that provider alive:

- the per-role runtime (`taskLLMRuntime`) that every task agent calls;
- the failover pool that wraps a provider in the fallback chain;
- the retry policy that the same-provider replay window consumes;
- the read-only "which model would this role use" report;
- the task-agent bundle that wires runtimes into planner/worker/main agents.

It does not own the profile table, the provider cache or HTTP routing; those are
`db/`, `server.go` and `server_mgmt.go`.

## Failure vocabulary

`taskLLMError{taskID, chainExhausted, cause}` wraps every failure the router
already handled. `Error()` prefixes a task id when the chain is exhausted;
`Unwrap` returns the cause. `isTaskLLMRuntimeError` and
`isTaskLLMChainExhausted` match it with `errors.As`; `engine.go` uses both to
suppress a worker replay.

`isQuotaExhaustedError(err)` is strict: nil is false; the call is delegated to
`agent.IsQuotaExhaustedMessage`. A plain 429, auth failure, 5xx, transport
error or oversized-context error is not a quota failure and never advances the
chain on its own.

## Consecutive-failure escalation

A per-`(task, profile)` counter trips after three consecutive failed calls on a
chain profile. The trip consumes the counter (the next failure starts at one)
and advances the chain exactly like a quota failure, with the true last error in
the reason. Any successful call deletes the counter. Counters are package state
behind one mutex; `resetLLMFailStreaksForTest` clears all of them.

## Selection

`taskLLMSelection` carries the task pointer, profile id, chain revision,
provider and the `agent.RetryConfig` resolved for this call. Profile id 0 means
"no explicit chain" (Agent binding or global provider) and disables chain-state
mutation.

`taskLLMRuntime{s, taskID, agentKey}` resolves per call. Precedence:

1. Agent binding (`agentBindingProvider`).
2. The task's explicit chain when non-empty. A nil active cursor is
   `taskLLMError{chainExhausted: true}`. A per-run pin from the context replaces
   the head **only when the pinned id is a member of the current chain**; the
   chain must also be in the ready state.
3. `globalProvider`.

`current()` uses a background context; `currentFor(ctx)` honours the pin. Every
path reloads the task row, rejects a missing task and syncs its chain state into
the live `Task` before selecting.

`activeCfg` mirrors that precedence read-only for per-setting fallbacks.
`nonStreaming` reports `!cfg.Stream`; `maxTokens` reports `cfg.MaxTokens`; both
fall back to streaming / 0 when nothing resolves.

`parseTaskID` accepts a positive decimal int64 only.

## Context pin

`llmProfilePinKey` is an unexported context key; `withLLMProfilePin` stores an
int64 and `llmProfilePinFrom` reports `(0, false)` for nil/absent contexts.

## Stream hooks

`taskLLMStreamHooks` supplies three callbacks:

- `current(ctx)` — the selection to try.
- `exhaust(selection, cause)` — persist the failure at the selection's
  revision and return `db.TaskLLMTransition`.
- `transition(selection, transition, cause)` — emit the operator audit.

The production hooks call
`MarkTaskLLMProfileQuotaExhaustedAtRevision(taskID, profileID, revision, reason)`
and re-sync the task afterwards. `Stream` and `Complete` tag the context with
`llmrec.WithTaskID`.

## Same-provider replay

`sameProviderStreamRetries = 2`. `sameProviderRetryBackoff(attempt)` is
`min(500ms << attempt, 4s)`; it is a variable so tests can zero it.
`sameProviderRetryPolicy(retry)` starts from that pair, replaces the count with
a non-zero `StreamAttempts` (negative clamps to 0 = off) and replaces the ladder
with a fixed `StreamInterval` when positive.

`isRetryableStreamError` rejects nil, quota, context-length markers and
deterministic statuses 400/401/403/404/422; everything else is transient.

A retry loop runs only while the context is live, the attempt budget lasts and
the failure is retryable. Between attempts it logs and `sleepCtx`s; a cancelled
context stops it.

## Streaming state machine

`streamTaskLLM(ctx, taskID, req, hooks)` returns an `iter.Seq2`. Per selection:

1. Buffer events until one commits output (`streamEventCommitsOutput`): text or
   tool-input deltas with non-empty text, or `SEMessageStart`-independent
   `SEToolUseStart`, `SEMessageDelta`, `SEMessageStop`. `SEMessageStart` alone
   does not commit. On commit, flush the buffer, then yield live.
2. Only an uncommitted stream may be replayed: same provider first, then the
   next profile.
3. Success resets the streak and flushes any tail.
4. Uncommitted, non-quota failure with a live context:
   - if the streak does not trip, yield nothing yet and surface the raw error
     after flushing;
   - if it trips, mark exhausted. A mark error while uncommitted yields the raw
     combined error and stops. Otherwise emit the transition when it advanced
     and was not stale. A stop with no next profile yields
     `taskLLMError{chainExhausted: transition.ChainExhausted}`; a stale
     transition restarts the loop on the replacement chain.
5. Profile id 0 or a non-quota failure surfaces the buffered events plus the
   error without touching chain state.
6. Quota failure: mark exhausted. A mark error yields the combined error — as a
   `taskLLMError` when the stream committed (tool execution may already have
   run) and bare when not. Emit an advanced, non-stale transition. A committed
   stream or an exhausted chain yields `taskLLMError`; otherwise loop on the
   next profile.

## Non-streaming path

`completeTaskLLM` is atomic. Each attempt may be replayed verbatim. The retry
loop has the same conditions as streaming. Success resets the streak. A
non-quota failure on a chain profile escalates on a streak trip (same advance
path); a non-trip, profile-0 or non-quota failure returns the raw error. A quota
failure always marks and advances. Any chain stop returns
`taskLLMError{chainExhausted, cause}`. A mark error is returned wrapped with
"mark profile exhausted/quota exhausted after …".

## Chain bookkeeping

`CompactionWindow` follows the selection precedence. With a chain it returns
the minimum window over the buildable entries (a switch must never shrink the
budget after one call), falling back to the agent default when none builds.

`streamEventCommitsOutput`, `sameProviderRetryPolicy` and the streak helpers are
package-level and testable.

## Providers

`agentBindingProvider(key)` resolves `effectiveProfileForAgent`, builds the
profile and returns it wrapped by `poolForBinding`; ok=false when unbound or
unbuildable, so callers fall through.

`globalProvider()` returns `s.llmProv`/`s.llmCfg` only while `llmOn` is set,
under `cfgMu`.

`taskRuntimeAvailable(t, keys...)` reports whether every named role resolves:
a binding always counts; otherwise the chain head (or the global provider when
the chain is empty) must build. An exhausted chain is a hard stop. No keys or a
nil task is false.

## Task bundles

`agentsForTask(t)` caches one `taskAgentBundle` per task id under `taskAgentMu`:
four runtimes (goals, planner, worker, mainagent), a transcript store under the
manager dir, and planner/worker/main agents. Each agent gets its finding
recorder, compaction resolver, non-streaming and max-token resolvers, noa flag,
run timeout, proxy, web search, constraint injection and (planner) kill/steer,
compactor and task-lesson wiring. The worker carries the configured max turns;
the planner and main agent carry theirs. `invalidateTaskAgents` drops the map.

`syncTaskLLMState(pt)` pushes the row's chain fields into the live task under
the manager lock.

## Audit

`emitTaskLLMTransition` writes an `llm_switch` activity (error when the chain
exhausted) with JSON metadata `{"llm_transition":{mode, reason, previous,
next}}`. A missing next flips the mode to `exhausted` and kind `llm_failover`.
`emitManualTaskLLMSwitch` writes the manual counterpart. Profile labels are
`name (format / model)`, `name`, `profile #id` or `default profile`.

## Failover pool wiring

`newLLMHealthRegistry(pg)` builds a process registry whose persist/forget hooks
write `LLMHealth` asynchronously; it restores unexpired rows. Nil db yields an
empty registry.

`poolMember(p, rank)` reuses the provider cache and maps the row onto a
`llmpool.Member` (window = resolved compaction window). `poolChain(headID,
headProv, headCfg)` returns nil unless the pool switch is on and at least two
members exist; the head leads at `llmpool.RankActive`, the default profile
ranks just below the head, priority otherwise. `poolForActive` wraps or returns
the bare provider. `poolForBinding` requires both the master and bound-fallback
switches.

`llmPoolStatus` reports `enabled`, `bind_fallback` and one row per profile
(`profile_id`, name, model, format, priority, active, excluded, breaker state
`ok|degraded|tripped`, fails, trips, remaining cooldown seconds, last error,
last time). Rows sort active first, then priority descending, stable otherwise;
`sortPoolStatus` is an in-place insertion sort, `poolLess` its predicate.

## Retry policy

`retryPolicy` reads the global row (nil db = zero). `resolveRetry(override,
policy)` layers each rule field-by-field via `RetryRule.Or` and copies attempts
plus `Interval()` into `agent.RetryConfig`. `applyProfileRetry` stores that into
a config. `applyRetryPolicy` pushes breaker attempts/interval into the registry.
`modelErrorRetryPolicy` and `emptyTurnNudgeLimit` read the process-wide policy
with the engine defaults when unavailable (`0` = default, negative = off for the
nudge limit; intent attempts clamp at 0).

## Role resolution report

`taskLLMResolution` is `{profile_id?, name, format, model, source, available,
reason?}`. `resolutionFromProfile` fills it from a profile: missing →
`reasonLLMProfileMissing`; keyless non-ollama → `reasonLLMProfileNoAPIKey`;
unbuildable → `reasonLLMProfileInvalid`; otherwise available.

`resolveTaskRoleLLM` mirrors selection without building a provider: binding,
then chain (nil cursor → `reasonTaskLLMChainExhausted`), then active profile,
then the environment config (`sourceNameGlobalConfig` when unnamed), else
`reasonNoLLMAvailable`. Database failures are errors, not unavailable rows. The
handler resolves mainagent/planner/worker and returns a map keyed by those
names; a 500 aborts the response.

## Invariants

- Binding beats chain beats global, always.
- A pin never leaves the current chain.
- Chain state mutates only for a non-zero chain profile.
- Only uncommitted streams replay; committed ones surface.
- Every handled failure keeps its cause unwrappable.
