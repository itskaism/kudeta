# Clean-room spec: application shell

Scope: root and route layouts, sidebar/navigation, header controls, auth pages, dashboard and chat
route components, preferences, i18n runtime, font registry and shell hooks. Other route areas and
`src/components/*` renderers are out of scope; their exports are contracts.

Constraints:
- Every file starts with `// SPDX-License-Identifier: MIT`; `"use client"` follows immediately.
- No new dependencies. Every public export name, prop shape and URL stays stable.
- The app is a static export (`output: "export"`): no middleware, Server Actions or `next/headers`.
- Backend requests go through `@/lib/api`; no direct `fetch`.

## Root layout (`src/app/layout.tsx`)

Server component. Emits `<html>` with `lang` from `resolveLocale()` and the default
`data-theme-mode|theme-preset|content-layout|navbar-style|sidebar-variant|sidebar-collapsible|font`
attributes, plus `suppressHydrationWarning`. `<head>` runs `ThemeBootScript` before paint. `<body>`
carries `fontVars` + `min-h-screen antialiased` and nests `IntlRuntimeProvider` →
`TooltipProvider` → `PreferencesStoreProvider` (default values) → children + `<Toaster />`.
Metadata title/description come from `APP_CONFIG.meta`.

## Main layout (`src/app/(main)/layout.tsx`)

Client component guarding the whole group:
- No token → `auth.clearToken()` (also clears the cookie) and hard-navigate to `/login`; render
  `null` until a token is confirmed so protected UI never flashes.
- `defaultOpen` is true unless cookie `sidebar_state` is exactly `"false"`.
- `sidebar_variant` / `sidebar_collapsible` are read from cookies and validated against
  `SIDEBAR_VARIANT_VALUES` / `SIDEBAR_COLLAPSIBLE_VALUES`, defaulting to `PREFERENCE_DEFAULTS`.
- Renders `SidebarProvider` with `--sidebar-width: calc(var(--spacing) * 68)`, `AppSidebar`, and
  `SidebarInset` with centered-layout rules, inset peer border and `--dashboard-header-height`.
  `MainContent` wraps children.

`MainContent` suppresses the global header on `/function/tasks/<id>` (trailing slash normalized,
percent-decoded). Otherwise renders the sticky/scrolling 48px header: sidebar trigger, separator,
search dialog, live version from `api.health()` (leading `v` stripped), layout controls, theme
switcher and account switcher. Children sit in a padded, overflow-safe flex column.

## Sidebar

`AppSidebar` renders the logo link (`/function/tasks`), `NavMain`, and footer `NavUser`. Once the
preference store is synced, store variant/collapsible override props.

`NavMain` groups `sidebarItems`. Group headings translate via `nav.group.*` mapping (`1=function`,
`2=system`); items translate via `nav.item.*` with the data title as fallback. Routes are
percent-decoded before comparison; a link is active only on an exact path, a parent when a child
path is a prefix. Collapsed desktop parents become right-side dropdowns; expanded parents are
collapsible submenus. The `approvals` item polls `api.interceptPending()` every 5s and shows an
amber count badge (cap `99+`). `nav-documents` and `nav-secondary` keep their props and markup.

`SearchDialog` is a command palette: `⌘/Ctrl+J` toggles, the trigger shows a `⌘J` kbd hint, disabled
and `coming-soon` entries are hidden from recommendations, queries search all entries grouped by
heading, selection clears the query, honors `newTab` via `window.open`, otherwise `router.push`,
and resets the query on close. Labels use `nav.*` with data fallback.

`ThemeSwitcher` cycles light → dark → system and persists `theme_mode`; the icon reflects the
resolved mode. `LayoutControls` popover offers theme preset (swatch colored from resolved mode),
font, theme mode, page layout, navbar behavior, sidebar style, collapse mode and restore-defaults.
Every change applies the DOM attribute first, updates the store, then persists.

`AccountSwitcher` lists users, marks the active row, opens the change-password dialog and signs
out. `NavUser` is the footer equivalent with an avatar/email trigger. `ChangePasswordDialog` resets
on close, rejects empty/mismatched input with toasts, calls `api.changePassword`, closes on success.

## Navigation data

`sidebar-items.ts` exports `NavBadge`, `NavSubItem`, `NavMainLinkItem`, `NavMainParentItem`,
`NavMainItem`, `NavGroup` and `sidebarItems` (groups 1 Functions, 2 System) with the existing ids,
titles, urls and Lucide icons.

## Preferences

- `theme.ts`: mode options light/dark/system, resolved union, preset options default/brutalist/
  soft-pop/tangerine with per-mode primary colors, value arrays and derived types. Generated markers
  stay.
- `layout.ts`: sidebar variant (sidebar/inset/floating), collapsible (icon/offcanvas), content
  layout (centered/full-width), navbar style (sticky/scroll); option, value and type exports.
- `preferences-config.ts`: value map, critical keys, defaults (light/default/geist/full-width/
  sticky/floating/icon), persistence map (all `client-cookie`), and the "layout-critical cannot use
  localStorage" typing.
- `preferences-storage.ts`: switch on persistence; cookie modes write a client cookie, localStorage
  writes storage, `none` is a no-op. Async signature retained.
- `layout-utils.ts` / `theme-utils.ts`: apply attributes/classes. Theme application toggles `dark`,
  disables transitions for one frame, sets `colorScheme`, resolves `system` via matchMedia and
  subscribes to system changes. Preset application sets `data-theme-preset`.
