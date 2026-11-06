# db/findings — clean-room behavior spec

Status: spec written 2026-11-01 from the package's behavior, its tests, its schema
and its call sites in `server/`, `agent/`, `evidence/`, `report/` and
`db/notification.go`. Implementation is authored against this document.

## Scope

The finding domain of package `db` — the standalone `findings` table, its
asset tree, its retest sessions, and the retained traffic evidence attached to
it:

| file | responsibility |
|---|---|
| `findings.go` | finding rows, filters/pages/groups/stats/export, follow-up intents, status and text-column setters, per-task metadata |
| `finding_assets.go` | "by asset" finding tree and asset-scope filter resolution |
| `finding_retests.go` | retest session lifecycle and terminal bookkeeping |
| `finding_traffic.go` | retained evidence snapshots, bindings, version CAS, finding recording |
| `finding_traffic_archive.go` | archived evidence snapshot decode and restore |

The schema itself (`schema.sql`) and the notification writer
(`RecordNotificationEventTx`, `SetFindingStatusTx`) belong to the foundation
wave and are consumed here, not specified. `assets.go`, `task_scope.go`,
`task_archives*.go`, `conversation.go` and `exploration.go` provide
`AssetStore`, `assetKey`/`companyKey`/`hostPortOf`/`coverageNodeLabel`/
`CoverageGraphNode`, archive snapshot helpers, `scanConv`/`convCols` and
`utf8Clean`; their names are fixed.

Every exported identifier, signature and struct field below is fixed by call
sites and is preserved exactly.

## Findings: types and states

`DBFinding` is the row shape. Field order is not part of the contract; field
names, types and JSON-relevant behavior are. Detail fields (`Report`,
`TrafficBindings`) are populated only by the dedicated detail/export paths.

Adding a finding:

```go
func (d *DB) AddFinding(taskID, nodeID int64, vulnclass, name, severity, summary, evidence, worker string, assetIDs []int64) (int64, error)
```

- `taskID` and `nodeID` are stored as NULL when 0 (or negative — anything not
  `> 0`); otherwise as the given id.
- `assetIDs` marshals to JSON; nil becomes the JSON text `[]`
  (marshal errors are ignored).
- The new row returns its id. No exploration node is created here; the caller
  owns that.
- `name` may be empty.

Triage states (`findings.status`) and their `Finding*` constants: `pending`,
`in_progress`, `confirmed`, `resolved`, `fixed`, `false_positive`, `ignored`,
`duplicate`, `risk_accepted`. `ValidFindingStatus` reports membership.

Severity values (`findings.severity`) and constants: `critical`, `high`,
`medium`, `low`. `ValidSeverity` reports membership. Neither validator
normalizes case.

## Reading findings

`findingSelectCols` is the shared projection for every list/export/detail read:

```
f.id, f.task_id, f.node_id, f.vulnclass, COALESCE(f.name, ''),
f.severity, f.summary, f.evidence, f.worker, f.asset_ids,
COALESCE(f.status, 'pending'), f.created_at,
COALESCE(t.description, '') AS task_description,
f.evidence_version, f.report_evidence_version,
(SELECT count(*) FROM finding_traffic_bindings b WHERE b.finding_id=f.id)
```

Every query aliases `findings f` and `LEFT JOINs tasks t` so a retained
finding after task deletion still reads (description empty). `scanFindings`
scans exactly that order into `DBFinding` and decodes `asset_ids`; a decode
failure is ignored and leaves an empty/nil slice.

- `ListFindings(limit)` — newest first, limit defaults to 500 when `<= 0`.
- `GetFinding(id)` — projection plus `COALESCE(f.report, '')`; `nil, nil` when
  absent. This is the only read that returns the report.

`ListFindingsForExport(f, ids)` returns unpaginated export rows with the report
appended to the projection. Non-empty `ids` exports exactly those ids and
ignores the filter (numbered placeholders, `IN`); empty `ids` exports by filter
with asset-scope resolution. Order in both modes is severity rank descending
(critical, high, medium, low, other) then `created_at` descending.

## Filtering and paging

`FindingFilter` fields: `Severity`, `Status`, `VulnClass`, `TaskID` (string),
`Query`, `Sort`, `AssetScope`, plus three resolved, caller-invisible fields
(`assetIDs []int64`, `assetNone`, `assetMiss`).

