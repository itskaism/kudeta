# evidence — behavior specification

Status: clean-room target. Derivation: call sites in `server/finding_traffic.go`,
`server/finding_traffic_export.go`, `server/task_archives.go`,
`server/server.go`, `agent/finding_recorder_test.go` plus the package's own
integration tests, and the SQL in `db/finding_traffic.go` /
`db/schema.sql`. Exported identifiers are fixed by those call sites.

## Scope

`package evidence` preserves HTTP request/response bodies attached to findings
in a private, content-addressed store that survives deletion of the disposable
traffic archive. The package owns:

- the immutable blob files under `Store.Dir`;
- the acquisition transaction that copies a traffic exchange into those files
  and then records its metadata (row identity + binding) atomically;
- read access for the API and for report/archive exports;
- grace-based garbage collection of bodies no longer referenced by any
  snapshot row.

It deliberately does not own the finding, snapshot or binding tables (see
`db`), the disposable traffic store (`traffic`), or the HTTP surface (`server`).

The zero value is not usable except as a field container: `DB`, `Traffic` and
`Dir` are supplied by `New`.

## Exported API

```go
type Store struct {
    DB      *db.DB
    Traffic *traffic.Traffic
    Dir     string
}

func New(pg *db.DB, tr *traffic.Traffic, dir string) *Store

func (s *Store) Record(ctx context.Context, in db.RecordFindingInput, refs []db.TrafficRef) (*db.RecordedFinding, error)
func (s *Store) Bind(ctx context.Context, findingID int64, refs []db.TrafficRef) (*db.FindingTraffic, error)
func (s *Store) WithBinding(ctx context.Context, findingID, bindingID int64, fn func(db.FindingTrafficBinding) error) error
func (s *Store) Binding(ctx context.Context, findingID, bindingID int64) (db.FindingTrafficBinding, error)
func (s *Store) OpenBody(snapshot db.TrafficEvidenceSnapshot, side string) (*os.File, int64, error)
func (s *Store) CopySnapshots(ctx context.Context, snapshots []db.TrafficEvidenceSnapshot, dest string) error
func (s *Store) InstallSnapshots(ctx context.Context, snapshots []db.TrafficEvidenceSnapshot, source string) error
func (s *Store) WithInstalledSnapshots(ctx context.Context, snapshots []db.TrafficEvidenceSnapshot, source string, restore func() error) error
func (s *Store) StageFindingsExport(ctx context.Context, findings []*db.DBFinding, dest string, copyBodies bool) error
func (s *Store) Collect(ctx context.Context, now time.Time) error
func (s *Store) RunGC(ctx context.Context)
```

`New` only stores its arguments; no directory is created until the first
write. `DB`/`Traffic` may be nil for a store used only from the CAS side (the
report exporter builds `New(nil, nil, stage)` and calls `OpenBody`); an
operation that needs the missing dependency panics on nil dereference.

## Blob layout (SHA-256 CAS)

A body is addressed by the lowercase hex SHA-256 of its exact bytes:

```
<Dir>/blobs/<hash[0:2]>/<hash>.bin
```

- The full hash is exactly 64 lowercase hex characters. Anything else is
  rejected with `invalid evidence hash` before any filesystem access.
- Files are mode `0600`, directories `0700`.
- A blob is immutable for the lifetime of its content: the hash is the
  filename, and every reader re-verifies bytes against the expected hash and
  length.
- `ReqHash`/`RespHash` on a snapshot are also the deduplication key. Equal
  bodies written by different findings share one file.
- `<Dir>/.staging` holds in-flight temp files (mode `0600`). Nothing in it is
  visible until renamed into `blobs/`.

The snapshot row identity is `db.TrafficSnapshotID(snapshot)`: SHA-256 over the
normalized metadata with `ID` and `CreatedAt` cleared. A stored snapshot whose
`ID` disagrees with a recomputation is rejected.

## Durable write protocol (`writeBody`)

Input is a reader plus the expected byte length and, for traffic-sourced
bodies, the expected SHA-256 (`""` means "trust the reader"). Steps:

1. `MkdirAll(.staging, 0700)`; create a temp file there; remove it on exit
   whether or not the write succeeds.
2. Stream the reader through `io.Copy` into a multi-writer of the temp file and
   a SHA-256 hasher. A read/copy error aborts.
