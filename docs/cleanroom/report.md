# Package `report`: behavior spec

The task report and finding exports use canonical `db.DBFinding` rows. Graph
registration is not evidence of confirmation. Markdown is a human deliverable,
not a byte-for-byte protocol; CSV columns and attachment paths are consumer
contracts.

## Data and callers

```go
type Input struct {
    Title       string
    Goal        string
    GeneratedAt time.Time
    AssetCounts map[string]int
    Findings    []*db.DBFinding
}
```

- `server.getReport` selects findings by the authorized task ID, reads only that
  task's asset counts, stages canonical evidence through `evidence.Store`, and
  calls `Markdown`. It must not reconstruct conclusions from stale node payloads
  or count another task's assets. Database/evidence failures are errors, not an
  empty successful report.
- Finding exports use `FindingsMarkdown`, `SingleFindingMarkdown`, `FindingsCSV`
  and `FindingFilename`; ZIP exports include the staged evidence attachments.
- The canonical fields include summary, evidence, detailed report, human triage,
  verification state, retest ID/time/receipt, evidence version and traffic
  bindings. Receipts contain exact proof/baseline traffic IDs, snapshot IDs,
  response hashes and observed status codes.

## Task Markdown

`Markdown` includes the task title/goal/time, registered finding count, separate
HTTP-evidence validation count, sorted scoped asset counts and canonical finding
sections. Each finding distinguishes human triage from the independent
retester's assessment and includes its evidence, detailed report, verification
receipt and traffic provenance. Candidate/legacy/inconclusive/failed states must
not be represented as a completed validated assessment.

A finalized receipt is different from staged or invalid observations. Invalid
receipts retain their reason and provenance without claiming successful
validation. The retester's vulnerability verdict is an agent assessment; the
machine checks the cited HTTP observations/assertions, not universal
vulnerability semantics. Human triage remains separate.

The caller's finding slice is not reordered. Sorting uses the shared severity
rank (`critical`, `high`, `medium`, `low`, empty); unknown values retain the
inherited rank-zero behavior. Finding exports additionally order equal ranks by
newest finding time. Timestamps use `2006-01-02 15:04:05` in the input location.

## Evidence and report freshness

Traffic sections show binding role, method, URL, observed status and evidence
version. Backticks in URLs are escaped. A detailed report whose
`report_evidence_version` differs from `evidence_version` is marked stale; it is
not silently presented as a refreshed assessment. Standalone finding ZIP
Markdown links to `evidence/<findingID>/<bindingID>/request.http` and
`response.http`. Combined Markdown does not claim those attachments are embedded.

## CSV

CSV retains a UTF-8 BOM and these columns:

`ID,Name,Type,Severity,Status,Task,Found at,Summary,Traffic evidence count,Traffic evidence IDs`

Rows contain ID, display title, vulnerability class, severity, human triage,
task description, time, trimmed summary, traffic-binding count and comma-joined
binding IDs. Normal CSV quoting applies. The triage column is not a machine
verification claim. Nil input emits a header only.

## Filenames

`FindingFilename` combines severity, display title and finding ID, replaces
unsupported runs with `_`, trims leading/trailing `._`, strips directory
components, applies the existing 120-byte basename limit and appends `.md`.
No path separator may survive. Exporters must not use a finding title directly
as a filesystem path.