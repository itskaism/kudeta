# Package `notify`: behavior spec

Independent reimplementation target. Derived from observed behavior (the package's
tests plus the call sites in `db/notification.go`, `db/finding_traffic.go`,
`server/notifier.go`, `server/notify_api.go`), not from the inherited comments.
English literals, emoji labels and the ` · ` separator are wire format and must
be preserved byte-for-byte.

Purpose: an IM/email delivery adapter layer for findings notifications. It is a
leaf package that imports the standard library only. The delivery engine, rate
limiting, persistence and retry policy live in `server` / `db`; this package
renders messages, validates channel configuration and performs one send.

## Callers (must not change)

- `db` builds `notify.Snapshot` values, records them with the event constants and
  filters fan-out with `notify.Match(notify.ParseFilter(raw), snap)`.
- `server/notifier.go` resolves channels with `notify.Get`, classifies failures
  with `notify.IsPermanent`, and drives `Channel.Send`. The returned delivered
  count splits a digest batch: the first `kept` deliveries are marked sent, the
  rest are deferred without consuming retry budget.
- `server/notify_api.go` uses `notify.Kinds`, `notify.ValidKind`,
  `Channel.Validate`, `Channel.DefaultRatePerMin`, `Channel.SecretKeys`,
  `notify.MaskConfig`, `notify.ParseFilter`, `Filter.Validate`,
  `notify.PrepareConfigUpdate`, `notify.MergeConfig`, `notify.MaskedPrefix`,
  `notify.IsMasked`, `notify.AllowLocalTargetsEnv` (in tests) and the `Kind*`
  / `Event*` constants.

## Channel kinds and events

```go
const (
    KindDingTalk = "dingtalk"
    KindFeishu   = "feishu"
    KindWeCom    = "wecom"
    KindWebhook  = "webhook"
    KindTelegram = "telegram"
    KindEmail    = "email"
)
const (
    EventFindingCreated       = "finding_created"
    EventFindingStatusChanged = "finding_status_changed"
)
const InitKind = KindDingTalk // fallback when config kind is empty
```

The registry is an explicit literal map, no `init()` self-registration:

```go
var registry = map[string]Channel{
    KindDingTalk: dingTalkChannel{},
    KindFeishu:   feishuChannel{},
    KindWeCom:    weComChannel{},
    KindWebhook:  webhookChannel{},
    KindTelegram: telegramChannel{},
    KindEmail:    emailChannel{},
}
```

`Get(kind) (Channel, bool)`, `ValidKind(kind) bool` read the registry;
`Kinds() []string` returns all keys sorted ascending (stable UI dropdown).

## Severity and status labels

```go
var severityRank = map[string]int{"low": 1, "medium": 2, "high": 3, "critical": 4}
func SeverityRank(severity string) int // unknown -> 0
func AtLeast(severity, min string) bool // min=="" -> true; else rank(severity) >= rank(min)
```

Unknown severities rank 0, so any non-empty `min` blocks them (skip rather than
misroute when in doubt). `AtLeast("", "low")` is false; `AtLeast("critical", "")`
is true.

Severity labels (emoji + space + word):

| key | label |
|---|---|
| critical | 🔴 Critical |
| high | 🟠 High |
| medium | 🟡 Medium |
| low | 🔵 Low |

Status labels for the nine keys `pending`, `in_progress`, `confirmed`,
`resolved`, `fixed`, `false_positive`, `ignored`, `duplicate`, `risk_accepted`:

| key | label |
|---|---|
| pending | Pending |
| in_progress | In progress |
| confirmed | Confirmed |
| resolved | Resolved |
| fixed | Fixed |
| false_positive | False positive |
| ignored | Ignored |
| duplicate | Duplicate |
| risk_accepted | Risk accepted |

`SeverityLabel(severity)` and `StatusLabel(status)` return the label; unknown
inputs are echoed unchanged (never invented).

## Event payload and message types

`Snapshot` is the JSON contract of `notification_events.snapshot`:

```go
type Snapshot struct {
    Kind      string  `json:"kind"`
    FindingID int64   `json:"finding_id"`
    TaskID    int64   `json:"task_id"`
    VulnClass string  `json:"vulnclass"`
    Name      string  `json:"name"`
    Severity  string  `json:"severity"`
    Summary   string  `json:"summary"`
    AssetIDs  []int64 `json:"asset_ids"`
    FromStatus string `json:"from_status,omitempty"`
    ToStatus   string `json:"to_status,omitempty"`
}
```

Fields are snapshotted at event time (a later rename/retriage must not rewrite
delivered text). `FromStatus`/`ToStatus` are only set for
`finding_status_changed`.

