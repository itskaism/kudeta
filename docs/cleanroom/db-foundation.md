# db (foundation) — clean-room behavior spec

Status: spec written 2026-11-01 from the package's behavior, its tests and its call
sites in `cmd/`, `agent/`, `server/`, `guard/`, `intercept/`, `evidence/` and
`llmrec/`. Implementation is authored against this document.

## Scope

The package foundation only:

| file | responsibility |
|---|---|
| `schema.sql` | complete, idempotent PostgreSQL schema and seed rows |
| `db.go` | DSN resolution, database creation, pool, migration, built-in seeds |
| `constants.go` | exploration node kinds, digest states, edge relations |
| `nkey.go` | natural-key normalization and URL templating |
| `digest.go` | cold-node counters, stamps, digests and covers edges |
| `testmain_test.go`, `zz_locale_helpers_test.go`, `jsonb_clean_test.go`, `db_test.go` | harness and foundation tests |

Domain files (`assets.go`, `findings.go`, `tasks.go`, …) stay inherited in this
wave. Every exported identifier and signature below is fixed. `settings.go` is
inherited, but its methods are part of the acceptance contract and their
behavior is specified under *Settings*.

## Exported surface

```go
type DB struct{ *sql.DB }

func DSN() (dsn, source string, err error)
func SuffixTestDatabase(suffix string)
func Open(dsn string) (*DB, error)

const (
    KindBegin, KindGoal, KindIntent, KindFact, KindFinding, KindHint, KindDigest = "begin", "goal", "intent", "fact", "finding", "hint", "digest"
    StateDigestActive, StateDigestSuperseded                                   = "active", "superseded"
    StateOrigin                                                                = "origin"
    StateIntentDeleted                                                         = "deleted"
    RelSpawns, RelDerivedFrom, RelYields, RelProves, RelCovers                 = "spawns", "derived_from", "yields", "proves", "covers"
)

func DomainKey(fqdn string) string
func IPKey(ip string) string
func RootDomain(host string) (root string, isApex bool)
func PortKey(ipID int64, proto string, port int) string
func ServiceKey(portID int64, svcName string) string
func SiteKey(scheme, host string, port int) string
func EndpointKey(siteID int64, method, urlTemplate string) string
func ParameterKey(endpointID int64, location, name string) string
func NormalizeParamName(name string) string
func TechKey(name, version string) string
func TemplatePath(path string) string
func SplitURL(raw, method string) (scheme, host string, port int, urlTemplate string, params []string, err error)

func (s *ExplorationStore) BumpRound() (int64, error)
func (s *ExplorationStore) RoundNo() (int64, error)
func (s *ExplorationStore) ColdStamps() (map[int64]*int64, error)
func (s *ExplorationStore) ApplyStampOps(ops []StampOp) error
func (s *ExplorationStore) ContentVersions() (map[int64]int, error)
func (s *ExplorationStore) ActiveDigests() ([]*Node, error)
func (s *ExplorationStore) AddDigest(payload map[string]any, memberIDs []int64) (int64, error)
func (s *ExplorationStore) CoveredMembers() (map[int64]int64, error)
func (s *ExplorationStore) DigestMembers(digestID int64) ([]int64, error)
func (s *ExplorationStore) SupersedeDigests(ids []int64) error
func (s *ExplorationStore) NodeAssets(ids []int64) (map[int64][]int64, error)

type StampOp struct {
    ID    int64
    Set   bool
    Round int64
}
```

Package-private but relied upon elsewhere in the package or by tests:
`schemaMigrationLockKey`, `maxOpenConns`, `schemaDeadlockRetryDelays`,
`schemaExecer`, `isPostgresDeadlock`, `applySchemaWithRetry`,
`withSchemaMigrationLock`, `coordinateWithSchemaMigration`, `ensureDatabase`,
`builtinAgent`, `promptVar`, `builtinAgents`, `builtinSkillVisibility`,
`deleteEndpointPathPattern`, and the seed methods.

## DSN and database creation

`DSN` returns `config.PostgresDSN()` unchanged: trimmed `KUDETA_PG_DSN` first,
then `database.dsn` / component fields from the config file, else an error.
There is no default DSN.

