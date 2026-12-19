# Kudeta: what this repository is

Kudeta is an autonomous offensive-security rig for authorized engagements. It
takes a blackhat posture, keeps traffic quiet where it can, and writes findings
as evidence rather than prose. The module path is `github.com/itskaism/kudeta`.

The codebase began from ARTEX by Autumn-27. It is licensed AGPL-3.0-or-later:
run it, host it, sell a service on it. If you modify it and expose that version
to users over a network, publish the source. No registration, no subscription,
no field-of-use limit.

## Assembled controls

| Control | Where | What it prevents |
|---|---|---|
| Authorized target boundary | `scope/`, `egress/`, `server/execution_boundary.go` | HTTP(S) destinations, every resolved IP and redirect are checked; connections use the admitted numeric IP, not a second DNS lookup |
| Isolated executors | `deploy/opsec/opsec-bash`, `cmd/kudeta-files`, `agent/session_boundary.go` | private mount/PID/network namespaces; no raw-shell fallback or SDK-added unwrapped executors |
| Engagement ownership | `server/task_authorization.go`, `server/operators.go` | operators can access only their own tasks, credentials, source tasks and task-scoped streams/exports; legacy ownerless tasks and global data are admin-only |
| Untrusted content fence | `agent/untrusted.go` | frames external page, terminal and file content as untrusted data; authorization does not rely on that framing |
| TOTP second factor | `server/auth_totp.go` | a stolen password alone; enrolment is two-step, recovery codes are single-use, disabling needs the password |
| Session binding | `server/auth.go` (`appClaims.UA`, hash-bound signing key) | replaying a copied cookie from another browser; a password change already kills every token |
| Fail-closed auth reads | `server/auth.go` | a DB blip opening the first-run init door |
| CORS allowlist + loopback bind | `server/server.go`, `compose` | any visited page POSTing to `/api/auth/init` |
| Intercept policy + LLM judge | `guard/`, `intercept/`, `server/intercept*` | destructive commands; rules are data, the judge is advisory, the timeout policy is explicit |
| Evidence-bound findings | `evidence/`, `agent/finding_*` | "the model said so": SHA-256 snapshot per request/response, version CAS, reporter separated from finder, retester lifecycle |
| Cost ledger + task concurrency cap | `llmrec/`, `server/llmrec*`, `server/engine_timeout.go` | runaway spend and a task herd |
| Detection export | `detections/` | findings without a blue-team artifact: Sigma, Suricata, ATT&CK layer, MISP indicators, triage script |
| Arsenal pipeline verdicts | `deploy/arsenal/` | required failures cannot become a clean result; deterministic candidate records carry source/output hashes, parser version and producing step |
| Edge + backups | `deploy/edge/Caddyfile`, `deploy/compose.hardened.yml`, `deploy/backup.sh` | TLS/HSTS/CSP omissions, exposed database, no restore path |

## Supported matrix

This is an installed-command inventory, not a claim of autonomous operational
coverage. The isolated agent adapter currently supports ordinary HTTP(S), local
file operations and local shell work. Raw TCP/UDP, protocol upgrades and
integrations without an isolated adapter are blocked, even when their binaries
are installed. External services and account/device contexts remain
operator-managed prerequisites.

