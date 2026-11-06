# traffic — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests, its SQL schema as read
by other packages, and its call sites in `server/` and `evidence/`. The
implementation is then authored from this document. Exported identifiers and
signatures below are fixed; the SQLite schema is also a contract because
`server/` and `evidence/` tests insert rows into it directly.

## Scope

The disposable capture store behind the MITM recording proxy. It owns:

* the embedded `go-mitmproxy` proxy and the addon that persists completed
  exchanges;
* a SQLite index (metadata, bodies, blob references, full-text index) under
  `<dir>/_index/index.sqlite`;
* a content-addressed blob store under `<dir>_blobs/sha256/**` for bodies above
  the inline threshold;
* the CA directory `<dir>/_ca` handed to go-mitmproxy;
* legacy compatibility with the pre-SQLite on-disk tree (one directory per
  request, `request.http` / `response.http`), which is read but never written;
* deletion, staged/atomic deletion with crash recovery, index-space
  reclamation, blob garbage collection;
* archive export/import of an exact host set, and a read-only evidence handoff
  for bodies bound to findings;
* three agent tools (`traffic_search`, `traffic_get`, `traffic_blob`).

Full capture, plaintext (no redaction), HTTP(S) traffic only. The zero value is
usable only as a container: `Open` supplies every field.

## Exported surface

```go
func Open(dir, addr string) (*Traffic, error)
func ValidateProxyURL(raw string) (*url.URL, error)
func SeedToolMetas() []actool.CoreTool
const TrafficSearchDescription string

type Traffic struct{ /* unexported */ }
func (t *Traffic) ProxyAddr() string
func (t *Traffic) SetUpstreamProxy(raw string) error
func (t *Traffic) CACertPath() string
func (t *Traffic) Start() error
func (t *Traffic) Close() error
func (t *Traffic) DB() *sql.DB

type ExchangeMeta struct { ID string; TS int64; Host, Method, URLTemplate, URL string; Status int; ContentType string; RespLen int; Path string }
type PageQuery struct { Host, Method, Query, Body, Path, Status string; RespMin, RespMax int64; Sort, Order string }
type HostCount struct { Host string; Count int }
type ExternalExchange struct { Method, URL string; Status int; RequestHeaders map[string]string; RequestBody string; ResponseHeaders map[string]string; ResponseBody string }
type EvidenceExchange struct { ID, URL, Method, ContentType string; TS int64; Status int; ReqHead, RespHead string; ReqLen, RespLen int64; ReqHash, RespHash string; Request, Response io.Reader }

func (t *Traffic) Search(host string, page, size int) ([]ExchangeMeta, error)
func (t *Traffic) Page(f PageQuery, page, size int) (rows []ExchangeMeta, total int, err error)
func (t *Traffic) Get(id string) (req, resp string, err error)
func (t *Traffic) Hosts() ([]HostCount, error)
func (t *Traffic) Count() (int, error)
func (t *Traffic) Blob(hash string) (*os.File, int64, error)
func (t *Traffic) BlobRange(hash string, offset, length int64) ([]byte, int64, error)
func (t *Traffic) DeleteHost(host string) (int64, error)
func (t *Traffic) DeleteHostsExact(hosts []string) (int64, error)
func (t *Traffic) DeleteAll() (deleted, reclaimed int64, err error)
func (t *Traffic) StageDeleteHostsExact(hosts []string) (*HostDeleteStage, error)
func (t *Traffic) StageDeleteHostsExactForArchive(hosts []string, archiveID, taskID int64) (*HostDeleteStage, error)
func (t *Traffic) RecoverHostDeleteStages(archiveCommitted func(int64, int64) (bool, error)) error
func (t *Traffic) ExportHosts(hosts []string, dir string) (int64, error)
func (t *Traffic) ImportArchive(dir string) (int64, error)
func (t *Traffic) RecordExternal(e ExternalExchange) error
func (t *Traffic) ReadEvidence(ctx context.Context, ids []string, consume func(EvidenceExchange) error) error
func (t *Traffic) Tools() []actool.CoreTool

type HostDeleteStage struct{ /* unexported */ }
func (s *HostDeleteStage) Deleted() int64
func (s *HostDeleteStage) Commit() error
func (s *HostDeleteStage) Rollback() error

type ArchiveSnapshot struct { Version int; Exchanges []ArchiveExchange; Blobs []string }
type ArchiveExchange struct { ID string; TS int64; Host, Method, URLTemplate, URL string; Status int; ContentType string; ReqLen, RespLen int; ReqHead string; ReqBody []byte; ReqBlob string; RespHead string; RespBody []byte; RespBlob string }
```