3. Verify the byte count equals the expected length (`incomplete body: expected
   <n> bytes, read <m> bytes`) and, when expected, verify the digest
   (`original traffic body hash mismatch`).
4. `Sync`, `Close`, resolve the destination path.
5. If the destination already exists: re-verify its bytes against the hash and
   length; on mismatch return the verification error. On success bump the
   file's mtime to the current time — this renews the GC grace period for a
   body restored but not yet committed to SQL. Do not rewrite the file.
6. Otherwise create the shard directory, rename the staged file into place,
   and `fsync` the shard directory before reporting success.

A body is thus never observable under its final name before its bytes are
durable; a failed commit may leave an unreferenced final file, which GC
collects only after the grace period.

## Transactions and version CAS

Every operation that reads or mutates evidence metadata runs inside
`db.DB.WithEvidenceTx`, which opens a transaction and takes the process-wide
PostgreSQL advisory xact lock covering the evidence filesystem and its SQL
references. Filesystem work therefore happens while the lock is held; the
callback must not take another evidence lock.

Write ordering is fixed: normalize refs, copy every body, then mutate rows, all
in the same transaction. Any failure rolls back the rows; leaked files are
harmless and grace-collected.

- `Record` additionally takes `db.LockTaskEvidenceTx(in.TaskID)` before copying
  and then calls `db.RecordFindingTx`, so a finding and its first bindings
  appear atomically. Task/exploration/asset consistency checks live in `db`.
- `Bind` takes `db.LockFindingEvidenceTx(findingID, nil)` before copying, then
  calls `db.AddFindingTrafficTx`. Existing `(finding_id, snapshot_id)` pairs
  keep their original role/note/position; duplicates do not bump the version.
  When at least one new binding is inserted, `findings.evidence_version` is
  incremented, which is the compare-and-swap token used elsewhere.
- `Record` sets `evidence_version` to 1 when refs are non-empty and
  `report_evidence_version` to 0. `report_evidence_version` is the
  `evidence_version` at which the current report was written; equality means
  the report is current, any difference means it is stale, and `-1` marks a
  legacy report of unknown provenance. Clearing the report version (to `-1`)
  is done by `db`, never by this package.
- Imported binds/records also clear `traffic_evidence_snapshots.unreferenced_at`
  on every touched snapshot.

## Operation semantics

### `prepare(ctx, refs)`

Normalize/validate refs via `db.NormalizeTrafficRefs` (blank ids and unknown
roles rejected; duplicate ids collapsed; empty role becomes `supporting`).
With no refs return an empty, non-nil slice and touch nothing.

Read each exchange through `traffic.ReadEvidence`, which exposes the complete
request and response bodies only for the duration of the callback. Copy both
sides with `writeBody`, assemble a `db.TrafficEvidenceSnapshot` from exchange
metadata, normalize its text columns, compute `ID` from the normalized form,
and pair it with the original ref. The traffic layer's writer lock prevents
host deletion from removing a blob mid-copy.

### `Record`

Ran as described above. On success returns the new finding id/node id plus the
committed `FindingTraffic` list (version 1, ordered bindings).

### `Bind`

Adds refs to an existing finding and returns the resulting full list. Empty
refs are a no-op returning current metadata.

### `WithBinding` / `Binding`

`WithBinding` reads the finding's binding list inside the lock and invokes `fn`
with the binding whose id matches, releasing the lock only after `fn` returns.
A missing binding yields `db.ErrEvidenceNotFound`. `Binding` is `WithBinding`
with a copy-out closure and therefore also holds the lock for its duration.

`Binding` is the streaming-safe variant: callers that will stream a large body
should resolve metadata with it and then call `OpenBody` after the lock is
released. That is safe because blobs are content-addressed, GC keeps a 24-hour
grace period, and an open descriptor survives an unlink.

### `OpenBody`

`side` is `request` or `response`; anything else errors with
`side must be request or response`. Resolve the side's hash/length, build the
CAS path, verify the stored file against hash and length, then open it and
return the file with the declared length. Verification reads the whole file, so
the returned descriptor is positioned at 0 only after re-opening.

### `CopySnapshots` / `copySnapshots`

