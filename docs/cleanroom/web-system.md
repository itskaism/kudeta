# web system: behavior spec

Status: spec written 2026-11-02 from routes, rendered behavior and API call
sites under `web/src/app/(main)/system/` plus `web/src/components/agent-editor.tsx`.
Exported component names, props, route paths and visible behavior are fixed.
Every file is a client component except the approvals route and carries
`// SPDX-License-Identifier: AGPL-3.0-or-later`.

Shared rules: `api` from `@/lib/api` is the only data layer; every mutation
refreshes from the server (optimistic only where stated, always reverting on
failure). Mutations toast success/failure through `sonner`. Icon-only buttons
have `aria-label` or `title`. Delete flows confirm first. Loading and empty
states are explicit; empty means a muted line `(no …)` or a centered card.
Sheet/drawer forms reset on open. Numeric inputs keep their raw text until
submitted and clamp with `Math.max(0, Math.floor(Number(v) || 0))` where the
backend expects non-negative integers. Lists never lose an error silently.

## Routes

- `/system/agents`: header title `Agent` with a one-line description and a
  `Create agent` button. Grid of agent cards (bot icon, name, mono key,
  Built-in/Custom badge, Disabled badge, two-line description, MCP/Skill/Tool
  counts). Clicking a card opens the editor in a right sheet at 45vw; custom
  cards show a hover delete icon guarded by an alert dialog. Create dialog
  validates key `^[a-z][a-z0-9_]*$`, requires a name, and opens the new agent.
- `/system/agents/detail?key=…`: back arrow to the list, `Agent` heading,
  mono key, full-width `AgentEditor`; `useSearchParams` sits under Suspense.
- `/system/intercept`: header, scope bar (zero tools = amber warning, `Adjust
  scope`), tabs `Interception rules` / `Model config`. Rules table sorts by
  priority as returned, shows target/type/pattern/policy/enabled and edit/delete.
  Rule sheet validates name, pattern and regex (JavaScript parse failure is a
  warning, not an error, because Go RE2 accepts more). Ask rules may enable a
  timeout with seconds and timeout action. Scope dialog groups SDK exec,
  SDK write/edit, system, custom tools and saves the enabled key set.
- `/system/intercept/approvals`: renders `ApprovalRecords` in a padded column.
- `/system/intercept/assets`: asset blocklist table (kind badge, pattern, note,
  built-in badge, enabled switch, edit/delete). Create/edit sheet with grouped
  kind select, pattern and note; blank pattern and malformed CIDR are rejected;
  CIDR needs `address/prefix`.
- `/system/llm`: profile cards with name, format, model, health badge
  (`No Key configured` without a key unless Ollama; `Tripped`/`Degraded` from
  pool state; else `Healthy`), limits, proxy and thinking summary. Star marks
  and tints the active card. Buttons: activate (disabled on active), delete
  (active is refused), `Pool settings`, `Create`; tabs `Model profiles` /
  `Retry & backoff`. Profile sheet creates/edits all connection fields, model
  picker popover, proxy, session header, key (blank keeps stored), limits,
  context K, priority, pool exclusion, streaming, output cap + cap field
  (openai only), thinking switch/effort, retry overrides and test connection.
  Pool sheet toggles enable/bound-config fallback, lists the failover chain
  with state/cooldown, per-profile and bulk recovery.
- `/system/logs`: filter input, level buttons (all/info/warn/error), pause,
  clear, counts; SSE tail keyed by `seq` capped at 3000, pause drops frames,
  "load older" fetches `/api/logs/history` with a `before` cursor, prepends,
  dedupes by `db_id` and caps at 5000. Auto-scroll only while the viewport is
  within 40 px of the bottom and not paused. Mock mode seeds six lines.
- `/system/mcp`: `Add MCP` dashed tile plus server cards (transport, connect
  badge, enable switch, delete, tool count, per-agent visibility checkboxes).
  Sheet form: transport buttons stdio/http/sse, name, command+args or URL with
  insecure TLS and timeout, env/header textarea; edit mode adds a `Tools` tab
  with refresh. Required name and command/URL are validated.
- `/system/notify`: master switch, five stat tiles (channels on/total, sent
  today, pending, failed, oldest backlog with red when >5 min), global settings
  card (link-back URL, digest minutes, save), tabs `Channels` / `Delivery log`.
  Channel cards show kind/mode/disabled badges and a filter summary. Editor
  sheet: type (locked after create), name, per-kind credential fields, timing,
  rate, filter rules, status-change switch, enabled switch, save/test. Secrets
  echoed as `__masked__…` render blank with a `Saved (tail …)` hint and are
  posted back verbatim; empty means clear. Delivery tab pages 50 rows with
  channel/state filters and retries failed/skipped rows.
- `/system/settings`: OPSEC, 2FA, traffic capture, automatic binding, global
  proxy, constraints injection (planner/worker), experimental noa compaction,
  web search master/source/key/proxy/test, Python interpreter with re-detect,
  worker concurrency and local chat send-key cards. `update-card.tsx` provides
  the version check/update/rollback card and is part of this area (the current
  page does not mount it).
- `/system/skills`: header with missed-call popover; left tree of skills and
  files (create skill/upload, hover new file/folder/delete, inline name input
  committing on Enter/blur and cancelling on Escape). Right panel: overview
  stats when nothing is selected; selected skill detail with call stats,
  per-agent visibility, linked MCP and file editor with dirty-gated save.
  Delete uses an alert dialog. Create sheet validates name and description and
  applies initial visibility.
- `/system/tools`: searchable catalog split into system/custom tabs, cards show
  key, kind/deferred/disabled badges, call count, description and bindings.
  System cards open a binding/description/parameter-default sheet; custom cards
  open a full shell/command/script/http editor with JSON validation, agent
  binding, deferred/enabled switches and a dry-run test box.

## AgentEditor (`src/components/agent-editor.tsx`)

`AgentEditor({ agentKey, onSaved? })`: loads the agent detail, versions,
variables, MCP servers, skills, tools and global settings. Unknown key renders
`Agent not found: <key>`. Tabs: Config & Prompt, Wrap-up Prompt, MCP, Skill,
Tools, and Triggers for custom agents. Config shows the model select (empty =
follow, sent as `null`), max turns/run seconds (hidden for `mainagent`/`goals`),
web search (hidden for `goals`, disabled unless globally enabled), interactive
shell (hidden for `goals`) and save. Prompt textarea is prefilled; clicking a
`{{.Var}}` chip appends the placeholder; preview dialog renders with sample
values. Save creates a version, restore resets to the built-in prompt. Version
history lists newest first with Current badge, view dialog (load into editor)
and line diff against current (red/green). Wrap-up tab edits the run wrap-up and
the task-timeout wrap-up when supported, each with turn cap, save/restore and
read-only default. MCP/Skill visibility checkboxes toggle optimistically and
persist the full arrays. Tool bindings persist the tool's agent list. Triggers
tab lists triggers, allows multi-condition create/edit, per-condition messages,
tool watching, enable switch and delete, and saves run/merge policy.

## Invariants

- All arrays from the API are defaulted (`.mcp ?? []`, `.versions ?? []`).
- A failed optimistic update restores the captured previous value.
- Sheet close never leaves stale edit state; edit objects are distinct from
  create mode.
- Buttons performing a request are disabled while it is in flight.
- Form payloads trim text and omit untouched optional fields.
- `data-content-padding="false"` only on the full-bleed skills layout.