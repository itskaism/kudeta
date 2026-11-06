# llmpool — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`server/`, `db/`, and `sidequestion/`. The implementation is then authored from
this document; the exported identifiers below are fixed and callers must not
change.

## What the package is

A `llm.Provider` decorator that walks an ordered chain of LLM profiles and, when
the current profile cannot serve a request, moves to the next. The failures it
exists for are account/endpoint failures: no credit, a revoked key, rate limits
that outlived the SDK's own retries, and upstream outages.

The chain is assembled by the caller from `llm_profiles` (active profile first,
then priority descending). Profiles sharing a priority rotate so duplicate keys
share load. A process-wide breaker registry lets one task's discovery make every
other task skip the broken profile. Both the chain and the registry are built
outside this package; nothing here reads the database.

The package is safe for concurrent use. Members are immutable after
construction; all mutable state is in the registry plus one atomic rotation
counter per pool.

## Exported surface (stable)

```go
type Member struct {
    ID           int64
    Name         string
    Model        string
    Format       string
    Priority     int
    Active       bool
    Rank         int
    WindowTokens int
    Prov         llm.Provider
}

const RankActive = int(^uint(0)>>1) - 1
var ErrExhausted error

type Pool struct{ /* unexported */ }
func New(members []*Member, health *Registry) *Pool
func (p *Pool) Members() []*Member
func (p *Pool) Head() *Member
func (p *Pool) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error]
func (p *Pool) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error)

type State struct {
    Fails     int
    Trips     int
    OpenUntil time.Time
    LastError string
    LastAt    time.Time
}
func (s State) Open() bool

type Registry struct{ /* unexported */ }
func NewRegistry(persist func(id int64, st State), forget func(id int64)) *Registry
func (r *Registry) SetPolicy(softTrip int, cooldown time.Duration)
func (r *Registry) Restore(id int64, st State)
func (r *Registry) Get(id int64) State
func (r *Registry) IsOpen(id int64) bool
func (r *Registry) Pass(id int64)
func (r *Registry) Trip(id int64, errMsg string, hard bool) (tripped bool)
func (r *Registry) Reset(id int64)
func (r *Registry) Snapshot() map[int64]State
```

`Member` is display metadata plus the already-built provider. `Prov` is wrapped
by the caller so every attempt is recorded under its own profile name. `Rank` is
the ordering key: higher runs earlier, and equal ranks rotate. The caller encodes
"the active or explicitly bound profile leads" as `RankActive`, which is above
every user-settable priority. `WindowTokens > 0` enables request-size skipping;
`0` disables it. `Priority` and `Active` are display-only here.

`Pool` implements `llm.Provider`. `New` returns nil for an empty chain so callers
can use the bare provider; a nil registry becomes an empty one. `Members` returns
the chain slice itself in chain order; `Head` returns its first element.

`State.Open` is `time.Now().Before(OpenUntil)`.

## Chain selection

`order(req)` decides what one call may try, in order:

1. Compute `est = estimateTokens(req)`.
2. Walk the chain front to back and keep a member when its breaker is closed and
   either `WindowTokens == 0` or `est <= WindowTokens`. Open breakers and
   too-small context windows are skipped.
3. If nothing survives, return the chain head alone: stalling the engine is
   worse than one guaranteed-failing probe.
4. Otherwise rotate each maximal run of equal `Rank` by the pool's monotonic
   counter. The counter starts at 0 and is pre-incremented per call, so the
   first call rotates by 0, the next by 1, and the offset within a group of
   length `g` is `counter mod g`. Members of different ranks never mix, and a
   run of length 1 is unchanged. The head keeps its own rank, so it never joins
   the fallback group's rotation.

`order` never returns an empty slice and never mutates `p.members`.

## Attempt policy

Two failure classes exist:

* **Failover-eligible** — the next member may be tried.
* **Terminal** — the failure is handed to the caller and the chain stops.

`shouldFailover(ctx, err)`:

* nil → false;
* context already done (`ctx.Err() != nil`) or an error matching
  `context.Canceled` / `context.DeadlineExceeded` → false;
* HTTP status parsed out of the error text (see below):
  * no status → true (transport failure: reset, DNS, timeout);
  * `400` → false (the same request fails identically everywhere);
  * `401`, `402`, `403`, `404`, `408`, `429` → true;
  * `>= 500` → true;
  * any other status → false.

`isHardFailure(err)` is true for `401`, `402`, `403`, `404`. These are
deterministic until a human fixes the profile.

Status extraction: the SDK's errors are plain strings shaped
`<prefix>: status <code>: <body>`. `statusOf` returns the first three-digit
number after `status `, or 0 when absent.

