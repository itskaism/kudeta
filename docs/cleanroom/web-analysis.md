# web-analysis: findings, traffic, assets, approvals, workspace: behavior spec

Scope: the analysis surfaces of the Kudeta web client. Routes keep their
existing URLs and query parameters; components keep every export and prop key.
All new files carry `SPDX-License-Identifier: AGPL-3.0-or-later`.

## Routes

| Route | Behavior |
|---|---|
| `/function/findings` | Cross-task vulnerability list with three views: flat, grouped by task, tree by asset. |
| `/function/findings/detail?id=&context_task=` | One vulnerability: digest, evidence, retest history, linked traffic, report, lineage tab. |
| `/function/assets` | Asset store by type tab, DSL search, company scope management. |
| `/function/commands` | Tool execution history, per-tool statistics, execution drawer. |
| `/function/llm-records` | LLM call recording switch, list, request/response split pane. |
| `/function/sync` | ScopeSentry data-source setup and asset import. |
| `/function/traffic` | Global capture list, advanced filters, raw viewer, batch deletion. |
| `/function/workspace` | Browser for the session workspace directory, text editing, upload. |

## Findings list

`FindingView` is `flat | grouped | asset`, default `flat`; the last view and
filters persist under `kudeta_finding_list_preferences`. Filters: severity,
status, vulnclass, task and free-text query (300 ms debounce), plus sort by
severity or time. Endpoints: `api.findingsPage`, `api.findingGroups`,
`api.findingAssetTree`, `api.findingStats`, `api.activeFindingRetests`.

- Flat/asset views share one page state and one table; the asset view adds a
  left tree whose selected key is sent as `assetScope` (the tree query itself is
  not scoped). Group rows expand into independent paginated lists.
- Filters reset pages, expansions and the asset selection. Loading keeps the
  previous snapshot. Polling runs every 5 s except for the asset view, which
  re-queries on entry, filter change and local mutations.
- Stat cards: total, pending, critical, high, medium, low. Export dialog offers
  filtered/all/selected scopes and md-single/md-zip/csv/json formats.
- Row actions: inline name/vulnclass/severity edit, status select, retest,
  deepen (creates a priority-10 intent), delete with confirmation. Expansion
  lazily loads the detailed report once. Checkbox selection survives pages.
- `findingRowKey` uses the finding id, else task-namespaced node id.
  `isSameFinding` compares those keys. `UNASSIGNED_TASK = "__unassigned__"`.

`AssetTree` turns the flat node array into a parent/child tree (missing parents
are promoted), hides duplicated label prefixes, filters with ancestor retention
and expands every match while searching. It reports truncated levels and offers
refresh.

## Findings detail

Loads `api.getFinding(id, context_task)`. Severity and status are selects unless
the finding is inherited (read-only). Panels: retest history, evidence, linked
traffic, report with stale warning, and the lineage tab (`api.findingLineage`)
rendered by `ExplorationGraph`. `FindingRetestPanel` polls while a retest is
active, shows verdict/notes/evidence per run, and is driven by
`FindingRetestDialog` (notes, submit lock). `FindingTrafficPanel` binds,
reorders, edits and unlinks traffic snapshots with an optimistic version guard;
`TrafficPickerDialog` filters captured exchanges and multi-selects; the viewer
pages large bodies and downloads full bodies.

## Assets

Type tabs: company, root_domain, ip, subdomain, app, service, endpoint, with
per-type counts. Non-company tabs use a debounced DSL query against
`api.searchAssets` or `api.assets`, server paging, row selection and bulk
delete. Tab, size and query resets go to page zero. Companies can be created,
have their scope replaced or appended (`ScopeTextEditor` parses the lines) and
deleted with an optional asset cascade. `AssetDslSearch` offers field,
operator and boolean suggestions and reports count/loading/error.
`AssetInterceptRulesEditor` edits action/kind/pattern/note rows using native
selects (Sheet-safe).

## Commands / LLM records / sync / workspace

Commands: debounced search, task filter, paging, per-tool stats dialog scoped by
the same filters, and a drawer with input/output. `toolInput` unwraps a bash
`command` field.

LLM records: session/model/task filters, paging, recording switch backed by
settings, and a split request/response pane with parsed or raw (SSE) view and
copy. Per-task deletion requires picking a task.

Sync: ScopeSentry status card (create, URL/key save, reachability badge) gates a
project/task workbench with asset-type checkboxes and a structured result.

Workspace: breadcrumbs, listing, upload, mkdir, text edit/save and delete; binary
or oversized files fall back to download.

## Traffic

Host picker with count sorting and batch selection, host substring filter,
content/path/status/size filters, method and size selectors, sortable time,
status and response-size columns (persisted), 5 s auto-refresh only on the first
page. Selection links flows to a finding. Rows open a request/response sheet.
Deletion modes: filter, selected hosts, or full purge (reports reclaimed bytes).

## Approvals

`ApprovalRecords` (optionally task-scoped) polls history and a pending queue,
filters by status/source, and renders pending and historical tables.
`ApprovalDetail` resolves the audit snapshot, shows review context, execution
correlation and result, and allows allow/deny while pending.
`ApprovalOrigin` records the execution before navigating.
`useApprovalFocus`/`useApprovalHistory` resolve `?approval=` through transcript
pages without splicing; `ApprovalExecutionFocus` renders that status bar.

## Invariants

- Date and number formatting uses English (`en-US`).
- Mutations refetch counts; failed mutations revert optimistic state.
- Dialogs close only when not busy; submit buttons disable while in flight.
- Empty, skeleton and error states exist for every async region.