```go
type Item struct {
    FindingID int64
    Name, VulnClass, Severity, Summary string
    Assets    []string // resolved display names, filled by the server
    DetailURL string   // empty means no back-link
    FromStatus, ToStatus string
}
func (i Item) IsStatusChange() bool // FromStatus != "" || ToStatus != ""
func (i Item) Title() string        // Name, else VulnClass, else "(untitled finding)"
```

`Title` never returns an empty string.

```go
type Message struct {
    Items []Item // exactly one for single sends; a whole batch for digests
    Batch bool
    WindowMinutes int // digest window, used only in copy when Batch
    HomeURL string    // platform entry link, omitted when empty
}
```

Empty `Items` is illegal for sends but every renderer must tolerate it without
panicking.

## Channel interface

```go
type Channel interface {
    Kind() string
    Validate(cfg map[string]any) error
    Send(ctx context.Context, cfg map[string]any, m Message) (int, error)
    DefaultRatePerMin() int
    SecretKeys() []string
    DestinationKeys() []string
}
```

Implementations are stateless: one instance serves many channel configs
concurrently, all credentials come from `cfg`. `Send` returns the number of items
actually delivered (`kept`); when a length limit truncated the batch, the caller
marks only the first `kept` deliveries sent. On error `kept` is meaningless.
`DefaultRatePerMin` is the suggested per-minute send cap for new channels (0 =
unknown/no limit). `SecretKeys` names credential fields (masked in API
responses); `DestinationKeys` names the fields that decide where messages go
(changing one requires re-affirming every credential field, see config merge).

Permanent errors:

```go
type PermanentError struct{ Err error }
func (e *PermanentError) Error() string
func (e *PermanentError) Unwrap() error
func Permanent(err error) error  // nil-safe: Permanent(nil) == nil
func IsPermanent(err error) bool // errors.As over the chain
```

Permanent means "do not retry": bad credentials, rejected targets, malformed
requests. Retryable means transient: network failures, 5xx, 408/429, SMTP 4xx.

## Config readers

Config arrives as `map[string]any` decoded from JSONB (numbers are `float64`,
arrays `[]any`). Helpers tolerate form sloppiness:

- `cfgString(cfg, key) string`: string values only, `strings.TrimSpace` applied;
  missing or non-string is `""`.
- `cfgInt(cfg, key) int`: accepts `float64`, `int`, and numeric strings
  (trimmed); anything else is 0.
- `cfgBool(cfg, key) bool`: accepts `bool` and strings `true`/`1`/`yes`
  case-insensitive after trimming; else false.
- `cfgStrings(cfg, key) []string`: `[]any` of strings, trimmed, empties dropped;
  a single string value is accepted as a one-element slice; else nil.
- `cfgMap(cfg, key) map[string]string`: `map[string]any` with string values,
  keys and values trimmed, empty keys dropped; else nil.

## Filter

```go
type Filter struct {
    MinSeverity      string  `json:"min_severity"`
    TaskIDs          []int64 `json:"task_ids"`
    AssetIDs         []int64 `json:"asset_ids"`
    VulnClassInclude []string `json:"vulnclass_include"`
    VulnClassExclude []string `json:"vulnclass_exclude"`
    OnStatusChange   bool    `json:"on_status_change"`
}
func ParseFilter(raw []byte) Filter
func ValidMinSeverity(s string) bool
func (f Filter) Validate() error
func Match(f Filter, s Snapshot) bool
```

`ParseFilter` never errors: empty input, malformed JSON, type mismatches and
non-object top levels all yield the zero `Filter` (match everything). Over-
delivering beats silently dropping a critical finding.

`ValidMinSeverity` accepts `""` and the four rank keys only. `Validate` is the
write-time gate; it rejects anything else with
`"invalid minimum severity: %q. Choose low / medium / high / critical, or leave it empty for no limit"`.
The read path stays lenient so historical bad values never break a channel.

`Match` never errors and evaluates in order:

1. `s.Kind == EventFindingStatusChanged` requires `f.OnStatusChange` (opt-in;
   creation events are unaffected).
2. `AtLeast(s.Severity, f.MinSeverity)`.
3. `len(f.TaskIDs) > 0` requires `slices.Contains(f.TaskIDs, s.TaskID)`.
4. `len(f.AssetIDs) > 0` requires a non-empty intersection with `s.AssetIDs`
   (linear scan; the sets are small).
5. Any `VulnClassExclude` keyword hit excludes, even when an include keyword also
   hits (exclude wins).
6. Non-empty `VulnClassInclude` requires a hit.

Keyword matching is case-insensitive substring on the lowercased vulnclass;
keywords are trimmed and blank keywords never match.

## Text helpers (render.go)

`ellipsis = "…"`.