`ensureDatabase(dsn)` parses the DSN and returns nil on unparsable input (Open
then reports the real error). For a path that is empty or `/postgres` it does
nothing. Otherwise it connects to the `postgres` maintenance database on the
same host/user/query, pings, checks `pg_database`, and runs
`CREATE DATABASE "<name>"` only when absent. A creation failure wraps as
`create database %q: %w`. All other failures are swallowed as best effort.

## Tenant suffix

`SuffixTestDatabase(suffix)` trims `KUDETA_PG_DSN`; empty is a no-op. It parses
the value and leaves it unchanged when parsing fails or the path is empty or
`/`. Otherwise it rewrites the path to `/<name>_<suffix>` and stores
`url.URL.String()` back into the environment, so userinfo, host, port and query
survive. `Open` then creates that database.

## Open

1. `ensureDatabase(dsn)`; its error is returned as-is.
2. `sql.Open("pgx", dsn)`; pool limits are `maxOpenConns` for both open and idle
   connections, lifetime 30 minutes, idle time 5 minutes.
3. `Ping`; failure closes the pool and returns
   `ping postgres (<config.Redact(dsn)>): %w`.
4. Under `withSchemaMigrationLock`: `applySchemaWithRetry` then `seedBuiltins`.
   Schema failure wraps as `apply schema: %w`, seed failure as
   `seed builtins: %w`. Any failure closes the pool and returns the error.

## Migration lock

The lock key is `7337741001`. `withSchemaMigrationLock` checks out one
`*sql.Conn`, takes `pg_advisory_lock(key)` on it, runs the action and always
unlocks on the same connection with a background context. Lock failure wraps as
`advisory lock: %w`; an unlock failure is only reported when the action
succeeded, as `advisory unlock: %w`.

`coordinateWithSchemaMigration(tx)` takes `pg_advisory_xact_lock(key)` inside an
archive transaction; failure wraps as `coordinate with schema migration: %w`.
Ordinary queries never take the lock.

## Deadlock retry

`applySchemaWithRetry` runs the embedded schema through a `schemaExecer`. A
`*pgconn.PgError` with code `40P01` (also when wrapped) is retried after
`schemaDeadlockRetryDelays[attempt]` (`100ms`, `250ms`, `500ms`, `1s`); after
those four delays the fifth error is returned. Any other error stops
immediately. The sleep function is injectable for tests.

## Settings (inherited implementation)

- `GetSetting(key)` returns the value and `ok=true`; a missing row returns
  `"", false, nil`.
- `SetSetting(key, value)` upserts and bumps `updated_at`.
- `InsertSettingIfAbsent(key, value)` inserts only when absent, relying on the
  primary key, and returns `inserted=false` for an existing key.
- `GetBool(key, def)` returns `def` when unset or on error, otherwise
  `value == "true" || value == "1"`.
- `SetBool` stores `"true"` / `"false"`.

## Schema

`schema.sql` is embedded and applied on every `Open`; it must be re-runnable
with no effect on an already-migrated database. It must also bring a database
created by any earlier revision to the current shape: every post-release column
is guarded by `ADD COLUMN IF NOT EXISTS`, every widened constraint is dropped
and re-added, and legacy-only constraints are detected in `DO` blocks. Fresh
databases created by `CREATE TABLE IF NOT EXISTS` must already carry every
column in the documented order, so archive restores that use
`json_populate_record` line up.

### Tables (54)

`companies`, `assets`, `company_scope`; `explorations`, `exploration_nodes`,
`exploration_edges`, `exploration_anchors`, `task_constraints`, `activity`,
`main_sessions`; `settings`, `llm_profiles`, `llm_profile_health`;
`task_categories`, `tasks`, `task_archives`, `task_templates`, `task_relations`,
`task_asset_links`, `task_llm_profiles`, `task_scope`; `agents`, `agent_prompts`,
`agent_prompt_vars`; `mcp_servers`, `mcp_tools_cache`; `agent_visibility`,
`agent_skill_visibility`, `skill_usage`, `tool_usage`; `tools`; `conversations`,
`conversation_activities`; `agent_triggers`, `scheduler_state`; `intercept_rules`,
`intercept_pending`; `findings`, `finding_retests`, `traffic_evidence_snapshots`,
`finding_traffic_bindings`; `server_logs`; `side_question_sessions`,
`side_question_requests`; `asset_intercept_rules`, `task_intercept_rules`,
`task_credentials`; `notification_channels`, `notification_events`,
`notification_deliveries`; `rsi_lessons`, `rsi_lesson_evidence`,
`rsi_lesson_usage`; `task_scopes`.

