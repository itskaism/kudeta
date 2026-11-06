# db notify + side questions — spec (clean-room)

Behavior contract for `db/notification.go`, `db/notification_delivery.go` and
`db/side_questions.go`. The files are the persistence layer only: rendering,
HTTP transport and rate token buckets live in `server`/`notify`.

## Tables

- `notification_channels(id, name, kind, enabled default true, config jsonb,
  mode default 'realtime', filter jsonb, rate_per_min, created_at, updated_at)`
  with an `updated_at` trigger.
- `notification_events(id, kind, finding_id, snapshot jsonb, fanned_out default
  false, created_at)`; no FK to findings, so history survives finding deletion.
- `notification_deliveries(id, event_id → events cascade, channel_id → channels
  cascade, state default 'pending', attempts default 0, next_attempt_at default
  now(), last_error default '', batch_id, created_at, sent_at)`.
- `side_question_sessions(session_key pk, conversation_id / task_id /
  exploration_id / intent_id (cascading FKs, XOR conversation vs task),
  run_id, version, snapshot jsonb, generation default 0, memory jsonb default
  '{}')`.
- `side_question_requests(id pk, ordinal bigserial unique, session_key →
  sessions cascade, generation, client_id, question, answer default '', status
  check running|completed|failed|cancelled|interrupted, error default '', model
  jsonb, snapshot_at, created_at, sequence default 0, usage jsonb default '{}',
  context_info jsonb default '{}', unique(session_key,generation,client_id))`
  plus a partial unique index on running sessions.

## Notification invariants

1. `RecordNotificationEventTx` is the only notification write on the finding
   path: one blind insert, no reads, no filter matching. It runs inside a
   SAVEPOINT so a notification error is rolled back to that point, the outer
   transaction stays usable, the error is logged, and the function returns
   false. Callers must not fail the finding write because of it.
2. `notify.Match` never fails: malformed channel filters parse to the zero
   filter (deliver everything).
3. Disabling a channel also marks its `pending` and `sending` deliveries
   `skipped` with `last_error='channel disabled'`; re-enabling does not revive
   them.
4. Active state set is `pending`/`sending`; lease expiry is expressed only by
   `next_attempt_at`, never a separate column.
5. A claim increments `attempts` optimistically. Retry budget is
   `MaxNotifyAttempts = 3`; a deferral decrements the counter (floored at 0) so
   segmentation does not burn budget.
6. All list/dashboard reads sort deterministically; channel lists put enabled
   rows first then id.

## Channel API

- `NotificationChannel{ID,Name,Kind,Mode,Config,Filter,Enabled *bool,
  RatePerMin,CreatedAt,UpdatedAt}`; `IsEnabled()` treats nil as true.
- `ListNotificationChannels`: all rows, `ORDER BY enabled DESC, id`.
- `NotificationChannelByID`: `ErrNotificationChannelNotFound` on no row.
- `SaveNotificationChannel(c) (id, error)`: empty mode → realtime; nil
  config/filter → `{}`; negative rate → error; nil Enabled → true; `ID==0`
  inserts returning the id; otherwise updates every mutable column and reports
  `ErrNotificationChannelNotFound` when zero rows match. Explicit `0` rate is
  preserved (0 means unlimited; only the server fills defaults).
- `SetNotificationChannelEnabled(id, enabled)`: transactional; missing row →
  not-found; disabling additionally skips active deliveries.
- `DeleteNotificationChannel`: missing row → not-found; deliveries cascade,
  events stay.

## Events and fan-out

- `RecordNotificationEventTx(ctx, tx, kind, findingID, snap) bool`: marshal
  failure, savepoint failure, or insert failure → log and false (rolling back
  to the savepoint on insert failure); success releases the savepoint and
  returns true. The savepoint name is fixed (`notify_event`).
- `AddNotificationEvent(ctx, kind, findingID, snap) (id, error)`: standalone
  insert for call sites without a transaction; marshal error is wrapped.
- `FanOutPendingEvents(ctx, limit) (events, deliveries, err)`: `limit<=0` →
  200. One transaction: load enabled channels, select `NOT fanned_out` events
  `FOR UPDATE SKIP LOCKED` up to limit, parse each snapshot (parse failure is
  tolerated and the event just matches nothing), route through `notify.Match`,
  bulk-insert one delivery per (event, channel), mark every selected event
  `fanned_out=true` — including events that matched no channel — and commit.
  Returns the number of events consumed and deliveries created.
- Selected event kind overrides the snapshot's `Kind` field before matching.
- `NotificationAssetNames(ctx, ids)`: empty input → nil,nil. One `IN` query
  over assets; labels come from `assetDisplayName`; output follows first-seen
  input order, skips missing ids, duplicate ids and empty labels.
- `assetDisplayName` picks per type: domain for root_domain/subdomain, ip for
  ip, app_name then bundle_id for app, url then domain then ip for
  service/endpoint, otherwise the first non-blank of domain/ip/url/app_name.
  Blank values are trimmed; no placeholder is invented.

## Findings status

