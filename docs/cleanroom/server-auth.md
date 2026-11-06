# server auth + ask-operator — clean-room behavior spec

Status: spec written 2026-11-01 from observed behavior and call sites;
implementation is authored against it and every file carries
`SPDX-License-Identifier: MIT`. The product has one admin account, `KUDETA`.
This slice owns first-run setup, login, password change, JWT issue/verify, the
failed-attempt limiter, the exposure warning, the auth middleware, and
`ask_operator`, which pauses an intent for a human answer.

## Scope

`auth.go` is all of the above but the tool; `ask_operator.go` is the tool and
its screenshot staging. Tests: `auth_test.go` (policy table), `auth_setup_test.go`
(DB-less contract), `auth_init_db_test.go` (DB rig and flows),
`auth_harden_sync_test.go` (fail-closed, byte cap, env bootstrap),
`auth_localized_test.go` (Korean messages), `ask_operator_test.go` (staging,
activity shape, description).

Fixed identifiers (tests, `server.go`, `auth_totp.go` and `docs/KUDETA.md` depend on them): `authPassKey`, `authErr*`, `validatePassword`, `loadOrCreateJWTKey`, `randomToken`, `appClaims`, `uaFingerprint`, `signJWT`, `verifyJWT`, `signingKey`, `readPassHash`, `passHashCacheTTL`, `cachedPassHash`, `setPassHash`, `reloadPassHash`, `verifyToken`, `bootstrapAuth`, `currentSetupToken`, `checkSetupToken`, `clearSetupToken`, `limiter`, `authLimiter`, `authAttempts`, `newAuthLimiter`, `allow`, `fail`, `reset`, `clientKey`, `clientLogID`, `isLoopbackAddr`, `WarnIfExposed`, `extractToken`, `requireAuth`, `authStatus`, `authInit`, `authChangePassword`, `authLogin`, `toolAskOperator`, `stageAskOperatorImage`, `askOperatorMaxImage`, `askOperatorImageExt`. Test-visible constants: `jwtKeyFilename`, `jwtTTL`, `keyChars`, `setupTokenEnv`, `adminPasswordEnv`, `minPasswordLen`, `maxPasswordBytes`, `setupTokenLen`, `authFreeFailures`, `authFailureWindow`, `authCooldownBase`, `authCooldownMax`, `authLimiterMaxItems`.

## User-facing messages

All handler errors are the following Korean constants, defined as one `const`
block of plain string literals in `auth.go` (the catalog test parses those
literals; every value already has en/zh/es/ja translations in
`server/errmsg_catalog.go`):

`authErrUnauthorized`, `authErrTokenInvalid`, `authErrPasswordAlreadySet`,
`authErrPasswordEmpty`, `authErrPasswordTooShort`, `authErrPasswordTooLong`,
`authErrNewPasswordEmpty`, `authErrPasswordHash`, `authErrSaveFailedPrefix`,
`authErrTokenGen`, `authErrBadRequest`, `authErrPasswordNotInit`,
`authErrCurrentPasswordWrong`, `authErrBadCredential`,
`authErrSetupTokenInvalid`, `authErrTooManyAttempts`, `authErrTOTPRequired`,
`authErrDataSourceUnavailable`.

The text is exactly the current Korean text; do not retranslate. Errors are
written with `writeErr(w, code, msg)` from `server.go`; `s.pg(w)` is the DB
accessor that writes its own 503 and returns nil when PostgreSQL is not
connected (handlers then return immediately). Bodies are decoded with
`decode(r, &req)` from `server_mgmt.go`.

## Password policy

