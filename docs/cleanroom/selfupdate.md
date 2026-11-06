# selfupdate — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`server/update.go`. The implementation is authored against this document; every
exported identifier and signature below is fixed.

## Upgrade protocol

A release upgrade spans three process starts:

1. the running server downloads a release zip, verifies it, smoke-runs it and
   stages it as `<exe>.new` plus `<exe>.new.sha256`, then exits with
   `ExitRestart`;
2. the supervisor restarts the **old** binary; bootstrap finds the staged file,
   re-verifies and smoke-runs it, swaps it in, and exits with `ExitRestart`;
3. the supervisor starts the **new** binary; bootstrap counts the attempt and
   startup later calls `Settle`, which clears the marker after the delay.

Every failure keeps the old binary running. Artifacts live beside the executable,
never in the working directory (services may run from `/`).

## Paths

```go
const ExitRestart = 75
const maxAttempts = 3

type Paths struct {
    Dir     string
    Current string
    New     string
    Sum     string
    Old     string
    Marker  string
}
func ResolvePaths() (Paths, error)
```

With executable `<dir>/<stem><ext>` (symlinks resolved when possible):

* `Current` is the resolved executable path;
* `New` is `<dir>/<stem>.new<ext>`;
* `Sum` is `New + ".sha256"`;
* `Old` is `<dir>/<stem>.old<ext>`;
* `Marker` is `<dir>/<stem>.upgrade.json`.

`ext` is preserved so Windows keeps `.exe` on every artifact. An executable
lookup failure is a Korean error.

```go
type marker struct {
    From     string `json:"from"`
    To       string `json:"to"`
    Attempts int    `json:"attempts"`
    StagedAt int64  `json:"staged_at"`
}
func readMarker(path string) (marker, bool)
func writeMarker(path string, m marker) error
func cleanStaged(p Paths)
```

The marker is JSON with two-space indentation, mode `0644`. A missing or
malformed marker reads as `ok=false`. `cleanStaged` removes `New` and `Sum`,
ignoring errors.

## Versions

```go
func CompareVersions(a, b string) (int, bool)
func parseVersion(s string) ([3]int, bool)
```

Both sides are trimmed, an optional leading `v` is removed, and the rest must be
exactly three dot-separated non-negative integers. A `dev` build or a
`git describe` suffix such as `0.3.7-2-gabc1234-dirty` is *not* comparable and
returns `(0, false)`. Comparable versions compare numerically, most significant
segment first, returning `-1`, `0` or `1`.

## Release metadata

```go
const Repo = "itskaism/KUDETA"

type Release struct {
    TagName     string    `json:"tag_name"`
    Name        string    `json:"name"`
    Body        string    `json:"body"`
    Draft       bool      `json:"draft"`
    Prerelease  bool      `json:"prerelease"`
    PublishedAt time.Time `json:"published_at"`
    HTMLURL     string    `json:"html_url"`
    Assets      []Asset   `json:"assets"`
}
type Asset struct {
    Name string `json:"name"`
    URL  string `json:"browser_download_url"`
    Size int64  `json:"size"`
}
func (r *Release) FindAsset(name string) (Asset, bool)
func AssetName(tag, goos, goarch string) string
```

`AssetName` is `kudeta-<tag without v>-<goos>-<goarch>.zip`. `FindAsset` matches
asset names case-insensitively and returns the first hit.

## HTTP client and URL gate

```go
func NewClient(proxy string) *http.Client
func checkURL(u *url.URL) error
func FetchLatest(ctx context.Context, c *http.Client) (*Release, error)
```

`NewClient` builds a fresh transport (HTTP/2 attempted, 15 s TLS handshake
timeout), applies `proxy` as a proxy URL when it parses, and uses a 30-minute
client timeout because whole archives are downloaded. Redirects are capped at
10 hops and every hop goes through `checkURL`.

`checkURL` requires scheme `https` and a hostname, lower-cased, present in:

```
api.github.com
github.com
objects.githubusercontent.com
release-assets.githubusercontent.com
raw.githubusercontent.com
```

Non-HTTPS and foreign-host errors are Korean and keep `HTTPS` / `GitHub`
verbatim.

`FetchLatest` GETs `https://api.github.com/repos/itskaism/KUDETA/releases/latest`
with headers `Accept: application/vnd.github+json` and
`User-Agent: kudeta-selfupdate`, and maps responses:

| status | result |
|---|---|
| 403, 429 | rate-limit error mentioning `60` |
| 404 | "repository has no official release" error |
| other non-200 | error carrying the numeric status and `GitHub` |
| 200 | JSON decode into `Release` |
| empty/whitespace `tag_name` | error mentioning `tag` |

Transport failures are Korean and mention that a global proxy can be configured.

## Staging (`Stage`)

```go
const sumsAsset = "SHA256SUMS"
const maxBinarySize = 512 << 20

type Phase string
const (
    PhaseIdle     Phase = "idle"
    PhaseDownload Phase = "downloading"
    PhaseVerify   Phase = "verifying"
    PhaseExtract  Phase = "extracting"
    PhaseStaged   Phase = "staged"
    PhaseFailed   Phase = "failed"
)
type Progress func(ph Phase, pct int, msg string)

func Stage(ctx context.Context, c *http.Client, rel *Release, currentVersion string, prog Progress) error
```

A nil `prog` is replaced by a no-op. `Stage`:

1. resolves paths and probes `p.Dir` with `checkWritable` (creates and removes a
   temp probe; failure is a Korean error naming the directory);
2. requires an asset named `AssetName(rel.TagName, runtime.GOOS, runtime.GOARCH)`;
3. downloads `SHA256SUMS`, requires an entry for the asset;
4. downloads the asset to `p.New + ".zip.part"` (progress phase downloading),
   hashing as it copies and rejecting a short body when `Asset.Size > 0`;
5. compares the digest case-insensitively with the listed value (verifying);
6. extracts the binary to `p.New + ".part"` (extracting), rejecting a missing or
   empty entry and enforcing `maxBinarySize`;
7. smoke-runs the extracted binary;
8. hashes it, writes the digest to `p.Sum`, renames the part file onto `p.New`;
9. writes the marker with `From: currentVersion`, `To: tag without v`,
   `StagedAt: now`; a marker write failure only emits a warning progress line;
10. emits the staged progress line.

All temporary files are removed on return by defers. Errors are Korean and the
short digest is elided. Progress percentages are `0..100` only while
downloading and `-1` otherwise.

`download` writes through a SHA-256 hasher and a throttled progress writer,
`Sync`s the file, and checks the byte count. `get` performs a gated GET with the
same user agent and rejects non-200 statuses. `checkWritable` must fail early
rather than after a multi-megabyte download.

`parseSums` accepts lines of exactly two whitespace-separated fields whose first
field is 64 hex characters, strips one leading `*` from the filename, stores the
digest lower-cased, and ignores everything else. `isHexSHA256` accepts only
`[0-9a-fA-F]` at length 64.

`extractBinary` scans zip entries for a non-directory whose base name equals
`kudeta`, or `kudeta.exe` on Windows, and writes it mode `0755` within the size
cap. `progressWriter` reports at most once per 300 ms.

`humanSize` renders `B`, `KB`, `MB`, `GB`, `TB` with one decimal above bytes.
`short` truncates a digest to 12 characters plus `…`.

## Bootstrap state machine

```go
const smokeEnv = "KUDETA_SELFUPDATE_SMOKE"

type Action int
const (
    Continue Action = iota
    Restart
)
type State struct {
    Pending     bool
    RolledBack  bool
    FailedStage bool
    Detail      string
}
func Bootstrap() (Action, State)
```

`Bootstrap` returns `(Continue, State{})` immediately when `smokeEnv` is set.
Otherwise it resolves paths (failure logs and continues) and then:

* `p.New` exists → `applyStaged`;
* marker exists → `confirmOrRollback`;
* neither → `(Continue, State{})`.

`applyStaged` verifies the staged file. On failure it logs, removes the staged
files and the marker, and returns `Continue, State{FailedStage: true, Detail:
Korean prefix + error}`. On success it swaps, sets `Attempts = 0`, fills
`StagedAt` when zero, writes the marker, logs, and returns `Restart,
State{Pending: true}`.

`confirmOrRollback` increments `Attempts` and writes the marker back. Above
`maxAttempts` it rolls back: success removes the marker, logs, and returns
`Restart, State{RolledBack: true, Detail: Korean prefix + From version}`; a
rollback failure removes the marker, logs, and returns `Continue,
State{Detail: Korean failure text}`. At or below the limit it logs and returns
`Continue, State{Pending: true}`.

`verifyStaged` reads `p.Sum`, hashes `p.New`, compares trimmed values
case-insensitively, then smoke-runs it.

`smokeTest` chmods `0755`, runs the binary with `-h` under a 30 s context and
with `smokeEnv=1` appended to the environment, and fails on timeout or non-zero
exit (including up to 300 bytes of trimmed output). `fileSHA256` returns the
lower-case hex digest.

`swap` removes any existing `Old`, renames `Current` to `Old`, renames `New` to
`Current`, and restores `Old` onto `Current` if the second rename fails; on
success it removes `Sum`.

`rollback` requires `Old`; it moves `Current` aside to `Current + ".failed"`
(removing any previous one) and renames `Old` onto `Current`. The failed binary
is kept for diagnosis.

## Manual rollback, settle, backup

```go
const SettleDelay = 30 * time.Second
func Settle()
func Rollback() error
func HasBackup() bool
```

`Settle` resolves paths and does nothing without a marker; otherwise it removes
the marker (absent is fine) and logs. Startup calls it after `SettleDelay`.

`Rollback` requires `Old`, cleans staged files, smoke-runs `Old`, then swaps
current and old through a `.swap` temporary so the operation stays reversible;
a failed install restores the current binary. It removes the marker and ignores
a failure to tidy the backup afterwards.

`HasBackup` reports whether `Old` exists.

## Docker detection

```go
func InDocker() bool
```

True when `/.dockerenv` exists, or `/proc/1/cgroup` contains `docker` or
`containerd`.

## Errors and state text

Every user-facing error is Korean, with command/flag/host/asset identifiers kept
verbatim. `orUnknown` turns an empty version into the Korean "unknown version"
text. `State.Detail` is a user-facing Korean sentence and may append the wrapped
error.

## Invariants

* The current binary is never deleted; a failed install restores it.
* Windows keeps the `.exe` extension on every artifact.
* Nothing trusts the release body: size, digest and execution are all checked.
* All network hops are HTTPS to a whitelisted GitHub host.
* A succeeded upgrade remains undoable until the next upgrade removes the old
  backup.