- `TruncateBytes(s string, max int) string`: byte budget, never splits a rune
  (walks back from the cut to a `utf8.RuneStart` byte). `max <= 0` or short
  input returns `s` unchanged. When truncating, the result is at most `max`
  bytes and ends with `…`; if `max` is smaller than the ellipsis itself the
  suffix is dropped rather than overflowing.
- `TruncateRunes(s string, max int) string`: rune budget; over-long input is cut
  to `max-1` runes plus `…` (for `max > 1`; `max == 1` yields one rune).
  `max <= 0` returns `s`. Telegram counts characters, WeCom counts bytes; both
  helpers exist because mixing them silently shortens CJK text to a third.
- `OneLine(s string, max int) string`: `strings.Fields` joined with single
  spaces, then `TruncateRunes`. Used for every line embedded in message bodies.
- `TruncateHTML(s string, max int) string`: rune truncation that never leaves a
  dangling `<` without a later `>` (cut backs up before it) and never leaves a
  dangling `&` without a later `;` (a torn entity can get a whole message
  rejected). It does not balance tags; the receiving parsers auto-close.
- `packItemCount(items []Item, maxSize, reserve int, footer string, size func(string) int, render func(Item, int) string) int`:
  counts how many whole items fit in `maxSize` minus `reserve` minus
  `size(footer)`, summing `size(render(it, i))`. `maxSize <= 0` means unlimited
  (return `len(items)`). Always at least 1 while items exist: one oversized item
  must not wedge a batch forever; the caller's final truncation covers it.
- `byteSize(s) = len(s)`, `runeSize(s) = utf8.RuneCountInString(s)`.
- `assetLine(assets []string, limit int) string`: empty when no assets; all
  assets joined with `", "` when within `limit` (`limit <= 0` = no limit);
  otherwise the first `limit` joined with `", "` plus `", and " + count + " more"`.
- `itoa(n int) string`: minimal integer formatting without importing strconv in
  render paths.

## Markdown rendering (DingTalk, WeCom, shared)

Constants: `maxAssetsShown = 3`, `maxSummaryRunes = 120`,
`markdownReservedBytes = 320` (head/foot allowance when packing).

`markdownEscape` escapes, in one `strings.NewReplacer`, backslash first (so the
inserted backslashes are not re-escaped), then `` ` `` `*` `_` `[` `]` `(` `)`
`!` `#` `>` `|` `~` each with a leading backslash. Rationale: titles, summaries,
vulnclasses and asset names come from model output and scanned URLs; unescaped
they can forge links, image beacons, list items or quotes.

`markdownText(s, maxRunes) = markdownEscape(OneLine(s, maxRunes))`.

`markdownTitle(m)` is unescaped raw text shared by four renderers (each output
format applies its own escaping):

- `m.Batch`: `"Vulnerability digest · %d total"` with `len(m.Items)`.
- No items: `"Vulnerability alert"`.
- Otherwise: `"[%s] %s"` with `SeverityLabel(severity)` and `OneLine(title, 0)`.

`markdownBody(m, maxBytes) (string, int)`:

- Single: `writeItem(items[0], "", true)`, then `TruncateBytes(body, maxBytes)`,
  kept = 1. An oversized single item still ships (truncation covers it).
  Empty items: `("", 0)`.
- Batch: footer is a newline, the link `[View all on the platform]` with the
  `HomeURL` target, and a newline when `HomeURL != ""`; otherwise empty. `kept = packItemCount(items, maxBytes, markdownReservedBytes, footer,
  byteSize, batchLineRenderer)` where the renderer numbers lines `"%d. "` and
  calls `writeItem(it, prefix, false)`. Body = `markdownBatchIntro(m, items,
  len(m.Items))` + the kept lines + footer, then `TruncateBytes(body, maxBytes)`.

`markdownBatchIntro(m, items, total)`:

1. `"**Last %d minutes: %d new findings**"` when `WindowMinutes > 0`, else
   `"**%d new findings**"`; `total` is the whole batch size.
2. When `total > len(items)`: `"(this message shows only the first %d; the remaining %d follow in the next message)"`.
3. Severity counts of the **included** items only, in fixed order
   critical/high/medium/low, each `"%s %d"` with the severity label, joined
   with `" · "`, on its own line (omitted when all zero).
4. Terminated with `"\n\n"`.

`writeItem(b *strings.Builder, it Item, prefix string, single bool)`:

- Line 1 both modes: `prefix + "**" + SeverityLabel + " · " + markdownText(Title, 0) + "**"`.
- Batch (`single == false`): one line; extras joined with `" · "` (asset line,
  then `markdownText(Summary, 60)` when non-empty), appended after `" · "`
  when any exist; line ends `"\n"`.
