# agent/prompt — clean-room behavior spec

Status: spec written 2026-11-01 from observed behavior, call sites and tests.
Implementation is authored against this document. Every file carries
`SPDX-License-Identifier: MIT`. Exported names, struct fields, prompt strings,
and rendering precedence are fixed.

## Scope

`prompt.go` renders system-prompt templates; `outputlang.go` resolves the
user-facing output language; `promptcatalog.go` holds seeded built-in prompts;
`wrapup.go` routes settlement prompts; `noa.go` adapts optional noa
compression; `coldgraph.go` is the pure hot/cold and grouping algorithm;
`compaction.go` generates background digests. `*_test.go` re-authors behavior
tests. Role bodies (`goalsDefaultTmpl`, `plannerDefaultTmpl`,
`workerDefaultTmpl`, `mainAgentDefaultTmpl`, `settleWrapUpPrompt`) live in role
files and are consumed here.

## Rendering (`prompt.go`)

`PromptOverride func(string) (string, bool)` is nil by default. It returns a
stored template for an agent key. `PlannerVars{Goal,Scope,AssetSummary,DataDir,Now}`,
`WorkerVars{ProxyAddr,WorkerName,DataDir,Now}`,
`MainVars{Goal,AssetSummary,FindingsSummary,DataDir,Now}` and
`GoalsVars{EngagementDescription,DataDir,Now}` are the only catalog variables.
`chatVars{DataDir,Now}` is declared in `chat.go`.

`nowStr()` formats local time as `2006-01-02 15:04:05 MST`, fresh each call.
`renderSystem` starts from `def`, replaces it with a non-empty override when
wired, renders with `missingkey=error`, re-renders `def` on failure, and returns
`def` verbatim if that also fails. `renderTmpl` parses/executes and returns text
or an error.

## Output language (`outputlang.go`)

`OutputLanguage func() string` is nil by default. `defaultOutputLang` is `ko`;
`SupportedOutputLangs` is `[en ko zh es ja]`. `normalizeLang` keeps a supported
code else returns the default; `resolveOutputLang` normalizes a non-empty hook
value else returns the default. `langPhrase`/`langBare` map codes to display
names (native gloss in the former).

`langDirective(code)` returns the code-owned display-language tail: user-facing
prose uses the selected language, technical excerpts stay verbatim, and the zh
variant affirms Chinese instead of forbidding it. Unknown codes fall back to the
default. Every user-facing builder appends it last.

## Catalog (`promptcatalog.go`)

`autoDefaultTmpl` and `pentestDefaultTmpl` are fixed agent bodies (pentest
carries the injection-hardening block). `DefaultAssistantPrompt` is the
custom-chat seed/fallback and `ReporterDefaultPrompt` the report-writer seed.
All four are byte-fixed. `BuiltinPromptSeeds()` maps goals, planner, mainagent,
worker, auto, pentest to their bodies (first four from role files).

## Wrap-up (`wrapup.go`)

Per-run settlement is overridable through `WrapupOverride` (non-empty trimmed
value wins) and its turn budget through `WrapupMaxTurnsOverride` (positive
wins). Built-in defaults: worker → `settleWrapUpPrompt`, planner →
`plannerWrapUpDefault`, mainagent → `mainAgentWrapUpDefault`, other keys →
`genericWrapUpDefault`. Default turns are 10 for those three; other keys get
`genericWrapupTurns` = 10. `WrapupDefault` and `WrapupTurnsDefault` expose the
built-ins. `wrapupSettlement(key, disabledTools)` returns a
`harness.Settlement{Prompt, DisabledTools, MaxTurns}` with resolved values.

Task-timeout settlement is a separate set. Defaults exist only for worker →
`workerTaskTimeoutDefault` and planner → `plannerTaskTimeoutDefault`; other keys
map to `""`. `WrapupTaskTimeoutOverride` / `WrapupTaskTimeoutTurnsOverride`
override them (non-empty / positive). `TaskTimeoutWrapupDefault` returns the
raw default. `resolveTaskTimeoutWrapup` resolves override over default.