JSON tags on `ExchangeMeta`, `HostCount`, `ExternalExchange`, `ArchiveSnapshot`
and `ArchiveExchange` are as listed in the original structs (`id`, `ts`, `host`,
`method`, `url_template`, `url`, `status`, `content_type`, `req_len`, `resp_len`,
`path`, `count`, `requestHeaders`, `requestBody`, `responseHeaders`,
`responseBody`, `version`, `exchanges`, `blobs`, `req_head`, `req_body`,
`req_blob`, `resp_head`, `resp_body`, `resp_blob`; bodies are `omitempty`).

## Directory layout

```
<dir>/_index/index.sqlite      index + inline bodies + FTS
<dir>/_blobs/sha256/<hh>/<hash>.bin          current blob layout
<dir>/_blobs/sha256/<hh>/<hh2>/<hash>.bin    layout written before the bucket change (read)
<dir>/_ca/mitmproxy-ca-cert.pem              PEM CA clients must trust
<dir>/_delete_staging/hosts-<rand>/           staged trees + journal.json
<dir>/<sanitize(host)>/...                   legacy tree, never newly written
```

`Open` creates `dir`, `_index`, `_blobs`, `_ca` with `0755`. Underscore-prefixed
entries are the store's own and never hosts.

`Open` builds `mproxy.NewProxy` with `Addr: addr`, `SslInsecure: true`,
`CaRootPath: <dir>/_ca`; the constructor loads or generates the self-signed CA
there, which is why `CACertPath` points at `mitmproxy-ca-cert.pem` in the same
directory. `ProxyAddr` returns `http://{}` + addr, except a bare `:port` which
becomes `http://127.0.0.1:port`.

## SQLite schema (contract)

Applied verbatim (modulo names) on every `Open`:

```sql
CREATE TABLE IF NOT EXISTS exchanges (
  id TEXT PRIMARY KEY, ts INTEGER, host TEXT, method TEXT, url_template TEXT,
  url TEXT, status INTEGER, content_type TEXT, req_len INTEGER, resp_len INTEGER,
  path TEXT
);
CREATE INDEX idx_ex_host ON exchanges(host);
CREATE INDEX idx_ex_tmpl ON exchanges(host, url_template);
CREATE INDEX idx_ex_ts   ON exchanges(ts);
CREATE INDEX idx_ex_status ON exchanges(status);
CREATE INDEX idx_ex_resp   ON exchanges(resp_len);
CREATE TABLE IF NOT EXISTS exchange_bodies (
  id TEXT PRIMARY KEY, req_head TEXT NOT NULL DEFAULT '', req_body BLOB,
  req_blob TEXT, resp_head TEXT NOT NULL DEFAULT '', resp_body BLOB, resp_blob TEXT
);
CREATE TABLE IF NOT EXISTS blob_refs (
  hash TEXT NOT NULL, exchange_id TEXT NOT NULL, PRIMARY KEY (hash, exchange_id)
);
CREATE INDEX idx_blob_refs_ex ON blob_refs(exchange_id);
```

FTS5 is applied separately so a driver build without FTS5 degrades to metadata
search instead of failing `Open`:

```sql
CREATE VIRTUAL TABLE IF NOT EXISTS ex_fts USING fts5(
  content, tokenize='trigram', content='', contentless_delete=1
);
```

A failure to create `ex_fts` logs and leaves `fts=false`; recording and
metadata search must still work. `fts` is true only when the virtual table was
created.

`path` is `''` for every row written now. A non-empty `path` marks a legacy row
whose bodies are `request.http`/`response.http` files under that relative
directory.

## Index initialization

`initIndex` runs on one pinned `*sql.Conn`:

