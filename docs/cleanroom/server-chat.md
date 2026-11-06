# server-chat — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests, its database API and
its call sites in `agent/`, `db/`, `intercept/` and `sidequestion/`. The
implementation follows this document; package names and helper signatures shared
with other server files are fixed.

Scope: conversation threads and their agent turns, chat attachment uploads,
`@[...]` record mentions, command/LLM-record listings, and the side-question HTTP
channel. All handlers live in package `server` and use `s.pg(w)` (missing DB →
503) unless stated otherwise. Error strings are the `zz_i18n_consts.go`
constants named below.

## Invariants

- A conversation is a thread bound to an agent key, not a task. One turn may run
  per conversation; the map key is `convBusyKey(id) == "conv-<id>"`.
- `chatBusy`, `chatCancel`, `triggerQ`, `triggerActive` and `triggerCfg` are
  guarded by `chatMu` / `queueMu` respectively and use the maps allocated by
  `New`.
- Every request body is decoded through `decodeConversationRequest`, which caps
  the body at 64 KiB and writes 413 + `convErrRequestTooLarge` on overflow, or
  400 + the decoder error otherwise.
- Request text is stored trimmed. Rune caps are enforced after trimming.
- All persisted activity and transcript text is `db.Activity`; the client polls
  the conversation activity stream, there is no per-conversation SSE channel.

## Conversation CRUD

`conversationListItem` embeds `*db.Conversation` and adds `running` from
`chatBusy` (read under `chatMu`).

- `GET /api/conversations` — database order (pinned first, then recently
  updated); `{"conversations": [...]}`.
- `POST /api/conversations` — JSON `{agent_key, title, llm_profile_id?}`.
  Trimmed `agent_key` is required, at most 120 runes and must resolve through
  `GetAgentByKey`; unknown agent → 404 `convErrAgentNotFound`. A profile must
  pass `loadProfileConfig` or 400 `convErrLLMProfile`. Blank title becomes
  `convDefaultTitle`; over 200 runes → 400 `convErrTitleTooLong`. Returns the
  created conversation.
- `PATCH /api/conversations/{id}` — JSON `{title?, pinned?}`; at least one field
  required (`convErrTitleOrPinned`). Trimmed title must be non-empty
  (`convErrTitleEmpty`) and at most 200 runes. Applies
  `db.ConversationPatch`; a missing row after update → 404. Returns the updated
  row. Re-pinning keeps the original `pinned_at`.
- `PATCH /api/conversations/{id}/profile` — JSON `{llm_profile_id}`; null clears
  the override. Profile validity as above. Returns `{"ok": true}`.
- `DELETE /api/conversations/{id}` — cancels that conversation's running turn
  and its side questions, deletes the row, returns `{"deleted": id}`.
- `POST /api/conversations/delete/batch` — JSON `{ids}`. Positive ids only,
  duplicates collapsed, 1–100 unique ids (`convErrIDsCount`). Cancels each
  conversation's run and side questions, deletes present rows in one statement,
  and answers `{"items":[{id, ok, error?}]}` in input order; absent ids carry
  `"conversation not found"`.

`convByID` resolves `{id}`: bad id → 400 `convErrBadConvID`, absent row → 404
`"conversation not found"`. Every `/api/conversations/{id}` handler starts with
it.

## Messages, polling and stop

- `GET /api/conversations/{id}/messages`
  - `?since=N`: incremental ascending tail after N with a minimum limit of 1000;
    returns `{items, cursor, running, hasMore:false}`.
  - otherwise `?before=N` (0 = newest): reverse history page of `?limit`
    (default 200); returns the page, cursor = last returned id (or `before` when
    empty), `running`, and `hasMore` from the database. Items are mapped through
    `activityDTOs`.
- `GET /api/conversations/{id}/messages/{seq}` — full lazy detail blob
  `{"detail": ...}`; bad seq → 400 `"bad seq"`.
- `POST /api/conversations/{id}/stop` — no registered cancel → 200
  `{"status":"idle"}`; else cancel with `agent.AbortChatStoppedByUser` and 200
  `{"status":"stopping"}`.
