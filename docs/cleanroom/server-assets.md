# server-assets — clean-room behavior spec

Status: spec written 2026-11-01 from the handlers, their tests and the `db`
contracts they call. The implementation follows this document. Route names,
exported identifiers and JSON field names below are fixed; callers and the
router keep them.

Scope: the company and asset HTTP surface, task/asset link endpoints,
global asset-intercept rules, task-level intercept rules, task operation
constraints and task categories. Package `server`; handlers use `s.m` and the
shared helpers `pg`/`s.pg` (missing database → 503), `pathInt`, `decode`,
`writeJSON`, `writeErr`, `parseTaskID`, `normalizeBatchTaskIDs`, `taskDTO`,
`resolvedTaskStatus`, `rfc3339`, `i64s`, `s.m.Assets()` and the company/asset
stores. User-facing errors are the `zz_i18n_consts.go` constants named below;
a bare `writeErr` string is quoted where no constant exists.

## Invariants

- A task lookup miss is 404 `task not found`. A malformed path id is 400
  (`bad asset id`, `bad rule id`, `bad task id`, `bad constraint id`,
  `bad task category id`, `invalid company id`, `invalid id`).
- Request bodies are capped by `http.MaxBytesReader`; overflow is 413 with the
  slice's Korean "body too large" constant (companies use
  `errCompanyRequestTooLarge`, task assets `errTaskAssetRequestTooLarge`,
  categories `errTaskCatRequestTooLarge`) except where stated.
- Company and asset stores are reached only through
  `s.companyStore()`/`s.assetStore()`; either returns nil when `s.m.pg` is nil.
- `companyScopeInputs` is `[]db.ScopeInput` with a custom decoder: each array
  element is either a legacy string (stored as `ScopeInput{Value}`) or a
  `{kind,value}` object. Anything else fails with
  `scope[<i>] must be a string or {kind,value}`.
- User text is trimmed before storage. The task asset summary and rule pattern
  are trimmed as well.

## Companies

`GET /api/companies` → `200` raw `CompanyWithScope` array in database order.

`POST /api/companies` accepts `{name,logo,scope}` through
`decodeCompanyMutationRequest` (2 MiB cap; overflow 413, other decode failures
400 `invalid JSON: <err>`). Trimmed name is required (400 `name required`).
`db.ValidateCompanyScopeInputBounds` failure → 400. Success calls
`CreateCompanyWithScope(name,logo,scope,"api")` and returns `201`
`{id,created,scope_added,scope_skipped,scope_invalid}`, adding
`scope_errors` when non-empty. `db.ErrCompanyNameConflict` → 409
`errCompanyNameConflict`; `*db.CompanyScopeValidationError` → 400; other
failures → 500.

`GET /api/companies/{id}` parses the id (400 `invalid id`), then returns
`200 {company,scope}`; absent company → 404 `company not found`; failures 500.

`POST /api/companies/{id}/scope` takes `{scope,reason,reset}`. Id parse 400
`invalid company id`; bounds 400. `reset` replaces scope through
`UpdateScopeInputsChecked`, otherwise `AddScopeInputsChecked`. Success is
`200 {added,skipped,invalid}` plus `errors` when non-empty. A non-empty
`MalformedIPAssetWarning` is reported under `warnings` and never fails the
committed write. `db.ErrCompanyNotFound` → 404 `company not found`;
`*db.CompanyScopeValidationError` → 400; other failures 500.

`DELETE /api/companies/{id}` takes an optional `{delete_assets}` body. Only an
actually empty body is ignored; malformed JSON or a second value → 400
`invalid JSON...`. It calls `s.m.DeleteCompanyWithAssets` (sweeping live task
DTOs) and returns `200 {deleted:1,assets_deleted}`; absent → 404; other
failures 500.

`POST /api/companies/reattribute` calls `RecomputeAttribution`; failure 500,
success `200 {"ok":true}`.

## Assets