`where()` builds `" WHERE …"` and args:

- `Severity`/`Status`/`VulnClass` compare equal (`f.<col> = $n`) when non-empty.
- `TaskID == FindingUnassignedTask` (`"__unassigned__"`) matches
  `(f.task_id IS NULL OR t.id IS NULL)` — findings created without a task and
  findings retained after their task was deleted share one bucket. Otherwise a
  positive integer task id compares `f.task_id = $n`; empty/unparsable is no
  filter.
- Asset state (mutually exclusive, in this order): `assetMiss` adds `FALSE`;
  `assetNone` matches an empty `asset_ids` array **or** an array whose ids all
  no longer exist in `assets`; a non-empty `assetIDs` set adds
  `f.asset_ids @> ANY($n::jsonb[])` with containment documents from
  `assetIDContainments` (`["<id>"]`), exploiting the GIN index.
- `Query` trims; spaces only are no filter. Backslash, `%` and `_` are escaped
  and the pattern is used as `%…%` with `ESCAPE '\'` against
  `COALESCE(name,'')`, `vulnclass`, `summary`, `evidence` and
  `COALESCE(report,'')` (one parameter reused five times). Matching is
  case-insensitive.
- No conditions yields `("", args)`.

`ListFindingsPage(f, page, pageSize)` normalizes `page < 1` to 1 and
`pageSize < 1` to 20, resolves the asset scope, counts matching rows with the
same FROM/WHERE, and returns `[]*DBFinding{}, total, nil` without a data query
when the count is 0 or `page > (total-1)/pageSize+1` (overflow-safe). The data
query is `LIMIT`/`OFFSET` with args appended. Ordering is
`f.created_at DESC, f.id DESC`; `Sort == "severity"` instead ranks severity
(`critical` 4 … `low` 1, else 0) descending before the same time/id tiebreak.

`ListFindingGroups(f, page, pageSize)` uses the same filter and defaults
(`pageSize` 10). Groups are formed by `GROUP BY t.id, t.name, t.description,
t.status, t.paused, t.queued`; the count query returns both the group count and
`SUM(finding_count)`. Empty/overrun pages return an empty group slice plus both
totals. The select returns task id (NULL-able), `COALESCE`d task name,
description and a status expression (terminal `done`/`failed`/`timeout` wins,
then `queued`, then `paused`, then the stored status, `COALESCE`d to `''`),
total count, per-severity counts, and `MAX(f.created_at)`. Order is
`MAX(f.created_at) DESC, t.id DESC NULLS LAST` (severity mode ranks the maximum
severity first, then the same tiebreak).

`FindingGroup` JSON fields are `task_id`, `task_name`, `task_description`,
`task_status`, `count`, `critical`, `high`, `medium`, `low`, `last_found_at`.
`TaskID` is nil for the unassigned/deleted bucket.

## Whole-table statistics

`FindingStats()` returns `Total`, `Pending`, `Critical`, `High`, `Medium`,
`Low`, the sorted distinct non-empty `VulnClasses`, and the task dropdown
(`Tasks`). It starts from one aggregate row over `findings`, then distinct
vulnclasses sorted ascending, then tasks that still have a `task_id` — name and
description `COALESCE`d, newest-found first — and finally folds every archived
task aggregate (`archivedTaskAggregates`): its totals and vulnclasses are added
and the class list is re-sorted. Archived tasks never contribute dropdown
entries. `VulnClasses` and `Tasks` are always non-nil slices.

`FindingTaskOption` JSON fields are `id`, `name`, `description`, `count`.
`FindingStats` JSON fields are `total`, `pending`, `critical`, `high`,
`medium`, `low`, `vulnclasses`, `tasks`.

## Mutation

- `SetFindingStatus(id, status)` — low-level bare update, returns rows affected;
  it does not register a notification. Production uses
  `SetFindingStatusWithNotify`.
- `setFindingCol(id, col, jsonKey, val)` (private; column and key are trusted
  constants) updates one text column and returns `node_id`, then best-effort
  mirrors the value into the originating node's payload with
  `jsonb_set(payload, '{<jsonKey>}', to_jsonb(val))`. A missing row returns
  `(0, nil)`; found rows return `(1, nil)`. The node sync never fails the call.
  `SetFindingSeverity`, `SetFindingName` and `SetFindingVulnClass` are the
  wrappers (`severity`, `name`, `vulnclass`), with `name` permitted to be empty.
