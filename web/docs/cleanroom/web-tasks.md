# Clean-room spec: task list and task detail

Scope: `/function/tasks`, `/function/tasks/detail?id=…`, and every tab under `detail/_tabs`.
Other areas are contracts. Implement from this spec, not by copying the old implementation.
Every file starts with `// SPDX-License-Identifier: MIT`. Keep the existing public exports,
props, routes, query parameter, copy, classes, and visual result.

## Module layout

`tasks/page.tsx` owns list state and composition; `tasks/_components/` holds the table row,
delete/move dialogs, archives panel, category sheet, create sheet, pickers and concurrency
dialog. Sessions helpers live in `sessions-model.tsx` / `session-parts.tsx`; the intercept-rule
card is its own module. Every one starts with the SPDX line.

## List page — `tasks/page.tsx`

Client component with two top-level tabs: `current` and `archived`.

Filters/toolbar (current tab):
- Search input matches description, goal, ID, name, and category name, case-insensitively,
  trimmed. Clear button; status select (`all` + created/queued/running/paused/done/failed/
  timeout); category select (`all`, `uncategorized`, then categories by ID).
- Filters persist in `localStorage` key `kudeta_task_list_filters`, hydrated only after mount;
  invalid data is ignored. The count reads `filtered/total tasks`.
- Selection bar appears only when items are selected: selected count, clear, bulk pause,
  bulk resume, bulk archive (archives only paused/done/failed/timeout and not queued),
  change category, delete selected. Batch calls cap at 100; failures are summarized.
- Toolbar buttons: concurrency settings dialog, category-management sheet, new-task sheet.
  Concurrency reads/writes `task_concurrency_enabled` and `task_concurrency_limit`.

Data:
- Poll `api.tasks()` every 10 s, mark `r.active` as `active`, skip identical serialized payloads.
  Category list loads once and after mutations. Task list tolerates failed polls.
- `pinned`/`pinned_at` tasks sort first, newest pin first; remaining rows sort by one of
  `id | created | duration | status` (persisted under `kudeta_task_list_sort`, default id desc).
  Duration counts live every second only while a running task exists; non-running rows get 0.
- Pagination is client-side, page sizes from `TablePagination`, reset to page 1 on every
  filter/sort change. Selection survives paging/filtering and prunes deleted IDs.
- Header checkbox selects/unselects the current page and supports indeterminate state.

Table columns: select, ID, Name, Description, Goal, Status, Goal progress `met/total`,
Findings `critical/high/medium/low`, Running workers, Created at, Duration, Token
(`input/cache/output` compact), sticky Actions.
- Name is inline-editable (Enter saves, Escape cancels, blank/unchanged no-op) linked to detail;
  active star and pin icon. Description links to detail. Actions: view, pause/resume,
  pin/unpin, archive, delete. Terminal controls stay visible but disabled.
- Archive inline action is blocked with a tooltip for queued/unfinished/dependent tasks.
  Delete opens a confirmation with shared cleanup checkboxes (assets, traffic, files,
  findings, LLM records, select-all) and reports cleanup counts; deletions run serially with
  live progress and partial-failure reporting.
- Empty states: no tasks; no matches.

Archived tab (`TaskArchivesPanel`):
- Server pagination `api.taskArchives({page,size,q,state})`, poll 2 s, search and state filter,
  page sizes, total. Selected rows support restore and permanent delete (ready/restore_failed
  or ready/delete_failed only), confirmation dialogs, retry on failed states, progress,
  warnings, phase/progress, size and record totals. Restored tasks trigger a list refresh.

Create sheet:
- Name, single searchable category (typing an unknown name and Enter creates it), description
  with multi-file upload staging and absolute-path manifest appended, goal, up to 8 linked
  tasks, linked companies, task-level intercept rules, ordered LLM failover chain, test
  accounts (empty password = agent-generated), collapsible advanced settings: timeout,
  ≥10-minute planner heartbeat, first-intent dispatch, coverage toggle.
- Template controls prefill description/goal/category/rules. Validation: description and goal
  required; create resets the form and refreshes tasks/categories.