- Single: the title line, then optional lines:
  - `"**Status change**: %s → %s"` with status labels (status change only);
  - `"**Type**: %s"` when `VulnClass != "" && VulnClass != it.Title()`;
  - `"**Assets**: %s"` with the asset line;
  - `"**Summary**: %s"` with `markdownText(Summary, maxSummaryRunes)` when non-empty;
  - a `[View details]` link to `DetailURL` when non-empty (the URL is
    admin-configured and unescaped).

## Feishu rendering

`feishuSeverityTemplate`: critical→`"red"`, high→`"orange"`, medium→`"yellow"`,
low→`"blue"`, anything else→`"grey"` (never blue, so unknown does not collide
with low). `feishuMaxCardBytes = 24000` (conservative card budget).

`feishuCard(m) (map[string]any, int)`:

- Batch: `packItemCount` with `feishuMaxCardBytes`, `markdownReservedBytes`,
  `""` footer, `byteSize`, `feishuBatchLine(it, idx+1)`; then elements: intro
  div (`markdownBatchIntro`), one div per kept batch line, and a
  `"View all on the platform"` button when `HomeURL != ""`.
- Single (items present): one `feishuItemLines(it)` div, plus a `"View details"`
  button when `DetailURL != ""`; kept = 1.
- Card skeleton: `{"config":{"wide_screen_mode":true},
  "header":{"title":{"tag":"plain_text","content":markdownTitle(m)},
  "template":feishuSeverityTemplate(items[0].Severity)}, "elements":[...]}`;
  the template key exists only when there is at least one item.
- `feishuMarkdownDiv(content)` = `{"tag":"div","text":{"tag":"lark_md","content":content}}`.
- `feishuButton(label, url)` = `{"tag":"action","actions":[{"tag":"button",
  "text":{"tag":"lark_md","content":label},"url":url,"type":"primary"}]}`.

`feishuItemLines(it)` mirrors the single-item markdown block exactly (same
labels, same conditions, same `markdownText` treatment), without the detail
link (the button carries it). `feishuBatchLine(it, index)` is
`"**%d. %s · %s**"` (index, label, escaped title) plus `" · " + asset line`
when assets exist. All external text goes through `markdownText` because lark_md
parses links and emphasis.

## Telegram rendering

`telegramTextLimit = 4096` (characters), `telegramReservedRunes = 160`.

`telegramHTML(m) (string, int)`:

- Always starts with `"<b>" + telegramEscape(markdownTitle(m)) + "</b>\n"`.
- Batch: footer `"\n\n<a href=\"%s\">View all on the platform</a>"` (escaped attr) when
  `HomeURL != ""`; `kept = packItemCount(..., telegramTextLimit,
  telegramReservedRunes, footer, runeSize, lineRenderer)` with
  `telegramBatchLine(it, idx+1)`; then rebuild: `<b>` +
  `telegramEscape(telegramBatchTitle(m, items, len(m.Items)))` + `</b>`, one
  `"\n" + escape(line)` per kept item, the footer; final `TruncateHTML` against
  the limit.
- Single: optional `"\n<b>Status change</b>: %s → %s"`, `"\n<b>Type</b>: "`,
  `"\n<b>Assets</b>: "`, `"\n<b>Summary</b>: "` (summary via `OneLine(., maxSummaryRunes)`),
  and `"\n\n<a href=\"%s\">View details</a>"` when `DetailURL != ""`; kept = 1;
  final `TruncateHTML`. Empty items: title only, kept = 0.

`telegramBatchTitle(m, items, total)`: `"Vulnerability digest · %d total"` with `total`;
when `total > len(items)` append `" (showing the first %d, the remaining %d follow in the next message)"`;
when `WindowMinutes > 0` prefix `"Last %d minutes · "`. The visible count is the
**included** count so the header cannot claim more than the message holds.

`telegramBatchLine(it, idx)` (unescaped; caller escapes):
`"%d. %s · %s · %s"` with the asset line, or `"%d. %s · %s"` without.

`telegramEscape` replaces `&`, `<`, `>` with entities in that order.
`telegramEscapeAttr` additionally escapes `"` as `&quot;` (an unescaped quote
closes `href` and becomes an injection point). HTML parse mode was chosen over
MarkdownV2 because it needs three escapes instead of eighteen.

## HTML email rendering

`htmlSeverityColor`: critical `#d32029`, high `#e8830c`, medium `#d4b106`,
low `#1677ff`, unknown `#8c8c8c`. Inline styles only; mail clients disagree
about `<style>` blocks.

`htmlTitle(m) = markdownTitle(m)` (unescaped; subject goes through RFC 2047
encoding at assembly).