- `DeleteFinding(id)` runs in `WithEvidenceTx` under
  `LockFindingEvidenceTx(id, nil)`. `ErrFindingNotFound` becomes a no-op
  `(0, nil)`; otherwise the `findings` row is deleted returning `node_id`, and
  that node is deleted when present and still `kind='finding'`. Success returns
  `(1, nil)`.
- `DeleteFindingsByTask(taskID)` bulk-deletes rows and returns rows affected;
  exploration nodes are dropped with the task's exploration subgraph elsewhere.

`FindingMeta` carries `TrafficCount`, `ID`, `Status`, `AssetIDs`.
`FindingMetaByNodeID(taskID)` returns an empty map for non-positive ids, else
maps each of the task's non-null node ids to id/status/asset ids/traffic count
(status `COALESCE`d to `pending`). `(*AssetStore).FindingMetaByNodeID`
delegates to it.

## Follow-up intents

`ErrFindingOriginUnavailable` is the sentinel for a finding whose live task,
exploration and finding node no longer line up.

`(*ExplorationStore).AddFindingFollowUpIntent(findingID, findingNodeID,
description, audit)` runs one transaction:

1. Resolve the live node by joining `findings` → `tasks` →
   `exploration_nodes`, requiring `n.id = f.node_id = $2`, `t.exploration_id =
   store exploration`, and `n.kind='finding'`; locks `f`, `t`, `n` `FOR SHARE`.
   No row yields `ErrFindingOriginUnavailable`.
2. Reads the node's anchors ordered by asset id.
3. Builds an intent payload `{summary, source_finding_id,
   source_finding_node_id}` plus `asset_ids` when anchors exist, and inserts an
   `exploration_nodes` row: kind `intent`, priority 10, state `open`, origin
   `human`, returning its id.
4. Copies the anchors (`ON CONFLICT DO NOTHING`) and inserts one
   `exploration_edges` row `findingNode --derived_from--> intent`.
5. Writes exactly one `activity` row from `audit` with `NodeID` set to the new
   intent, `Summary` trimmed-and-suffixed `" #<intentID>"` (empty stays empty),
   empty metadata defaulted to `{}`, text fields passed through `utf8Clean`.
   Returns the committed id and `created_at` on the audit.
6. Commits; any failure rolls everything back.

## Asset tree

`FindingUnassignedAsset` (`"__none__"`) is both the unlinked bucket key and its
list-filter sentinel. `findingAssetTreeMaxNodes` is 3000.

`FindingAssetNode` JSON fields: `key`, `parent` (omitempty), `kind`, `label`,
`asset_id` (omitempty), `company_id` (omitempty), `self`, `total`, `critical`,
`high`, `medium`, `low`, `last_found_at`. `FindingAssetTree` JSON fields:
`nodes`, `finding_total`, `truncated`, `dropped_kinds` (omitempty).

`assetRow` holds the fields needed for assembly. Its label reuses
`coverageNodeLabel` except that a service without a URL whose host/port is
resolvable is labelled `host:port`; `hostPort` defers to `hostPortOf` (domain,
else URL host, else IP). `findingAssetSelectCols` selects id, type,
`COALESCE`d company/domain/root/ip/url/port/service_type/app_name.

`BuildFindingAssetTree(f)` builds with the 3000-node cap.
`buildFindingAssetTree(f, maxNodes)` clears `AssetScope`/resolved fields, runs
one query of severity, created_at and `asset_ids::text` under the filter, and:

1. Collects every positive asset id as a hit set; `FindingTotal` is the hit
   count.
2. Loads the hit asset rows plus ancestors: up to four backfill rounds resolve
   missing service rows for endpoints, subdomain/IP rows for hosts, and root
   rows for subdomains; each round is bulk `= ANY($1::text[])` per kind and
   stops early when nothing is missing or nothing was added.
3. Assembles nodes and parent links, then company parents for unattributed
   top-level `root_domain`/`ip`/`app` nodes that carry a company id. Missing
   root-domain rows synthesize `r:<domain>` placeholders so subdomains stay
   grouped; missing company rows are skipped; an empty company name becomes
   `Company #<id>`.