1. `PRAGMA journal_mode=WAL`, `PRAGMA busy_timeout=5000` (also in the DSN).
2. If `SELECT count(*) FROM sqlite_master WHERE type='table'` is 0:
   `PRAGMA auto_vacuum=incremental`, then `VACUUM`.
3. Read `PRAGMA auto_vacuum`; `incrementalVacuum` is `mode == 2`. Any other
   value logs one warning that deletions will not shrink the file.
4. Apply the schema; then try FTS.

The DSN is `file:<abs>?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`
unless the path contains `?`, in which case the bare path is used (the driver
splits at the first `?`). `busy_timeout` lives in the DSN because it is
per-connection.

## Lifecycle

`Start` is `proxy.Start()` and blocks; callers run it in a goroutine.

`Close` closes the `closed` channel once (nil-safe, `sync.Once`), waits on the
reaping `WaitGroup`, then closes the DB. `stopping()` is a non-blocking receive
on `closed`; a nil channel reads as "not closing".

The write mutex `wmu` serializes `record`/`RecordExternal` against every
deletion, blob GC and archive read. `reaping` tracks background work so `Close`
never unlaces files from under a removed data directory. `reclaiming` admits one
background reclamation at a time.

## Proxy behavior

* Upstream: `SetUpstreamProxy` stores a parsed URL atomically (`atomic.Pointer`),
  empty/whitespace clears to nil. The proxy's upstream callback returns the
  stored pointer, so an environment `HTTP_PROXY` never diverts traffic and a
  configured egress proxy applies to intercepted and tunneled connections alike.
* `ValidateProxyURL` trims, parses, and accepts only `http`, `https`, `socks5`
  with a host. Missing scheme, other schemes and missing host are errors.
* MITM is attempted for every host except ones in the `pass` map. `RequestError`
  checks `proxyCausedErr` (case-insensitive substring: `head request`, `http2`,
  `http/2`, `protocol error`, `protocol_error`, `malformed`); such a host is
  stored (once, with one log line) and thereafter tunneled transparently. Hosts
  failing for target-side reasons stay intercepted.
* `hostOnly` strips a `:port` when `net.SplitHostPort` succeeds, so CONNECT
  (`host:443`) and request-URL (`host`) forms key the same entry.
* `sink.Response` records only flows that have both request and response.
  `sink.RequestError` forwards to `maybePassthrough`.

## Recording

Both capture paths share `insertExchange(id, ts, host, method, urlTemplate, rawURL,
status, contentType, reqLen, respLen, reqHead, reqB, respHead, respB)`:

Inside one transaction: `INSERT OR REPLACE` the exchange row with `path=''`;
take `LastInsertId` as the rowid; `INSERT OR REPLACE` the body row with
`nullIfEmpty(hash)` blob columns; `INSERT OR IGNORE` one `blob_refs` row per
non-empty hash; when `fts`, `INSERT INTO ex_fts(rowid,content)` with
`url \n reqHead \n reqB.index \n respHead \n respB.index`. Commit. Every failure
logs and returns; no partial row survives a failed transaction.

`record` builds the id as `fmt.Sprintf("%d-%04d", now.Unix(), seq%10000)` from
an atomic counter, captures request/response heads (`METHOD URI PROTO` +
headers, `HTTP <status>` + headers) and spills both bodies before starting the
transaction. `requestHeaderLines` restores `Host:` from `Request.Raw().Host`
(falling back to `URL.Host`), then the remaining headers; `headerLines` writes
`k: v\n` per value.

`RecordExternal` validates the URL (must parse with a host) and a non-empty
method (upper-cased), defaults status 0 to 200, derives the host with
`Hostname()`, and uses `HTTP/1.1` as the request proto. Response content type is
read from the (extension lower-cased) `content-type` key.

## Body policy

* `len(body) == 0` → nothing stored.
* Binary classification: content-type prefix in `image/`, `audio/`, `video/`,
  `font/`, `application/octet-stream`, `application/zip`, `application/gzip`,
  `application/x-gzip`, `application/x-tar`, `application/x-7z-compressed`,
  `application/x-rar`, `application/pdf`, `application/x-msdownload`,
  `application/vnd.android.package-archive`, `application/java-archive`,
  `application/wasm`, `application/x-shockwave-flash`; otherwise a NUL byte in
  the first 512 bytes.