`htmlBody(m, maxRunes)`: wrapper
`<div style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Microsoft YaHei',sans-serif;font-size:14px;color:#262626;line-height:1.6;">`;
batch renders `htmlBatchIntro` then `htmlItem(it, false)` for every item, single
renders `htmlItem(items[0], true)`; when `HomeURL != ""` appends
`<p style="margin:16px 0 0;"><a href="%s" style="color:#1677ff;">View all on the platform</a></p>`
(escaped attr); closes the div; `TruncateHTML(b.String(), maxRunes)`
(`maxRunes <= 0` = unlimited).

`htmlBatchIntro(m)`: `<h2 style="font-size:16px;margin:0 0 4px;">Last %d minutes: %d new findings</h2>`
or `<h2 style="font-size:16px;margin:0 0 4px;">%d new findings</h2>`; then
severity counts as `<span style="color:%s;font-weight:600;">%s %d</span>`
(escaped label, severity color) in critical/high/medium/low order joined with
`" &middot; "`, wrapped in `<p style="margin:0 0 12px;">…</p>` when any.

`htmlItem(it, full)`: colored left border block
(`<div style="border-left:4px solid %s;padding:8px 0 8px 12px;margin-bottom:12px;">`
full / 3px + 4px/10px/8px compact); title row
`<div style="font-weight:600;">%s &middot; %s</div>` (escaped label and title).
Compact: extras row `<div style="color:#595959;font-size:13px;">%s</div>` with
asset line and `OneLine(Summary, 60)` joined by `" &middot; "` when present.
Full adds: `<div><b>Status change</b>: %s → %s</div>`, `<div><b>Type</b>: %s</div>`,
`<div><b>Assets</b>: %s</div>`, `<div><b>Summary</b>: %s</div>` (OneLine 120), and
`<div style="margin-top:6px;"><a href="%s" style="color:#1677ff;">View details</a></div>`
(escaped attr). `htmlEscape` handles `&`, `<`, `>`; `htmlEscapeAttr` adds `"`.

## HTTP transport (http.go)

`AllowLocalTargetsEnv = "KUDETA_NOTIFY_ALLOW_LOCAL"`; `allowLocalTargets()` is
true when the env value is `1` or `true` (case-insensitive, trimmed).

`isBlockedDialIP(ip)`: nil → blocked; IPv4-mapped IPv6 is normalized via
`To4` first; blocked families are loopback, link-local unicast, link-local
multicast, interface-local multicast, unspecified, multicast. RFC1918 private
ranges are deliberately allowed (self-hosted relays are normal deployments).

`blockInternalDial(_, address, _)`: passes when the opt-in is set; otherwise
splits host:port, rejects unparseable hosts with
`"could not parse the target address: %q"`, and rejects blocked IPs with
`"not sending to the local or link-local address %s (set %s=1 to reach a local service)"`.

Transport: a clone of `http.DefaultTransport` (preserving all tuning) with
`DialContext` = dialer `Timeout: 10s`, `Control: blockInternalDial`. Client:
`Timeout: 15s`, that transport, and `CheckRedirect` refusing after 5 hops
(`"too many redirects"`) and any cross-host hop
(`"redirects to another host are not allowed (%s → %s)"`). Credentials live in
the URL for most channels, so following a redirect to another host hands them
over. It deliberately does not use the global outbound proxy.

`respBodyLimit = 8 << 10`.

`doJSON(ctx, method, url, headers, payload) ([]byte, error)`:

- `payload == nil` sends no body (GET / bodyless endpoints). Marshal failure →
  `Permanent("could not build the request body: %w")` (a local bug will not heal).
- Request build failure → `Permanent("request address is invalid: %s")` with
  `redactRequestTarget` (never the raw URL).
- `Content-Type: application/json; charset=utf-8` set only when a payload
  exists; custom headers set afterwards, last write wins.
- Transport error → `"request failed: %s"` with `redactTransportError`
  (retryable).
- Body read is limited to `respBodyLimit`; read error → `"could not read the response: %w"`.
- 2xx returns the body. 429 and 408 → retryable
  `"the remote server rate-limited the request or responded slowly (HTTP %d): %s"`.
  5xx → retryable `"the remote server returned an error (HTTP %d): %s"`.
  Other 4xx → `Permanent("the remote server rejected the request (HTTP %d): %s")`.

`snippet(raw) = OneLine(string(raw), 200)`: single-line bounded context for
`last_error` columns and tables.

`redactRequestTarget(raw)`: the single URL-redaction shape, deliberately coarse
because credentials sit in the query (DingTalk, WeCom), at the path tail
(Feishu) or mid-path (Telegram); result is `scheme + "://" + host + "/…"`, or
`"(address cannot be parsed)"` when parsing fails or host is empty (the raw string is
never echoed).