Category management sheet:
- Category list with uncategorized bucket, counts, create/rename/delete, task list per category,
  drag task onto category to move (dnd-kit pointer/keyboard sensors), delete confirmation moves
  tasks to uncategorized.

## Detail page — `detail/page.tsx`

Reads `id` from `useSearchParams`; wraps in `Suspense` for static export.
- Poll task + stats every 5 s; overlay `active_task` counters. Poll pending intercepts every
  5 s; profiles once. In-flight task request dedupes by ID.
- Header: sidebar trigger, back link, name/description, ID, LLM chain popover (edit order,
  active profile, exhausted reset), engine/task status badge, archive action (paused/terminal
  and not blocked; otherwise tooltip), pause/resume/terminal control, goal line.
- Tabs, horizontally scrollable, in order: sessions, overview, graph (Exploration graph),
  broadcast, findings, retests, assets, credentials, coverage, intercept, report. Intercept
  badge shows pending count (99+ cap). Content renders the tab component with `taskId`;
  retests keyed by ID; coverage receives `coverageEnabled`.
- Missing task shows loading, then “deleted, archived, or does not exist” and back button.
- Archive confirms then navigates to the list.

## Tabs

`sessions-tab`: session sidebar (main segments, coordinator, system, workers derived from intents
and the task agent roster), mobile collapse, unread/live/pending badges, named-agent spawn sheet,
delete worker dialog (soft/hard + reason), new-main-session confirmation, token totals, run
duration. Roster shows name, state, generation, depth and parent; pre-existing intents without a
runtime identity are marked read-only for durable messaging. One task-level SSE opened after
the current main segment's history snapshot cursor; frames routed by `session_key`, merged by
`seq`, deduped, capped at 4000; EventSource reconnect + DB compensation; connection status
shown. Reverse-paginated per-session history (200/page), lazy latest load, scroll-up older
pages with scroll anchoring. Main chat composer with mention textarea, attachments, send/stop,
`/btw` side questions; coordinator/worker durable mailbox thread with queued/delivered/
acknowledged state, reply target, 8192-byte UTF-8 composer, explicit resume by sending to a
paused agent, pause control; read-only inherited sessions; transcript, approval focus, todo
popover, token/LLM/config/asset badges; LLM switch toasts.

`overview-tab`: original description/goal; goal CRUD with vuln class; authorized scope editor
with digest; operation-constraint CRUD with allow/deny; task intercept-rule CRUD with enable
switch; optional coverage summary; per-model token table and totals; test scope CRUD with
inherited rows; heartbeat card; running/attention/findings cards; blocked intents with single
and bulk re-run; stat cards. Poll 3 s (auth scope once).

`graph-tab`: exploration graph, 20 s poll, skip identical render signature.

`broadcast-tab`: search/filter/sort/paging over exploration nodes, auto-refresh toggle,
unread “back to latest” banner, day grouping, expandable rows with relations/assets/payload,
skeleton and empty states.

`findings-tab`: task/inherited findings, severity, summary, assets, status select for local
finding records, evidence expansion, detail link, discovery-time sort, 3 s poll.

`retests-tab`: paginated task findings list, selection, detail link, `FindingRetestPanel`,
retry on error, refresh after completion, 3 s poll.

`assets-tab`: type tabs with counts, DSL search, server pagination with page sizes, type-specific
columns, source tooltip, detach confirmation, add-assets scope sheet, 10 s poll.

`credentials-tab`: list declared/agent-recorded accounts, masked password reveal/copy, delete,
add form, 15 s poll, skeleton/empty state.

`coverage-graph-tab`: G6 force graph of coverage assets/edges, fold groups of 20 (+20),
tested/in-scope rendering, asset and fold sheets, legend/stats/refresh, coverage-disabled
flattening, lazy import.

`intercept-tab`: `ApprovalRecords` keyed by task.

`report-tab`: fetch Markdown report; loading/empty states; rendered Markdown; copy with toast.

## Shared behavior

- Errors use `sonner` toasts where the old UI did; best-effort polls keep last data.
- All labels and user-visible copy match the previous implementation.
- No new dependencies; React 19 + existing Radix/base-ui wrappers only.