`wrapupSettlementForTask(key, disabledTools, clamped)` starts from the per-run
settlement. When `clamped` and a task-timeout prompt exists, it also sets
`PromptByReason`: `harness.ReasonTimeout` → task-timeout prompt,
`harness.ReasonMaxTurns` → per-run prompt, and `MaxTurns` →
`resolveTaskTimeoutTurns` (override, else per-run turns). When not clamped it
is exactly `wrapupSettlement`.

## Noa (`noa.go`)

`noaWarn(session)` returns a logger printing `[noa] <session>: <msg>`.
`enableNoa(opts, enabled, archiveRoot, sessionID, onWarn)` is a no-op when the
resolver is nil or false. It installs `onWarn` as `opts.OnWarn` only when
unset, then calls `noaadapter.Enable` with archive base `archiveRoot/noa`,
session ID, and warn sink. On success it clears `opts.Compaction`; on error it
warns and leaves built-in compaction in place. Integration failures never
abort the run.

## Cold graph (`coldgraph.go`)

`cgNode{ID,Kind,State}`, `cgEdge{From,Rel,To}`, `coldParams{R,K}` (defaults 6,2).
Edges run parent→child. `newColdGraph` drops `RelCovers` edges and edges with
missing endpoints, then builds child and parent adjacency.

`isLiveIntent` is true for intents in `open`, `running`, `paused`.
`foldableKind` is true only for intents and facts. `hotSet` starts from live
intents, walks parents iteratively, and also marks every direct child of a
live intent. `structuralCold` is every foldable node not hot.

`computeStampOps(structCold, coldSince, round)` emits, sorted by id: a set op
at `round` for cold nodes with a nil stamp, and a clear op for stamped nodes
that are not cold. Existing stamps are never replaced. `eligibleCold` requires
a stamp and `round-stamp >= R`.

`group(set, params)` uses union-find. First union every cold↔cold parent→child
edge. Then, for components still of size one, union siblings sharing a common
direct parent that is a real (non-digest) node; only groups of ≥2 siblings are
joined. Components smaller than `K` are dropped. Blocks carry sorted members
and sorted distinct external-parent anchors (never members, never digests),
and are ordered by first member. `blockSignature` is the hex SHA-256 of
`m:<id>:<version>;` for each member then `a:<id>:<version>;` for each anchor.

## Compaction (`compaction.go`)

`Compactor{prov,model,params,n=20,m=8,cooldown=60s,maxDur=5m,mu,running,lastRun}`;
`NewCompactor` fills defaults. Nil receiver/provider/store is a no-op.
`OnPlannerRound`: maintain synchronously, then, when uncompressed eligible
nodes ≥ n or active digests ≥ m and `tryStart` succeeds, run one detached
`minor` (if only n fired) or `major` (if m fired) under a `WithoutCancel`
timeout and a stable `exp<id>-compactor` session id.

`maintain`: bump round, load graph and stamps, recompute stamps, apply them,
recompute eligibility in place, and count uncovered eligible nodes and active
digests. It never calls the LLM.

`minor`: reload state, group only eligible nodes not already covered, and fold
each block with generation 1; when it folded at least one block, afterwards run
`major` if active digests ≥ m.
`major`: group all eligible nodes, index active digests by signature, keep
signature matches, supersede all other active digests, and fold only new or
changed blocks with `generationFor`.

`foldBlock`: compress, reload, drop members that are hot again, skip below K,
then add a digest with member ids, anchors, generation, signature and body.
`generationFor`: 1 without active digests; otherwise highest generation among
overlapping active digests plus one. `tryStart` enforces one run per
exploration and the cooldown; `finish` clears and timestamps it.

Helpers: `loadColdGraph` reads all rows and returns the view plus node index;
`toDBStampOps` converts ops; `applyStampsInPlace` mutates the stamp map;
`digestPayload` splits member ids into facts/intents; `digestSigGen` and
`digestMemberIDs` read payloads; `nodeSummary` prefers summary then text;
`nodeConfidence` reads confidence. `buildCompressionInput` renders members,
sorted internal lineage edges and anchor context. `compress` sends the fixed
`compressionSystemPrompt`, one user message, 1500 max tokens, thinking
disabled, and rejects an empty trimmed body.

## Gate

`go build ./...` and `go test ./agent -run 'Cold|Prompt|Wrapup|Output'` must pass.