`trimErr` replaces newlines with spaces, trims surrounding space, and keeps at
most 300 runes, suffixing `…` when truncated. It is for logs and the breaker's
displayed `LastError` only.

## Registry semantics

`Fails` counts consecutive failures and is reset when the counter is absorbed by
a trip and by `Pass`. `Trips` counts openings and indexes the cooldown ladder.
`OpenUntil` in the future means the breaker is open; zero or past means closed.

Cooldown ladder: first trip 1 minute, second 5 minutes, third and later 30
minutes. The default transient threshold is 3 consecutive failures.

`SetPolicy` replaces both knobs:

* `softTrip == 0` → default threshold 3;
* `softTrip < 0` → transient failures never trip (threshold 0);
* `softTrip > 0` → that many consecutive transient failures;
* `cooldown > 0` → fixed window for every trip, otherwise the ladder.

The policy applies from the next `Trip`; it does not retime open breakers.

`Trip(id, errMsg, hard)` under the lock: create the state if absent, increment
`Fails`, stamp `LastError`/`LastAt`, and — when `hard` or when the threshold is
positive and reached — increment `Trips`, set `OpenUntil = now + cooldown(Trips)`,
reset `Fails` to 0 and report true. It persists a snapshot of every failure
(not only openings) after unlocking, so `tripped` tells the caller to log once.

`Pass(id)`: when the state is absent or already clean (`Fails == 0`,
`Trips == 0`, zero `OpenUntil`), do nothing. Otherwise delete the state and
call `forget`.

`Reset(id)` deletes unconditionally and calls `forget`. `Restore(id, st)` stores
a copy without persistence. `Get` returns a copy or the zero state. `Snapshot`
copies the whole map.

`persist` and `forget` may be nil and are always invoked outside the lock.
Clearing a breaker (`Pass`/`Reset`) is what drops the persisted row.

## Streaming

`Stream` snapshots `order(req)` when the sequence is created, not when the
consumer starts. For each member it pumps the provider into `yield`.

Per member:

* while no event has reached the caller, a failover-eligible error abandons the
  member: trip its breaker, log, continue with the next member;
* once any event (text, thinking, tool call, stop) has been yielded, a later
  error is terminal: it is yielded as-is and the chain stops. Re-sending then
  would duplicate the assistant turn;
* a terminal error that occurs before any output (context cancel, 400) is
  yielded as-is and stops the chain without touching the breaker;
* a clean end calls `Pass` and stops the chain;
* when the caller's `yield` returns false, the sequence returns immediately,
  without `Pass`.

The emitted flag is set for every event, including one that carries an error;
only the first event of a member can be failed over on.

When every member was abandoned, yield one error wrapping `ErrExhausted` with
the last failure (`fmt.Errorf("%w: %v", ...)`). `errors.Is(err, ErrExhausted)`
must hold. A member that was never attempted does not contribute.

## Non-streaming

`Complete` is atomic, so every failover-eligible error is safe to retry. For
each member in order: success → `Pass`, return the result; terminal error →
`Pass` (the profile served the call in the sense that its answer is definitive),
return the error untouched; failover-eligible → trip and continue. Exhaustion
returns the zero message/stop-reason/usage and wraps `ErrExhausted` the same way
as `Stream`.

## Request size estimate

`estimateTokens` is deliberately crude, biased upward, and only distinguishes
"far too large" from "fits":

```
chars = Σ len(system segment)
      + Σ message content size
      + Σ (len(tool.Name) + len(tool.Description) + 120 * len(tool.InputSchema))
tokens = chars * 2 / 7
```

Content size recursively counts `Text`, `Thinking`, `Input`, `Name`, and nested
`Content`. The `120` per schema property approximates serialized JSON.

## Error text

Exhaustion is user-facing: a worker records it in the run transcript. The
sentinel reads `LLM 페일오버: 모든 프로필을 사용할 수 없습니다` (Korean, no Han
characters). The surfaced wrapper keeps that text as its prefix and the last
provider failure after it. All logging is English.

## Invariants

* Chain order is the caller's; this package only filters and rotates within
  equal-rank runs.
* A request is never sent to a member whose known window is smaller than the
  estimate, and never to an open breaker, unless every member is filtered out —
  then the head is probed.
* Rotation is monotonic and per-pool; two pools do not share a counter.
* `Pass` clears everything; a failure streak is consecutive, not cumulative.
* A hard failure opens the breaker on its first occurrence; a transient one
  only after the configured streak.
* Persistence callbacks observe a consistent snapshot and run outside the lock.
* A member is abandoned mid-stream only before its first event.
* `New` returns nil for an empty chain; `Head` indexes without checking.