* `≤ 256 KiB` → whole body inline. Larger → SHA-256 blob at
  `_blobs/sha256/<h[:2]>/<h>.bin` (`0644`, written only if absent) with
  `hash` set and a preview inline: `truncateUTF8(body, 8 KiB)` for text, a
  `[binary <ct>, <n> bytes, magic=<hex of first 4 bytes>]` tag for binary.
  Blob-directory or write failures fall back to an inline preview and no hash.
* FTS text is the whole body clipped to 4 MiB, text only (binary contributes
  nothing). The index is fed from memory, so a spilled body stays searchable.

Helpers: `clipBytes(b,n)` returns `b[:n]` when longer; `truncateUTF8` never
splits a rune (backs off up to 3 bytes; invalid UTF-8 keeps the cut);
`nullIfEmpty` returns nil for `""`.

## Query surface

`Search(host, page, size)`: size defaults to 100 when `<=0` or `>500`; optional
`host=?`; `ORDER BY ts DESC LIMIT ? OFFSET ?` (`page*size`). Returns metadata
rows only.

`ftsFilter(term)` yields
`rowid IN (SELECT rowid FROM ex_fts WHERE ex_fts MATCH ?)` with `ftsQuote(term)`
(the term in double quotes, embedded quotes doubled) only when `fts` is on and
the term has at least 3 runes.

`statusFilter`: `Nxx` → `status>=N*100 AND status<N*100+100`; a decimal →
`status=?`; anything else skipped.

`Page`: size 100 when `<=0` or `>500`; page `<0` → 0. Filters AND together:
`host LIKE %h%`, `method=UPPER(m)` (trimmed), `url_template LIKE %p%`,
status filter, `resp_len>=`/`<=` when `>= 0`. `Query` adds
`((host LIKE ? OR url LIKE ? OR url_template LIKE ? OR method LIKE ? OR
content_type LIKE ? OR CAST(status AS TEXT) LIKE ?))` and ORs the FTS term when
servable. `Body` adds only the FTS term, silently skipped when too short.
Counts matching rows first, then selects ordered by a whitelisted column
(`ts`|`status`|`resp_len`, default `ts`) `ASC`/`DESC` (default `DESC`) with
`id DESC` as a stable tiebreak and `LIMIT ? OFFSET ?`. Returns rows, total, err.

`Get(id)` reads the body row joined to the exchange. If present, rebuilds both
sides as head + `\n` + inline body, appending
`\n…[truncated] @blob sha256:<hash> (len=<n>)` when the side spilled. If the
body row is missing, a non-empty `path` is joined to the data directory and read
from the legacy tree (no containment check here; `ReadEvidence` does validate
it); otherwise `exchange %s has no body record`.

`Hosts` groups by host with counts ordered by `MAX(ts) DESC`.
`Count` is `COUNT(*)` over exchanges.

`query(host, contains, bodyContains, page, limit)` powers the tool: limit
default 3, cap 10; `host` goes through `normalizeSearchHost` and matches
`host=?`, plus — when a port was given — `url LIKE %://host:port/%`,
`%://host:port?%` or `%://host:port`. `contains` matches `url` or
`url_template`. `bodyContains` requires a servable FTS term and otherwise
returns an explicit error (no FTS index / fewer than 3 characters).

`normalizeSearchHost` accepts a full URL, `host:port`, `[v6]` and bare host;
returns lower-cased host and a validated numeric port (1–65535), error when
empty or unparseable.

## Deletion

`deleteWhere(tx, where, args...)` runs, in order: delete matching `ex_fts`
rowids, matching `exchange_bodies`, matching `blob_refs`, then the matching
`exchanges` rows; returns rows affected by the last.

`DeleteHost(host)` (substring `LIKE %host%`): resolve legacy host directories
*before* deleting, delete rows in a transaction, stage the directories, commit,
reap the stage in the background, and when rows were deleted start reclamation
and run blob GC. A failed stage/commit restores the trees and joins the errors.

