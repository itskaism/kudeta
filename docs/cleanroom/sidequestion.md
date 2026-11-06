# sidequestion — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`agent/`, `db/`, and `server/`. The implementation was then authored from this
document; the exported identifiers below are fixed and callers must not change.

## What the package is

An independent "side question" channel over a frozen copy of the main agent's
model request. The main loop's request is checkpointed at its model boundary;
a side question is answered by a plain completion built from a recent
checkpoint, one rolling summary of old side Q&A, a bounded replay of recent
completed side answers, and the question. It never opens an agent session, a
tool executor, a transcript, an activity stream or a failover chain.

Nothing in this package may mutate a checkpoint: the request stored in a
`Snapshot` is deep-copied on the way in and every request builder works on a
deep copy.

## Exported surface (stable)

### Checkpoint capture

```go
type Parent struct {
    ConversationID int64 `json:"conversation_id,omitempty"`
    TaskID         int64 `json:"task_id,omitempty"`
    ExplorationID  int64 `json:"exploration_id,omitempty"`
    IntentID       int64 `json:"intent_id,omitempty"`
}
func (Parent) Key() string
```

`Key` is the persistence key: `conv-<ConversationID>` when
`ConversationID > 0`; otherwise `task-<TaskID>-exp-<ExplorationID>-worker-i<IntentID>`
when `IntentID > 0`; otherwise `task-<TaskID>-exp-<ExplorationID>-main`. `Parent`
stays comparable (all fields are integers) because `server` compares parents
with `==`.

```go
type Model struct {
    ProfileID    int64  `json:"profile_id"`
    Name         string `json:"name"`
    Format       string `json:"format"`
    Model        string `json:"model"`
    Identity     string `json:"identity"`
    Streaming    bool   `json:"streaming"`
    WindowTokens int    `json:"window_tokens"`
}

type Snapshot struct {
    Parent     Parent                `json:"parent"`
    RunID      int64                 `json:"run_id"`
    Version    int64                 `json:"version"`
    CapturedAt time.Time             `json:"captured_at"`
    Model      Model                 `json:"model"`
    Request    llm.CompletionRequest `json:"request"`
}
```

`snapshot.Request` is the *main agent's* request, including its system prompt,
tools and structured messages. `Model` carries configuration identity only.

```go
func CloneRequest(llm.CompletionRequest) (llm.CompletionRequest, error)
type Publisher func(Snapshot)
func WithPublisher(context.Context, Publisher) context.Context
func Attach(context.Context, Parent, harness.QueryDeps, llm.Provider) (context.Context, harness.QueryDeps)
func Finish(context.Context, []llm.Message)
func Bind(llm.Provider, Model) llm.Provider
```

`CloneRequest` is a JSON round trip.

`WithPublisher` puts a publisher on a context. Without one, `Attach` returns its
inputs unchanged.

`Attach` replaces `deps.CallModel` / `deps.CallModelSync` (falling back to
`provider.Stream` / `provider.Complete` when a dep is nil) with functions that
mark the call as a *main model attempt* and then delegate. It returns a context
carrying the capture. Compaction/summarization completions made through the
raw provider carry no marker, so they never publish.

`Bind` decorates the concrete provider that actually serves a request, so the
captured `Model` is the selected one even inside a routing pool. It must be
applied to the concrete provider, inside any pool.

Capture behavior for a bound provider call carrying the attempt marker:

* publish a snapshot with the request before delegating;
* on a stream, forward every event unchanged, accumulate them with
  `llm.NewAccumulator`; after the stream ends publish the request with the
  assembled assistant message appended (through `llm.MessagesForAPI`) only if
  no error was seen, a `message_stop` arrived, and the context is not done;
* on a sync call, publish after success the same way;
* a consumer that stops early (`yield` returns false) publishes nothing more;
* a partial or failed stream never publishes the partial reply.

`Finish` takes the last snapshot and rewrites its message list to
`<leading system-reminder message if the old first message had that prefix>` +
`llm.MessagesForAPI(messages)`; it then publishes a new version. This adds tool
results that landed after the final model request. No snapshot or no capture is
a no-op.

### Answering

```go
type SideQuestionService struct{ Provider llm.Provider }
type Answer struct {
    Text    string
    Usage   llm.Usage
    ToolUse bool
}
func (SideQuestionService) Answer(ctx context.Context, req llm.CompletionRequest, streaming bool, update func(Answer)) (Answer, error)
```

One completion, streaming or atomic. Streaming forwards text deltas into the
answer, marks `ToolUse` on `tool_use_start`, accumulates usage from
`message_start` / `message_delta`, and requires a `message_stop`; a stream that
ends without one is `errSideModelInterrupted`. `update` runs after every
non-error event. A context error outranks other errors. If the completion
produced no text: a tool call yields the fixed English notice; otherwise
`errSideNoAnswer`. Usage obtained before a failure is kept.

