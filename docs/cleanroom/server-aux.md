# server aux — behavior specification

Independent reimplementation target for the `server` package's auxiliary slices:
notification HTTP API and delivery engine, MCP discovery, skill ledgers and zip
intake, tool-usage metering, self-update HTTP surface, workspace file manager,
activity broadcast and log sink.

Shared helpers stay owned elsewhere and keep their signatures: `(*Server).pg`,
`writeJSON`, `writeErr`, `pathInt`, `queryInt`, `decode`, `atoiDefault`,
`trMsg`, `s.m.pg`, `s.m.PG()`, `s.m.dir`, `s.m.GlobalProxy()`, `s.ctx`,
`BuildVersion`. User-facing constants live in `zz_i18n_consts.go`; every error
response passes one through `writeErr` so the localization layer can translate
it. Routes are mounted behind `requireAuth`.

## Notify channels (notify_api.go)

`notifyChannelDTO{ID,Name,Kind,Enabled,Mode,Config,Filter,RatePerMin,CreatedAt,
UpdatedAt,SecretKeys}` returns `Config` with every `SecretKeys` field masked by
`notify.MaskConfig`; `SecretKeys` comes from the registered channel.
`notifyDeliveryDTO{ID,FindingID (JSON string),EventKind,ChannelID,ChannelName,
ChannelKind,State,Attempts,LastError,BatchID *int64,omitempty,CreatedAt,
SentAt *time.Time,omitempty,NextAttemptAt,Title,Severity}` derives Title from
the snapshot name, else vulnclass.

`GET /api/notify/meta` returns `kinds` in `notify.Kinds` order with
`{kind,default_rate_per_min,secret_keys}`, the `notify_enabled` bool (default
true), `notify_public_base_url`, `notify_digest_interval_min`,
`defaults.digest_interval_min = notifyDefaultDigestMinutes`, and
`NotificationStatsSnapshot` (failure 500).

`GET /api/notify/channels` → `{channels:[...]}` in DB order; an unparsable
stored config reads as `{}`.

`POST /api/notify/channels` takes `notifyChannelRequest{Name,Kind,Enabled,Mode,
Config,Filter,RatePerMin}` (business fields pointers). Checks in order: invalid
JSON → 400 `notifyErrBadJSON+err`; missing/unknown kind → 400
`notifyErrKindInvalidFmt` with kinds joined by ` / `; empty trimmed name → 400
`notifyErrNameMissing`; `Channel.Validate` → 400; invalid mode → 400
`notifyErrModeInvalid`; negative rate → 400 `notifyErrRateNegative`; invalid
filter → 400; save failure → 500. Defaults: mode `realtime`; rate
`DefaultRatePerMin()` when absent (an explicit 0 is kept as "no limit"). Filter
is marshalled only when present. Success `{id}`.

`PATCH /api/notify/channels/{id}`: bad id 400 `notifyErrChannelID`, lookup
404/500, invalid JSON 400, invalid or changed kind validated as above (a change
drops the stored config). Same-kind config goes through
`notify.PrepareConfigUpdate(kind, stored, req.Config)` (mask echo preserves,
empty clears, destination change re-affirms credentials; error 400), then
`Channel.Validate` (400). Name empty → 400 `notifyErrNameEmpty`; mode/rate/
filter as create. When `enabled` flips, save at the old value first, then call
`SetNotificationChannelEnabled`, so disabling skips pending rows. Success
`{id}`.

`DELETE /api/notify/channels/{id}` → 400 bad id, 404 missing, 500 other, else
`{"ok":true}`.

`POST /api/notify/channels/{id}/test` rejects bad id (400), missing channel
(404), unregistered kind (400 `notifyErrKindUnregFmt`) and invalid stored config
(400), then sends synchronously: error → 502 with the raw error, success →
`{ok:true,latency_ms}`. `notifyTestMessage` is one low item named
`notifyTestName`, class `notifyTestClass`, summary `notifyTestSummary`, the
platform URL as HomeURL and asset `kudeta.example.com`.

`GET /api/notify/deliveries` filters `state`, `event_kind`, numeric
`channel_id`; default page 1, page_size 50; returns `{deliveries,total,page,
page_size}`. `POST /api/notify/deliveries/{id}/retry` → 400 on bad id or DB
error, else `{"ok":true}`. `notifyChannelLookupErr` maps
`db.ErrNotificationChannelNotFound` to 404 `notifyErrChannelNotFound`, else 500.
`notifierBaseURL` trims trailing slashes.

## Delivery engine (notifier.go)

Settings `notify_enabled`, `notify_public_base_url`, `notify_digest_interval_min`.
Constants: tick 3 s, lease 3 min, fan-out 200, default digest 30 min, unlimited
burst 50, 5 sends per channel per tick, send timeout 30 s,
`notifyBackoff = [1s,5s,30s]` (length equals `db.MaxNotifyAttempts`).