Used by report downloads and portable task archives; the destination receives
real byte copies, never links. For each snapshot and both sides: open the
source body, create the destination path with `O_CREATE|O_WRONLY|O_EXCL`, copy,
`Sync`, `Close`. An already-present destination file is not overwritten; it is
verified against the hash and length instead. Errors from copy/sync/close are
joined. Runs under the evidence lock.

### `WithInstalledSnapshots` / `InstallSnapshots`

Restore path. Every snapshot must satisfy `ID == TrafficSnapshotID(v)` or the
call fails with `archived evidence snapshot metadata hash mismatch`. Each body
is read from `<source>/blobs/...` and written into the local store through
`writeBody`, which verifies both length and hash. After all bodies are durable,
`restore()` runs inside the same transaction and before the lock is released,
so GC cannot reap the freshly installed but not-yet-committed bodies.
`InstallSnapshots` uses an empty restore callback.

### `StageFindingsExport`

Inside one transaction, for every finding: load its bindings/version, copy
`Bindings`, `EvidenceVersion` and `ReportEvidenceVersion` onto the `DBFinding`,
and load its `report` column. With `copyBodies`, also copy every snapshot body
into `dest`. Callers start their HTTP response only after this returns, so the
export sees one frozen version even while writers continue. The caller owns and
removes `dest`.

### `Collect(ctx, now)`

GC. In one transaction:

1. Stamp `unreferenced_at = now` on snapshots that have no binding and are not
   already stamped.
2. Delete snapshots whose `unreferenced_at < now-24h` and that still have no
   binding. Deletion cannot fail on the FK because no binding exists.
3. Collect the union of `req_hash` and `resp_hash` from all remaining snapshots
   into a referenced set.
4. Walk `blobs/` and `.staging/`; delete every file whose name (minus a
   trailing `.bin`) is not in the referenced set and whose mtime is at least 24
   hours older than `now`. Missing roots are ignored. Never delete directories.

Both the row clock and the file clock use the caller-supplied `now`, so tests
can advance time deterministically. Because files are stamped by the clock, not
by wall time, a `now` far in the past makes nothing eligible.

### `RunGC`

Hourly ticker until `ctx` is done; each tick calls `Collect(ctx, tick time)`
and logs failures other than `context.Canceled`. Used by the server's
background goroutine.

## Error shapes

- `invalid evidence hash` — malformed hash (length, case, hex).
- `incomplete body: expected %d bytes, read %d bytes` — short/long source.
- `original traffic body hash mismatch` — source bytes disagree with the
  traffic store's recorded hash.
- `evidence body verification failed: <hash>` — stored/destination file
  corrupt relative to its name.
- `side must be request or response`.
- `archived evidence snapshot metadata hash mismatch`.
- `db.ErrEvidenceNotFound` — binding id absent from the finding.
- `db.ErrEvidenceConflict`, `db.ErrFindingNotFound`, `db.ErrTaskArchiveState`
  — propagated unchanged from `db` locks/rows.
- Filesystem errors are propagated unwrapped (a `*PathError`, etc.).

## Invariants

- Blob bytes always match their filename and the length recorded on the
  snapshot; readers verify before serving.
- A snapshot id always equals the hash of its normalized metadata.
- Snapshot rows are insert-once (`ON CONFLICT(id) DO NOTHING`); a shared body
  is shared, never duplicated by finding.
- Bindings are unique per `(finding_id, snapshot_id)` and ordered by
  `position, id`; positions are append-only within a batch.
- The body never outlives its last referencing snapshot by more than the grace
  period plus one GC run.
- No write can make a committed snapshot unreadable: bodies land before rows
  commit, and verification failures roll the transaction back.

## Test matrix (re-authored)

- Full lifecycle: record with three roles, duplicate bind leaves notes and
  version unchanged, second finding shares the snapshot id, host deletion
  leaves all bodies readable, version CAS on the report path, GC keeps a body
  still bound to the other finding.
- Atomic failures: absent traffic id, truncated source body, unwritable store
  directory, failing SQL (nonexistent asset) all leave zero findings and zero
  exploration nodes; legacy `path` traffic and a ref-less finding still record.
- Concurrency: eight simultaneous binds converge to one binding, one version;
  a bind racing host deletion either commits fully or not at all.
- GC: copied archive survives, grace holds until 24h, orphan removed after,
  a collector blocks on an active restore, install rejects a tampered id.
- Unit: hash path validation, verify on length/hash mismatch, side validation.