`redactTransportError(err)`: for `*url.Error` returns `"%s %s: %s"` (Op, host,
inner error) or `"%s %s: unknown error"` when the inner error is nil; anything
else goes through `redactURLsInText`. `redactURLsInText` rewrites every
`http://`/`https://`-prefixed run (terminated by space, tab, newline or a quote)
via `redactRequestTarget` and leaves other text untouched.

Invariant: no error text leaving a channel implementation may contain a
credential. Transport errors, URL validation errors, platform business errors
and parse errors all flow into `notification_deliveries.last_error`, the
deliveries API response, server logs and the test-send 502 body.

## DingTalk

Rate 20/min (over-sending is silently dropped server-side while HTTP stays
200). Secrets: `webhook`, `secret` (the URL carries the access token).
Destination: `webhook`. Validate: missing webhook → `"Webhook address is missing"`;
invalid → `"Webhook address is invalid: %w"`.

`dingTalkSignedURL(hook, secret, now)`: empty secret returns the hook unchanged
(robots without signing are supported). Otherwise timestamp is
`now.UnixMilli()`; HMAC-SHA256 with **key = secret** over
`timestamp + "\n" + secret`, base64 std encoding; `timestamp` and `sign` are
added as query parameters while preserving existing ones. URL parse failure →
`"could not parse the webhook address: %s"` with the redacted target.

`Send`: validate (failure is `Permanent`), sign, then:

- Single item with `DetailURL`: `actionCard` payload with `title`, `text`,
  `"btnOrientation": "0"`, `singleTitle: "View details"`, `singleURL` = detail URL.
- Otherwise `markdown` payload with `title` and `text` from
  `markdownBody(m, 20000)` (no official byte limit; the cap guards against
  pathological evidence).
- POST via `doJSON`. Response `{"errcode":0,"errmsg":…}` means success;
  parse failure → `"could not parse the DingTalk response: %w (%s)"`;
  nonzero errcode → `Permanent("DingTalk returned an error (%d): %s")`
  (301000 signature failure and 310000 keyword mismatch are configuration
  errors, retrying cannot heal them). Success returns the kept count.

`validateHTTPURL(raw)` (shared by five channels): parse failure →
`"could not parse the address (%s)"` (redacted; `url.Error` echoes the full URL with
credentials); scheme must be `http`/`https` → else
`"only http and https are supported, got %q"`; empty host → `"host name is missing"`;
a literal IP that is blocked (and no opt-in) → the blocked-address message.
The dial-stage guard remains the real enforcement point (DNS rebinding), this
is an early, actionable hint at save time.

## WeCom

Rate 20/min. Secret and destination: `webhook` (the `key` query parameter is
the whole credential; no signing exists). `weComMarkdownLimit = 4096` bytes,
the tightest limit of the six channels; `Send` truncates client-side with
`markdownBody(m, weComMarkdownLimit)` because a rejected batch loses
everything while truncation delivers the prefix. Validate texts match
DingTalk's. Response mapping: parse failure → `"could not parse the WeCom response: %w (%s)"`;
`errcode == 45009` (rolling rate window) → retryable
`"WeCom rate limit hit (%d): %s"`; any other nonzero errcode (93000 invalid
key) → `Permanent("WeCom returned an error (%d): %s")`.

## Feishu

Rate 100/min (~5/s). Secrets: `webhook`, `secret`. Destination: `webhook`.
Validate texts match DingTalk's. `feishuSign(timestamp, secret)` is
`base64(HMAC-SHA256(key = timestamp + "\n" + secret, message = empty))`, the
exact inverse of DingTalk's parameter roles; copying either implementation to
the other fails with 19021.

`Send`: validate; card from `feishuCard`; payload
`{"msg_type":"interactive","card":card}` plus `timestamp` (unix seconds as
string) and `sign` only when a secret is configured; POST; response accepts
both field namings (`code`/`msg` and `StatusCode`/`StatusMessage`); parse
failure → `"could not parse the Feishu response: %w (%s)"`; nonzero code or
StatusCode → `Permanent("Feishu returned an error (%d): %s")`. Success
returns kept.

## Telegram

Rate 20/min. Secret: `bot_token` only (`chat_id` is a recipient, not a
secret). Destination: `base_url` (it decides where the token is sent).
Validate: `"bot token is missing"`, `"chat ID is missing"`, and for a non-empty
`base_url` the shared URL check wrapped as `"API address is invalid: %w"`.

`telegramEndpoint(cfg)`: `base = cfgString("base_url")`, default
`"https://api.telegram.org"`, trailing `/` trimmed, then
`base + "/bot" + token + "/sendMessage"`. Parse failure →
`"could not build the API address (API address: %s)"` (redacted base).

