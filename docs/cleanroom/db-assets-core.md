# db assets core: behavior spec

Status: spec written 2026-11-01 from behavior, tests, schema and call sites in
`server/`, `agent/`, `enrich/` and `db/task_assets*.go`. Implementation is
authored against this document. Every file carries `SPDX-License-Identifier: AGPL-3.0-or-later`.
## Scope

`assets.go` (model, upserts, queries, deletes, host lookups), `asset_dsl.go`
(tokenizer/parser/SQL compiler/scoped queries), `companies.go` (company CRUD,
scope ingestion, attribution), `company_scope.go` (classification, guardrails) and
the five re-authored tests. Schema, `DomainKey`, `RootDomain`, `scopeTargetCTE`
and `hydrateTaskAssetSources` sit outside this slice.
## Asset model

`Asset` is the JSON row shape: identity, type, optional company/task links, and
per-type columns (`domain`, `root_domain`, `ip`, `c_segment`, `port`, `icp`,
`bound_domains`, `open_ports`, `record_type`, `record_value`, app fields, service
fields, endpoint fields, `extra`, `last_seen`, task-source metadata). Export
`AuthItem`, `ParamItem`, `PortService{Port,Service}`. All fields/tags are fixed.

`AssetStore{db *DB, company *CompanyStore, tx *sql.Tx}` comes from `DB.Assets()`;
`AssetStore.Companies()` returns the same company store. A non-nil `tx` runs
writes inside it and does not lock again, so nested side effects share it.

Fixed invariants:

- **Attribution lock.** Every caller-facing write opens a transaction, takes
  `pg_advisory_xact_lock(companyScopeMutationLock)` first, then resolves company
  and writes. `companyScopeMutationLock = 7337741003`; the schema lock
  (`7337741001`) and suite lock (`7337741002`) must stay distinct.
- **Attribution source.** `company_id` and `company_source` always change
  together. A resolution writes `'scope'`; an existing `explicit` company is
  never overwritten by scope resolution. Insert resolution order is exact
  `root_domain` domain rule, IP/CIDR rule, normalized exact ICP; ties break on
  longest domain/mask, then lowest `company_id`.
- **IP guard.** `ValidateAssetIP` accepts empty or `net.ParseIP` input; else it
  wraps `ErrAssetIPInvalid`, repeats the value and states the fix (“type=subdomain
  … resolve A/AAAA first”). Every ip-bearing write validates first.
- **Task ids** are a `bigint[]` literal `{}`/`{id}`, merged with
  `ARRAY(SELECT DISTINCT unnest(existing || excluded))`.
- **Array encoding.** `marshalStringArray` emits a `text[]` literal (`{}` empty).
  `marshalJSONBArray` JSON-marshals and backslash/quote-escapes each element into
  a `jsonb[]` literal (`{}` empty); `marshalPortServices` maps to `{port,service}`.
- `nullableInt(0)` is NULL. `calcCSegment` gives `a.b.c.0/24` (IPv4), network/48
  (IPv6), `""` otherwise. `normalizeURL` lowercases scheme/host and drops a bare
  root trailing slash; `parseURL` gives lowercase host, defaulted port (80/443)
  and `HTTP`/`HTTPS`/upper-scheme service name.
## Asset writes

Upserts trim/lowercase their natural key as noted and return the id. `ON CONFLICT`
targets must match the schema's partial unique predicates.

- `UpsertRootDomainReq{Domain,ICP,TaskID}` → `root_domain` with domain and
  root_domain set; empty domain errors. Conflict keeps existing ICP and explicit
  company, merges tasks/extra, bumps `last_seen`.
- `UpsertIPReq{IP,BoundDomains,OpenPorts,TaskID}` → `ip`; empty/invalid IP errors.
  Conflict unions bound domains and open ports (deduplicated by port, non-empty
  service preferred), keeps c_segment and explicit company, merges tasks, bumps
  `last_seen`.
- `AppendIPPort(ip,port,service)` / `AppendIPBoundDomain(ip,domain)`: no-op on
  empty args; direct update of matching `ip` rows, same port dedup, bump time.
- `UpsertSubdomainReq{Domain,RecordType,RecordValue,ICP,TaskID}` → `subdomain`;
  empty domain errors; root_domain falls back to the domain; resolve by root + ICP.
  Side effects: upsert the root domain; for `A`/`AAAA` split values on commas,
  keep valid addresses and upsert each IP bound to the domain. The first valid
  address fills subdomain ip/c_segment and is the fallback company lookup.
  Conflict on domain + `COALESCE(record_type,'')`; merge fields with COALESCE,
  tasks, record values, extra and explicit company.