4. Counts each finding once per ancestor chain: all direct asset nodes get
   `Self++`; the union of their ancestor key chains (including themselves) gets
   one `Total`/severity/`LastFoundAt` increment. A finding with no resolvable
   asset increments the `Unlinked assets` node's `Self`, `Total` and severity
   once.
5. Emits nodes with `Total > 0`, appends the unlinked node when it has hits,
   sorts (unlinked last; then `Total` descending; then label ascending), and
   truncates to `maxNodes` when positive by dropping every `endpoint`, then
   every `service` node, recording `Truncated` and `DroppedKinds`; counting is
   already in the ancestors, so totals survive.

Parent priority, matching the coverage graph: subdomain → its root row;
service → subdomain of its domain/host, else IP, else root row; endpoint →
same-host same-port service, then any same-host service, then subdomain, IP,
root; company wraps only top-level root/IP/app nodes. A node is never its own
parent.

`applyAssetScope(f)` trims the scope. Empty leaves the filter untouched.
`"__none__"` sets `assetNone`. Otherwise it builds an untruncated tree, walks
that node's descendant set (BFS, cycle-safe) and stores the asset ids. A scope
key absent from the tree, or a subtree with no asset ids, sets `assetMiss` so
the result is empty rather than unfiltered.

## Evidence transactions and CAS