### Functions

- `set_updated_at()` — trigger function, `NEW.updated_at = now()`.
- `try_inet(text) inet` — `IMMUTABLE STRICT`, returns NULL instead of raising.
- `sync_task_asset_links()` — after insert/update of `assets.task_ids`: inserts
  a `system` link for each live task id, then deletes links for ids no longer
  present.
- `stop_deleted_conversation_retest()` — on conversation delete, marks its
  pending/running retests `stopped` with `error='retest session deleted'`.

Triggers `trg_*_upd` call `set_updated_at()` on every table with `updated_at`;
`trg_assets_task_links` and `trg_conversation_retest_delete` call the two
special functions.

### Key identities

- `assets`: partial unique indexes on `domain` (root_domain), `ip` (ip),
  `(domain, COALESCE(record_type,''))` (subdomain), `bundle_id` (app with
  bundle), `app_name` (app without bundle), `url` (http service),
  `(COALESCE(domain,''), COALESCE(ip,''), port, service_name)` (other service),
  `(url, method)` (endpoint).
- `company_scope`: `uq_sv2_domain`, `uq_sv2_net` are constraints; `uq_sv2_value`
  is a partial unique index over `(company_id, kind, value)`.
- `settings.key`, `agents.key`, `companies.nkey`, `task_categories.nkey`,
  `task_templates.nkey`, `llm_profiles.name`, `mcp_servers.name`,
  `mcp_tools_cache(server_id, tool_name)`, `agent_visibility` PK,
  `agent_skill_visibility` PK, `task_asset_links` PK,
  `task_llm_profiles(task_id, profile_id)` + `(task_id, position)`,
  `task_relations` PK, `task_credentials(task_id, domain, username)`,
  `task_scope` `uq_task_scope_v2` expression index, `exploration_edges` PK,
  `exploration_anchors` PK, `finding_traffic_bindings(finding_id, snapshot_id)`,
  `finding_retests.conversation_id`, `side_question_requests`
  `(session_key, generation, client_id)`, `rsi_lessons.dedupe_key`,
  `rsi_lesson_evidence` PK, `rsi_lesson_usage` PK, `tasks.exploration_id`,
  `task_archives.task_id`.
- Single-row partial unique: `findings` GIN on `asset_ids jsonb_path_ops`;
  `llm_profiles` one default; `finding_retests` one active per finding;
  `side_question_requests` one running per session; notification indexes for
  pending events/due deliveries only.

### Startup data statements

- `UPDATE assets SET company_source='explicit' WHERE company_source IS NULL`
  (legacy backfill).
- `INSERT … 'ScopeSentry' … ON CONFLICT (name) DO NOTHING`.
- legacy `task_asset_links` backfill from `assets.task_ids`.
- legacy `task_llm_profiles` backfill and `active_llm_profile_id` fill.
- `intercept_pending.decision_source` backfill (`rule`, `model`, `unknown`) where
  empty.

## Built-in seeds

`seedBuiltins` runs once per `Open`, inside the migration lock. It is
idempotent and never resurrects a user edit.

1. Agents `goals`, `planner`, `mainagent`, `worker`, `auto`, `pentest` with the
   recorded name, role, description, creation-time `interactive_shell` and
   `run_seconds` (only `pentest` passes `0` = unlimited; others use the column
   default). `ON CONFLICT (key)` refreshes name and description only.
2. Each agent's prompt-variable catalog (names, descriptions, examples,
   sources), upserted.
3. Deletes the retired variable names `EngagementTitle`, `CoverageGaps`, `Now`.
4. One-shot `interactive_shell_default_v1`: sets `interactive_shell=true` for
   `planner`, `worker`, `mainagent`, `auto` and records `"true"`.
5. Seeds `browser` (stdio npx, headless args, disabled) and `nodriver` (stdio
   python3, `/app/tools/nodriver-mcp/server.py`, Jakarta/Win32 env, disabled)
   with `ON CONFLICT (name) DO NOTHING`, upgrades a `nodriver` env lacking
   `NODRIVER_TZ`, and replaces the untouched browser default args with the
   stealth set (fixed UA, viewport, locale, `{"TZ":"Asia/Jakarta"}`).