`validatePassword(pw)` returns `""` when valid, else `authErrPasswordTooShort`
when fewer than `minPasswordLen` (8) runes, or `authErrPasswordTooLong` when
longer than `maxPasswordBytes` (72 bytes, bcrypt's hard cap). Runes are counted
with `utf8.RuneCountInString`, bytes with `len`. Handlers reject an empty
password with their own message before calling it.

## JWT key file

`loadOrCreateJWTKey(keyDir, dataDir)` uses `filepath.Join(keyDir,
jwtKeyFilename)`. `keyDir` is the project base dir, deliberately outside the
browsable workspace; the legacy location `dataDir/jwt.key` is migrated once:
if the new file is absent and the legacy file reads, write it at the new path
`0o600`, remove the legacy file and log the move (translated with `logT`).
A file whose trimmed content is at least 32 characters is returned trimmed;
otherwise a fresh `randomToken(32)` key is generated, written `0600` and logged.
Read/write failures are wrapped and returned.

`randomToken(n)` builds a `[]byte` of length n, choosing each byte from
`keyChars` (alphanumerics) with `crypto/rand.Int(rand.Reader, …)`; it returns
the rand error unchanged.

## Tokens, claims and signing key

`appClaims` embeds `jwt.RegisteredClaims` and adds `UA string
\`json:"ua,omitempty"\``. `uaFingerprint(ua)` is `""` for an empty UA, else the
first 16 hex characters of `sha256("kudeta-ua:" + ua)`.

`signJWT(key, ua ...string)` issues an HS256 token with subject `KUDETA`,
`IssuedAt` now and `ExpiresAt` now + `jwtTTL` (7 days). The first optional UA,
when passed, is stored as its fingerprint; with no UA the token is unbound.
`verifyJWT(tokenStr, key, ua ...string)` parses with `appClaims`, requires an
HMAC signing method and a valid registered-claim set, and — when a UA was
passed and the claim is non-empty — requires the claim to equal
`uaFingerprint(ua[0])`. An empty claim verifies an unbound token. Any parse
error or invalid token is false.

`(s *Server).signingKey(hash)` returns `s.jwtKey` when the hash is empty, else
`HMAC-SHA256(s.jwtKey, hash)`. Every password write therefore revokes earlier
tokens. `readPassHash()` returns `""` with nil error when `s.m` or `s.m.pg` is
nil; otherwise it returns `GetSetting(authPassKey)`'s value, mapping any read
error to the returned error (never folded into `""`).

## Password-hash cache (fail-closed)

`passHashCacheTTL` is a mutable package `var`, 2 seconds. The cache fields are
`passHash`, `passHashLoaded` and `passHashAt` under `authMu`. `setPassHash`
stores all three. `cachedPassHash` returns the cached value only while loaded
and younger than the TTL, else calls `reloadPassHash`. `reloadPassHash` reads
with `readPassHash`, leaves the cache untouched on error, and on success
refreshes and returns it.

`verifyToken(tok, ua...)` is false for an empty token and for a cache-read
error. It tries `verifyJWT` with the current key; on failure it calls
`reloadPassHash` and, if that succeeds with a different hash, retries once.
A cache read error is never treated as "no password set".

`bootstrapAuth()` returns without touching state when there is no DB. It
reloads the hash; a read error logs and returns (no env init, no token). With a
hash present it returns. With no hash and a non-empty `KUDETA_ADMIN_PASSWORD`
value it enforces the same policy, hashes with `bcrypt.DefaultCost` and claims
the password with `InsertSettingIfAbsent`. An `inserted=false` result means a
concurrent instance won: reload and return. On success it caches the hash and
logs. A missing, short or over-long env value logs a reason and falls through to
`currentSetupToken()`.

## Setup token

`currentSetupToken()` returns the in-memory token under `authMu`, generating
once: a trimmed, non-empty `KUDETA_SETUP_TOKEN` is used verbatim and only
mentioned in the log, otherwise `randomToken(setupTokenLen)` (32) is generated
and printed with instructions. A rand failure logs and returns `""` (not
cached). `checkSetupToken` trims the presented value and compares it with
`subtle.ConstantTimeCompare`; an empty expected token never matches.
`clearSetupToken` empties it. `authStatus` calls `currentSetupToken()` while the
stored hash is empty so the console has a token.

## Failed-attempt limiter

`(s *Server).limiter()` lazily allocates `newAuthLimiter()` under `authMu`.
`authLimiter.now` is `time.Now` (tests replace it), `clients` maps a client key
to `*authAttempts{fails, last, until}`; the mutex guards everything.

`allow(key)` is true for unknown clients; records older than
`authFailureWindow` (10 minutes) are deleted and allowed; otherwise true only
when now is not before `until`. `fail(key)` starts a fresh record when absent
or stale (clearing the whole map first if it holds `authLimiterMaxItems` =
10000), increments `fails`, sets `last`, and from the
`authFreeFailures` (5)th failure onward sets `until = now + min(authCooldownBase
<< extra, authCooldownMax)` with base 30 s and cap 10 min. `reset` deletes.
A shift overflow or non-positive cooldown clamps to the cap.

## Client identity, loopback and exposure

`clientKey` is the TCP peer host from `net.SplitHostPort(r.RemoteAddr)`; on
split failure the raw `RemoteAddr`. `X-Forwarded-For` is client-controlled and
must not key the limiter. `clientLogID` returns `RemoteAddr` plus
`" (X-Forwarded-For: " + header + ")"` when the header is present.

`isLoopbackAddr(addr)` is true for host `localhost`, and for an IP that parses
and `IsLoopback()`; false for an empty host (all interfaces), malformed hosts
and non-loopback IPs. `WarnIfExposed(addr)` returns silently without a DB or on
a loopback address; otherwise it warns only when the cached hash is empty *and*
its read succeeded.

## Token extraction and middleware

`extractToken` checks, in order, `Authorization: Bearer ` (trimmed prefix),
cookie `kudeta_token` with a non-empty value, then query parameter `token`.

`requireAuth(h)` serves paths prefixed `/api/auth/` and exactly `/api/health`
without checking. Otherwise a missing token is `401 authErrUnauthorized`, an
invalid one `401 authErrTokenInvalid` (verified with the request User-Agent),
and only then is `h` served.

## Handlers

All four start with `pg := s.pg(w); if pg == nil { return }`.

`authStatus` (GET): reads `authPassKey` from `pg`; a read error is 503
`authErrDataSourceUnavailable` (never `initialized:false`). It caches the hash,
issues the setup token when the hash is empty, and always answers 200 with
`{"initialized": hash != "", "setup_token_required": hash == ""}`.

`authInit` (POST): limiter `allow` else 429. Decode
`{password, setup_token}` (400 `authErrBadRequest`). Under `initMu`, re-read the
hash (503 on error) and cache it; a present hash is 403
`authErrPasswordAlreadySet`. A wrong setup token is 403
`authErrSetupTokenInvalid`, counts one `fail`, logs with `clientLogID`. Then
empty password 400 `authErrPasswordEmpty`, then `validatePassword`. Hash with
bcrypt (500 `authErrPasswordHash`). `InsertSettingIfAbsent`; error is 500
`trMsg(authErrSaveFailedPrefix)+err.Error()`; `inserted=false` is 403 already
set. On success cache, clear the setup token, `reset` the limiter, sign an
unbound token (500 `authErrTokenGen`), log, and return 200 `{"token": tok}`.

`authChangePassword` (POST): `verifyToken(extractToken(r), r.UserAgent())` else
401 `authErrUnauthorized`; limiter else 429. Decode `{old_password,
new_password}` (400 bad request). Empty new password 400
`authErrNewPasswordEmpty`, then `validatePassword`. Read the hash (503 on
error); missing/empty is 403 `authErrPasswordNotInit`. Compare the old password
with bcrypt; a mismatch is 401 `authErrCurrentPasswordWrong`, one `fail`, and a
log. Hash the new password, `SetSetting` (500 save prefix + error), cache,
reset the limiter, sign an unbound token, log the invalidation, and answer 200
`{"ok": true, "token": tok}`.

`authLogin` (POST): limiter else 429. Decode `{username, password, totp}` (400).
Read the hash (503 on error); missing/empty is 403 `authErrPasswordNotInit`.
Always run `bcrypt.CompareHashAndPassword`; username must be exactly `KUDETA`
and the comparison must pass, else 401 `authErrBadCredential` with one `fail`
and a log. `checkSecondFactor(pg, totp)` from `auth_totp.go`: an error is 503
data source unavailable, a false answer is 401
`{"error": authErrTOTPRequired, "totp_required": true}` plus one `fail`. On
success cache the hash, reset the limiter, sign the token bound to
`r.UserAgent()`, and answer 200 `{"token": tok}`.

## ask_operator

`toolAskOperator` builds a tool through `wrTool("ask_operator", description,
schema, run)`.

The description states it asks the human operator for input the agent cannot
get itself (captcha, OTP, 2FA, decision, operator-only action), that the
question and optional screenshot appear in the intent chat and the intent
pauses until the reply resumes it. It must contain the literals
`copy-pastable` and `do not retry or work around`: when the block is
environmental, the agent gives one copy-pastable command for the operator's own
terminal and what to paste back instead of retrying.

Schema: object with required `question` (string) and optional `image_path`
(string), both described.

Run: unmarshal `{question, image_path}`; a trimmed empty question is
`actool.Errorf("Error: question is required")`. `agent.RunInfoFrom(ctx)` must
carry non-zero TaskID and IntentID, else an error saying the tool is only usable
in a worker intent run. Resolve the task by decimal TaskID with
`s.m.ResolveTask`; nil is `"Error: task not found"`. Stage the screenshot with
`s.m.dir`; its error is returned as `"Error: " + err`. Emit a user activity via
`userActivityWithAttachments("worker", text, att)`, text
`"OPERATOR INPUT REQUESTED: " + question + " (this intent is pausing; reply
here to resume it with your answer)"`, with `NodeID` set to the intent id, and
emit through `s.engine.emitActivity`. Pause with
`s.applyIntentControl(context.Background(), t, ri.IntentID, "pause",
firstLine(q, 120), "")` — the detached context is required because the pause
cancels the run — and return `"Error: question delivered but pausing the intent
failed: " + err`. Success text says the question was delivered, the intent is
pausing, and the agent should record facts and stop.

`stageAskOperatorImage(dataDir, taskID, src)` returns nil for an empty trimmed
src. The extension (lower-cased) must be in `askOperatorImageExt` (png, jpg,
jpeg, webp, gif) else `image_path must be a png/jpg/jpeg/webp/gif file, got
"<base>"`. The file must stat and be at most `askOperatorMaxImage` (10 MiB;
error `image too large (<humanBytes>, max 10MB)`). Copy it to
`<dataDir>/tasks/<taskID>/uploads/ask-operator-<unix seconds><ext>` (dirs
`0o755`, stamp `time.Now().Unix()`) and return one `chatAttachment{Name: name,
Path: "uploads/"+name, Size: st.Size()}`.

## Operator RBAC

`operators` (id, unique username, password hash, role `admin|operator`,
`totp_secret`, `totp_recovery`, disabled, created_at) replaced the single global
account. `api_tokens` (id, operator_id cascade, name, unique SHA-256 hash, role,
last_used, created_at) carries machine credentials. `ensureOperatorSchema` in
`db/operators.go` creates both idempotently and copies `auth.password_hash` into
a KUDETA admin row; `bootstrapAuth` and every password write keep that row in
step so `reset-password.sh` still applies to KUDETA. Login resolves operators and
rejects disabled accounts with `errAccountDisabled`. JWTs carry `sub` (username)
and `role`; `requireAuth` loads the row, verifies the hash-bound signature
(KUDETA may also hold a raw file-key token), attaches the identity and returns
403 for non-admins on `/api/operators`, `/api/settings`, `/api/llm`, `/api/mcp`,
`/api/notify`, `/api/agents`, `/api/tools` and `/api/update`. An API token
authenticates as its operator with `min(operator.role, token.role)` and touches
`last_used` at most once a minute; revocation deletes the row. `POST /api/tasks`
is wrapped by `createTaskAttributed`, which stores `tasks.created_by` and appends
an `audit` activity worker=username. Token endpoints live under
`/api/auth/tokens` (own tokens; admins may pass `operator_id`), operator CRUD
under `/api/operators` (admin). The last enabled admin cannot be demoted or
deleted and an operator cannot delete itself.

## Tests

Re-authored against this spec. The DB rig (`authTestRig`, `newAuthTestRig`,
`do`, `expect`, fields `s`/`h`) and `assertKoreanError` stay because
`auth_totp_test.go` embeds the former; DB tests skip when `db.DSN()` fails.
Coverage includes: a rejected init stores nothing, the bcrypt cap is a 400, and
an outside reset revokes tokens after the cache TTL.
