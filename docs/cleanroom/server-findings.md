# server/findings — clean-room behavior spec

Status: spec written 2026-11-01 from the area's behavior, its tests and its
route/table consumers. Implementation is authored against this document.

## Scope

The HTTP surface, agent tools and export writer that sit on top of the finding
domain. The `db` and `evidence` packages are consumed, not specified; their
exported names and signatures are fixed by `docs/cleanroom/db-findings.md`.

| file | responsibility |
|---|---|
| `finding_retests.go` | retest history/status routes, retest start validation, the two retest tools, retester agent seeding, terminal bookkeeping |
| `finding_traffic.go` | traffic route registration, access gate, summary/detail/body reads, bind/edit/order/delete, agent read and bind tools, tool migrations |
| `finding_traffic_export.go` | evidence attachments for the `md-zip` export |
| `finding_workflow.go` | runtime schema upgrade for report/hint tools and the reporter binding migration |
| `findings_groups.go` | shared filter parsing, asset tree, task groups, manual deep-exploitation intent |
| `*_test.go` | harness tests re-authored from this spec |

Every exported/package identifier exercised from other files keeps its name and
signature: `registerFindingTraffic`, `evidenceError`, `readEvidencePreview`,
`evidencePreview` (fields and JSON tags), `evidenceStore`,
`seedFindingTrafficTools`, `toolGetFindingTraffic`,
`seedFindingWorkflowTools`, `toolBindFindingTraffic`,
`findingFilterFromQuery`, `findingPaginationParam`, `findingAssetTree`,
`findingGroups`, `deepenFinding`, `maxFindingFollowUpRunes`,
`startFindingRetest`, `listFindingRetests`, `listActiveFindingRetests`,
`findingRetestTools`, `seedFindingRetester`, `finishRetest`,
`writeFindingsEvidenceZip`, `writeFindingsZipEntries`,
`buildFindingsEvidenceZip`.

## Shared HTTP conventions

`writeJSON`, `writeErr`, `s.pg(w)`, `pathInt`, `decodeConversationRequest`,
`normFilter`, `atoiDefault`, `i64s`, `contains`, `findingProvenanceInTask`,
`agent.RunInfoFrom`, `intercept.ConvIDFromContext`, `roTool`, `wrTool`,
`objSchema`, `strParam`, `parseProfileID`, `jsonResult` are package-fixed.
User-facing error texts are the Korean constants in `zz_i18n_consts.go`;
unknown-write failures keep `err.Error()`.

## Traffic routes

`registerFindingTraffic(mux)` on `/api/exploration/findings/{id}/traffic`:

| method | suffix | handler |
|---|---|---|
| GET | — | list summary |
| POST | — | bind refs |
| PATCH | `/{binding_id}` | edit note/role |
| DELETE | `/{binding_id}` | remove binding |
| PUT | `/order` | reorder all bindings |
| GET | `/{binding_id}` | detail with request/response previews |
| GET | `/{binding_id}/body` | paged preview or `download=1` attachment |

`findingTrafficAccess(w, r, write)` parses `id` (`400 invalid finding id`),
loads the finding (`500`, `404 finding not found`), and when `context_task` is
present resolves that task (`404 context task not found`) and checks
`findingProvenanceInTask`: not allowed → `404 finding not available in task
context`; inherited plus `write` → `403` `errFindingTrafficInheritedReadonly`.

`evidenceError` maps `db.ErrEvidenceConflict`/`db.ErrTaskArchiveState` to 409,
`db.ErrFindingNotFound`/`db.ErrEvidenceNotFound` to 404, everything else to 422.

`trafficSummary` deep-copies the binding slice and blanks both snapshot heads,
so lists stay small while metadata survives.

### Bind / edit

`POST` decodes `{"traffic_refs":[...]}` under a 1 MiB cap. Bad JSON → 400
`invalid body`; empty slice → 400 `errFindingTrafficSelectRequired`. It calls
`evidenceStore().Bind(ctx, id, refs)` and returns the summary.