| Capability | In the image | External |
|---|---|---|
| Web recon, fuzzing, WAF probe | nuclei, httpx, subfinder, katana, ffuf, dalfox, sqlmap, `arsenal` chains | none |
| SMB / LDAP / Kerberos / ADCS | netexec, impacket suite, certipy, enum4linux-ng, smbclient, ldapsearch, kerbrute, hashcat, john, responder, mitm6, `/opt/windows-tools` triage exes via `wine` | Neo4j + BloodHound CE server (collection zips are produced locally) |
| Cloud accounts | aws, az, gcloud CLIs, cloudfox, prowler | the account credentials/contexts themselves |
| Kubernetes | kubectl, trivy, kube-bench, grpcurl (etcd v3), curl/kubelet | a kubeconfig; control-plane host access for `kube-bench` |
| Mobile | apktool, jadx, apkid, frida, objection, adb, apksigner, zipalign, gitleaks, trufflehog | a device/emulator; frida-server on the device (root) |
| Streaming / RPC | websocat, grpcurl, curl (h2/h3) | graphql-cop |
| Payload build and smoke | mingw-w64, nasm, sRDI, Donut, wine, checksec, ROPgadget | osslsigncode (signing), `xvfb-run` for GUI payloads |
| Tunnels / C2 | chisel, ligolo-ng, sliver-client, mythic launcher, `opsec-c2` | the C2 servers themselves |
| OSINT | theHarvester, amass, bbot, whois, dnsrecon | API keys for the paid sources |
| Evidence | `evidence/`, SHA-256 snapshots, detection export | none |

The executor never receives a Docker socket or host device mounts. Its Linux
namespace boundary shares the host kernel; it is not a VM.

## Deliberate limits

- **No wireless.** The image has no monitor-mode driver, `aircrack-ng` or
  `hcxdumptool`; capture needs a host adapter passed through and the tools
  installed on it. Cracking the captured PMKID/EAPOL can stay here (hashcat 22000).
- **No Windows host provisioning.** There is no WinRM/Ansible/`winrm` client. A
  Windows box is reached with the AD tooling over SMB/LDAP/RPC or a payload; it is
  never bootstrapped. `wine` is a smoke-test runtime, not a Windows host.
- **Neo4j is external.** BloodHound collection runs in the image, the graph
  database does not; import needs a CE stack the operator runs.
- **The docker socket is not mounted by default.** `docker` is installed, but
  `docker ps` fails until the operator bind-mounts `/var/run/docker.sock`; without
  it the container cannot see sibling containers on its own host.
- **No GPU.** hashcat runs CPU-only; keep the wordlist/rule budget in mind and say
  which device a crack used.
- **Linux execution is fail-closed.** Bubblewrap namespace/pivot-root permission,
  the packaged helpers and an authorized workspace are required. Use the
  hardened compose overlay; an unsupported host gets an error, not a raw shell.
- **Network adapters are explicit.** Browser and `WebFetch` requests use the
  task's HTTP(S) gateway. Search uses a separate gateway restricted to its
  configured provider endpoint. Other MCP integrations without an adapter, raw
  sockets and protocol upgrades remain blocked. The lexical scope extractor is
  an advisory preflight, not the final boundary.
- **The reasoning prompts keep their benchmarked wording.** Only user-facing
  text is English.
- **One licence.** The repository is AGPL-3.0-or-later; third-party tools keep
  their own licences.

## Deployment

```bash
cp .env.example .env          # POSTGRES_PASSWORD, KUDETA_ADMIN_PASSWORD (16+ chars), KUDETA_SETUP_TOKEN
docker compose -f docker-compose.yml -f deploy/compose.hardened.yml up -d
# → https://kudeta.localhost (or your DNS name once Caddy has a certificate)
```

The compose file fixes the project name to `kudeta`; volume and container names
do not follow the checkout directory. Compose pulls the GHCR image by default.
Before the first publish, build `kudeta:local` as described in the README and
run with `KUDETA_IMAGE=kudeta:local`.

Nightly: `deploy/backup.sh cron 04:30` installs the crontab. Restore: `deploy/RESTORE.md`.

Stored secrets (LLM API keys, task-account passwords and notification channel
credentials) are sealed with AES-256-GCM. The key comes from
`KUDETA_SECRET_KEY` (base64, 32 bytes; generate with `openssl rand -base64 32`)
or, when unset, is generated once at
`<data>/secret.key` with mode `0600`. **Back up that file together with the
database**, or keep the key in a secret manager and inject it, because a
restored database without the original key leaves every `enc:v1:` value
unreadable. Legacy plaintext rows are encrypted once on startup and need no
manual step.

## Multi-provider OAuth and preset login

