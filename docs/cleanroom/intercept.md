# intercept: behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`guard/`, `agent/` and `server/`. The implementation was then authored from
this document; the exported identifiers below are fixed and callers must not
change.

## What the package is

The user-configurable tool-call interception layer behind the guard's
pre-tool hook. Rules come from the database, are cached as pre-compiled regexes
or literal patterns, and are evaluated highest-priority first. A matched rule
yields one of three actions (`allow`, `deny`, `ask`); `ask` creates a pending
row and parks the calling goroutine until a human decides, the rule times out,
or the work is cancelled.

A second path, the **LLM fallback judge**, runs only when no rule matches, and
classifies the single call with a model. It can be disabled entirely; when
wired and enabled, its verdict is turned into the same `Decision` shape.

The package also owns the **review input envelope** (what the judge gets to
see), the **audit trace** (what is recorded next to the call for later
inspection), and the **verdict parser** for the model reply.

## Exported surface (stable)

```go
const ConvIDKey ctxKey = 0
func WithConvID(ctx context.Context, convID int64) context.Context
func ConvIDFromContext(ctx context.Context) int64

func WithTaskContext(ctx context.Context, taskID, agentName string, emit func(db.Activity)) context.Context
func TaskIDFromContext(ctx context.Context) (int64, bool)

type Reviewer func(ctx context.Context, profileID int64, prompt string, input ReviewInput) (Decision, error)

type Interceptor struct { /* unexported */ }
func New(d *db.DB) *Interceptor
func (i *Interceptor) Invalidate()
func (i *Interceptor) IsToolEnabled(name string) bool
func (i *Interceptor) GetEnabledTools() ([]string, error)
func (i *Interceptor) SetEnabledTools(tools []string) error
func (i *Interceptor) SetReviewer(r Reviewer)

type Decision struct {
    ModelInput       json.RawMessage
    ModelInputDigest string
    ModelFallback    bool
    RuleName         string
    ConfigDigest     string
    ProfileID        int64
    Action           string // "allow" | "deny" | "ask"
    Message          string
    RuleID           int64
    TimeoutEnabled   bool
    TimeoutSeconds   int
    TimeoutAction    string // "deny" | "allow"
}

type JudgeConfig struct {
    Enabled           bool   `json:"enabled"`
    ProfileID         int64  `json:"profile_id"`
    Prompt            string `json:"prompt"`
    TimeoutSeconds    int    `json:"timeout_seconds"`
    FailAction        string `json:"fail_action"`
    AskTimeoutSeconds int    `json:"ask_timeout_seconds"`
    AskTimeoutAction  string `json:"ask_timeout_action"`
}
func (i *Interceptor) GetJudgeConfig() JudgeConfig
func (i *Interceptor) SetJudgeConfig(c JudgeConfig) error
func (i *Interceptor) Judge(ctx context.Context, tool string, arguments json.RawMessage) (Decision, bool)

func (i *Interceptor) Match(toolName string, input []byte) (Decision, bool)
func (i *Interceptor) Log(ctx context.Context, convID int64, dec Decision, toolName string, input []byte, status string)
func (i *Interceptor) HandleAsk(ctx context.Context, convID int64, dec Decision, toolName string, input []byte) bool
func (i *Interceptor) Decide(pendingID int64, allowed bool) error
var ErrAlreadyDecided = errors.New("approval request was already decided or does not exist")

const BackgroundUserMessage = "user_message"
type ReviewBackground struct {
    Source    string `json:"source"`
    Text      string `json:"text"`
    Truncated bool   `json:"truncated,omitempty"`
}
type ReviewInput struct {
    Version    int               `json:"version"`
    WorkingDir string            `json:"working_directory,omitempty"`
    Background *ReviewBackground `json:"background,omitempty"`
    Tool       string            `json:"tool_name"`
    Arguments  json.RawMessage   `json:"arguments"`
}
func WithReviewContext(ctx context.Context, workingDir string, background ReviewBackground) context.Context
func WithReviewWorkingDirectory(ctx context.Context, workingDir string) context.Context
func BuildReviewInput(ctx context.Context, tool string, arguments json.RawMessage) (ReviewInput, error)

type Trace struct { /* unexported */ }
func WithTrace(ctx context.Context, user string, prior []db.InterceptContextEntry) (context.Context, *Trace)
func (t *Trace) Append(e db.InterceptContextEntry)
func (t *Trace) Start(id, tool string, input []byte)
func (t *Trace) Complete(id, output string, isError bool)
func (t *Trace) Finish()
func WithCall(ctx context.Context, tool string, input []byte) context.Context

const JudgeContextBoundary = …
const JudgeOutputContract = …
const DefaultJudgePrompt = … + JudgeOutputContract
func EffectiveJudgePrompt(prompt string) string
type Verdict struct { Action, Reason string }
func ParseVerdict(text string) Verdict
```