`PATCH`/`DELETE`/`PUT` decode `version`, `role`, `note`, `binding_ids` (1 MiB).
Bad JSON or missing `version` → 400 `errFindingTrafficVersionRequired`. `PUT`
requires the array (else 400 `errFindingTrafficBindingIDsRequired`) and parses
each positive id (else 400 `invalid binding id`); other methods parse the path
binding id the same way. Then `EditFindingTraffic(ctx, id, bindingID, version,
role, note, remove, order)` runs, errors go through `evidenceError`, success
re-reads the summary.

### Detail / body

Detail parses the binding id, resolves it with `WithBinding`, renders 8 KiB
previews of both sides, and returns `{binding, request, response}`.

The body route resolves the binding first (`Binding`, outside the evidence
lock). With `download=1` it streams the exact bytes with
`application/octet-stream`, `X-Content-Type-Options: nosniff`, disposition
`evidence-<binding>-<side>.bin`, and `Content-Length`. Otherwise `offset` and
`length` query values override the defaults.

`readEvidencePreview(store, snapshot, side, offset, length)` rejects negative
values, defaults length to 8192 (also above 8192), opens the side, rejects
offsets past the end, and reads at most `length`. When more remains and the tail
splits a UTF-8 rune, it backs the partial rune out. The preview reports
`offset/total/next_offset/truncated`; `binary` is set on a NUL byte or invalid
UTF-8 at offset 0, in which case `content` is
`[binary body, N bytes; download to view]`; otherwise content is the
replacement-cleaned string.

## Traffic tools

`toolGetFindingTraffic()` is a read tool: `finding_id`, optional `binding_id`,
`side`, `offset`, `length`. It parses numeric-or-string ids, enforces
`agentFindingTrafficAccess(ctx, id, false)`, lists when `binding_id` is absent,
defaults `side` to `response`, and otherwise returns `{binding_id, head, body}`
where head is the chosen side's snapshot head.

`toolBindFindingTraffic()` is a write tool requiring `finding_id` and
`traffic_refs`. It refuses while `settingAgentTrafficBinding` is off, enforces
access with `write=true`, requires a non-empty ref list, binds all refs
atomically, and returns the summary.

`agentFindingTrafficAccess` rejects non-positive ids with the standalone-ID
explanation, missing findings with the `db.ErrFindingNotFound`-wrapped hint,
and applies the same provenance rules for `RunInfo.TaskID` (inherited writes
refused).

## Tool migrations

`seedFindingTrafficTools` runs once under `finding_traffic_tools_v1`. For
`report_finding` it adds `traffic_refs`, for `update_finding_report`
`evidence_version`, taken from the live built-in/current schema; both use
`jsonb_set` only when the property is absent, preserving edited descriptions,
required lists, enabled flags and bindings. It then binds `get_finding_traffic`
to `reporter` and sets the flag. A loaded `reporter` is optional.

`seedFindingWorkflowTools` first upgrades the `traffic_search` description from
the legacy text to `traffic.TrafficSearchDescription` under
`finding_workflow_tools_v3_host_search_description`; failure is logged and the
flag left unset without skipping the rest. Under
`finding_workflow_tools_v2_reporter` it adds `evidence_hint_id` to
`report_finding`, and to `add_hint`/`add_task_hint` adds top-level
`traffic_refs` plus complete `hints[].{text,asset_ids,traffic_refs}` shapes.
Each update is conditional on the exact old schema so a concurrent user edit
wins. It then replaces only the original reader binding lists with
`[worker,reporter]`, expands the original two-agent `get_finding_traffic` list,
moves the original five-agent `bind_finding_traffic` to `reporter`, ensures the
reporter binding, and sets the flag. `objectProperty` creates a missing object
child.

## Retests

`listActiveFindingRetests` returns `{retests}` from
`ListActiveFindingRetests` (no snapshot fields). `listFindingRetests` validates
the id, 404s a missing finding, and returns `{retests}`.