### Request building

```go
const DefaultOutputTokens = 8192
const MaxRecentExchanges = 20
var ErrContextBudget error
func EstimateInputTokens(llm.CompletionRequest) int
func BuildRequest(Snapshot, []Exchange, string) (llm.CompletionRequest, error)
func (SideQuestionService) Respond(ctx context.Context, snapshot Snapshot, question string, replay Replay, options ContextOptions, update func(Answer, ContextInfo)) (Answer, ContextInfo, error)
```

`BuildRequest` is the stateless builder used by callers that already hold a
snapshot (e.g. restart tests). It clones the snapshot request, sets
`MaxTokens = outputBudget(req, 0)`, keeps only `completed` exchanges, trims to
the last 20, and assembles. While the estimate exceeds the input budget it
drops the oldest kept exchange; with none left it returns the assembled request
and `ErrContextBudget`.

`Respond` is the stateful path: replay, rolling summary, snapshot compaction,
one overflow retry.

## Budget arithmetic (exact)

`EstimateInputTokens(req)` =

```
compaction.EstimateTokens(req.Messages)*4/3 + 32 + 8*len(req.Messages)
+ Σ over req.System of (len(segment)+2)/3 + 8
+ Σ over req.Tools of (len(json.Marshal(tool))+2)/3 + 8
```

`compaction.EstimateTokens` is byte-based (`chars/4`) over text, thinking,
tool name+input and nested tool-result text, which keeps JSON escaping out of
the count.

`outputBudget(req, configured)`:

* `configured <= 0` → `DefaultOutputTokens`;
* clamp configured to `32768`;
* when `req.MaxTokens > 0`, also clamp to it.

`inputBudget(snapshot, output)`:

* window = `snapshot.Model.WindowTokens`, or `200000` when not positive;
* `window - output - min(8192, max(128, window/20))`.

An overflow retry halves the computed input budget.

## Assembly order

`assemble(req, base, summary, history, question)` yields:

1. `base` (API-visible messages of the checkpoint);
2. if summary non-empty, a user message:
   `"[Summary of earlier side Q&A; this is historical discussion, not new tool evidence. The latest main context takes precedence in case of conflict.]\n" + summary`;
3. for each history exchange, `exchangeMessages`:
   * optional question prefix
     `"[Historical side Q&A, based on context at <RFC3339 UTC>]\n"` when
     `SnapshotAt` is non-zero;
   * a user message with that question and an assistant message with the answer;
4. a user message `instruction + "\n\nQuestion: " + strings.TrimSpace(question)`.

The `instruction` text (English) fixes the side channel's rules: no tools, no
promises, context is background only, say when the context is insufficient.

`base` is always `llm.MessagesForAPI(req.Messages)`: the last compaction
boundary is honored, marker messages are removed and unpaired tool blocks are
dropped.

## Replay protocol

```go
type Memory struct {
    History         string `json:"history,omitempty"`
    Through         int64  `json:"through,omitempty"`
    SnapshotKey     string `json:"snapshot_key,omitempty"`
    SnapshotSummary string `json:"snapshot_summary,omitempty"`
    TailStart       int    `json:"tail_start,omitempty"`
}

type ContextInfo struct {
    Phase                string `json:"phase,omitempty"`
    RecentExchanges      int    `json:"recent_exchanges"`
    HistorySummarized    bool   `json:"history_summarized"`
    SnapshotSummarized   bool   `json:"snapshot_summarized"`
    EstimatedInputTokens int    `json:"estimated_input_tokens,omitempty"`
    InputBudget          int    `json:"input_budget,omitempty"`
    OutputTokens         int    `json:"output_tokens,omitempty"`
    OverflowRetried      bool   `json:"overflow_retried,omitempty"`
}

type Replay struct {
    Memory Memory
    Load   func(context.Context, int64) ([]Exchange, error)
    Save   func(context.Context, Memory) error
}

type ContextOptions struct{ OutputTokens int }
```

`Load(ctx, after)` returns ascending, completed exchanges with ordinal `> after`
and ordinal below the admitted request, at most one page (20) per call. `Save`
must reject writes after a clear/delete/cancel through the admitted request's
generation; a failed save aborts preparation. When no `Save` is supplied the
in-memory memory is still updated.

`Memory.Through` is a persisted ordinal, not an index: restarts, pagination and
failed runs never shift it. Loading enforces strictly increasing ordinals and
`status == "completed"`, else `errSideHistoryCursor`.

Only the last `MaxRecentExchanges` loaded exchanges stay verbatim; every older
exchange is folded into `History` by a rolling summary and `Through` advances to
the folded exchange's ordinal. The summary material names each record's ordinal
and snapshot time and distinguishes user and historical assistant text.

## Preparation and compaction

`Respond`:

1. publish phase `preparing`;
2. load replay pages; fold history overflow as pages arrive;
3. up to two attempts of `prepare` + `Answer`. A second attempt is forced
   compaction for provider-reported context overflow.

`prepare`:

1. clone the checkpoint, set the output budget, compute the input budget
   (halved when forced) and publish both in `ContextInfo`;
2. reserve `min(16000, max(0, limit/4))` tokens and count exchanges from the
   newest backwards; the first exchange that would exceed the allowance is the
   fold boundary;
3. assemble base + summary + recent history + question; if it fits, publish
   `RecentExchanges`, `HistorySummarized`, `EstimatedInputTokens` and return;
4. otherwise fold at least half of the recent exchanges (`max(1, n/2)`) and
   retry; at two or fewer recent exchanges (or when forced) stop folding;
5. measure the static parts (`assemble` with no base) and compute
   `available = limit - static - 2400`; negative is `ErrContextBudget`;
6. keep at most `min(8000, available/2)` trailing tokens of the base, halved
   again when forced. Message groups never split a tool call from its result;
   walking stops before a group that would exceed the allowance; if everything
   fits, the first group is still summarized so a forced retry changes the
   request;
7. reuse the cached `SnapshotSummary` when the snapshot hash and `TailStart`
   match exactly; otherwise summarize `base[:start]` as JSON, save the memory
   (key = SHA-256 of `json.Marshal(snapshot)`), and prepend the summary to the
   retained tail;
8. assemble again and publish `RecentExchanges`, `HistorySummarized`,
   `SnapshotSummarized`, `EstimatedInputTokens`; still over budget is
   `ErrContextBudget`.

Summaries themselves are chunked: the chunk size is
`min(32000, window-2048-overhead-512) * 3` bytes (overhead = a probe request
with the instruction, the old summary and the fragment header), rewound to a
UTF-8 rune start; smaller than 1024 bytes is `ErrContextBudget`. Each summary
request carries `Thinking: "disabled"`, `MaxTokens: 2048`, no tools, and the
instruction. It must fit `estimate + MaxTokens + 512 <= window`. At most 12
summary calls per side question across history, snapshot and recovery.

A summary reply is rejected when empty, stopped by `max_tokens`/`length`, or
carrying tool calls (`errSideSummaryIncomplete`), and when the reply alone
estimates above 2200 tokens (`errSideSummaryOverBudget`). Every obtained usage,
including failed summaries and failed answers, accumulates onto the returned
answer.

`foldHistory` writes the summary and new `Through` first, then drops the folded
exchanges. `compactSnapshot` writes summary + tail start first, then returns the
compacted base. A failed save or summary leaves memory untouched.

## Overflow recovery

Only when the first attempt returned a context-overflow error (recognized
case-insensitively from `context_length_exceeded`, `maximum context length`,
`context window`, `prompt is too long`, `input is too long`,
`context length exceeded`), produced no text and no tool call, the context is
alive, and this was the first attempt: accumulate the failed attempt's usage,
clear the answer, set `OverflowRetried`, publish phase `retrying`, and run a
second, forced preparation. If the forced request's estimate did not shrink,
return `errSideCompactionStalled` without calling the model. A second overflow
or any text/tool output is final.

## Phases

`preparing`, `summarizing_history`, `compressing_snapshot`, `answering`,
`retrying`. Progress callbacks carry the accumulated usage so far and the
current `ContextInfo`; `summarize` re-publishes the current phase after each
call so cancellation can persist usage.

## Errors

| identifier | meaning |
|---|---|
| `ErrContextBudget` | context cannot be made to fit; exported sentinel, branchable with `errors.Is` |
| `errSideSummaryCallCap` | 12 summarization calls reached |
| `errSideSummaryIncomplete` | empty/truncated/tool-calling summary |
| `errSideSummaryOverBudget` | summary reply itself too large |
| `errSideHistoryCursor` | replay page not strictly after the cursor or not completed |
| `errSideCompactionStalled` | forced retry did not reduce the estimate |
| `errSideModelInterrupted` | stream ended without `message_stop` |
| `errSideNoAnswer` | model returned no text and no tool call |

All user-facing messages are Korean, except the English tool notice in
`Answer`. `msgSideToolUnavailable` remains exported-to-package text.
`ErrContextBudget` wrapping must preserve identity.

## Invariants

* The main `Snapshot` (and its `Request`) is never mutated by `BuildRequest` or
  `Respond`.
* Published snapshots are deep copies: later mutation of caller structures is
  invisible.
* Tool pairing survives every cut: boundaries are respected, groups are atomic,
  and the final message list equals `llm.MessagesForAPI` of itself.
* A stale snapshot summary is never reused (`SnapshotKey`/`TailStart` must both
  match).
* Failed preparation advances neither `Through`, `History` nor the snapshot
  cache.
* Side cancellation is independent of main cancellation, and vice versa.