`Interceptor` is safe for concurrent use. Rule cache, enabled-tool cache and
reviewer are behind one `sync.RWMutex`; the pending manager has its own.

## Rule cache

`New` stores the DB handle and a fresh pending manager; nothing is read yet.

Cache fields are tri-state: `nil` = not loaded. `rules()` and
`IsToolEnabled` both take the read lock, return immediately when their field is
loaded, and otherwise take the write lock, load when still nil, and return.

`loadLocked` reads `ListInterceptRules` (already priority-descending). Disabled
rules are skipped; `regex` rules are compiled and a rule whose pattern does not
compile is skipped instead of failing the load; string rules are kept without a
compiled regex. The enabled-tool set comes from the `intercept_enabled_tools`
setting: absent → the built-in default list, JSON array → those names, invalid
JSON → the empty set. A DB error from `ListInterceptRules` aborts the load and
is returned (both callers then treat the cache as a miss).

The default enabled tools are `Bash`, `WebFetch`, `web_search`, `shell_open`,
`shell_send`, `Write`, `Edit`, `MultiEdit`.

`Invalidate` nils both caches under the write lock; the next use reloads.

`GetEnabledTools` always reads the setting: absent → a copy of the default
list, invalid JSON → empty slice, otherwise the stored names. `SetEnabledTools`
marshals, persists, then invalidates.

## Matching

`Match` loads the rules; an error or empty list is a miss. Otherwise the first
rule that matches wins:

- `match_target = tool_name` → the tool name; `tool_input` → the raw input
  bytes as a string; any other target never matches.
- `match_type = regex` → the compiled regex must be non-nil and match;
  otherwise → `strings.Contains(subject, pattern)`.

The hit message is the rule message, or the derived default when the rule has
none: deny → `Intercept rule [<name>] blocks this tool call`,
ask → `Intercept rule [<name>] needs user approval. Wait for the decision`,
allow → empty.

The resulting `Decision` carries the rule id/name, the action, the message,
`ConfigDigest = digest(canonical JSON of the whole db.InterceptRule)`, and the
rule's timeout triple.

## Audit tracing

`digestInput` canonicalises JSON (numbers kept verbatim, object keys sorted by
re-encoding) and returns the lowercase hex SHA-256 of the result; invalid JSON
is hashed as the raw bytes.

`bounded` returns `(s, false)` when `len(s) <= limit`, otherwise the longest
prefix not exceeding `limit` that ends on a rune start, with `true`.

Limits: `contextLimit = 24` entries, `entryLimit = 8 KiB`, `promptLimit =
32 KiB`, `outputLimit = 64 KiB`.

`WithTrace` creates a run id from `crypto/rand.Text()`, a call map, bounds the
user message to `promptLimit` (marking `userCut`) and appends the prior entries;
the new context is returned together with the trace.

`append` (internal, caller holds the lock) bounds the entry text to
`entryLimit`, ORs the truncation into the entry, the run-level `cut` flag and
keeps only the newest `contextLimit` entries (dropping also sets `cut`).