`Notifier` holds server, DB, mutex and per-channel token buckets. `Run` ticks
until cancellation. `step` returns when disabled; otherwise fans out (200),
lists channels and the public base URL, and for each enabled channel takes
tokens before claiming: digest consumes 1 token and claims up to
`db.MaxDigestBatchSize` (`digestTickPlan`), realtime requests up to 5.

`takeTokens(channel,ratePerMin,want,now)` returns 0 for `want<=0`; for
`ratePerMin<=0` returns `min(want,notifyUnlimitedBurstPerTick)`; otherwise
refills at rate/60 per second capped at rate and takes `min(tokens+1e-9,want)`,
keeping the remainder. Buckets are per channel.

`stepRealtime` claims with the lease, fails all rows for an unregistered kind,
else renders and sends each row; a render error fails only that row.
`stepDigest` requires `DigestBatchDue(window)`, claims, fails an unregistered
kind, and `renderBatch` skips broken snapshots (failed explicitly by the
caller) and errors `errDeliveryBatchAllUnparseable` when none render.

`send` uses a 30 s timeout. Success with `delivered>0` clamps to the row count,
marks the prefix sent and defers the remainder with
`errDeliveryChannelLengthCapped` (attempts restored). Zero deliveries without
error becomes `errDeliveryNoDeliveredCount`. Failures classify per row:
permanent → fail; attempts at `db.MaxNotifyAttempts` →
`errDeliveryRetryExhausted`; else reschedule grouped by backoff tier.

`adapt` returns a registered channel and parsed config (`{}` on parse error);
`renderSingle`/`renderBatch` parse snapshots (batch carries window minutes);
`itemFor` resolves asset names (log-only on failure) and adds
`/function/findings/detail?id=<id>` when a base URL exists. `parseSnapshot`
errors `errDeliverySnapshotEmpty`/`errDeliverySnapshotParse`, defaulting a
missing kind from the delivery event. `digestInterval` falls back to 30 minutes
unless a positive integer is stored. `excludeDeliveries` compares pointers.

## MCP discovery (mcpdiscover.go)

`mcpClient` is `Tools(ctx) ([]actool.CoreTool,error)` plus `Close()`, satisfied
by the stdio and HTTP/SSE clients. `connectMCP` validates before dialling:
stdio without command → `errMCPStdioNoCommand`; http without URL →
`errMCPHTTPNoURL`; sse without URL → `errMCPSSENoURL`; else
`errMCPUnknownTransportFmt`. Env doubles as HTTP headers.

`discoverAndCacheMCP` dials, lists tools, records health (`false`+error, or
`true`+empty), saves `db.MCPTool{Name,Description}` and logs the count.
`discoverEmptyMCPsOnStartup` walks enabled servers without cached tools, each
under 90 s, best effort.

## Skill and tool ledgers

`GET /api/skill-gaps?limit=` rejects non-integers and values outside 1..500
(400), queries `SkillGaps` (500 "skill gap query failed") and returns
`{gaps,count}`.

`meteredSkill` records `db.SkillUsage` before delegating: trimmed name resolved
to the skill directory base when found, capped at 128 bytes, attribution
`agentKey` and `RunInfo`, `ArgsLen`, `Found`; parse/empty skips and insert
failure logs. `meterSkillTool` is a no-op for nil DB.

`meteredTool` records `db.ToolUsage{ToolKey,AgentKey,TaskID,ExplorationID,
IntentID,SessionID}` before delegating; insert failure logs. `meterTool` is a
no-op for a nil recorder.

## Skill zip intake (skill_zip.go)

Compression IDs: Store 0, Deflate 8, Deflate64 9, bzip2 12, LZMA 14, zstd 20/93,
XZ 95, JPEG 96, WavPack 97, PPMd 98, AES 99; `zipMethodName` maps them (else
`unknown`). `newSkillZipReader` wraps `zip.NewReader` with `errSkillZipParse`
and registers bzip2 plus one zstd decompressor for both zstd IDs.
`skillZipEntries` drops directories, `__MACOSX` and `.DS_Store`; `zipEntryName`
keeps valid UTF-8 and otherwise decodes GBK, falling back to raw.
`checkSkillZipMethods` rejects encryption (flag bit 0 or AES) with
`errSkillZipEncrypted` and unsupported methods with `errSkillZipUnsupported`;
only Store, Deflate, bzip2 and zstd are accepted.

## Self-update surface (update.go)

Messages: `updateMsgPreparing`, `updateMsgFailed`, `updateMsgStaged`,
`updateErrNotReleaseFmt`, `updateErrAlreadyLatestFmt`, `updateErrInProgress`,
`updateErrRollbackInProgress`. `restartCh` closes once via `requestRestart`;
`RestartRequested` exposes it; boot state has getter/setter under a mutex.

`releaseCache` holds rel/err/at and an injectable fetch (default
`selfupdate.FetchLatest`). `get` serves success for `releaseTTL=30m` and errors
for `releaseErrTTL=2m`, bypasses on force, fetches under a 20 s timeout and
does not cache caller cancellation. The mutex spans the fetch.