Evidence errors: `ErrEvidenceConflict` ("traffic evidence has changed, please
refresh and retry"), `ErrFindingNotFound` ("finding does not exist"),
`ErrEvidenceNotFound` ("traffic evidence does not exist").

`findingEvidenceLockKey` is `7337741004` and must not collide with the
migration (…001), test (…002), company (…003) or other reserved keys.

`WithEvidenceTx(ctx, fn)` opens a transaction, takes
`pg_advisory_xact_lock(7337741004)`, runs `fn`, and commits; every metadata
read/write of this domain goes through it.

`TrafficRef` JSON fields: `traffic_id`, `role`, `note`.
`NormalizeTrafficRefs` trims the id, rejects an empty id
("traffic_id must not be empty"), defaults an empty role to `supporting`,
rejects unknown roles (`invalid traffic role %q`), and collapses duplicate ids
to the first occurrence. `ValidTrafficRole` accepts `baseline`, `proof`,
`verification`, `supporting`.

`TrafficEvidenceSnapshot` JSON fields: `id`, `source_traffic_id`,
`captured_at`, `url`, `method`, `status`, `content_type`, `req_head`
(omitempty), `resp_head` (omitempty), `req_hash`, `resp_hash`, `req_len`,
`resp_len`, `created_at`. `Normalize()` `utf8Clean`s id-source, URL, method,
content type and both head blocks, leaving hashes, lengths and time intact.
`TrafficSnapshotID(s)` normalizes, clears `ID` and `CreatedAt`, marshals, and
returns the lowercase hex SHA-256. The ID therefore matches exactly the stored
bytes.

`FindingTrafficBinding` JSON fields: `id` and `finding_id` (`,string`),
`snapshot_id`, `role`, `note`, `position`, `created_at`, `snapshot`.
`FindingTraffic` JSON fields: `finding_id` (`,string`), `version`,
`report_version`, `bindings`.

`LockTaskEvidenceTx(tx, taskID)` is a no-op for task 0. It locks the task row
`FOR UPDATE` (missing row errors), refuses when `deleted_at` is set or when an
archive row exists in any state except `archive_failed` (`ErrTaskArchiveState`).
`LockFindingEvidenceTx(tx, findingID, version)` resolves the task id
(`ErrFindingNotFound` when absent), takes that task lock, then re-reads
`evidence_version FOR UPDATE` and compares it to a non-nil `version`
(`ErrEvidenceConflict` on mismatch).

`InsertEvidenceSnapshotTx` verifies `s.ID == TrafficSnapshotID(s)`
("evidence snapshot metadata hash mismatch"), normalizes, restores the id,
defaults a zero `CreatedAt` to now UTC, and inserts every column
`ON CONFLICT (id) DO NOTHING`.

`AddFindingTrafficTx(tx, findingID, prepared)` takes the next position
(`COALESCE(MAX(position)+1,0)`), and for each item inserts the snapshot, clears
its `unreferenced_at`, and inserts the binding `ON CONFLICT
(finding_id,snapshot_id) DO NOTHING`; only inserted bindings advance the
position. If anything was inserted, `evidence_version` is bumped once (a
one-row `+1` update); otherwise it is unchanged.

`FindingTrafficTx(tx, findingID)` reads both versions (`ErrFindingNotFound`
when absent) and the bindings joined to their snapshot as `to_jsonb(s)`,
ordered by position then id, decoding the snapshot JSON.
`GetFindingTraffic` wraps it in `WithEvidenceTx`.

`EditFindingTraffic(ctx, findingID, bindingID, version, role, note, remove,
order)` validates a non-nil role first. Inside the lock it CASes `version`. A
non-nil `order` replaces all positions: the supplied id count must equal the
current binding count and every id must belong to the finding, otherwise
`ErrEvidenceConflict`; positions are rewritten in slice order. Otherwise a
single binding is deleted (`remove`) or updated with
`role=COALESCE($3,role), note=COALESCE($4,note)`; zero affected rows is
`ErrEvidenceNotFound`. Success bumps `evidence_version`.

## Recording a finding

`RecordFindingInput` fields: `TaskID`, `ExplorationID`, `IntentID`, `VulnClass`,
`Name`, `Severity`, `Summary`, `Evidence`, `Worker`, `AssetIDs`.
`RecordedFinding` JSON fields: `finding_id` and `finding_node_id` (`,string`),
`traffic`.

`RecordFindingTx(ctx, tx, in, prepared)`:

1. `LockTaskEvidenceTx(in.TaskID)`.
2. With a task, its exploration must equal `in.ExplorationID`
   ("the finding's task does not match the exploration record").
3. With an intent id, it must be an intent of `in.ExplorationID`
   ("intent_id must be an intent of this task (intents of associated tasks are
   read-only)").
4. Inserts an `exploration_nodes` finding node (payload
   `{vulnclass,name,severity,summary,evidence:{by,poc}}`, priority 9, state
   `confirmed`, origin worker), its anchors, and an `intent --yields--> node`
   edge when an intent was given.
5. Inserts the `findings` row with `NULLIF($1,0)` task id and the asset ids as
   JSON (`[]` when nil).
6. Calls `RecordNotificationEventTx` for a created event in the same
   transaction and ignores its boolean (best effort, isolated by its own
   savepoint).
7. Adds the prepared traffic bindings and returns the finding with its traffic
   read-back.

`(*ExplorationStore).RecordFinding(ctx, in)` fills `ExplorationID` from the
store and wraps the call in `WithEvidenceTx`.

`FindingIDByNodeID(nodeID)` returns the finding id for an originating node.
`PopulateFindingTrafficIDs(nodes)` skips nil/non-finding/duplicate nodes,
looks up all remaining node ids in one `IN` query, and fills `FindingID`,
`FindingNodeID` and `TrafficCount` on the already-visible nodes; an empty input
is a no-op.

## Report CAS

`SetFindingReportByNodeID(nodeID, report)` is
`SetFindingReportVersionByNodeID(context.Background(), nodeID, report, nil)`.

`SetFindingReportVersionByNodeID(ctx, nodeID, report, version)` runs in
`WithEvidenceTx`. A node with no finding row returns `(0, nil)`. It then takes
`LockFindingEvidenceTx` with the version and updates `report` plus
`report_evidence_version = COALESCE($3, CASE WHEN evidence_version=0 THEN 0
ELSE -1 END)`: an explicit version is copied verbatim, a missing version only
claims currency for a finding that never had evidence, otherwise the report is
marked stale with `-1`. Rows affected are returned.

## Retests

`FindingRetestAgentKey` is `retester`. Terminal reasons are user-facing Korean
constants: `retestNoConclusionReason` (the agent saved no conclusion) and
`retestServiceRestartReason` (the service restarted).

`ErrRetestNotRunning` is returned when a conclusion write targets a retest
that is not `running`.

`FindingRetest` JSON fields: `id`, `finding_id`, `conversation_id`, `status`,
`verdict`, `notes`, `snapshot` (omitempty), `summary`, `evidence`, `error`,
`created_at`, `started_at`, `finished_at`. History lists never load the
snapshot. `ActiveFindingRetest` JSON fields: `id`, `finding_id` (`,string`),
`conversation_id`, `status`.

- `ListActiveFindingRetests` returns pending/running retests that still have a
  conversation, oldest first.
- `ListFindingRetests` returns one finding's history newest first, snapshots
  omitted.
- `FindingRetestForConversation` returns the retest for a conversation
  (nil/nil when absent) and then loads its snapshot.
- `CreateFindingRetest(ctx, findingID, notes)` runs one transaction: locks the
  finding `FOR UPDATE` and builds a snapshot of the finding row, its assets
  (ids contained in `asset_ids`) and its task's constraints; returns an
  existing pending/running retest unchanged with `created=false`. Otherwise it
  derives a title from name, else vuln class, else `Uncategorized`, truncates
  to 100 runes, creates a `conversations` row titled `Retest #<id> · <title>`
  for the retester agent, inserts the retest with trimmed notes, inserts one
  user `conversation_activities` row ("Please retest vulnerability #<id>")
  whose detail is `InitialMessage()`, and commits. Missing finding is
  `sql.ErrNoRows`. A concurrent duplicate is prevented by the row lock and the
  single-active partial unique index.
- `(*FindingRetest).InitialMessage()` instructs the agent to read the context
  tool, verify, and save through the result tool, appending the notes as
  "Additional notes for this retest".
- `FailPendingRetestForConversation(conversationID, reason)` seals the
  conversation's pending/running retest as failed with `finished_at`.
- `StartFindingRetest(ctx, id)` flips pending → running with `started_at`,
  reporting whether it did.
- `RecordFindingRetestResult(ctx, conversationID, verdict, summary, evidence)`
  requires verdict `reproduced`/`fixed`/`inconclusive`, trims summary and
  evidence, rejects either being empty, caps summary at 16000 bytes and
  evidence at 128000, and updates only a `running` retest whose verdict is
  either empty or identical (idempotent replay). Zero rows is
  `ErrRetestNotRunning`.
- `FinishFindingRetest(id, status, reason)` accepts only
  `completed`/`failed`/`stopped`. It locks the finding first (missing
  finding/retest is a silent no-op, as is a replay of an already terminal
  retest). `completed` without a staged verdict becomes `failed` with
  `retestNoConclusionReason`; other cases store the given reason. A final
  `completed` + `fixed` verdict changes the finding to `FindingFixed` through
  `SetFindingStatusTx` inside the same transaction; only then is triage
  touched.
- `RecoverFindingRetests()` seals every pending/running retest as `stopped`
  with `retestServiceRestartReason`.

## Archive integration

`ArchiveEvidenceSnapshots(snapshot)` returns no rows for an empty
`traffic_evidence_snapshots` table; a snapshot format below 3 is
`ErrTaskArchiveFormatMismatch`; otherwise the JSON is unmarshalled into
snapshots.

`restoreFindingTrafficTx(tx, snapshot)` inserts the archived snapshots,
rejecting duplicate ids ("duplicate archived evidence snapshot"). Binding rows
(format ≥ 3 required when present) are decoded and validated: numeric
`finding_id` ("invalid archived evidence finding id"), known snapshot id and
valid role ("invalid archived evidence binding"), and an existing finding owned
by the archived task (`evidence references finding outside archived task: %d`).
Valid rows are inserted with `json_populate_recordset` over
`finding_traffic_bindings`, and snapshots that end up referenced have
`unreferenced_at` cleared.

`normalizeArchivedFindingVersions(raw)` defaults missing
`evidence_version` and `report_evidence_version` to 0 for pre-version archive
rows and returns the rewritten JSON.

## Invariants

- The evidence advisory lock is held across every evidence metadata check and
  write, and across body copies in `evidence`.
- `evidence_version` moves only on a real binding change; every traffic edit
  CASes the version the caller read.
- A finding never appears twice in the tree's aggregate for one hit; ancestors
  are deduplicated per finding.
- The unlinked tree bucket count and the `__none__` list filter always agree.
- A retest is terminal exactly once; replayed terminal writes never override a
  later manual decision.
- The snapshot stored on a retest is immutable; later finding edits do not
  change it.
