# enrich — behavior spec

Engine-side, non-AI asset auto-completion. A bounded worker pool resolves domain
assets over DNS (dnsx) and probes web assets over HTTP through the recording proxy,
writing the findings back into the asset graph. DNS is ungated; HTTP is triggered
only where RoE already admitted the asset. Callers treat every trigger as
fire-and-forget.

Consumer: `server` constructs one engine per manager (`enrich.New(m.assets,
m.ProxyAddr, 4)`) and hands it to `agent.EnrichTrigger` (`ResolveDomain(id, host)`,
`ProbeSite(id, url)`). Persistence goes through the same `db.AssetStore` the rest of
the engine writes to.

## Exported API

```go
type Engine struct{ /* unexported fields */ }

func New(as *db.AssetStore, proxy func() string, workers int) *Engine
func (e *Engine) ResolveDomain(id int64, host string)
func (e *Engine) ProbeSite(id int64, rawURL string)
func (e *Engine) Close()
```

- `New` never returns nil and never fails. A failed dnsx init is logged
  (`[enrich] dnsx init failed, DNS resolution disabled: …`) and leaves DNS disabled;
  HTTP probing still works.
- `proxy` is consulted once per HTTP request, not once at construction, so a runtime
  traffic-capture toggle applies to the next probe. `nil` proxy or `""` result means
  direct. A non-empty result is parsed as a proxy URL; a parse error surfaces as the
  request error and the probe is dropped.
- `ResolveDomain` / `ProbeSite` enqueue and return immediately. They are safe on a
  nil `*Engine` receiver and are no-ops when the asset id is `<= 0` or the argument
  is empty.
- `Close` is nil-safe and idempotent. It signals workers to stop; jobs already
  buffered may stay unprocessed and `enqueue` after `Close` is still accepted (the
  queue stays open, no send panic). It does not drain or wait.

## Construction

- `workers <= 0` → 4.
- Worker pool size is fixed at construction.
- Job buffer: 1024 entries.
- dnsx options: the library default resolver list, 3 retries, question types
  A + AAAA + CNAME, 4 s query timeout.

## Queue

`enqueue` is non-blocking: buffered send, and if the buffer is full the job is
dropped with `[enrich] queue full, dropping job kind=%d id=%d`. Enrichment is
best-effort; a trigger never blocks an agent turn.

Each worker takes one job at a time, checks the cooldown, then dispatches on kind.

## Cooldown / dedup

A per-`(kind, id)` last-run stamp lives in a `sync.Map`. Before running a job the
worker consults it:

- entry younger than 5 minutes → job skipped, stamp untouched;
- otherwise the entry is (re)stamped with the current time and the job runs.

DNS and HTTP are separate key spaces for the same asset id. The stamp is written
before the work runs, so a duplicate that arrives while the first copy is in flight
is already suppressed.

## DNS job

1. If the resolver failed to initialise, return without touching the store.
2. `QueryMultiple(host)` with the A + AAAA + CNAME question set.
3. An error or a nil response ends the job.
4. A and AAAA values are merged and de-duplicated (order-preserving), then each IP is
   upserted with `BoundDomains = {host}`.
5. Every A value is upserted as a subdomain record of type `"A"`, every AAAA as
   `"AAAA"`, every CNAME as `"CNAME"` — one upsert per value, each carrying that single
   value as `RecordValue`. An empty record type set causes no upserts.
6. Upsert errors are ignored; a failed record does not abort the remaining records.

## HTTP job

1. Parse the host out of the URL; an unparsable URL or empty host ends the job.
2. `GET` the URL with `User-Agent: kudeta-enrich/1.0`.
3. Redirects are not followed (`ErrUseLastResponse`); the 3xx response itself is
   recorded.
4. Transport: TLS verification skipped, keep-alives disabled, TLS-handshake timeout
   and client timeout both 12 s.
5. A request error ends the job.
6. The body is read through a 1 MiB limit; the recorded content length is the number
   of bytes actually read, not the server's `Content-Length`.
7. The page title is the first `<title>` content, HTML-unescaped and trimmed; absent
   title → empty string.
8. Upsert one HTTP service with URL, status code, content length and title.
   Upsert errors are ignored.

## Invariants

- No exported state; all mutation is through `db.AssetStore` upserts.
- No panics on nil engine, nil resolver, closed engine, bad URLs, empty arguments.
- Bounded memory: 1024 queued jobs, 1 MiB per response body, 5-minute dedup window.

## Tests

- defaults (`workers <= 0` → 4; buffer 1024; client timeout 12 s; insecure TLS;
  keep-alives off; single-hop redirects)
- nil/zero/empty trigger no-ops and nil-receiver `Close`
- full-queue drop keeps `enqueue` non-blocking
- cooldown: skip within the window, allow after expiry (backdated stamp), independent
  per kind and per id
- DNS: disabled resolver is a no-op; A+AAAA de-duplicated into `BoundDomains`; one
  record per value with the right record type; error/nil response no-op
- HTTP: request shape (method, UA), title extraction (unescape + trim), the 1 MiB
  cap, redirect recorded rather than followed, proxy consulted per request and the
  capture toggle flipping mid-flight, upsert error tolerance
- `Close` idempotent and workers stop delivering
