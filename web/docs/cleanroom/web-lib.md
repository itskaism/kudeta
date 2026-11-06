# Clean-room spec: `src/lib` core

Scope: HTTP/stream client, auth persistence, shared types, status semantics, mock backend and small UI
utilities. Route components and server code are out of scope; their imports of this area are contracts.

Constraints:
- Every file starts with `// SPDX-License-Identifier: MIT`.
- Zero React rendering; client-only modules are marked `"use client"`.
- No new runtime dependencies. Exact public export names/signatures are preserved.
- Backend URLs and payload field names stay byte-compatible with the Go API.

## `api.ts`

`http<T>(path, init)`:
- `MOCK` short-circuits to `mockHandle(method, path, body)`.
- Prefixes `/api`, sends `Content-Type: application/json` only with a body, and `Authorization: Bearer`
  from `localStorage.kudeta_token` when present.
- 401: clear token + cookie, redirect to `/login` except for `/auth/login`; throw `Error` with
  `status = 401` and `totpRequired` from `totp_required`. JSON `error` is preferred, otherwise
  `"Unauthorized"`.
- Other non-OK: throw the trimmed JSON `error`, else `"<METHOD> <path>: <status>"`.
- 204 yields `undefined`; success parses JSON.

`sseUrl(path)`:
- Base: `NEXT_PUBLIC_SSE_BASE`, else dev browser origin with `:8787`, else same-origin.
- Append `?token=` (or `&token=`) with the encoded token.

`api` object preserves every endpoint method and response type from the current client. Collection
responses coerce backend `null` to `[]`; paginated list responses preserve `total`. Multipart and
blob endpoints (`workspaceUpload`, `workspaceDownload`, `chatUpload`, `skill upload`, exports,
evidence body download) bypass `http` only to stream bodies, but keep auth and error semantics.
`api.report` returns the mock Markdown report in mock mode. No retries, caching or transforms beyond
those declared.

## `auth.ts`

- Token key `kudeta_token`, cookie max-age 7 days, `SameSite=Lax`.
- `getToken` is SSR-safe; mock mode falls back to `"mock-demo"`.
- `getCurrentUser` decodes the JWT payload `sub` without signature verification and returns a display
  user, or `null` on malformed input.
- `setToken` / `clearToken` update localStorage and the mirror cookie.

## `types.ts`

Pure declarations and two constant exports. Preserve every exported name, literal union, optional
marker and comment that defines backend serialization. `FINDING_UNASSIGNED_ASSET = "__none__"`.
Exact object shapes are the wire contract; no runtime code.

## `status.ts`

- `Tone` union and `toneClasses` / `toneDot` records keep the existing Tailwind strings.
- Domain tables: intent, task, severity, finding, engine, goal, audit, node, delivery.
- `statusMeta(domain, key)` returns the mapped label/tone, else `{ label: key, tone: "neutral" }`.
- `StatusDomain` derives from the map keys.

## `utils.ts`

- `cn(...ClassValue)` = `twMerge(clsx(...))`.
- Capture-phase `pointerdown` records whether a Radix overlay was open; sheets read it to avoid
  closing when only a popover should dismiss.
- `copyText` uses the async clipboard in secure contexts, then a hidden-textarea `execCommand`
  fallback; true only on success.
- `getInitials` uppercases first letters of whitespace words, `"?"` for empty/non-string.
- `formatCurrency` delegates to `Intl.NumberFormat` with currency/locale/fraction overrides and
  `noDecimals`.

## Small client utilities

- `cookie.client`: set (default 7 days), read, delete; path `/`.
- `local-storage.client`: guarded get/set; write failures log only outside production.
- `chat-send-mode`: `useSyncExternalStore` over a localStorage key + same-tab listeners,
  `shouldSubmitOnKey` with IME guard, Enter/Shift+Enter default, Ctrl/Cmd+Enter option.
- `sort-preference`: persisted `{field,direction}` validated against allowed fields, hydrated after
  mount so SSR is stable.
- `chat-mentions`: kind catalog, active `@` detection, alias search, token encode/decode.
- `activity-merge`: dedupe by `seq`, last write wins, ascending order.
- `task-assets`: type/source labels with raw fallback.
- `company-scope`: IPv4/IPv6/CIDR/domain parsing, 1024-char cap, preserved-rule reuse, line-numbered
  errors and normalized values.

## `mock/enabled.ts`

`MOCK = process.env.NEXT_PUBLIC_MOCK === "1"`.

## `mock/data.ts`

Deterministic fixtures for every page: tasks, categories/templates, companies/assets, findings,
exploration graph/activity/sessions, tokens, traffic, audit, LLM, agents, MCP, skills, tools,
settings, intercept, conversations, coverage, workspace, commands, records. Export names are
consumed by `mock/handler`; derived values are computed from fixtures. Mutating routes clone on
module init so exports stay pristine.

## `mock/handler.ts`

- `mockHandle<T>(method, path, body)` delays ~120 ms, parses path/query/JSON, dispatches, and
  returns safe defaults for unmatched routes: `[]` for collections, `{}` otherwise, `{ ok: true }`
  for writes.
- Preserve all route semantics: auth shortcuts, task CRUD/control/archives/scopes/assets, findings
  and asset tree, traffic evidence, companies, coverage, workspace, stats, tokens, LLM, agents,
  conversations, tools, MCP, skills, visibility, intercept, and side questions.
- Errors are thrown as `Error` with the same messages; validation caps (100 batch ids, 4000 chars,
  pagination limits) stay intact.

## Tests

- `utils.test.ts`: initials and currency formatting, including fallbacks and locale.
- `status.test.ts`: tone mapping and neutral fallback.

## Acceptance

`npx tsc --noEmit` is clean for the tree; `npx vitest run src/lib` passes; all listed exports and
route behavior are intact; every file carries the SPDX MIT line.