- `POST /api/conversations/{id}/messages` — JSON `{message, attachments?}`.
  Trimmed message plus at least one attachment is required
  (`convErrMessageEmpty`). Mentions are expanded first (see below). The
  conversation's resolved chat agent must exist, else 503 with
  `chatUnavailableReason()`. A second in-flight turn → 409 `convErrBusy`.

  On acceptance: append the human `kind="user"` activity. Summary is
  `firstLine(msg, 200)`. With attachments, detail is `{text, attachments}` JSON;
  otherwise detail is the full text. A default/empty title is auto-replaced by
  `firstLine(msg, 40)` (or `convAttachmentTitle` when that is empty). The row is
  touched. Absolute attachment paths under `s.m.dir/sessions/<busyKey>` are
  appended by `composeAgentMessage`, the turn is started in the background, and
  the handler answers 202 `{"status":"accepted"}`.

## Turn execution

`runConversation` builds a cancellable context (registered in `chatCancel`
before returning, so an immediate stop/delete cannot race), optionally adds
`intercept.WithReviewContext(..., BackgroundUserMessage, text)` for a human
turn, and starts `runConversationTurn` in a goroutine. `runConversationSync`
runs the same turn inline for the trigger drain loop.

`runConversationTurn` always clears `chatBusy`/`chatCancel`. For the finding
retest agent key, the first pending retest is read without the run context,
started, and sealed on exit (`completed`, or `stopped` with
`convRetestStoppedOrClosed` when the context ended); a read failure seals the
pending row with `convRetestStatusReadFailed`. The chat agent comes from
`resolveChatAgent`; max turns / duration and web-search come from the agent
record. `Chat` steps are appended as they are emitted. A genuine error (context
not cancelled) appends one error text using
`transcriptErrorSummary("", err.Error())` and leaves the status failed; success
is completed. The conversation is touched at the end.

## Trigger queue (P3)

`triggeredRun`, `triggerBehavior` and the queue maps are shared with the
scheduler. `StartTriggeredRun` reads the agent policy before locking, appends
the fire, pumps under `queueMu`. `pumpLocked` stops when `s.ctx` is done; the
limit is 1 for `serial` and `maxParallel` (`<=0` = unlimited) for `parallel`.
Each goroutine runs the fire, decrements the active count, re-pumps, and drops
idle map entries.

`nextTriggerRun`: parallel or merge `none` pops only the head; `all` drains the
whole queue into `mergeAllRuns`; `by_task` merges the head plus later mergeable
same-task fires into `mergeTriggeredRuns`, leaving others in order. A
non-mergeable/zero-task head pops alone.

`taskContextHeader` is empty without desc/goal; otherwise
`[Task #<id> <desc200>]` plus ` (goal: <goal500>)` when a goal exists.
`finalTriggerMessage` prepends that header plus newline. Merged runs clear
desc/goal and embed each task header once: `mergeTriggeredRuns` numbers its
events under one task; `mergeAllRuns` groups interleaved tasks in first-seen
task order and numbers all events. Both title the generated conversation.
`runTriggeredRun` creates the conversation, records the human turn, marks busy
and runs synchronously; a panic is logged rather than killing the drain.

`firstLine` trims, keeps text before the first CR/LF, and truncates to the rune
cap with `…`.

## Uploads

`POST /api/chat/upload?scope=task|session|staging&id=<id>`; multipart field
`file` (repeatable), 128 MiB request cap.

- Unknown scope → 400 `errChatUploadScopeInvalid`; id must match
  `^[A-Za-z0-9_-]+$` → otherwise 400 `errChatUploadBadID`.
- `task` additionally requires a live task (404) and the delete barrier (409
  `errChatUploadTaskDeleting`), releasing the inflight slot on return.
- Directory is `<workDir>/{tasks|sessions|drafts}/<id>/uploads`, created 0755;
  failure → 500 `errChatUploadMkdir + err`.
- Multipart parse failure → 400 `errChatUploadParse + err`; no files → 400
  `errChatUploadNoFile`.
- Each part's base name is kept if valid. `uniqueUploadPath` adds `-1`, `-2`, …
  before the extension instead of clobbering. Save failure → 500
  `errChatUploadSaveFailed + err`.
- Response `{"attachments":[{name, path:"uploads/<base>", size, abs}]}`.

`chatAttachment` is `{name, path, size, abs?}`. `composeAgentMessage` appends a
labelled absolute-path manifest plus `humanBytes` sizes. `humanBytes` renders
B/KB/MB with one decimal above 1024. `userActivityWithAttachments` produces the
user activity described above.

## Mentions

Wire tokens are `@[<label>#<id>[ <display>]]`; labels accept both the Chinese
tokens and `finding|asset|company|endpoint|IP|app|domain|subdomain|service`.
`chatMentionKinds` canonicalizes them (`IP`→`ip`, `domain`→`root_domain`).
`chatMentionKindLabel` supplies Korean display labels.

