# Kudeta

Kudeta is an autonomous penetration-testing rig for authorized targets. An LLM
planner and named workers explore an asset graph, run real tools inside an
isolated Linux executor, and record what they prove. The backend is Go, the UI
is Next.js, and PostgreSQL holds the graph and evidence. One container runs the
whole application.

Agent execution needs an operator-saved authorized scope and the isolated
executor. When scope, sandbox permissions or a supported network adapter is
missing, the run stops instead of falling back to the host.

- Go 1.26.12 or later to build from source

- PostgreSQL 16
- An LLM API key (`ANTHROPIC_API_KEY` or `OPENAI_API_KEY`) or a local Ollama
  endpoint
- Docker with Compose, or a Linux host with bubblewrap for a source build

## Authorized use and legal notice

Run Kudeta only against systems you own or have written permission to test. The
tool reaches real targets and can change them within its scope. In Korea,
unauthorized access or interference falls under the Network Act, and collected
personal data falls under the Personal Information Protection Act. Authorization
and scope remain the operator's responsibility.

## Screenshots

| Login | Dashboard |
| :---: | :---: |
| ![Login](screenshots/login.png) | ![Dashboard](screenshots/dashboard.png) |

| Tasks | Settings |
| :---: | :---: |
| ![Tasks](screenshots/tasks.png) | ![Settings](screenshots/settings.png) |

## What it does

- **Scope guard.** Every HTTP(S) destination, resolved IP and redirect is checked
  before a connection; the request dials the admitted numeric IP. Missing or
  stale policy fails closed.
- **Isolated execution.** Agent Bash and file operations run in private mount,
  PID and network namespaces. The executor gets no Docker socket and no host
  device mounts.
- **Agent coordination.** A planner owns goals, durable PostgreSQL planning
  todos and intents; named workers write facts and findings back to the graph;
  a durable mailbox carries child messages, optional per-worker `effort`
  overrides (`low`/`medium`/`high`/`max`) and batch `await_agents` receipts.
  Oversized untrusted outputs spill automatically to SHA-256 workspace artifacts
  with head/signal/tail previews. Delegation cannot widen the saved scope.
- **Evidence-bound findings.** Request and response snapshots are stored with
  SHA-256 hashes. Reports carry an evidence version, and an independent retester
  must reproduce a finding from fresh traffic.
- **Traffic and assets.** A recording MITM proxy, a browser extension for
  authenticated sessions, and ScopeSentry asset sync feed the same store.
- **Detection export.** Findings and tool behavior map to Sigma, Suricata,
  ATT&CK and MISP artifacts in `detections/`.

The full control inventory, supported tool matrix and deliberate limits
(wireless, Windows provisioning, Neo4j, GPU) are in
[`docs/KUDETA.md`](docs/KUDETA.md).

## Agent web access

Enable web search in Settings and in each agent's configuration. `ddgs` needs no
API key; the provider-test button checks connectivity, not agent permissions.
Search returns source URLs and snippets without visiting those URLs.

For rendered pages, enable the `browser` stdio MCP and make the `web-browser`
skill visible to the agent. Loading that skill reveals its browser tools.
Browser navigation and `WebFetch` require an explicit authorized task scope and
a configured target egress route. Unscoped chat can search, but cannot open a
target browser.

Each browser run has its own profile and network namespace. Chromium's renderer
sandbox and upstream TLS verification remain enabled. Follow snapshots before
interacting, verify the resulting page, and retain screenshot paths as evidence.
The current agent SDK is text-only: agents inspect DOM snapshots; screenshots
are artifacts for operator review, not image inputs to the model.

## Operator decisions and run continuity

- `ask_operator` waits for a reply in the task or chat transcript. Send selected
  options and an optional note together; the waiting agent receives both.
  Decline, expiry, cancellation and interrupted runs never count as consent.
  A reply does not change authorized scope or approve a separate tool action.
- `Bash` and `Monitor` retain process receipts and workspace output artifacts.
  `timeout_ms` is a hard deadline; `yield_ms` and `TaskOutput` waits do not extend
  it. Finite jobs wake the agent when they finish. `TaskStop` cancels current-run
  processes, and run cleanup stops monitors too. A restart marks surviving
  receipts interrupted; it does not resume their processes.