`Append` locks and appends.

`Start(id, tool, input)` registers the call under `id`: correlation key
`tool + ":" + digest(input)`, and an audit snapshot with run id, tool-use id,
`correlation = "exact"`, input digest, bounded user message and its flag,
`captured_at = now UTC`, a copy of the current entries and their cut flag. It
also appends a `tool_use` context entry carrying the raw input text.

`WithCall` claims the event before any model call. Without a trace in the
context the audit is just `correlation = "unavailable"` plus digest and
timestamp. With a trace, every unclaimed call with the same key is a candidate:
exactly one candidate (and not already flagged ambiguous) → mark it claimed and
use its snapshot; otherwise fill in the run id and user message, and if there
was at least one candidate set `correlation = "ambiguous"` and mark all
candidates ambiguous (ambiguity is sticky). The derived audit is stored under
its own context key.

`bindResult` registers a completion callback only when the correlation is
`exact` and a tool-use id exists; the callback calls `CompleteIntercept(id,
runID, toolUseID, status, output, truncated)` and drops its error.

`bind(id, f)` sets the callback. `Complete(id, output, isError)` removes and
locks out the call, then, only if it had a callback, bounds the output to
`outputLimit` and reports `succeeded`/`failed`. `Finish` swaps the map and
reports `unknown` with `execution ended but no tool result was received` for
every remaining bound call: a missing result is never presented as success.

`auditFor(ctx, dec, input, status)` starts from the claimed audit, or a fresh
`unavailable` one. It copies the decision (initial action/reason, model
fallback flag, model input + digest, rule name/config digest/profile id) and
sets `execution_status = "not_started"`. `status == "allowed"`: effective
action `allow`, execution `awaiting_result` (or `unknown` when the correlation
is not exact), and drops the replay snapshot (user message, context), those
rows are written for every call the judge sees. `status == "denied"`:
effective `deny`, execution `not_executed`.

## Review envelope

`ReviewInput.Version` is 4. `BuildReviewInput` rejects invalid JSON with
`tool arguments are not valid JSON` and deep-copies the arguments. The context
environment (working dir + background) is read from `WithReviewContext`; only
a background whose source is `BackgroundUserMessage` **and** whose trimmed text
is non-empty is attached, bounded to `reviewTextLimit = 4000` with the
truncation flag ORed in. `WithReviewWorkingDirectory` updates only the working
directory of an existing environment.

No history, correlation, task or worker summary is part of the envelope.

## Judge configuration

Settings keys: `llm_judge_enabled`, `llm_judge_profile_id`,
`llm_judge_prompt`, `llm_judge_timeout_seconds`, `llm_judge_fail_action`,
`llm_judge_ask_timeout_seconds`, `llm_judge_ask_timeout_action`.

Defaults: disabled, profile 0, prompt empty→`DefaultJudgePrompt`, timeout 15 s,
fail action `allow`, ask timeout 300 s, ask timeout action `deny`.

`judgeConfig` reads all keys fresh, trims integers, accepts only enumerated
choices (`FailAction` ∈ allow/ask/deny, `AskTimeoutAction` ∈ allow/deny), and
forces non-positive timeouts back to their defaults. `GetJudgeConfig` returns
it (prompt always non-empty). `SetJudgeConfig` persists every field, but writes
the prompt as empty when it is blank or (trimmed) equals the built-in template,
so template updates reach uncustomized installs.

## Judge

`Judge` reads the config and the reviewer; disabled or unwired → `(Decision{},
false)`.

The review context gets `TimeoutSeconds` as deadline. `BuildReviewInput` is
built first: invalid arguments cannot be reviewed faithfully and produce
`ask` + `ModelFallback` + `review context is incomplete, so a human needs to check: <err>`
regardless of fail action. Otherwise the marshalled input is kept and the
reviewer is called.

Reviewer error → `ModelFallback`, action = configured fail action, message
`model approval failed, so the failure policy applies: <err>`. Invalid/empty
verdict action → same with `the model output could not be parsed, so the failure policy applies`.
Non-zero profile ids returned by the reviewer replace the configured one; the
decision always carries it.