`Send`: validate (Permanent), build endpoint, payload
`{"chat_id":…, "text":…, "parse_mode":"HTML", "disable_web_page_preview":false}`
with `telegramHTML`'s text; POST; response `{"ok":bool,"error_code":int,
"description":string}`; parse failure → `"could not parse the Telegram response: %w (%s)"`;
`ok` → kept; `error_code == 429` → retryable
`"Telegram rate limit hit: %s"`; anything else (400/401/403/404) →
`Permanent("Telegram response error %d: %s")`.

## Generic Webhook

Rate 0 (no official limit; the operator sets one per channel). Secrets: `url`,
`headers` (the URL often embeds a token; headers usually carry auth).
Destination: `url`.

`webhookDefaultTemplate` (used when `body_template` is blank) emits a JSON
object with `title` (`{{json .Title}}`), `batch`, `count`, and an `items` array
of `finding_id`, `name`, `vulnclass`, `severity`, `summary`, `assets`,
`detail_url` per item, built with `{{json $it.*}}` so quotes and newlines
cannot break the envelope.

`webhookTemplateData{Title, Batch, Count, Items, HomeURL, SentAt}` and
`webhookItem{FindingID, Name, VulnClass, Severity, SeverityLabel, Summary,
Assets, DetailURL, FromStatus, ToStatus, StatusLabel}` are pure data (no
exported methods, so templates cannot call into behavior). `SentAt` is
RFC3339 now. `StatusLabel` is `"from → to"` with status labels for status changes,
empty otherwise. Template funcs are exactly `json` (marshal to a JSON
fragment) and `jsons` (marshal, then re-marshal as a string and strip the
outer quotes, for embedding one JSON document inside another's string value).
Parsing uses `missingkey=zero`.

Validate: missing url → `"target URL is missing"`; invalid →
`"target URL is invalid: %w"`; method (uppercased) must be empty or one of
GET/POST/PUT/PATCH → else `"unsupported method: %s (choose GET/POST/PUT/PATCH)"`;
non-empty template must parse → else `"request body template syntax is invalid: %w"`.

`Send`: validate (Permanent); method default POST; GET sends no body; otherwise
render (blank template → default), require `json.Valid` → else
`Permanent("the rendered request body template is not valid JSON")`, send as
`json.RawMessage` (no double escaping). `content_type` overrides the
`Content-Type` header after custom headers. No truncation: the receiver is the
user's own service and the body size is their template's decision, so all items
count as delivered.

## Email

`emailDialTimeout = 10s`, `emailSessionTimeout = 45s` (`net/smtp` has no
timeouts of its own; a stuck peer must not wedge the serial delivery loop).
Rate 60/min. Secret: `password`. Destinations: `host`, `port`, `tls` (changing
the transport requires re-affirming the password, including when switching TLS
off).

Validate: `"SMTP server address is missing"`, `"SMTP port is invalid (must be in the 1-65535 range)"`,
`"sender address is missing"`, `"at least one recipient address is required"`.

`emailDial(ctx, addr, host, implicitTLS)`: implicit TLS dials with
`tls.DialWithDialer` (ServerName host, MinVersion TLS 1.2); otherwise a plain
dial; both use a dialer with `Control: blockInternalDial` (SMTP is otherwise
the SSRF gap: it can reach loopback and the cloud metadata endpoint, and the
handshake error line gets echoed via `last_error`). The session deadline is set
immediately after dialing, before `smtp.NewClient`, because the underlying
connection is not reachable later. Dial failure → `"SMTP server connection failed: %w"`;
handshake failure → `"SMTP handshake failed: %w"`.

`Send`: validate (Permanent); build the message (failure Permanent); dial;
when not implicit TLS and the server advertises STARTTLS, upgrade
(`"STARTTLS failed: %w"`); when `username != ""`, AUTH PLAIN; the unencrypted-
connection refusal is translated to
`"credentials were not sent: the connection is unencrypted. Enable TLS, use port 465 (implicit TLS), or check \"Use TLS\" (%w)"`
(permanent), other auth failures → `Permanent("SMTP authentication failed: %w")`. No
username means no AUTH (some relays reject uninvited AUTH). `MAIL FROM` /
`RCPT TO` failures go through `smtpStageError`:
`"sender address %s was rejected"` / `"recipient address %s was rejected"` plus the
server reply; a 5xx reply is `Permanent`, a 4xx (greylisting) is retryable, an
unparseable reply is retryable (never kill a maybe-transient failure for lack
of a code). `smtpReplyCode` reads the first three digits, else 0. DATA open →
`"SMTP DATA failed: %w"`, write → `"writing the mail body failed: %w"`, close →
`"submitting the mail failed: %w"`. `Quit` errors are ignored (the message is already
accepted). Delivered count is `len(m.Items)` (no truncation).

`buildEmailMessage(from, to, m)`: `From:`, `To:` (comma-joined), `Subject:` via
`mime.QEncoding.Encode("utf-8", htmlTitle(m))` (CJK subjects need RFC 2047),
`MIME-Version: 1.0`, `Content-Type: text/html; charset="UTF-8"`,
`Content-Transfer-Encoding: base64`, blank line, then the base64 body of
`htmlBody(m, 0)` wrapped at 76 characters with CRLF. base64 both respects the
1000-byte SMTP line limit and avoids dot-stuffing.

## Credential masking and config merge (mask.go)

`MaskedPrefix = "__masked__"`. `MaskedValue(secret)`: for `len <= 6` returns
the bare prefix (no hint); otherwise `MaskedPrefix + ":…" + last six bytes`.
The tail hint lets an operator recognize which bot the field belongs to without
revealing the credential. `IsMasked(v)` is a prefix check.

`MaskConfig(kind, cfg)`: unknown kind → empty map (never echo possibly
credentialed content). Secret keys with string values become `MaskedValue(v)`;
non-string secret values (e.g. the headers object) become the bare prefix.
Other keys are copied unchanged. The input map is never mutated.

`MergeConfig(stored, incoming)`: copies `stored`, then for each incoming key:
a masked string keeps the stored value; a string that trims to empty deletes
the key (explicit clearing; a form submits unfilled fields as empty strings);
any other string or non-string value overwrites. Keys absent from `incoming`
survive (partial update).

`ErrDestinationChangedWithoutCredentials{Changed []string, Missing []string}`
with `Error()` exactly:
`"The destination address (" + join(Changed, ", ") + ") changed. Re-enter the credential fields (" + join(Missing, ", ") + ") along with it: provide new values, or leave them empty to mark that credentials are no longer needed. Existing credentials are only valid for the previous address, so reusing them hands them to the new address."`.

`PrepareConfigUpdate(kind, stored, incoming)`:

1. Unknown kind → error `"unregistered channel kind: %q"`.
2. `rejectMaskedInContainers` first (before the early return): for every
   non-string secret value present in `incoming`, if its JSON encoding contains
   `MaskedPrefix`, reject with
   `"the %s field contains the masking marker (%q). Leave the whole field empty to keep the existing value or submit the whole field as a new value; the marker cannot be embedded inside the struct"`.
   A buried sentinel would otherwise be stored literally and silently break
   auth later.
3. Collect destination keys that changed: present in `incoming`, not a masked
   string, and `!sameConfigValue(raw, stored[key])`.
4. No changes → `MergeConfig(stored, incoming), nil`.
5. Otherwise every secret key must be explicitly re-affirmed: present with a
   new value or explicitly cleared; absent or masked counts as missing; any
   missing key → `&ErrDestinationChangedWithoutCredentials{...}`.
6. Else `MergeConfig(stored, incoming), nil`.

`sameConfigValue(a, b)`: both blank → equal; otherwise JSON-marshal comparison
(float64 vs int representations of the same number must not count as a
change, or every save of an untouched port would demand the password again).
`isBlankConfigValue(v)`: nil or a string that trims to empty. Treating blank
as equal to a missing key is required: `MergeConfig` deletes blank strings, so
the second save of a channel whose optional destination field stayed blank
(`base_url`) must not suddenly see "the address changed".

## Error messages

Every user-visible message (validation errors, send failures, redaction
placeholders) is English; technical tokens (`Webhook`, `SMTP`, `URL`, HTTP
codes, platform names DingTalk/Feishu/WeCom) stay Latin. The tests reject Han
or Hangul characters in rendered labels and messages. Unknown severities,
statuses and channel values are echoed, never invented.

## Invariants

- No error text from any channel carries a credential (transport, validation,
  business-error and parse paths alike).
- Byte-budget truncation never emits invalid UTF-8; rune-budget truncation
  never exceeds the rune count; HTML truncation never leaves a dangling tag or
  entity fragment.
- Digest packing counts whole items; `kept` is truthful; the intro line states
  how many items continue in the next message whenever `total > kept`.
- `ParseFilter` and `Match` never fail; malformed configuration degrades to
  match-all, never to deliver-nothing.
- `MaskConfig` never mutates its input and never returns credentials for an
  unknown kind.
- Registry coverage: every kind answers `Kind()` equal to its registry key and
  declares non-empty `SecretKeys` and `DestinationKeys`.
- The package stays standard-library-only.