- `checkpoint_context` stores a run-fenced summary, evidence references,
  decisions and remaining work. Fresh model requests receive the current task
  scope, recent operator decisions, process receipts and saved notes even after
  history compaction. Notes remain unverified claims, never authorization.
  Tool work prompts a checkpoint before a normal finish; agents should also save
  at milestones because cancellation and budget exhaustion can end a run early.

Output SHA-256 verifies retained bytes, not whether a test or task succeeded.
Keep PostgreSQL and the workspace together in backups. These run facilities use
one active control-plane instance per database.


## Install

The repository is private, so cloning needs access. It has no release tag and no
public image yet. The source build and the local image build below are the paths
that work now; `install.sh`'s all-Docker mode, the Compose pull and the release
zips start working once those artifacts are published.

### Option 1: build and run from source (works now)

This path builds the UI, embeds it and runs the binary against your database.

```bash
git clone https://github.com/itskaism/kudeta.git
cd kudeta
cd web && npm ci && npm run build:static && cd ..
rsync -a --delete web/out/ server/webui/dist/
CGO_ENABLED=0 go build -tags embedui -o kudeta ./cmd/kudeta
cp config.example.json config.json   # fill in the database connection
./start.sh                           # → http://localhost:8787
```

Open `http://localhost:8787`. The first visit goes through `/setup`, which
requires the one-time setup token printed on the `[auth]` console line (or
pinned via `KUDETA_SETUP_TOKEN`) before setting the admin password. Start
through `start.sh`; the wrapper restarts a crashed
process with a backoff. To run it in the background:

```bash
nohup ./start.sh >kudeta.log 2>&1 &
```

Only `-tags embedui` embeds the frontend. `./build.sh --release` produces the
cross-platform archives; `KUDETA_TARGETS` narrows the target list. UPX is opt-in
with `--upx` because compressed binaries break on some kernels and security
policies.

### Option 2: build the container locally (works now)

The Dockerfile ships a pre-built binary and needs no compiler inside the image.
Prepare the binary and a fresh UI export first.

```bash
cd web && npm ci && npm run build:static && cd ..
rsync -a --delete web/out/ server/webui/dist/
mkdir -p dist/amd64
CGO_ENABLED=0 go build -tags embedui -o dist/amd64/kudeta ./cmd/kudeta
docker build -t kudeta:local .                     # full arsenal image
# Or build the lightweight core image (~1.5 GB, browser + sandbox, no heavy extras):
# docker build -f Dockerfile.slim -t kudeta:slim .
cp .env.example .env                 # set POSTGRES_PASSWORD
KUDETA_IMAGE=kudeta:local docker compose up -d
```

The compose file pins the project name `kudeta`, so containers and the `pgdata`
volume keep the `kudeta_` prefix whatever the checkout directory is called.
`./skills` and `./data` are bind mounts and survive container replacement.

For the hardened overlay, set `KUDETA_ADMIN_PASSWORD` too and expose Caddy on
`kudeta.localhost`:

```bash
cp .env.example .env                 # set POSTGRES_PASSWORD and KUDETA_ADMIN_PASSWORD
KUDETA_IMAGE=kudeta:local docker compose -f docker-compose.yml -f deploy/compose.hardened.yml up -d
```

### Option 3: install script

```bash
git clone https://github.com/itskaism/kudeta.git
cd kudeta
./install.sh
```

The script detects Docker and offers an all-Docker install or a local build. The
local path asks for a database, writes `config.json`, builds the embedded binary
with Go, and starts it. The all-Docker path pulls the GHCR image, so it works
after the first image is published.

### Option 4: Docker Compose with the published image (after first publish)

```bash
git clone https://github.com/itskaism/kudeta.git
cd kudeta
cp .env.example .env          # set POSTGRES_PASSWORD
docker compose up -d          # pulls ghcr.io/itskaism/kudeta
# → http://localhost:8787
```

The image includes the tool arsenal. `./skills` and `./data` are persisted as in
the local image path.

### Option 5: prebuilt binary (after the first release)