- `parseChatMentions` collects unique `kind:id` refs; id must parse and be > 0
  (`errChatMentionBadID`); more than 10 refs → `errChatMentionTooMany`.
- `GET /api/chat/mentions?kind=&q=` rejects an unknown non-empty kind or a query
  over 200 runes (400 `errChatMentionBadSearch`), then returns the DB page.
  `db.ErrInvalidChatMentionCursor` → 400; other errors → 500.
- `prepareChatMentionMessage` runs `composeChatMentionMessage` and maps input
  errors to 400, other errors to 500.
- `composeChatMentionMessage`: no refs → message unchanged. A missing DB →
  `errChatMentionDataUnavail`. Otherwise appends a snapshot preamble, then for
  each ref a `kind #id:` JSON record: findings include assets; companies include
  scope; assets include the asset and its company; a non-asset kind whose asset
  type differs is not found. A nil record → `errChatMentionNotFoundFmt` with the
  Korean label. JSON strings over 16000 runes and arrays over 100 entries are
  truncated with visible markers by `boundChatMentionValue`; whole output over
  384 KiB → `errChatMentionTooLarge`.

## Side questions

`initSideQuestions` allocates `sideQuestionState`, reads
`KUDETA_BTW_MAX_OUTPUT_TOKENS` (256–32768), marks persisted running requests
interrupted, and installs a publisher that keeps only newer `(run_id, version)`
snapshots per parent key as `latest` + `pending`. A 250 ms goroutine flushes
`pending` through `SaveSideSnapshot`; `ErrSideParentGone` and success clear the
matching latest entry, other failures requeue only if still newer. Flush holds
`commands` for the whole batch.

`sideSnapshot` returns the in-memory latest or the stored snapshot.
`cancelSideWhere` cancels matching runs and returns their done channels.
`drainTaskSideQuestions` holds the admission barrier, cancels task sides, waits,
flushes, and reports `sideErrCtxNotSaved` if anything is still pending.
`cancelWorkerSide` does the same for one intent.

`sideModel` hashes the profile-relevant config into `Identity`; `bindSideProvider`
wraps a provider with that identity. `sideProvider` rejects a deleted/changed
profile (`sideErrModelConfigChanged`) and returns the cached or global provider.

Routes: GET/POST/DELETE on `/api/conversations/{id}/side-questions`,
`/api/tasks/{id}/chat/side-questions`, `/api/tasks/{id}/intents/{iid}/side-questions`;
`GET /api/side-questions/{requestID}/events`; `POST .../cancel`.

`sideParent` requires the side service and DB (503
`sideErrServiceUnavailable`); validates the conversation or live, non-deleting
task and non-stopped intent.

- DELETE cancels the session's runs and clears history (`{"cleared":true}`).
- GET returns the newest 20 history items, current running request, next cursor
  and snapshot metadata `{captured_at, model, available, reason}`.
- POST requires a 1–4000 rune question and valid request id
  (`sideErrBadQuestion`), a non-deleting task, and idempotency per client id
  (same question → 200 replay; different → `sideErrRequestIDReused`). No
  snapshot → `sideErrNoSnapshot`; invalid provider → 409; one run per key
  (`db.ErrSideBusy`) and four globally (`sideErrConcurrencyLimit`). Mentions are
  expanded, the snapshot saved, admission performed, and the request answered
  202 while a goroutine answers it. A deadline of 120 s yields
  `sideErrAnswerTimeout`; cancellation yields `sideErrAnswerStopped` (partial
  answer and usage are persisted). Answers persist at most every 250 ms or on
  phase change, with three final attempts.
- `sideEvents` is `text/event-stream`: cumulative snapshot frames every 250 ms
  while running, keepalives every 15 s, `event: cleared` when the row vanished.

## Commands and LLM records

- `GET /api/commands` — `page`, `size` (defaults 0/50), `q`, `task` (lenient
  int64 filter) → `{commands,total}`.
- `GET /api/commands/stats` — same filters → `{stats}` (empty on no DB).
- `GET /api/llm/records` — model/session/task filters → `{records,total}`.
- `GET /api/llm/records/by-model` — required task → `{models}` (empty on no DB).
- `GET /api/tokens/usage` — `days` (default 365) → `{by_profile,daily}`.
- `GET /api/llm/records/tasks` → `{tasks}`.
- `DELETE /api/llm/records` — required task → `{deleted}`.
- `GET /api/llm/records/{id}` — numeric id, else 400; absent row → 404.