Under System → LLM Profiles, **Sign in / Providers** exposes the built-in
`llmauth` catalog (`GET /api/llm/providers`):

- **OAuth 2.0 PKCE** (`POST /api/llm/oauth/start`, `/complete`): Anthropic
  Claude Pro/Max, OpenAI ChatGPT Codex, OpenRouter, Z.AI Coding Plan, GitLab
  Duo (including self-hosted domains), Stencil, and BYO Google Gemini OAuth
  (configured via `KUDETA_GOOGLE_OAUTH_CLIENT_ID`).
- **OAuth 2.0 Device Code** (`POST /api/llm/oauth/start`, `/poll`): OpenAI
  Codex headless device flow, GitHub Copilot (public & Enterprise with short-lived
  Copilot token exchange), Kimi Code Global/China, xAI Grok OAuth (OIDC
  endpoint pinned to `*.x.ai`), Factory Droid, and Muse Code.
- **API-key, local keyless, and gateway-bridge presets**: one-click profile
  prefill for 65+ OpenAI/Anthropic/Responses/Ollama providers plus explicit
  gateway-bridge entries for proprietary RPC transports (Bedrock Converse,
  Vertex AI, Cursor, Devin, Kiro, Antigravity CLI, Google AI Ultra).

Access tokens, refresh tokens, and provider metadata are encrypted at rest with
AES-256-GCM (`enc:v1:`) in `llm_oauth_accounts` and are never returned in HTTP
responses. Outgoing LLM requests refresh expiring tokens single-flight per
profile and attach provider-specific headers (`Authorization: Bearer`,
`anthropic-beta: oauth-2025-04-20`, `chatgpt-account-id`, Copilot headers).

## Refuseless model configuration

The OMP worker/judge model choice can be used through an ordinary OpenAI Chat
Completions profile; `openai` is the wire format, not the service hosting it.
In System → LLM Profiles, create and activate:

| Field | Value |
|---|---|
| Base URL | `https://api.refuseless.com/v1` |
| Model | `deepseek-v4.1-flash-abliterated` |
| Format | `openai` |
| Streaming | enabled |
| Reasoning effort | `max` |
| Thinking type | unset; do not add a separate switch |
| Context window | `1000` K tokens |
| Maximum output | `131072`, using the default `max_tokens` wire field |

The OMP model declaration advertises 1,048,576 context tokens; Kudeta's local
compaction ceiling remains 1,000,000. These are configured limits, not proof that
a full-window request was exercised. The output setting is a ceiling per reply.
Pricing remains unset unless an operator supplies verified EUR-per-million
rates; unset does not mean free.

Provide the key through the protected profile input, not source code, argv or a
checked-in dotenv. Stored profiles take precedence over environment defaults.
For a uniform model across all current roles, bind `goals`, `planner`,
`mainagent`, `worker`, `auto`, `pentest`, `reporter` and `retester` to that profile.
Bindings take precedence over task chains and pinned conversations. Keep the
judge on profile `0` to inherit the active profile; disable the provider pool and
binding fallback when switching to a different model must not happen implicitly.
Older profiles can remain stored for an explicit rollback.

Profile creation, activation and agent bindings hot-apply through the existing
API; no service restart or OMP/VPS configuration change is required. Verify the
stored profile with `/api/llm/test`, inspect `/api/llm` and
`/api/tasks/{id}/llm/resolution`, and check each agent's `llm_profile_id`.
Chat success alone is not a tool-integration test: validate a real tool call,
tool execution and consumption of its result as a separate smoke.

## Agent coordination