- `UpsertAppReq{Name,BundleID,Category,Description,ICP,CompanyID,TaskID}` → `app`;
  empty name errors; non-nil CompanyID is stored `explicit`, else resolve by ICP.
  Conflict on `bundle_id`, or `app_name` when bundle id is NULL. Merge
  descriptive columns, explicit incoming ownership beating all stored values.
- `UpsertHTTPServiceReq{URL,Technologies,StatusCode,ContentLength,PageTitle,
  FaviconMMH3,Auth,IP,TaskID}` → `service`/`http`; empty URL errors. Normalize and
  split URL, derive root, resolve by root+IP, conflict on `url`. Merge nullable
  metrics/ip/c_segment with COALESCE; union technologies, dedup auth by JSON text,
  tasks. Side effects: link host; upsert IP with host binding and port.
- `UpsertOtherServiceReq{Domain,IP,Port,ServiceName,Auth,TaskID}` → `service`/
  `other`. Require domain or IP, valid IP, port, service name (lowercased/trimmed).
  Conflict on `COALESCE(domain,''), COALESCE(ip,''), port, service_name`. Merge
  domain/ip/c_segment, auth and tasks. Side effects: upsert IP with port, link host.
- `linkHostAssets` best-effort upserts the root domain and, for a real hostname
  below it, the subdomain.
- `UpsertEndpointReq{URL,Method,Params,IP,TaskID}` → `endpoint`; URL/method
  required, method uppercased. Conflict on `(url,method)`. Merge params
  deduplicated by `(location,name)` keeping the greatest JSON, ip/c_segment
  COALESCE, tasks. Side effects: link host, upsert IP.

Side-effect errors are swallowed; all others propagate.
## Reads and deletes

- `QueryByType`/`CountByType`: exact type. `QueryByCompany`/`CountByCompany`:
  company, optional type. `QueryByTask`/`CountByTask`: `id = ANY(task_ids)`,
  optional type; query hydrates task sources. `CountsByType`,
  `CountsByTypeForTask`: group by type.
- Lists order `last_seen DESC, id DESC`. Query defaults limit to 50 when <=0 and
  clamps negative offsets to 0; company/task queries omit LIMIT when limit<=0 but
  keep the order.
- `GetByIDs`: empty → nil, `WHERE id IN (...)`. `DeleteByIDs`: empty → 0.
  `DeleteByCompanyID`; `DeleteByHost(host)` normalizes via `DomainKey`, errors
  when empty, deletes rows whose domain, root_domain or ip equal it and returns
  counts by type. `DeleteByTaskID` hard-deletes rows whose task set is exactly
  `{id}`, then unlinks the id elsewhere; returns the hard-delete count.
- `HostsByTask` lowercases, dedupes and sorts domain/ip/URL-host candidates.
  `HostsForTaskDeletion(taskID,explorationID)` treats task-owned or
  exploration-anchored hosts as candidates and hosts of another live task
  (directly or via a live exploration anchor) as protected; returns sorted
  candidates minus protected. One implementation serves `db` and `tx`.
- `scanAssets` scans the wide select, converts nullable values and unmarshals
  every JSON array; `assetSelectCols` is the shared complete projection.
## DSL

Tokens: `FIELD` (`field op value`), `BARE`, `AND`, `OR`, parentheses; operators
`=`, `==`, `!=`, `>`, `>=`, `<`, `<=`; keywords case-insensitive; values may be
double-quoted (unterminated quote runs to end); unknown fields become bare tokens.
Grammar `or := and (OR and)*`, `and := atom (AND atom)*`, `atom := FIELD | BARE |
'(' or ')'`; AND binds tighter; empty input is a nil tree.

Known fields: strings `domain, root_domain, ip, url, page_title, title, icp,
service_name, app_name, bundle_id, category, app_icp, method, service_type,
record_type`; arrays `technology, technologies, tech`; numerics `port,
status_code, status`; plus `company_id`, `task_id`. `type` is not a field.

Bare text ORs `ILIKE %v%` over domain, root_domain, ip, url, page_title, icp,
service_name, app_name, app_description plus EXISTS over technologies and
bound_domains. `task_id` requires an int and compiles to `$n = ANY(task_ids)`;
`company_id` to equality. Numeric ops are the listed comparisons (`==`→`=`).
Array `==` is membership, `!=` negation, `=` an ILIKE EXISTS. String `=` ILIKE,
`==` exact, `!=` NOT ILIKE. Unknown field, bad number, unsupported operator and
syntax faults error (`DSL syntax error: …`). Placeholders start at `$1`, or
`$base+1` for `buildDSLWhereBase`.