- `SetFindingStatusWithNotify` wraps `SetFindingStatusTx` in `WithEvidenceTx`.
- `SetFindingStatusTx` locks the finding (`FOR UPDATE`), reports
  `found=false` with no write when missing, performs no event when the status
  is unchanged (`changed=false`), otherwise updates the status and registers a
  `finding_status_changed` event whose snapshot carries the finding identity,
  task id, asset ids and from/to status. Event failure does not fail the
  update. Returns `(from, found, changed, notified, err)`.
- `NotificationStatsSnapshot`: counts channels, enabled channels, active,
  failed and sent-today deliveries, and the oldest active delivery's age in
  milliseconds (`0` when none).

## Delivery API

- `NotificationDelivery` includes the joined event snapshot, event kind,
  finding id and channel config plus display-only channel name/kind. Column
  list and join are fixed.
- `ClaimRealtimeDeliveries(channelID, limit, lease)`: no-op on `limit<=0`;
  claims due rows of an enabled realtime channel in `pending` or lease-expired
  `sending`, ordered by `next_attempt_at, id`, `FOR UPDATE OF dd SKIP LOCKED`.
- `DigestBatchDue(channelID, minAge)`: true iff an enabled channel has active
  rows and the oldest `created_at` is at least `minAge` old (SQL interval from
  seconds).
- `ClaimDigestBatch(channelID, limit, lease)`: no-op on `limit<=0`; clamps
  limit to `MaxDigestBatchSize=500`; same claim by ascending id; post-claim
  writes `batch_id=COALESCE(batch_id, min(id))` so retries keep the first batch
  id.
- `claimDeliveries`: transaction; select ids, no rows → commit/nil; set
  `state='sending'`, `attempts+1`, `next_attempt_at=now()+lease`; run optional
  post-claim; reload full joined rows; commit.
- `MarkDeliveriesSent`: empty ids no-op; set `sent`, `sent_at=now()`,
  `last_error=''`.
- `RescheduleDeliveries`: empty ids no-op; back to `pending` with delay and
  truncated error.
- `DeferDeliveries`: empty ids no-op; back to `pending`, decrement attempts
  floored at 0, due now, truncated reason.
- `FailDeliveries`: empty ids no-op; `failed` plus truncated error.
- `RetryNotificationDelivery`: only from `pending`/`failed`/`skipped`; reset to
  pending, attempts 0, due now, clear error; no match → error.
- `ListNotificationDeliveries(filter,page,pageSize)`: page `<1` → 1; pageSize
  outside 1..200 → 50. Count then page newest-first by id; filter matches
  channel, state and event kind. Returns rows and the unpaged total.
- `truncateNotifyError`: max 500 bytes, backs up to a UTF-8 start byte, appends
  `…`.
- `placeholders(start, ids)` produces `$n,…` and the matching args.

## Side questions

Errors: `ErrSideBusy` (a running request exists in the session) and
`ErrSideParentGone` (parent deleted/archived). Parent key comes from
`sidequestion.Parent.Key()`. Zero foreign-key ids are stored as NULL.

- `lockSideParent`: `FOR SHARE` on the conversation, or on the live,
  non-deleted/non-archived task and (when set) a non-stopped intent. No row →
  `ErrSideParentGone`.
- `SaveSideSnapshot`: lock parent, upsert session keyed by session_key only
  when `(run_id,version)` is newer, snapshot bytes pass `jsonbClean`, commit.
  Deleted/archived parent is not resurrected.
- `SideSnapshot`: missing row → `(nil,nil)`.
- `ExistingSideRequest(key, client)`: request for the session's current
  generation and client; missing → `(nil,nil)`.
- `SideRequest(id)`: missing → `(nil,nil)`.
- `CurrentSideRequest(key)`: the running request, or nil.
- `SideHistory(key, before, limit)`: newest-first page; `before==0` means from
  the top; scan errors abort.
- `SideReplay(key)`: the newest 20 completed exchanges, reversed to ascending
  order.
- `StartSideRequest(snapshot, clientID, question)`: lock parent and session
  generation `FOR UPDATE`; an existing (session, generation, client) row is
  idempotent — same question returns it with `created=false`, different
  question errors; a running row → `ErrSideBusy`; otherwise insert a `running`
  request with a UUID, the snapshot model and capture time, returning it with
  `created=true`.
- `UpdateSideRequest(e) (ok, error)`: conditional update only while the row is
  `running`, its sequence is lower than `e.Sequence`, and its session
  generation still exists; returns whether one row updated.
- `ClearSideHistory`: bump the session generation, reset `memory='{}'`, delete
  all requests, one transaction.
- `SideMemory(e)`: session memory for the request's live generation and
  running status; missing is an error.
- `SideReplayPage(e, after)`: up to 20 completed exchanges of the request's
  generation with ordinal above `after` and below the request's ordinal,
  ascending.
- `SaveSideMemory(e, memory)`: update the session memory only when the
  generation matches and the request is still running; zero rows →
  `ErrSideParentGone`.
- `InterruptSideRequests`: mark every `running` request `interrupted`, set a
  restart error, bump sequence.

## Testing

PostgreSQL-backed cases skip when no DSN is configured. Assertions cover
savepoint recovery, filter routing/idempotent fan-out, lease/mode/disable
claiming, digest due/batch stability, state transitions, history paging,
status-change emission, stats, channel CRUD/cascade, side idempotency, busy
handling, paging/replay windows, clear races, legacy rows without new columns,
archive-before-v3 compatibility and parent deletion.
