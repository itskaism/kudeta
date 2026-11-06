# llmrec — behavior specification

Status: clean-room target. Derivation: call sites in `agent/provider.go`,
`agent/provider_capture_test.go`, `agent/provider_capture_e2e_test.go`,
`server/server.go`, `server/intercept.go`, `server/task_llm.go`,
`server/side_questions.go`, `server/llmrec_raw_test.go`, plus the package's own
tests and the `db` inserts it calls. Exported identifiers are fixed by those
call sites.

## Scope

`package llmrec` decorates an `llm.Provider` with recording:

- a lightweight, always-on usage ledger row for every call (`llm_usage`);
- an optional heavy record (`llm_records`) containing the request, the
  reconstructed response, token usage and the untouched HTTP wire bodies.

It also provides the `Capture` value that the HTTP transport finds on the
context to hand back raw wire bytes.

## Context carriers

Two optional string attributes ride the context. Both trim whitespace and leave
the context untouched when the trimmed value is empty; readers tolerate `nil`
contexts and return `""`.

- **Task id** — `WithTaskID` / `TaskIDFrom`, key type `taskIDContextKey`.
  Registry task ids are distinct from exploration ids. When absent, the
  recorder falls back to the exploration id parsed from the session (legacy,
  non-task callers).
- **Worker lane override** — `WithWorker` / `workerFrom`, key type
  `workerContextKey`. When absent the lane comes from the session string. It
  exists for calls made outside worker/planner sessions (the intercept judge),
  which attach `judge` explicitly so the ledger can attribute that spend.

Session ids themselves come from `transcript.SessionIDFrom(ctx)`.

## Session parsing

`parseSession(s)` recognizes `exp<N>-<role>[-suffix]`:

- without the `exp` prefix → `("", "")`;
- `exp12` (no dash) → `("12", "")`;
- `exp12-worker-i99` → `("12", "worker")`;
- `exp2-planner` → `("2", "planner")`.

The parsed task id becomes the meter's exploration id through
`db.ParseExpID` (non-numeric or negative → 0).

## Recorder

```go
type Recorder struct { /* unexported */ }

func Wrap(inner llm.Provider, pg *db.DB, model, profName, thinkingType, reasoningEffort string, enabled func() bool) *Recorder
func WithTaskID(ctx context.Context, taskID string) context.Context
func WithWorker(ctx context.Context, worker string) context.Context
func TaskIDFrom(ctx context.Context) string
```

`Wrap` snapshots the configured model, profile name and the thinking
parameters that norma's transport injects into the wire body (they are not on
`CompletionRequest`). A `nil` predicate means "record unconditionally"; a
non-nil `false` disables body recording but never usage metering.

`Recorder` implements `llm.Provider`:

- `Stream(ctx, req) iter.Seq2[llm.StreamEvent, error]`
- `Complete(ctx, req) (llm.Message, string, llm.Usage, error)`

Both paths:

1. Decide `recordBodies = enabled == nil || enabled()`.
2. Capture the start time, session, parsed exploration/worker, worker override,
   exploration id, and explicit task id (parsed fallback when absent).
3. When recording bodies: serialize the request and attach a fresh `Capture`
   to the context used for the inner call.

`Complete` delegates once, meters, records when enabled, and returns the inner
values unchanged.

`Stream` returns a lazy iterator that delegates to the inner provider. It
accumulates:

- text deltas when body recording is on;
- thinking deltas when body recording is on;
- usage by **adding** `SEMessageStart` and `SEMessageDelta` usage (input and
  output arrive split across those events; overwriting would drop the input
  side);
- the last non-empty `SEMessageDelta.StopReason`.

Exactly one finalization runs, guarded by a boolean: on the first provider
error (record as `error`, yield the error, stop), on consumer cancellation
(yield returned false), or when the stream ends (`ok`), plus a deferred
finalization with `ctx.Err()` for abnormal exits. Finalization always writes
the usage row and, when body recording is on, the full record. It runs before
the iterator returns so a task deletion can drain calls and then delete rows
without a late insert resurrecting them.

`thinkingText(msg)` concatenates the `BlockThinking` text of all content
blocks.

## Usage ledger (`recordUsage`)

One `llm_usage` row per call: task id, exploration id, worker, model, profile
name, latency in milliseconds, input/output/cache-read/cache-write tokens and
status (`ok`/`error`). Skipped when `pg` is nil, and when the model is empty and
all four token counters are zero (nothing worth metering). Insert failures are
logged, never returned.

## Full record (`record`)

One `llm_records` row with the same attribution, latency, usage and status, the
error text when failed, and:

- `RequestBody`: JSON of `system`, `messages`, `max_tokens`; effective
  `thinking` object `{type, effort}` when either value is non-empty (request
  `Thinking` overrides the configured type; effort has no override); tool
  **names only** plus `tools_count`; `temperature` when set; `stop` when set.
  Marshalling errors are ignored (the structure is marshal-safe).
- `ResponseBody`: JSON object `{text, stop_reason, usage{input_tokens,
  output_tokens, cache_read_tokens, cache_write_tokens}}` plus `thinking` only
  when non-empty.
- `RawRequest` / `RawResponse`: from the Capture; empty when the transport
  never filled it (no HTTP happened, or an unwrapped client).

Insert failures are logged, never returned.

## Capture

`Capture` is a mutex-guarded collector of one logical call's wire traffic. It
is attached to the context by `NewCapture`; `CaptureFrom` returns it or `nil`.
Every method is safe on a `nil` receiver.

- `SetRequest(body)`: keeps the **first** non-empty request body; retries
  re-send identical bytes.
- `TeeResponse(status, rc) io.ReadCloser`: opens a new attempt and returns a
  wrapper that mirrors every byte read into that attempt while delivering the
  identical bytes and close to the caller. A `nil` capture or body passes `rc`
  through unchanged.
- `RawRequest()`: the first request body or `""`.
- `RawResponse()`: zero attempts → `""`; exactly one → the untouched bytes
  (replayable, no framing); two or more → each attempt preceded by
  `===== attempt <i>/<n> — HTTP <status> =====\n` and terminated with a newline
  when its body lacks one, in attempt order.
- `Attempts() []Attempt`: every attempt in order with status, bodies
  undelimited, for diagnostics such as "HTTP 401 + body".

`Attempt` is `{Status int; Body string}`.

Reads and snapshots share the mutex, so a snapshot taken while the transport's
stream goroutine is still writing never races. Attempt order is registration
order, which is the order the HTTP layer issued them.

## Invariants

- A call yields exactly one `llm_usage` row, including error and cancellation
  paths, and at most one `llm_records` row.
- Body recording off performs no request serialization and no capture.
- The tee never changes bytes, ordering or close semantics of the wrapped
  stream.
- `RawResponse` with a single attempt is byte-identical to what arrived.
- Token usage is additive across events, never overwritten.
- Attribution prefers explicit context values over session parsing.
- Recording errors never surface to the provider caller.

## Test matrix (re-authored)

- Task-id trimming, blank-preserving parent context, nil context.
- Session parse positives and the non-session negative.
- `Complete` forwards message, stop reason and usage verbatim.
- Streaming usage folds start+delta; consumer cancellation records once; DB
  variant skipped when no DSN.
- Nil and bare contexts yield no capture; all nil-receiver methods are inert.
- Capture keeps the first request body, tees a single stream verbatim, keeps
  every retried attempt with ordered headers, and is empty with no HTTP.