Download a platform zip from
[Releases](https://github.com/itskaism/kudeta/releases). The archive contains
`kudeta`, `start.sh` (`start.bat` on Windows), `skills/` and
`config.example.json`.

```bash
cp config.example.json config.json   # fill in the database connection
./start.sh                           # → http://localhost:8787
```

## Configure

Database settings go in `config.json` or `KUDETA_PG_DSN`:

```json
{
  "database": {
    "host": "127.0.0.1", "port": 5432,
    "user": "kudeta", "password": "yourpass",
    "dbname": "kudeta", "sslmode": "disable"
  }
}
```

Set an LLM key in the environment or add a provider under System → LLM
Profiles. A local Ollama server can be added without a key (base URL
`http://127.0.0.1:11434/v1`). `KUDETA_LLM_PROVIDER`, `KUDETA_LLM_MODEL`,
`KUDETA_LLM_BASE_URL` and `KUDETA_LLM_PROXY` override the provider settings.

Workers per task live in System Settings; the default is 3.

`./start.sh -addr :8787 -proxy :8788` sets the application and traffic-proxy
ports. Arguments pass through to `kudeta` unchanged.

### Reverse proxy

The UI, API and SSE stream share the backend port. Same-origin SSE is the
default, so expose 443 and keep 8787 private. The proxy must disable buffering:

```nginx
server {
    listen 443 ssl;
    server_name your.domain.com;

    location / {
        proxy_pass http://127.0.0.1:8787;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
    }
}
```

Caddy equivalent, with automatic TLS:

```
{$KUDETA_DOMAIN:kudeta.example.com} {
	reverse_proxy 127.0.0.1:8787 { flush_interval -1 }
}
```

Set `NEXT_PUBLIC_SSE_BASE` only when SSE needs another origin. The value is
baked in at build time.

## Operate

Back up the database and the data directory together:

```bash
scripts/backup.sh --with-data          # database dump plus data archive, keep 14
scripts/backup.sh --keep 7             # database only, keep 7
```

Stored secrets (`llm_profiles.api_key`, task credentials, notification channel
values) are sealed with AES-256-GCM. The key comes from `KUDETA_SECRET_KEY` or
`<data-dir>/secret.key`, generated on first start with mode 0600. A restored
database without the matching key leaves every `enc:v1:` value unreadable.
Keep the key off-host.

Restore procedure: [`deploy/RESTORE.md`](deploy/RESTORE.md).

Upgrade with `./update.sh`, or pull the new image and restart:

```bash
docker compose pull kudeta
docker compose up -d kudeta
```

The binary re-runs `schema.sql` on start, so no manual migration is required.
Keep the JWT signing file if existing sessions must survive a container
replacement.

## Develop

Most contributions (Go backend, Next.js UI, detection rules, arsenal parsers,
and benchmark fixtures) do **not** require building the full runtime Docker
image:

```bash
# Fast local verification loop (no full container image needed)
go test ./...                                              # set KUDETA_PG_DSN for DB integration suites
cd web && npm run check && npx tsc --noEmit && npx vitest run && npm run build:static
python3 -m unittest discover -s deploy/arsenal -q
python3 -m unittest discover -s scripts/benchmark -p 'test_*.py' -q
python3 scripts/benchmark/pair_bench.py --runs 2
```

Run backend + live frontend together with `./dev.sh` (backend `:8787`, traffic
proxy `:8788`, frontend `:5173`), or preview the UI without a backend using
`cd web && NEXT_PUBLIC_MOCK=1 npm run dev`.


Contribution rules, commit format and detection-rule tests are in
[`CONTRIBUTING.md`](CONTRIBUTING.md). Maintainer procedures are in
[`MAINTAINING.md`](MAINTAINING.md). Report vulnerabilities through
[`SECURITY.md`](SECURITY.md). The defender guide is
[`docs/defense.md`](docs/defense.md); the traffic-evidence design is
[`docs/finding-traffic-evidence.md`](docs/finding-traffic-evidence.md).

## License and attribution

Kudeta is licensed under **AGPL-3.0-or-later**. The codebase began from
[ARTEX](https://github.com/Autumn-27/ARTEX), an autonomous pentesting project by
Autumn-27. You may run, modify and host it. If you expose a modified version
over a network, publish its source. The CLA lets a contributor grant relicensing
rights for their own contribution; it does not replace the terms of inherited or
third-party code.

The approval-detail layout follows the
[AegisHook component](https://github.com/RuoJi6/AegisHook/blob/main/web/src/components/CallDetail.vue).
ScopeSentry sync targets [Autumn-27/ScopeSentry](https://github.com/Autumn-27/ScopeSentry);
agent tooling uses the [norma SDK](https://github.com/Autumn-27/norma).
Third-party tool and licence details stay with their packages.