The existing graph remains the scheduler: goals and constraints feed the
planner; worker intents write facts/findings back. Both `MainAgent` (the
operator's primary conversational point of contact) and the planner
`Coordinator` hold durable depth-0 runtime identities, and every worker intent
has a stable named identity rather than a reused `work#N` slot.
`runtime_agents` and `runtime_agent_messages` are PostgreSQL-backed and bound
to one engagement.

`list_agents` exposes the live engagement roster (names, `agent://<name>`
addresses, states, briefs, parent linkage, and unread counts) to `MainAgent`,
`Coordinator`, and every worker so peers never duplicate work blindly.
`spawn_agent` creates a real child intent and identity atomically, with an
optional `effort` override (`low`, `medium`, `high`, `max`) that selects a
cached derived provider without changing profile ownership.
`send_agent_message` accepts numeric `recipient_id` or name/prefix addressing
(`agent://<name>`, `Coordinator`, `MainAgent`, or `all` for active peer
broadcast); `read_agent_messages`, `ack_agent_messages`, `await_agent` and
batch `await_agents` (`all`/`any` barrier, by id or name) exchange scoped
messages and actual completion receipts. Read-only console projections sit at
`GET /api/sessions` (owner-scoped unified conversation + task index) and
`GET /api/tasks/{id}/messages` (chronological task-wide IRC timeline). Planner `TodoStore` scratchpads persist
in PostgreSQL (`planner_todos`) across restarts. Sender
identity comes from the running lease, never a model-supplied sender field.
Identical `client_id` retries return the existing row; conflicting replays are
rejected. Delivery is not acknowledgment: a failed pre-turn run must not
acknowledge unseen messages. Explicit operator replies use the same durable bus.

Each child receives its own brief, selected graph context, executable tool
subset, transcript and intent workspace, not the parent transcript or provider
credentials. Tool selection can only narrow the approved role. Scope cannot
expand through delegation. The system namespace `Worker-<digits>` is reserved
for implicit graph workers.

| Boundary | Limit |
|---|---|
| Reserved live worker identities | 4 per engagement |
| Lifetime worker identities | 32 |
| Child depth / generations | 2 / 4 |
| Child exploration turns / output ceiling | 12 / 8192 tokens |
| Brief or selected context text | 16384 UTF-8 bytes |
| User/peer message body | 8192 UTF-8 bytes |
| Admitted user/peer messages / reply hops | 200 / 8 |

The root Coordinator is not subject to the child's generation budget. Result
summaries are bounded and visibly marked when truncated. In-memory notifications
only wake the scheduler; the database is the queue and result authority.
Interrupted actions are paused for owner review, not silently replayed.

The task Sessions surface exposes the roster and mailbox through
`/api/tasks/{id}/agents` and `/api/tasks/{id}/agents/{agentID}/messages`.
Task ownership applies to every route. Queued agents accept durable messages
before a claim; sending ordinary mail never resumes a paused engagement. Reply
targets and acknowledgments remain explicit. This is the Kudeta graph plus named
coordination, not a copy of OMP's generic session runtime. `spawn_task` still means
a complete engagement, and UI SSE is not an unrestricted agent broadcast bus.

### Operator questions and context handoff

`ask_operator` is a run-bound wait, separate from the runtime mailbox and tool
approval intercept. Its task/conversation endpoints enforce the same owner
boundary as the transcript. Answers carry selected option IDs and the complete
note to the waiting tool call. The UI supports single/multiple choices, free
text, optional authenticated screenshots, decline and retryable loading errors.
Defaults are not consent. Duplicate answers, expired leases and older runtime
generations cannot deliver into a newer run. Requests orphaned by a restart or
archive restore become interrupted rather than replaying.

`checkpoint_context` reads or saves working notes with an expected revision.
Ownership is task/conversation, role, intent and any side-session identity;
another run fences older writers, and runtime actors additionally need their
current running generation and lease. Scope is always read from the canonical
task, compiled and checked against its stored digest. Agent notes and operator
answers cannot edit it or grant tool approval.

The provider adds a fresh bounded context segment after the selected compactor
has projected history; it does not rewrite stored messages or replace Noa.
It includes saved notes, ten recent process receipts and three recent delivered
or declined operator decisions. Previews identify truncation; a checkpoint read
returns complete decision notes and pages the scope by UTF-8 byte offset.
Save concise notes at milestones and before large output. The normal stop hook
requests a save after tool work, but cancellation and budget settlement may
interrupt before that save. Hidden reasoning and credentials do not belong in
working notes. The graph remains the scheduling authority.


## Independent retesting

New findings are candidates. A separate retester receives the finding snapshot,
assets and current constraints, with a fresh session/workspace and no worker
transcript. It uses the same configured model binding but a different role and
tool set. Automatic retesting is controlled by `finding_retest_auto`, the enabled
retester and its four bound context/traffic/result tools. Pending work survives
restart; uncertain running attempts stop. Automatic admissions are capped at two.

The gateway records actual exchanges. Both `reproduced` and `fixed` require
distinct fresh proof and healthy baseline captures from the same task/retest and
method/path. Status, header and body assertions are checked against canonical
snapshots. Negative checks cannot use incomplete captures; negative text checks
cannot use invalid UTF-8. A receipt is staged until successful completion;
failed/stopped/inconclusive attempts cannot finalize it as valid.

Retester execution is capped at 12 turns, 8192 output tokens per reply and
20 minutes. Its assessment is not universal vulnerability proof: the machine
validates cited HTTP observations/assertions. Human triage is separate and is
not overwritten by a model verdict. Task reports and exports retain the receipt,
traffic/snapshot IDs, response hashes and report-freshness state.

## Isolated execution

Agent Bash, interactive shell and background commands use
`/usr/local/opsec/bin/bash`. The shell exposes one writable workspace plus
read-only runtime/tool files, with private `/proc`, `/tmp`, `/run` and home
directories. It does not mount the data root, other engagements, host caches or
private `/etc` files. Provider keys, database credentials and original proxy
credentials are not forwarded.
Packaged Java runtimes also need their read-only `/etc/java-*-openjdk` security
configuration: binding `/usr` alone leaves those runtime symlinks unresolved.


SDK Read/Write/Edit/MultiEdit/LS/Glob/Grep operations run through
`/usr/local/bin/kudeta-files` in a separate offline namespace, not in the
control-plane process. Paths are checked on both sides, with Linux
`openat2(RESOLVE_BENEATH)` and held descriptors for actual file access. There is
no unsupported-kernel path fallback or dependency auto-install. Missing helpers,
invalid child results and nonzero child exits are errors.

WebFetch is registered before the catalog and boundary wrappers. SDK automatic
WebFetch/WebSearch/background additions are disabled so they cannot append an
unwrapped executor afterward. Background managers belong to one bounded run and
are stopped before its gateway closes.

Finite `Bash` jobs default to a five-minute hard deadline (at most one hour).
`yield_ms` controls only the initial wait; `TaskOutput` can wait up to one minute
without cancelling or extending a job. `Monitor` permits a zero deadline until
`TaskStop` or run cleanup. Output is capped at 50 MiB per job and retained under
`cmd-output/jobs`; stdout and stderr share the same artifact.

Receipts distinguish completed, failed, timed out, cancelled and interrupted.
Terminal output pages are checked against the sealed SHA-256. Running or
interrupted output is unsealed; changed artifacts fail integrity checks.
`receipt_persisted=false` means the database did not confirm the terminal write.
No receipt produces a verified task/test verdict automatically. Read and inspect
the result before claiming success. Shell PTY sessions retain their separate
`shell_read`, `shell_list` and `shell_close` controls.

Completion wakes a waiting agent without polling. Finite terminal receipts
prompt `TaskOutput` before normal completion. A control-plane restart marks
previously running records interrupted, and archive restore does the same;
neither reattaches to an old process group. This assumes a single active
control-plane writer per database. Backup and restore the database and workspace
artifacts together.


Home, temporary files and cookie state belong to one run inside its engagement.
The curl jar additionally includes the task id; a shared hostname does not share
another task's cookies. Separate authenticated identities still require separate
application sessions or explicit cookie files.

Administrative custom command/script/HTTP tests must supply `task_id` for an
existing task with saved authorization. Scripts use the same isolated shell;
native HTTP tools use the same gateway and never retry directly on proxy failure.

## Scope and egress routing

Save an explicit allow policy in the task's Authorized scope panel, or provide
`authorized_scope` when creating the task. Without an allow rule, network
execution is blocked. Rules bind host/IP, port and path prefix; protocol-specific
authorization is not represented. Deny rules take precedence.

The unsaved policy has an empty revision token. Saving the first rule and
editing an existing policy use atomic compare-and-swap. Concurrent writes of
different policies have one winner; stale editors must reload after HTTP 409.
The gateway verifies that stored source and digest agree before execution.

The editor preserves drafts and keyboard focus after a failed save, and retains
new edits made while an earlier save is pending. It submits one save at a time.
Failed policy loads are visible and block editing/saving until reloaded.
After a conflict, copy any unsaved draft before reloading to review the newer
policy. Instructions and live errors are linked to the keyboard-accessible editor.

Each HTTP request reloads the policy, resolves the hostname, checks every
returned address and dials the admitted numeric IP. DNS failure, mixed
allowed/denied answers, ambiguous encoded paths and out-of-scope redirects fail
closed. Internal addresses require an explicit literal-IP/CIDR authorization.
HTTPS CONNECT is inspected HTTP, not an unrestricted TCP tunnel; the run gets
only the public gateway CA, and original certificate verification stays enabled.

All supported target HTTP egress uses the fixed configured global proxy route.
No pool rotation or whole-command retry is added. Direct target connections need
the explicit operator setting `KUDETA_EGRESS_ALLOW_DIRECT=1`; the disposable
benchmark enables it only for its local lab. DNS resolution is performed by the
control plane for address pinning. This is not an anonymity guarantee.

`target_rps`/`target_burst` meter actual HTTP requests by canonical resolved IP,
including aliases and requests inside one shell command. The older launch
throttle is additional, not proof of a wire request limit. A failed write is not
replayed automatically.

### Search and rendered pages

Web search requires both the global switch and the agent's `web_search` flag.
It is assembled before catalog and child-tool restrictions, not appended by the
SDK after safety checks. Search uses its dedicated configured proxy (or direct
provider access when that setting is empty), checks redirects and resolved
addresses, and never treats a returned source URL as a network permission.
Provider credentials stay in the control plane, outside the browser and shell.

The enabled `browser` stdio MCP is exposed through direct visibility or the
`web-browser` skill. Agent calls do not execute its discovery client's host
handler: a separate MCP process starts inside the task executor. Its private
namespace maps the caller to UID/GID 1000, allowing Chromium's own sandbox to
remain enabled. The run imports only its gateway CA into a private NSS store;
the gateway independently verifies origin certificates.

Tabs share state within a browser context, but profiles and cookies do not cross
agent runs. Cleanup terminates the owned process tree and removes the profile.
Snapshot and screenshot artifacts remain in the workspace. Follow linked
snapshots with `Read`; the current SDK passes text rather than image blocks, so
screenshots are evidence for the operator, not model vision.

Spawn requests with explicit tool subsets must include `Skill`, `Read`, and the
required discovered `mcp__browser__...` names. The worker's MCP enablement and
visibility still apply. Unscoped chat cannot browse targets, and discovery
success alone is not evidence that navigation works.


## Self-hosted OOB

The optional `oob` compose service remains operator-managed. Its presence does
not grant the isolated agent a DNS listener, tunnel or public-network adapter.
External callback services require separate authorization and configuration;
their end-to-end behavior is not established by the local web fixture.

## Verdicts and artifact provenance

`arsenal doctor` checks an explicit accepted exit set and output shape for each
installed tool. A healthy version/help probe is `OK`; a copied Windows
executable is only `PRESENT`, never operational proof. `FAIL`, `ERROR`,
`MISSING`, `TIMEOUT` or `PRESENT` keep aggregate `ok` false; an otherwise healthy
inventory with unexecuted PE files is `partial` and exits nonzero. The
ProjectDiscovery httpx binary is retained separately so Python dependency
installation cannot replace it with the unrelated Python httpx CLI.
Version/help inventory must be exercised inside the task's isolated executor.
A guarded wrapper invoked outside that boundary without a broker is expected to
fail closed; that is not evidence that the underlying executable is missing.


Pipeline consumers must inspect `summary.json.status` and each step's status,
not infer success from an artifact file or an empty findings list.

| Pipeline status | CLI exit | Meaning |
|---|---|---|
| `success` | 0 | required steps and parsers completed |
| `dry_run` | 0 | planned commands only, not executed evidence |
| `failed` | 1 | required stage/parser/configuration failed |
| `blocked` | 2 | scope gate refused execution |
| `partial` | 3 | optional failure/skip or incomplete parsed output |

Failed-stage stdout is retained with hashes for diagnostics but is not parsed
into candidates. Nmap XML, httpx JSONL and nuclei JSONL normalize deterministically
with malformed/duplicate counts and provenance: input SHA-256, output SHA-256,
artifact path, producing step and parser version. Scanner records remain
`candidate`; they do not bypass the executed-evidence finding workflow.

## Local validation

```bash
python3 scripts/benchmark/pair_bench.py --runs 2
python3 -m unittest discover -s deploy/arsenal -q
python3 -m unittest discover -s scripts/benchmark -p 'test_*.py' -q
docker compose -f docker-compose.bench.yml config --quiet
```

The model-free fixture has user A, user B and admin, vulnerable/fixed modes,
ownership and role controls, expiry and logout. Each mode runs 16 scenarios;
two paired runs produce 64 mode observations and six discriminating pairs.
Setup/readiness/request/teardown failures are errors, never secure passes.
These are fixture/harness controls, not autonomous model detection rates or
evidence of AD/cloud/mobile capability. See
[`scripts/benchmark/README.md`](../scripts/benchmark/README.md).


## Independent finding verification

New findings enter as `candidate`; existing history stays `legacy` and is never
relabelled as machine-verified. With `finding_retest_auto` enabled (default) and
a task-bound finding, one durable retest is queued by the unique-active index and
started through the normal retest session under a two-run cap. The retester gets a
fresh conversation, private session workspace/cookies and only a finding/assets/
constraints snapshot, never the worker transcript. It cannot spawn workers or
report findings; the current role/profile and engagement gateway stay authoritative.

The execution gateway observer records every forwarded HTTP exchange into the
existing traffic/CAS store with task, intent, retest, capture time and SHA-256
request/response hashes. The model sees only its own retest captures
(`list_retest_traffic`, `get_retest_traffic`); worker traffic and earlier retests
are rejected as proof.

`record_finding_retest_result` stages one verdict with `proof_refs` and, for a
fix, `baseline_refs`. Every ref must belong to the current retest, match the
finding task, postdate the run start, be distinct, and pass its assertions.
Supported assertions are deliberately narrow: exact status membership/absence,
response-header presence/value, and case-insensitive response-body
substring/absence. There is no regex, JSONPath, redirect following, timing or
semantic reasoning, so arbitrary vulnerability semantics are not machine-proven.
Negative body/header assertions are refused on a truncated response capture,
where an absent marker could be a capture artefact.

Bars: both `reproduced` and `fixed` need distinct fresh proof and a healthy
2xx/3xx baseline control on the same method/path (a legitimate-actor request, or
a query-only control). Fixed additionally needs a negative assertion on the
proof. Expired-session 401 responses cannot be the healthy control. A valid completed receipt sets the machine state (`reproduced` or
`fixed`); human triage stays untouched and must be changed manually. Inconclusive, failed, stopped,
no-verdict and invalid-receipt runs never promote. Human triage remains a separate
column and survives replays; retest proof is bound to the finding as new evidence
and bumps the evidence version so existing reports become stale.