6. `builtinSkillVisibility` (`api-recon` → `auto`, `pentest`, `worker`) inserts
   visibility rows if absent.
7. Intercept rules, each gated by a `done` setting:
   - `intercept_default_rules_v1` (priority 100/90/80): the system, database,
     HTTP-DELETE and bulk-path rules listed in `db.go`, all enabled, `deny`,
     timeout disabled with 60 s / `deny`.
   - `intercept_default_rules_v2`: destructive-command rule enabled, exfil-pipe
     rule disabled; both priority 100/80.
   - `intercept_default_rules_v3`: `deleteEndpointPathPattern` inserted only
     while a rule with the same name is absent.
8. `asset_intercept_default_rules_v1`: `.gov`, `.gov.cn`, `.edu`, `.edu.cn` as
   built-in `fuzzy_domain` rules, then `"done"`.

A gate value of anything but the checked sentinel re-runs that seed.

## Natural keys

- `DomainKey`: trim, lower-case, drop one trailing dot. `IPKey`: trim only.
- `RootDomain`: `DomainKey`; empty and IP literals are their own apex;
  `publicsuffix.EffectiveTLDPlusOne` failure is its own apex; otherwise apex is
  the eTLD+1 and `isApex` reports equality.
- Composite keys join with `|`: port `id|lower(proto)|port`, service
  `id|lower(name)`, site `lower(scheme)|lower(host)|port`, endpoint
  `id|UPPER(method)|template`, parameter `id|lower(location)|name`, tech
  `lower(name)|version`.
- `NormalizeParamName`: trim and lower-case, no synonym merging.
- `TemplatePath`: `""` → `/`; each segment that is all digits, a UUID, hex of
  16+, or a 24+ `[A-Za-z0-9_-]` token becomes `{id}`, `{uuid}`, `{hex}`,
  `{token}`. Empty segments are left as-is.
- `SplitURL`: parse; lower-case scheme and hostname; explicit port or scheme
  default (`https` 443, `http` 80, else 0); template the escaped path; collect
  query names (order unspecified); return the parse error unchanged.

## Digest persistence

- `BumpRound` increments and returns `round_no`; a missing exploration scans as
  `sql.ErrNoRows`.
- `ColdStamps` covers only intent/fact nodes and maps unstamped nodes to a nil
  pointer.
- `ApplyStampOps` no-ops on an empty slice; otherwise one transaction, set or
  clear per op, committed at the end.
- `ContentVersions` maps every node to `content_version`.
- `ActiveDigests` returns active digest nodes oldest-first via `nodeCols` /
  `scanNodes`.
- `AddDigest` marshals the payload, inserts the node with `priority 0`,
  `state='active'`, `origin='compactor'`, then inserts `covers` edges for every
  member except the digest itself. One transaction; the id is returned after
  commit.
- `CoveredMembers` joins edges to active digest nodes, ordered by digest id, and
  keeps the first (lowest) digest per member.
- `DigestMembers` returns covered ids sorted ascending.
- `SupersedeDigests` no-ops on empty; otherwise deletes `covers` edges and sets
  `state='superseded'` per id in one transaction.
- `NodeAssets` returns an empty map for no ids; otherwise one query with
  numbered placeholders scoped to the exploration, appending asset ids in scan
  order.

## Test harness

`TestMain` suffixes the DSN with `db`, opens and pings it, takes advisory lock
`7337741002`, runs the suite, unlocks and exits with the suite code; any setup
failure still runs the suite so DB tests can skip.

Helpers: `testDSN` (skip when unconfigured), `openTest` (Open + cleanup skip on
unreachable PostgreSQL), `schemaExecFunc` (function adapter for the retry
tests), `hasLatin`.

## Invariants

- `Open` always applies the schema before seeding, both under the lock.
- A DSN is never invented; a missing one is an error from `config`.
- Pooled connections are never used for session-level locks.
- Every seed statement is idempotent and gated where user edits are possible.
- Schema application terminates: deadlock retries are bounded, everything else
  fails fast.
- `SuffixTestDatabase` never touches a config-file DSN.