`ValidateDSL` parses and compiles only. `CountDSL` counts; `QueryDSL` pages in
standard order and hydrates when taskID>0. `QueryDSLInScope` uses `scopeTargetCTE`
with `$1` as task id plus `id IN (SELECT id FROM target)`; taskID<=0 falls back
to global `QueryDSL`. `GetByIDsInScope` drops out-of-scope ids and hydrates. Both
default limit to 50, clamp offset and append type/task placeholders.
## Company model

Fixed JSON shapes: `Company{ID,Name,NKey,Logo,CreatedAt,UpdatedAt}`,
`CompanyWithScope{Company,Scope,AssetCount}`, `ScopeRule{ID,CompanyID,Kind,
Domain,Net,Value,Raw,Reason}`. Errors `ErrCompanyNameConflict`,
`ErrCompanyNotFound`; `CompanyScopeValidationError{Message}` marks client input.
`companyNKey` lowercases and collapses name whitespace. `UpsertCompany` upserts
on `nkey`, keeps an existing logo when incoming is empty, returns
`created = (xmax = 0)`; `UpsertByName` delegates. `GetCompany`/`GetCompanyByName`
return nil,nil when absent. `ListCompanies` lists name order with asset count and
scope. `GetScope` is id order. `DeleteCompany` delegates;
`DeleteCompanyWithAssets(id,true)` deletes the company's assets, then the company,
`ErrCompanyNotFound` on zero, then always recomputes; both lock and commit.

`MaxCompanyScopeRawRunes`/`MaxCompanyScopeValueRunes` are 1024.
`ValidateCompanyScopeInputBounds` checks per-rule raw runes and returns the
numbered validation error; rule count is unbounded.
## Scope parsing

`NormalizeICP` lowercases and strips Unicode whitespace; keywords lowercase and
collapse whitespace. `ParsedScope{Kind,Domain,Net,Value,Raw}`;
`ScopeInput{Kind,Value}`. `ParseScopeInput` trims/lowers kind: empty
auto-classifies; typed domain/ip/cidr must parse to exactly that kind; icp/keyword
normalize and reject empty; others error. `ParseAutoScopeLine` parses valid
CIDR/IP, rejects malformed slash, IP-ish and over-broad networks, treats URL or
dot-containing single-token text as domain, ICP-looking text without a dot
(contains `icp`/`filing`) as ICP, and the rest as keyword.

`ParseScopeLine` accepts CIDR (IPv4 >= /16, IPv6 >= /32), single addresses
(stored /32 or /128), and hostnames via URL, IDNA ASCII and length/label checks;
IP ranges must be CIDR; bare public suffixes are rejected. `parseScopeInputs`
keeps valid rules and reports invalid ones as `"<value>: <error>"`; normalized
bounds are rechecked afterwards.
## Scope mutations and attribution

`AddScope` wraps lines as auto inputs; `AddScopeInputs` delegates to the checked
form and appends storage errors to its string slice. Checked flows validate,
parse, validate bounds, open a transaction, lock, verify the company, insert with
`ON CONFLICT DO NOTHING` (duplicates are skipped) and recompute when a non-keyword
rule was added; no valid rules commits unchanged. `CreateCompanyWithScope` also
inserts the company with `ON CONFLICT DO NOTHING`, returning
`ErrCompanyNameConflict` on no row; validation stays partial and storage errors
roll back. `UpdateScopeInputsChecked` refuses to overwrite on any invalid rule
(`CompanyScopeValidationError`, added 0), else deletes, inserts and always
recomputes, even for an empty set.

`RecomputeAttribution` locks and commits. The rebuild clears only `'scope'` rows,
then assigns domain rules by exact root_domain (root_domain/subdomain/service/
endpoint), IP/CIDR through `try_inet(ip)` with longest-mask precedence (ip/
subdomain/service/endpoint), then ICP (`icp`/`app_icp`) to still-unowned rows;
ties use lowest company id and explicit rows are untouched.

`ResolveCompany`/`ResolveCompanyWithICP` mirror that precedence at insert time.
`malformedIPAssetWarning` lists up to five `#id ip` samples (window total, “and N
more”) for unparseable non-empty ip in those four types; `MalformedIPAssetWarning`
exposes it. Rebuilds log a non-empty warning prefixed `[assets] `.
## Tests

DB tests skip without PostgreSQL (`testSetup`), use unique names, clean up, and
pin dedup/merge, paging order, scope-lock waiting, explicit-ownership survival,
network/ICP attribution, precedence, guardrails, error separation, deletes and
scoped DSL; unit tests cover parsers, DSL and helpers, and `company_lock_test.go`
pins the lock key.