# guard — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`server/` and `agent/`. The implementation was then authored from this
document; the exported identifiers below are fixed and callers must not change.

## What the package is

The pre-execution safety boundary for every tool call of an agent session.
A `Guard` owns a hook registry with exactly two hooks:

- `PreToolUse` — scope enforcement, audit-log bookkeeping and (when an
  interceptor is attached) user-configured rule evaluation plus the LLM
  fallback judge.
- `PostToolUse` — failure attribution for `Bash` results only.

The package itself hard-codes no destructive-command heuristics: those live in
the database intercept rules and are reached only through the optional
`intercept.Interceptor`. A guard built by `New` therefore never blocks.

## Exported surface (stable)

```go
type AuditEntry struct {
    TS      int64  `json:"ts"`
    Tool    string `json:"tool"`
    Action  string `json:"action"` // allow|block
    Reason  string `json:"reason,omitempty"`
    Command string `json:"command,omitempty"`
}

func New() *Guard
func NewWithInterceptor(ic *intercept.Interceptor) *Guard
func (g *Guard) WithScope(fn func(ctx context.Context) (*scope.Policy, bool))
var DefaultScopeProvider func(ctx context.Context) (*scope.Policy, bool)
func (g *Guard) Hooks() *hook.Registry
func (g *Guard) Attributions() map[string]int
func (g *Guard) Audit() []AuditEntry
```

`AuditEntry` and the `Guard` pointer stay safe for concurrent hook calls: the
audit slice and the attribution counters are guarded by one mutex. The hook
registry is created once and its two hook functions are method values on the
same guard.

Both constructors allocate a non-nil attribution map. `NewWithInterceptor`
stores `ic`; `New` stores nil, which permanently disables the intercept path
(both scope and attribution still work).

## PreToolUse ordering (invariant)

Exactly this order, for every tool:

1. Derive the shell-command surface for the audit row: `Bash` and `shell_open`
   from `{"command": …}`, `shell_send` from `{"text": …}`, every other tool
   from nothing (empty string). Malformed JSON yields an empty string; a
   decoding error is not a block.
2. Run scope enforcement. If it blocks, return that result and do not touch
   the audit log, the interceptor, the judge, or any DB row.
3. Append an `allow` audit entry (`reason` empty, the derived command).
4. Run intercept evaluation and return its result.

Step 3 runs before any rule is consulted, so every call that reached the hook
and passed scope leaves one allow entry even when the same call is afterwards
denied by a rule. A scope block leaves exactly one block entry.

## Scope enforcement

`scopeFor` is the guard-level resolver installed by `WithScope`; when it is nil
the package-level `DefaultScopeProvider` is consulted. Nil resolver, `ok=false`
or a nil policy means "no scope" and step 2 passes.

Otherwise every target from `scope.ExtractTargets(input)` is checked with
`policy.Check(host, port, path)`. The first target whose verdict is not
`scope.Allow` blocks the whole call (`allow` verdicts continue). The block
reason is

    target <host>[:<port>] <why> (scope <first 12 chars of policy.Digest()>)

wrapped by `systemBlockMessage`, recorded with an empty command, and returned
as `hook.Result{Decision: "block", Message: …}`. A port of 0 is omitted from
the target text. `ASK` verdicts block exactly like `DENY`; the verdict word is
carried by `why`. Targets extracted from a tool that never touches the network
simply pass.

## Intercept evaluation

No interceptor, or a tool that `IsToolEnabled` reports false: return the zero
`hook.Result` (allow).

Otherwise the call context is enriched with `intercept.WithCall` (so audit
capture is bound to this exact call), then the decision comes from
`Interceptor.Match`. On no rule match the LLM fallback is asked via
`Interceptor.Judge`; when the judge is off/unwired the call is allowed. Switch
on the effective action:

- `deny` — log the decision as `denied` through `Interceptor.Log` and block
  with `systemBlockMessage(dec.Message)`.
- `allow` — log it as `allowed` and allow.
- `ask` — when the context is already done, block without a DB row with the
  "work cancelled; platform safety controls blocked execution" reason. Else
  call `Interceptor.HandleAsk`; false blocks with the "manual approval not
  granted (user rejected or approval timed out)" reason, true allows.
- any other action — allow.

## Block result shape and framing

`block` appends an audit entry `{Action: "block", Reason, Command}` and returns
`hook.Result{Decision: "block", Message: reason}`.

Every model-facing block reason goes through `systemBlockMessage`:

    [KUDETA platform control, not target defense] This call was intercepted by the platform. Reason: <reason>. This operation is forbidden.

The prefix must stay byte-identical and untranslated: the model reads it as a
policy decision instead of a target-side WAF and pivots instead of retrying.
Raw reasons in audit and intercept rows are not framed.

## PostToolUse attribution

Only `Bash` is classified. Order:

1. `reBlocked` (case-insensitive word match on `403`, `forbidden`, `waf`,
   `blocked`, `rate limit`/`rate-limit`, `429`, `captcha`, `denied`) → `blocked`
2. else `ev.IsError` → `error`
3. else `ok`

One counter is incremented under the mutex; the result is always the zero
`hook.Result`. The regular expression is compiled once at package init.

`Attributions` returns a copy of the counters; `Audit` returns a copy of the
audit slice. Neither exposes internal state.

## Audit retention

`record` stamps `time.Now().Unix()`, appends, and keeps the newest 2000 entries
by re-slicing off the front. `Audit` returns entries oldest-first.