`DeleteAll`: measure `indexBytes` before, collect every non-underscore directory,
delete all rows, stage trees, commit, reap, GC blobs, then `compactIndex`. A
failed compaction is logged and does not fail the purge. Returns deleted and the
byte difference. Bound evidence is untouched.

`DeleteHostsExact` = stage + `Commit`, returning the staged count.

### Staging

`stageTreesForArchive(dirs, hosts, archiveID, taskID)` deduplicates sources,
skips missing ones, and returns early when there is nothing to move and no
hosts. It creates `_delete_staging/hosts-<rand>` (parent `0700`), writes and
fsyncs `journal.json` (`O_CREATE|O_EXCL|O_WRONLY`, `0600`), then renames each
source into it; a failed rename returns the partially applied moves so they can
be restored. Journal:

```json
{"version":1,"archive_id":17,"task_id":42,"hosts":["h"],"moves":[{"source":"...","staged":"..."}]}
```

`archive_id`/`task_id` are omitted when 0, `hosts` when empty.

`restoreTrees` renames moves back newest-first, refuses to overwrite an existing
destination, removes the stage only when every rename succeeded, and joins
errors.

`reapStage` removes the stage in the background.

### Stage handle

`HostDeleteStage` holds the traffic pointer, the open `*sql.Tx`, stage dir,
moves, deleted count and a `done` flag; it owns `wmu` from a successful stage
until `Commit`/`Rollback` (both no-ops once done, nil-safe). `Commit` commits
SQLite; on failure it restores the trees, releases and returns the joined
error. Success reaps, reclaims, GCs blobs, releases. `Rollback` rolls the tx
back (`sql.ErrTxDone` tolerated), restores trees, frees `wmu` and joins errors.

`StageDeleteHostsExactForArchive` requires positive IDs. A stage failure
restores everything it had done before releasing.

### Recovery

`RecoverHostDeleteStages(archiveCommitted)` walks `_delete_staging` under
`wmu` (nil receiver → nil). Directories without a journal are left for manual
inspection. A bad journal, version ≠ 1, or an out-of-bounds source/staged path
(must stay within `dir` / the stage dir) is reported and skipped. A row is
committed when: `archiveID > 0` and the callback says so (missing callback is
an error), else when no exchange row remains for any journaled host.
Committed → delete those hosts' rows, remove the stage; uncommitted → restore.
Any completion triggers one reclaim + GC. All problems are joined.

## Reclamation

`indexBytes` sums `index.sqlite`, `-wal`, `-shm`.

`reclaim` is single-flight and backgrounded; it pins one connection, then loops
up to 512 steps within a 5 minute budget, taking and releasing `wmu` per step:
`reclaimChunk` (a) spends one of 16 merge budgets on
`INSERT INTO ex_fts(ex_fts, rank) VALUES('merge', -256)` and (b) when
`incrementalVacuum`, reads `freelist_count`, and if non-zero runs
`PRAGMA incremental_vacuum(8192)` and reports progress if the freelist shrank.
Progress stops the loop; `stopping()` or the limits log and stop. Finally it
takes `wmu` to `PRAGMA wal_checkpoint(TRUNCATE)`. Errors log.

`compactIndex` (under `wmu`): FTS `optimize`, `PRAGMA auto_vacuum=incremental`,
`VACUUM`, re-read the mode into `incrementalVacuum`, `wal_checkpoint(TRUNCATE)`.

## Blob store

`blobPath` requires 64 lowercase hex characters (case/space-normalized), then
probes one-level and two-level layouts and returns the first regular file.
`Blob` opens it and returns size; `BlobRange` clamps offset to 0 and length to
the remainder, reads with `ReadAt`, tolerates `io.EOF`.

`gcBlobs` (under `wmu`) collects live hashes from `blob_refs`, adds hashes
pointed at by legacy `.http` files when any row has `path<>''` (skip walking
`_`-prefixed subtrees and every file except `request.http`/`response.http`),
walks `_blobs/sha256` deleting `<hash>.bin` files not in the set, then removes
emptied buckets deepest-first (`os.Remove`, harmless when non-empty).