`updateProgress{Phase,Percent,Message,Version,Error}`. `updateHub` serializes
one upgrade: `begin` publishes preparing, `finish(nil)` publishes staged,
`finish(err)` failed, `publish` keeps the version; `snapshot`, and `subscribe`
returns a 64-buffer channel plus idempotent unsubscribe. Fan-out is
non-blocking.

`GET /api/update/check` returns current, mode (`docker` under
`selfupdate.InDocker`, else `binary`), os, arch, backup, repo, boot notice and
rollback flag; a fetch error adds `error` in the same 200 body. Success adds
latest, notes, html_url, published_at, asset name/availability/size, comparable
and has_update; a non-comparable current adds `updateErrNotReleaseFmt`.

`POST /api/update/apply` refreshes the cache, requires a comparable older
version, claims the hub (409 `updateErrInProgress`), returns 202 and runs
`selfupdate.Stage` on `s.ctx` in a goroutine; success sleeps 1.5 s then
requests restart. `POST /api/update/rollback` is 409 while running, calls
`selfupdate.Rollback`, returns 202 and restarts after 500 ms.
`GET /api/update/stream` is SSE (no-cache, keep-alive, `X-Accel-Buffering: no`)
sending the current snapshot, then progress and a `: ping` every 20 s.

## Workspace (workspace.go)

Read cap 2 MiB, upload cap 512 MiB. `wsResolve` trims spaces and a leading
slash, cleans a `/`-rooted path, joins it under `s.m.dir` and rejects escapes.
`wsRel` returns a forward-slash path (empty for root).

`wsList`: 400 `errWsIllegalPath`, 404 `errWsPathNotFound`, 400 `errWsNotDir`,
500 read error. Entries `{name,path,dir,size,mtime}`; stat failures skip;
directories first, then case-insensitive name; body `{path,entries}`.

`wsRead`: 400 invalid, 404 `errWsFileNotFound`, 400 `errWsIsDir`; over-cap and
binary (NUL or invalid UTF-8) return `{path,size,too_large:true|binary:true}`;
text returns `{path,size,binary:false,content}`.

`wsWrite` (`{path,content}`): 400 invalid/root, 400 `errWsTargetIsDir` for a
directory, creates parents, writes 0644. `wsMkdir` uses `MkdirAll(0755)` and
the same path rules.

`wsDelete`: 400 invalid, 400 `errWsCannotDeleteRoot`, 404 missing, else
`RemoveAll` + `{ok:true}`.

`wsDownload`: 400 invalid, 404 missing/directory; sets an attachment
`Content-Disposition` with a sanitized token plus RFC 5987 `filename*` and
serves the file.

`wsUpload` (query `path`, field `file`, repeated): 400 invalid, 400
`errWsUploadDirMissing`, body cap `MaxBytesReader` plus
`ParseMultipartForm(32 MiB)` with `errWsUploadParse`, empty list 400
`errWsNoUploadFile`. Each part saves under its base name; failure 500; response
`{uploaded:n}`. `sanitizeFilename` removes quote, backslash, CR and LF.

## Broadcast (broadcast.go)

`Broadcaster` maps task id → subscriber set under a mutex. `Subscribe` returns a
256-buffer channel and an idempotent unsubscribe that drops the task entry when
empty and closes the channel. `Publish` fans out non-blocking per task.

## Log sink (logsink.go)

`LogLine{Seq,DBID omitempty,TS,Level,Tag,Text}`. The global sink keeps a 3000
line ring, monotonic sequence, subscribers and stderr passthrough.
`StartLogCapture` points the standard logger at it. `Write` writes stderr,
trims newlines, skips blanks, appends `parseLog`.

`SetDB` is nil-safe and once-only: installs a 2000-buffer writer channel,
restores the newest 100 DB rows into the ring, and starts an insert goroutine;
insert errors go to stderr and the returned DB id is stamped onto the ring
entry. A cancelled context ends it.

`add` assigns the sequence, trims the ring, then offers the line to the DB
channel and subscribers non-blocking. `recent` returns `Seq>since` lines, at
most `limit` (default/ceiling `cap`), newest kept, plus the cursor.
`subscribe` uses a 256-buffer channel and idempotent removal.

`parseLog` strips a leading `yyyy/mm/dd hh:mm:ss ` prefix, records the first
`[tag]`, stamps RFC 3339 now and classifies. `levelOf` checks case-insensitively:
error keywords first (`fatal`,`panic`,`error`,`err:`,`failed`,`dropped`,
`refused`,`✕`,`unreachable`), then warn (`warn`,`disabled`,`disable`,`skip`,
`stopped`,`⚠`,`retry`), else `info`.

## Invariants

* Secrets never leave the API unmasked; mask echo preserves, empty clears.
* Notifier failures never break the loop; deferred rows keep attempts.
* Tokens are taken before claims.
* Zip paths stay under the skill directory; GBK names normalize.
* Workspace paths never escape `s.m.dir`.
* Staging stays inside `selfupdate`; the handler only authorizes and streams.