`RuleID` stays 0 (history stores NULL for model verdicts). A stored model input
is kept with its digest; the config (with the final profile) is hashed into
`ConfigDigest`. The message is prefixed `[model] `, either the action label when the reviewer gave none, or the reviewer's own text when it is
not already prefixed. `ask` always sets `TimeoutEnabled`, the configured ask
timeout and ask timeout action. Result is `(Decision, true)`.

## Logging and approval

`Log` writes an already-decided row through `CreateDecidedIntercept` (status
supplied by the guard: `allowed`/`denied`) with the audit from `auditFor`, then
binds the completion. DB errors are swallowed: logging never changes the call
outcome.

`HandleAsk` (returns true only on approval):

1. Build the `pending` audit and `CreateInterceptPending`; an insert error
   returns false.
2. Bind the result, register the waiting channel, and re-read the row: a
   decision that landed between INSERT and registration wins
   (`allowed`, or effective action `allow`).
3. Emit the inline request: `intercept_request` activity with
   `{"pending_id":…,"tool":…,"input":…}`, summary
   `tool <name> requests approval (#<id>)`, appended to the conversation when
   `convID != 0`, otherwise through the task emitter when present.
4. No timeout enabled → wait for the channel or cancellation.
5. Timeout enabled → `TimeoutSeconds` (≤ 0 → 60) timer.
6. Cancellation in either wait: resolve `denied`/`deny` with `the work was
   cancelled`, complete the audit `not_executed`/`the work was cancelled before
   execution`, return false.
7. Timer fires: `ResolveIntercept(id, "timeout", action, approval timed out, so the
   timeout policy applies)` where action is `allow` only for timeout action
   `allow`. A resolve error returns false; if the row was already decided
   concurrently the stored status/effective action decides.
8. A channel value returns it directly.

A rule `ask` created with an empty conversation id still inserts
(`conversation_id` NULL) so the approvals page shows it.

`Decide(id, allowed)` maps the bool to status `allowed`/`denied`, effective
action and reason (`a human allowed execution` / `a human denied execution`),
resolves, returns `ErrAlreadyDecided` when the row was no longer pending, and
otherwise wakes the waiter with the bool.

## Context helpers

`WithConvID`/`ConvIDFromContext` carry an `int64` conversation id (0 when
absent). `WithTaskContext` stores the task id/agent name and, when non-nil, the
activity emitter; `TaskIDFromContext` parses the stored task id and reports
false when absent, unparsable or ≤ 0.

## Verdict prompt and parser

`EffectiveJudgePrompt` appends `JudgeContextBoundary` and then
`JudgeOutputContract` when the prompt does not already contain them, separated
by a blank line; a prompt containing both is returned unchanged. The boundary
and the output contract are application-owned and must also be appended to
custom policies.

`ParseVerdict` first strips one surrounding markdown code fence
(`stripCodeFence`): trimmed, must start and end with ```` ``` ````, and be
longer than 6 bytes; the body is trimmed and, when it does not start with `{`,
its first line (language tag) is dropped. It is a deterministic unwrap only.

Parsing is strict, streaming-token based: the reply must be exactly one JSON
object whose keys are `decision` and `comment` (both present, no duplicates, no
other keys), each a string (a JSON `null` value is rejected), followed
immediately by EOF. `decision` must be `allow`, `ask` or `deny`. The trimmed
`comment` must be at most 2400 bytes and start with `Actual action: `; it is
split on `; Consequence if successful: ` and then `; Matched rule: ` and all
three segments must be non-blank. Success returns the action and the trimmed
comment as `Reason`; any failure returns the zero `Verdict`.

## Action labels

`judgeActionLabel(action)` returns the label for allow/deny/ask (English keeps
the key) and passes an unknown action through. The enum keys are identifiers;
the `[model]` marker stays literal.