## Archive

`ExportHosts`: nil receiver or no hosts → `(0,nil)`. Creates `<dir>/blobs`
`0700`, takes `wmu`, dedupes hosts (trim/lower/uniq/sort), reads exchanges
`WHERE host IN (...) ORDER BY ts,id`, reads the body row (legacy rows fall back
to the tree), copies each referenced blob into `blobs/<hash>.bin` (`0600`) and
lists it sorted in `traffic.json` (`0600`, version 1). Returns the exchange
count.

`ImportArchive`: missing `traffic.json` → `(0,nil)`. Rejects unknown versions.
Verifies every blob name and re-hashes its bytes; writes missing blobs (0644).
`INSERT OR IGNORE` each exchange (current row wins), and only for newly inserted
rows write the body, blob refs and FTS entry. Returns imported count; commit at
the end.

## Evidence

`ReadEvidence` (nil receiver → error, under `wmu`): for each id, honour
`ctx.Err`, load metadata and body row. Legacy body row missing + path → open
both files, split head from body at the first blank line (1 MiB head cap) and
hand the open files as readers. Otherwise readers are byte readers, replaced by
open blob files (and their hashes) when present. Missing blob is an error.
Consumers must read before the callback returns.

## Tools

Three `actool` tools, read-only, always allowed. `traffic_search` requires
`host`, takes `contains`, `body_contains`, `limit`, `page`; default page 3/10;
returns a JSON array of `{id,method,url,status,resp_len}` or
`No matching traffic.`; missing host returns the required-parameter error.
`traffic_get` takes `id` and returns `=== REQUEST ===` + 2500-byte clip and
`=== RESPONSE ===` + 4000-byte clip. `traffic_blob` takes `hash`, `offset`,
`length` (default/max 8192), reports `[offset= chunk= total=]`, hexes the first
512 bytes when binary and otherwise returns the text. `clip` appends
`\n... [truncated, %d bytes total; full content in the traffic file tree] ...`.

`SeedToolMetas` builds the same list on a zero receiver; handlers are not
invoked there. `TrafficSearchDescription` is the fixed search description used
by the catalog migration.

## Invariants

* Every mutation of rows, blobs or trees happens under `wmu`.
* Ids are `unix-seconds-4-digit-sequence`, sequence modulo 10000.
* Bodies never leave memory for SQLite columns above 256 KiB; only a preview and
  a hash pointer remain inline.
* `ex_fts` is optional; the recorder must work with `fts=false`.
* Blob names are validated before touching the filesystem.
* A deletion never destroys a stage before its SQLite transaction committed.
* Recovery prefers restoring unless the archive/state says the delete committed.
* Background work is always joined by `Close`.

## Test matrix (re-authored)

| File | Covers |
|---|---|
| `proxy_test.go` | CA generation and parsing, `ProxyAddr`, proxy URL validation, upstream swap/clear, passthrough classification, Host header capture, live request through the proxy, lifecycle/`Close` join, tool metadata |
| `record_test.go` | inline storage, no per-request tree, body/header capture, FTS substrings and phrases, spill preview and search, blob dedup, binary exclusion, legacy `Get`, page filters/sort/paging, host/port/URL query forms, UTF-8 truncation, binary classification, concurrent recording, tool round trip, id shape |
| `delete_test.go` | substring delete, host list, exact batch delete, staging failure and rollback, transaction rollback, write-lock hold, blob GC (shared and orphaned), recovery for archive/plain stages, bad journals, path containment |
| `reclaim_test.go` | auto_vacuum on new files, space return after delete, FTS tombstone merge, legacy no-op, `DeleteAll` purge/compact/conversion |
| `upgrade_test.go` | old database opened in place, history preserved, legacy path kept, downgrade readability |
| `archive_test.go` | export/import round trip, current-row precedence, blob copy and checksum, legacy rows, edge cases |
| `evidence_test.go` | inline and blob readers, legacy splitting, traversal rejection, cancellation, missing pieces |
| `external_test.go` | ingest equivalence, validation, header handling |
| `blob_test.go` | both bucket layouts, hash validation, range clamping, GC of blobs/buckets and legacy pointers |