`GET /api/assets` reads `type`, `limit` (default 50, cap 200), `offset`
(negative → 0), optional `dsl`, `company_id`, `task_id`. An invalid DSL is 400
before querying. With `dsl`, counts and pages through `CountDSL`/`QueryDSL`
scoped by non-zero `task_id`; otherwise `company_id > 0` uses
`CountByCompany`/`QueryByCompany`, `task_id > 0` uses
`CountByTask`/`QueryByTask`, and the default view forces type `root_domain` and
uses `CountByType`/`QueryByType`. A page is queried only when `offset < total`.
Response `200 {count,total,assets}` (empty assets slice, not null). Database
errors 500.

`GET /api/assets/counts` returns the raw type map, scoped by positive
`task_id` through `CountsByTypeForTask`, else `CountsByType`; failure 500.

`DELETE /api/assets` takes `{ids}`; decode failure 400 `invalid JSON: <err>`,
empty ids 400 `ids required`, success `200 {deleted}` from `DeleteByIDs`.

`POST /api/assets` takes `{task_id,assets:[...]}`. Each entry's `type` selects
an upsert: `root_domain`, `ip`, `subdomain`, `app`, a `service` (URL present →
HTTP service, else other service), or `endpoint`; `service_ip` falls back to
`ip`. Unknown types and per-entry upsert errors do not abort the batch: they
are returned as `{index,error}`. Successes are `{index,id,type}` and, with
`task_id > 0`, record provenance through `SetTaskAssetSource(taskID,id,"api",
"registered via the asset API",nil)`. Always `200 {results,errors}`.

## Task asset links

`POST /api/tasks/{id}/assets` (512 KiB cap) takes `{asset_ids,source_summary,
scope}`. `scope` and non-empty `asset_ids` together → 400
`errTaskAssetScopeConflict`. Decode overflow → 413
`errTaskAssetRequestTooLarge`; other decode failure 400. A non-nil `scope`
registers through `RegisterTaskAssetScopes`; otherwise
`AttachAssetsToTask`. Both notify the task and return the store's mutation
object. `writeTaskAssetError` maps `db.ErrTaskAssetInvalid` → 400, task/asset
not-found → 404, else 500.

`DELETE /api/tasks/{id}/assets/{assetID}` detaches; a false result → 404
`asset is not associated with this task`; success `{detached:<id>}` and notify.

`GET /api/tasks/{id}/intent-assets` → `{assets}` from `IntentAssets`.

## Global asset-intercept rules

Rules persist only; matching lives in `db`. `assetInterceptRuleReq` is
`{enabled,kind,pattern,note}`. The validator trims pattern; empty → 400
`errAssetInterceptPatternEmpty`; `exact_ip` must parse via `net.ParseIP` (400
`errAssetInterceptInvalidExactIPFmt`); `cidr` via `net.ParseCIDR` (400
`errAssetInterceptInvalidCIDRFmt`); accepted free-form kinds are
`exact_domain`, `exact_url`, `fuzzy_domain`, `fuzzy_ip`, `fuzzy_url`; anything
else 400 `errAssetInterceptInvalidKindFmt`. Messages pass through `trMsg`.

- `GET /api/asset-intercept/rules` → `{rules}` (empty array when nil).
- `POST /api/asset-intercept/rules` → created rule.
- `PUT /api/asset-intercept/rules/{id}` → updated rule.
- `DELETE /api/asset-intercept/rules/{id}` → `{deleted:<id>}`.
- `POST /api/asset-intercept/rules/{id}/toggle` takes `{enabled}` → `{ok:true,
  enabled}`.
All non-validation database failures are 500.

## Task intercept rules

`taskInterceptRuleReq` adds `action` to the same fields. Empty action defaults
to `block`; only `block`/`allow` pass, else 400
`errTaskInterceptInvalidAction`. The remaining validation delegates to the
global validator with the action removed. `buildTaskInterceptRules` validates
each entry and returns `[]db.TaskInterceptRuleInput` (nil for none).