- `preferences-store.ts`: zustand vanilla store with all values, setters and `isSynced`.
- `preferences-provider.tsx`: creates one store from props, hydrates safe DOM values on mount, and
  keeps the resolved mode in sync (including media subscription) until unmount. `usePreferencesStore`
  throws outside the provider.
- Cookie key names equal preference keys; `sidebar_state` is managed by the UI library.

## i18n

- `config.ts`: locales en/ko/zh/es/ja, default `en`, native labels, cookie/storage key
  `kudeta_locale`, `isLocale` guard and env-only `resolveLocale()` (`NEXT_PUBLIC_LOCALE`, otherwise
  default).
- `locale-store.ts`: `useSyncExternalStore` over localStorage plus same-tab listeners; setter writes
  storage and a one-year cookie and notifies. Server snapshot is the build locale.
- `intl-runtime-provider.tsx`: bundles all five message files, chooses messages by active locale,
  mirrors `<html lang>` after mount, and supplies the resolved timezone to
  `NextIntlClientProvider`.
- `request.ts`: per-locale static import loaders returning `{locale, messages}` from
  `resolveLocale()` without dynamic request APIs.
- `datetime.ts`: BCP47 date locale from the stored locale, defaulting to the build locale during SSR.
- `config.test.ts`: locale list/labels, guard narrowing and env fallback.

## Fonts

`registry.ts` uses the local Geist variable fonts for every family (offline build) and exports
`fontRegistry`, `FontKey`, the joined `fontVars` and `fontOptions`.

## Hooks

- `use-current-user.ts`: returns a KUDETA operator fallback, replaced by `auth.getCurrentUser()`.
- `use-mobile.ts`: `useIsMobile` below 768px and `useIsTablet` below 1280px, both media-query driven,
  with `TABLET_BREAKPOINT` exported; measurement starts `undefined`.
- `use-lg.ts`: true at ≥1024px.
- `use-side-questions.ts`: `/btw` side-question client. State resets per parent, history merges by
  id/sequence ordered by ordinal, SSE reconnects while a request runs, accepted/failed drafts
  restore, clear/stop/cancel call the side API, and the returned surface matches the existing
  `SideQuestions` type. Failures surface as toasts.

## Auth routes and redirects

`(auth)/layout.tsx` passes children through. `(external)/page.tsx` redirects to
`/function/tasks`. `not-found.tsx` shows translated not-found copy and a button back to tasks.

`login/page.tsx`: redirects signed-in visitors (token synced to the cookie first); otherwise probes
`api.authStatus()` and replaces with `/setup` when uninitialized, surfacing backend failures.
Presents a split hero/form, fixed username `KUDETA`, password field, conditional TOTP field (shown
after `totpRequired`, allowing recovery codes), mandatory Terms checkbox unlocked only after the
terms dialog has been scrolled to the end, and error text. Successful login stores the token and
hard-replaces to `/function/tasks`. The terms dialog holds the eight articles, scroll progress text
and a disabled-until-read agree button.

`setup/page.tsx`: redirects to `/login` when initialized; on status failure treats the instance as
unconfirmable and offers retry rather than risking a password overwrite. Validates confirmation and
an 8-character minimum, calls `api.initPassword`, stores the token and replaces to `/function/tasks`.

## Dashboard (`dashboard/page.tsx`)

Polls in three independent lanes (tasks 5s with JSON signature dedupe; summary batch 5s; slow
system/traffic/assets 15s), preserving stale data on failures. Renders: five stat cards (tasks by
status, findings by severity, asset count, traffic/capture state, token total), a token panel with
old (activity) and new (`llm_usage`) sources, profile tabs, per-type bars, cache-hit rate and a
windowed stacked daily chart, an activity feed, recent findings, a five-row task table with status,
engine, goal progress, in-flight count and relative time, plus asset distribution, traffic status
bars/recent requests and system status with pending approvals. Helper formatters and color maps
stay equivalent.

## Chat (`chat/page.tsx`)

Left rail: new conversation, agent filter with counts, optional multi-select with select-all/
bulk-delete confirmation, pinned block, collapsible agent groups (persisted key
`kudeta.chat.collapsed-agents`), paged "load more", per-row rename (double-click, Enter/Escape),
pin, delete confirmation. `?c=<id>` restores selection; selection mirrors to the URL with
`replaceState`; `?approval=` switches to the loading/deleted state when appropriate.

Right pane: `DraftChat` creates the conversation lazily on first send or attachment upload (agent
defaults to `auto`, `chatUpload` scope `session`, dir `conv-<id>`) and hands text/attachments to
`ChatView`. `ChatView` loads the newest 200-step page, polls the incremental tail every second
while running, reverse-paginates on scroll near the top with scroll anchoring, sticks to bottom
only when already there, renders `Transcript`/`ApprovalExecutionFocus`, token totals and turns,
`/btw` interception, attachment chips, uploads, stop, LLM profile switching and the latest
`TodoWrite` popover. Both panes use `SideQuestionWorkspace`/`SideQuestionButton`.

## Acceptance

Spec-first rewrite complete; all named exports/props preserved; `npx tsc --noEmit` clean; scoped
vitest for `src/i18n` green; every listed file carries `// SPDX-License-Identifier: MIT`.