`startFindingRetest` validates the path id, decodes `{notes}` via
`decodeConversationRequest`, trims and caps notes at 4000 runes
(`errFindingRetestNotesTooLong`), and loads the finding. It then requires an
enabled retester agent (`errFindingRetestAgentMissing`), both retest tools
enabled and bound to that agent (`errFindingRetestToolRequired` + key), an
available chat agent (503 `chatUnavailableReason`), and a live server context
(503 `errFindingRetestServiceStopping`). `CreateFindingRetest` returning
`sql.ErrNoRows` is 404. Only a newly created retest marks its conversation
busy and starts `runConversation` with `retest.InitialMessage()`; the response
is 202 `{retest, created}` when created, else 200.

`findingRetestTools` returns the no-argument context reader (conversation-bound
retest plus current task constraints; unassociated conversations error) and the
result writer (`verdict` enum reproduced/fixed/inconclusive, `summary`,
`evidence`; conversation-bound). `finishRetest` delegates to
`FinishFindingRetest` and logs failures.

`seedFindingRetester` seeds both tool rows for the retester agent, then under
advisory lock `7337741010` and flag `finding_retester_seed_v1` inserts the
non-builtin agent `db.FindingRetestAgentKey` with its Korean display text, its
initial prompt from `agent.RetesterDefaultPrompt`, and the flag. Existing
agents/prompts are kept. Seeding adds no automatic trigger.

## Groups / filter / deepen

`findingFilterFromQuery` maps `severity`, `status`, `vulnclass`, `task_id`
(through `normFilter`) plus raw `q`, `sort`, trimmed `asset_scope`.
`findingPaginationParam` uses `atoiDefault`, falls back on non-positive values
and caps only when the bound is positive.

`findingAssetTree` returns `BuildFindingAssetTree` for the shared filter.
`findingGroups` normalizes page/limit (1/10 defaults, limit cap 100), returns
`{items,total,finding_total,page,page_size}`, and when an engine exists fills
`TaskStatus` via `resolvedTaskStatus` for task-backed groups.

`deepenFinding` caps the body at 32 KiB (413 on `MaxBytesError`), rejects bad
JSON or blank/over-4000-rune descriptions (400), and requires a live task and
node on the finding (409). It brackets admission with
`beginTaskOperation`/`decInflight`, writes the follow-up intent with a
`system/text` audit row whose summary is `auditFindingFollowUpSummary`, maps
`db.ErrFindingOriginUnavailable` to 409, rolls the intent back if `admitTask`
fails, then publishes the committed audit once, touches the task and reports
the observed intent state plus the queued flag.

## Export attachments

`writeFindingsEvidenceZip` writes a zip through `writeFindingsZipEntries`.
Each finding becomes `report.FindingFilename` (later collisions get `-2`, `-3`
before `.md`), containing `report.SingleFindingMarkdown`. Every binding under
`evidence/<finding>/<binding>/` gets `manifest.json`, `request.http` and
`response.http` (trimmed CRLF head, blank line, exact body), plus exact
`request.bin`/`response.bin` copies. Snapshots are opened through a private
`evidence.New(nil,nil,stage)` so garbage collection cannot reach them.

`buildFindingsEvidenceZip` creates the file exclusively (`0600`), writes, syncs,
closes and then re-opens every entry to validate CRCs before the caller starts
the attachment response.

## Tests

`finding_traffic_test.go` covers migration preservation, the route lifecycle
(summary, stale version, order, detail, binary preview, offset error, download
after traffic deletion, cross-finding 404), export attachments/corruption,
archive round trip/retry, failed-report trigger watermark, UTF-8 paging,
inherited read-only writes and report versioning. `finding_retests_test.go`
covers the status lifecycle, the full conversation flow, stop/failure/no-verdict
outcomes, fixed propagation and validation/seeding. `findings_groups_test.go`
covers pagination, grouping, deepen audit/broadcast/rollback and validation.
The three `*_localized_test.go` files pin the Korean messages.