Base `GET|POST /api/tasks/{id}/intercept-rules`,
`PUT|DELETE /api/tasks/{id}/intercept-rules/{rid}` and
`POST /api/tasks/{id}/intercept-rules/{rid}/toggle` (body `{enabled}`).
Responses: list `{rules}` (empty array when nil), create/update the rule,
delete `{deleted}`, toggle `{ok:true,enabled}`. Bad task/rule ids and database
failures follow the invariant above.

## Constraints

Settings `constraints_inject_planner` and `constraints_inject_worker` are read
per round through `GetBool(...,true)` by `constraintInjectPlanner`/`Worker`.
Constraints are prompt context; human edits do not notify the planner. All
three mutations take the task-deletion barrier (`beginTaskOperation`, 409 with
the per-action constant, `defer decInflight`).

- `GET /api/tasks/{id}/constraints` → `{constraints:[ConstraintDTO]}` (allow
  first, then deny, from `ListConstraints`). `ConstraintDTO` carries string
  `id`, `kind`, `text`, optional `origin`, optional RFC3339 `ts`.
- `POST` body `{text,kind}`; trimmed empty text → 400
  `errConstraintTextEmpty`; `normalizeConstraintKind` lowercases/trims and
  accepts only `allow`/`deny`, else 400 `errConstraintKindInvalid`. Adds with
  origin `human` and returns the DTO.
- `PATCH /api/tasks/{id}/constraints/{cid}` same validation, returns the
  updated DTO (no origin/ts).
- `DELETE .../{cid}` → `{"ok":true}`.
Malformed JSON is 400 `invalid JSON`; store failures 500.

## Task categories

Category names are trimmed and capped at `db.MaxTaskCategoryNameRunes` (80).
`decodeTaskCategoryRequest` caps at 16 KiB, writes 413
`errTaskCatRequestTooLarge` on overflow and 400 otherwise; missing/blank name
→ 400 `errTaskCatNameEmpty`; over-long → 400 `errTaskCatNameTooLong`. The
single-task PATCH decodes directly, so its overflow is also 400.
`writeTaskCategoryError` maps `ErrTaskCategoryInvalid` → 400,
`ErrTaskCategoryNameConflict` → 409 `errTaskCatNameConflict`,
`ErrTaskCategoryNotFound`/`ErrTaskCategoryTaskNotFound` → 404, else 500.

- `GET /api/task-categories` → `{categories}`.
- `POST /api/task-categories` → `201` created category.
- `PATCH /api/task-categories/{id}` → updated category.
- `DELETE /api/task-categories/{id}` → `{deleted:<id>}`; false → 404.
- `PATCH /api/tasks/{id}/category` body `{category_id}` where missing → 400
  `category_id is required`, `null` clears, non-positive/non-numeric → 400
  `errTaskCatInvalidID`; returns the refreshed task DTO.
- `POST /api/tasks/category/batch` body `{task_ids,category_id}` runs the same
  id parsing, de-duplicates through `normalizeBatchTaskIDs`, and requires 1 to
  `db.MaxTaskCategoryBatchSize` ids (400 `errTaskCatBatchSizeFmt`). One
  `{id,ok,error}` item is returned per requested id; unknown ids are per-item
  `task not found`, malformed ids `bad task id`; the database move is atomic.
  Response `{items,category}`, category null when clearing.

## Inheritance invariants (test-only section)

These live outside this slice but its tests pin them. `taskNodeDTO`,
`activityDTO` and `coverageAssetRefDTO` copy `Inherited` and render a positive
`SourceTaskID` as a decimal string. `findingDTOsForOwner` stamps the owner task
id/description and keeps the node's inherited/source fields.
`inheritedIntentResult` is true only for `done`, `blocked`, `exhausted`,
`stopped`. `inheritedGraphSnapshot` drops nil nodes and live intents, stamps
`SourceTaskID`/`Inherited` on the rest and removes edges touching dropped ids.
`findingProvenanceInTask` allows the context task's own findings (not
inherited) and direct `SourceTaskIDs` (inherited, source set), rejecting
detached and unrelated findings.
