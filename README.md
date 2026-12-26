<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/kudeta-lockup-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="assets/brand/kudeta-lockup-light.svg">
    <img src="assets/brand/kudeta-lockup-light.svg" alt="Kudeta" width="360">
  </picture>
</p>

<p align="center">
  <strong>Autonomous penetration-testing rig with scope-locked execution and verifiable evidence.</strong>
</p>

<p align="center">
  <a href="https://github.com/itskaism/kudeta/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/itskaism/kudeta/ci.yml?branch=main&style=flat&colorA=18181b&colorB=16a34a&label=CI" alt="CI status"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.26.12-00ADD8?style=flat&colorA=18181b&logo=go&logoColor=white" alt="Go 1.26.12"></a>
  <a href="web/package.json"><img src="https://img.shields.io/badge/Next.js-16-fafafa?style=flat&colorA=18181b&logo=nextdotjs&logoColor=white" alt="Next.js 16"></a>
  <a href="db/schema.sql"><img src="https://img.shields.io/badge/PostgreSQL-16-4169E1?style=flat&colorA=18181b&logo=postgresql&logoColor=white" alt="PostgreSQL 16"></a>
  <a href="https://github.com/itskaism/kudeta/releases"><img src="https://img.shields.io/github/v/release/itskaism/kudeta?style=flat&colorA=18181b&colorB=d97706&label=release" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--or--later-2563eb?style=flat&colorA=18181b" alt="AGPL-3.0-or-later"></a>
</p>

<p align="center">
  <strong>99</strong> LLM providers · <strong>64</strong> offensive binaries · <strong>4</strong> detection formats · <strong>1</strong> embedded Go binary
</p>

---

Kudeta coordinates an LLM planner and named workers over a PostgreSQL exploration graph. Every command, file read, and browser action runs inside an isolated Linux namespace bounded by an operator-saved target scope. Findings stay bound to SHA-256 traffic snapshots and require independent reproduction before confirmation.

> [!IMPORTANT]
> Agent execution requires both an operator-saved authorized scope and the isolated Linux executor. When scope, sandbox permissions, or a supported network adapter is missing, execution stops closed instead of falling back to the host.

## Authorized use and legal notice

Run Kudeta only against systems you own or have written permission to test. The tool reaches real targets and can change them within its scope. In Korea, unauthorized access or interference falls under the Network Act, and collected personal data falls under the Personal Information Protection Act. Authorization and scope remain the operator's responsibility.

## Console preview

| Overview dashboard | Findings triage |
| :---: | :---: |
| ![Overview dashboard](screenshots/dashboard.png) | ![Findings triage](screenshots/findings.png) |

| Finding detail, CVSS 4.0 and Proof basis | Agent Hub and inter-agent IRC |
| :---: | :---: |
| ![Finding detail, CVSS 4.0 and Proof basis](screenshots/finding-detail.png) | ![Agent Hub and inter-agent IRC](screenshots/tasks.png) |

| Traffic workbench, HAR 1.2 and Repeater | AI providers, OAuth pool and role routing |
| :---: | :---: |
| ![Traffic workbench, HAR 1.2 and Repeater](screenshots/traffic.png) | ![AI providers, OAuth pool and role routing](screenshots/settings.png) |

## Architecture

```mermaid
flowchart LR
  UI["Operator Console<br/>(Next.js 16 embedded)"] --> API["Go Control Plane<br/>(REST, SSE, gzip, ETag)"]
  API --> PG[("PostgreSQL 16<br/>Graph, Evidence, AES-256-GCM")]
  API --> LLM["LLM Router & OAuth Pool<br/>(99 providers, budgets, vision)"]
  API --> EXEC["Isolated Executor<br/>(bubblewrap mount/PID/net ns)"]
  EXEC --> GUARD["Scope Guard & Egress Relay<br/>(IP-pinned, fail-closed)"]
  GUARD --> TARGET["Authorized Target"]
```

## Capabilities

### 01 · Scope-locked isolated execution

Every HTTP(S) destination, resolved IP, and redirect passes through the scope guard before dialing; the outbound connection uses the admitted numeric IP. Missing or stale policy fails closed. Agent `Bash` and file operations run inside private mount, PID, and network namespaces (`bubblewrap`, `opsec-bash`, `kudeta-files`) with no Docker socket, `PYTHONSAFEPATH=1`, and no host device mounts. Task credentials can be referenced in HTTP headers via `{{KUDETA_CRED:domain/username}}` placeholders expanded strictly at the egress boundary for matching hosts without entering transcripts or traffic logs. Both the recording proxy and per-session egress gateway preempt stagnant HTTP loops with synthetic `429` responses, and admins can trigger a persistent global **Emergency stop** (`POST /api/system/emergency-stop`) that freezes all tools, pauses active tasks, cancels live chats, and blocks new admissions across restarts.

For rendered pages, enabling the `browser` stdio MCP and `web-browser` skill launches Chromium inside a dedicated namespace with its renderer sandbox and upstream TLS checks intact, with separate `worker` and `reserved` slot pools so background runs cannot starve interactive sessions. Unscoped chat can run configured web searches (`ddgs` needs no API key), while target navigation and `WebFetch` always require an authorized task scope and egress route.

### 02 · Multi-provider LLM auth, OAuth pool, and budgets

Kudeta ships a searchable catalog of 99 LLM providers in `llmauth/`:

| Auth mode | Count | Examples |
|---|---:|---|
| OAuth 2.0 PKCE | 8 | Anthropic Pro/Max, OpenAI Codex, OpenRouter, Z.AI, GitLab Duo, Stencil, BYO Google OAuth |
| Device-Code | 7 | GitHub Copilot, OpenAI Codex Device, Kimi Code (Global/China), xAI Grok, Factory Droid, Muse Code |
| API-Key presets | 72 | Anthropic, OpenAI, Gemini, DeepSeek, xAI, Groq, Mistral, Fireworks, Together, Perplexity, Qwen, MiniMax |
| Local keyless | 4 | Ollama, vLLM, LM Studio, llama.cpp |
| Gateway bridges | 8 | Bedrock, Vertex AI, Google AI Ultra, Antigravity CLI, Cursor, Devin, Kiro, Cloudflare Workers AI |

Tokens are encrypted at rest with row-bound AES-256-GCM AAD (`enc:v2:` in `llm_oauth_accounts`, `llm_oauth_pool_accounts`, `llm_profiles`, and `task_credentials`) and refreshed in single-flight with per-provider wire headers. Saved API keys and OAuth credentials are origin- and proxy-pinned so `/api/llm/models` and `/api/llm/test` reject caller-supplied destination overrides or cross-origin redirects. Loopback redirect URIs support automatic local callback capture with manual paste-code fallback, and `/api/llm/discover-local` detects reachable Ollama, LM Studio, and vLLM gateways. Each profile supports RPS, RPM, and in-flight `max_concurrency` caps. Multiple accounts on one profile rotate with session-sticky affinity and per-account 429 cooldowns. Per-task USD and token ceilings (`GET/PUT /api/tasks/{id}/budget`) pause runs automatically on `budget_exceeded` and report prompt-cache hit rates.

### 03 · Durable coordination and run continuity

A planner owns task goals, PostgreSQL-backed planning todos (`planner_todos`), and intents. Named workers write facts and findings back to the graph, exchange durable mailbox messages, support per-worker `effort` overrides (`low`/`medium`/`high`/`max`), and synchronize through batch `await_agents` (`all`/`any`). Oversized untrusted outputs spill automatically to SHA-256 workspace artifacts with head, signal, and tail previews under Norma's 30 KB limit. Delegation cannot widen the saved scope.

- `ask_operator` pauses for structured choices and optional notes in the transcript. Decline, expiry, cancellation, and interrupted runs never count as consent, and replies never widen scope.
- `Bash` and `Monitor` stream live stdout/stderr progress into the console transcript and retain process receipts and output artifacts with hard `timeout_ms` deadlines. `TaskStop` cancels current-run processes; restarts mark surviving receipts interrupted rather than resuming them.
- `checkpoint_context`, the built-in `compactor` role, and deterministic 0-token auto-checkpoints (triggered when an intent exhausts its step budget) retain run-fenced summaries, evidence references, active scope, and key decisions across history compaction.
- Runtime prose output uses the Anti Slop v4.1.6 response contract (`antislop_responses`, enabled by default under System Settings and paired with `skills/antislop`) to keep operator reports direct and evidence-grounded.

### 04 · Multimodal vision and evidence-bound findings

`inspect_image` sends workspace screenshots or captured PNG, JPEG, WebP, and GIF images to the active multimodal model across Anthropic, OpenAI, Ollama, and OpenAI Responses wire formats, enforcing magic-byte validation, a 5 MiB input cap, `os.Root` containment, and untrusted output fencing.

Findings attach request and response snapshots with SHA-256 hashes, carry an evidence version, distinguish `proof_bound` evidence from `baseline_only` observations, persist structured FIRST CVSS 4.0 vectors/scores and CWE IDs (`PATCH /api/exploration/findings/{id}`), and require an independent retester to confirm from fresh traffic (with `Proof basis` and `Counterevidence` badges in the console). Reports export to **SARIF 2.1.0**, print-ready self-contained **HTML**, **Markdown**, **CSV**, and **JSON**.

A recording MITM proxy, **Passive findings** scanner (`GET /api/traffic/passive`), **HTTP Repeater** (`POST /api/traffic/replay`), side-by-side **Comparer** with deterministic cross-identity response diffing (`POST /api/traffic/diff-identity`), HAR 1.2 import/export (`POST /api/traffic/import/har`, `GET /api/traffic/export/har?redact=1`), a standalone read-only stdio MCP server (`cmd/kudeta-mcp-server`), a browser extension for authenticated sessions, and ScopeSentry asset sync feed the same store.

### 05 · Detection export

Findings and tool behaviors map to Sigma rules, Suricata signatures, a MITRE ATT&CK navigator layer, and MISP indicator exports under [`detections/`](detections/). The full control inventory, tool matrix, and deliberate limits (wireless, Windows provisioning, Neo4j, GPU) are documented in [`docs/KUDETA.md`](docs/KUDETA.md).

### 06 · Headless CI scanning

`kudeta scan` runs non-interactive authorized engagements against a live Kudeta instance (`--url`, `--token`, `--target`, `--scope`, `--goal`, `--timeout-minutes`), exits non-zero when confirmed findings meet `--fail-on` (`critical|high|medium|low|none`), and writes `--sarif`, `--html`, and `--json` reports directly for CI artifacts.

## Install

### Requirements

| Dependency | Version | Purpose |
|---|---|---|
| Go | 1.26.12+ | Backend build and tests |
| PostgreSQL | 16 | Exploration graph, evidence, secrets |
| Node.js | 22.12+ / 24 LTS | Static Next.js console build (CI runs Node 24) |
| Docker / Linux `bubblewrap` | Current | Container deployment or native isolated executor |

Build from source (Option 1) or build the container image locally (Option 2) directly from `main`. Prebuilt release archives and GHCR container images publish automatically via `.github/workflows/release.yml` when version tags (`v*`) are pushed.

### Option 1: build and run from source

```bash
git clone https://github.com/itskaism/kudeta.git
cd kudeta
cd web && npm ci && npm run build:static && cd ..
rsync -a --delete web/out/ server/webui/dist/
CGO_ENABLED=0 go build -tags embedui -o kudeta ./cmd/kudeta

# On Linux, isolated execution also needs the two namespace helpers on PATH / /usr/local/bin:
CGO_ENABLED=0 go build -o /usr/local/bin/kudeta-egress-relay ./cmd/kudeta-egress-relay
CGO_ENABLED=0 go build -o /usr/local/bin/kudeta-files ./cmd/kudeta-files

# Optional standalone read-only stdio MCP server for external clients:
CGO_ENABLED=0 go build -o kudeta-mcp-server ./cmd/kudeta-mcp-server

cp config.example.json config.json   # fill in database settings
./start.sh                           # http://localhost:8787
```

Open `http://localhost:8787`. First startup routes to `/setup`, which requires the one-time setup token printed on the `[auth]` console line (or pinned via `KUDETA_SETUP_TOKEN`) before setting the admin password. `start.sh` restarts crashed processes with backoff; for background runs use `nohup ./start.sh >kudeta.log 2>&1 &`. On native Linux builds, `kudeta-egress-relay` is resolved from `PATH` and `kudeta-files` defaults to `/usr/local/bin/kudeta-files` (override with `KUDETA_FILES_HELPER`).

Only `-tags embedui` embeds the frontend into the Go binary. `./build.sh --release` builds cross-platform archives including the companion helpers (`KUDETA_TARGETS` narrows targets; `--upx` is opt-in because UPX breaks under some security policies).

### Option 2: build the container locally

The Dockerfiles copy a pre-built main `kudeta` binary (with the static UI embedded) from `dist/<arch>/kudeta` and compile only the three small helper binaries (`kudeta-egress-relay`, `kudeta-files`, `kudeta-mcp-server`) in a lightweight Go builder stage. Build the main embedded binary first:

```bash
cd web && npm ci && npm run build:static && cd ..
rsync -a --delete web/out/ server/webui/dist/
mkdir -p dist/amd64
CGO_ENABLED=0 GOARCH=amd64 go build -tags embedui -o dist/amd64/kudeta ./cmd/kudeta

# Full 64-binary arsenal image (single deduplicated Chromium runtime)
docker build -t kudeta:local .

# Or lightweight core image (~1.5 GB, browser + sandbox, no heavy extras)
docker build -f Dockerfile.slim -t kudeta:slim .

cp .env.example .env                 # set POSTGRES_PASSWORD
KUDETA_IMAGE=kudeta:local docker compose up -d
```

`docker-compose.yml` pins the project name `kudeta`, keeping the `kudeta_` volume prefix regardless of checkout folder. `./skills` and `./data` remain bind mounts across container upgrades.

For the hardened overlay (Caddy on `kudeta.localhost`, private DB network), set `KUDETA_ADMIN_PASSWORD` in `.env`:

```bash
KUDETA_IMAGE=kudeta:local docker compose -f docker-compose.yml -f deploy/compose.hardened.yml up -d
```

<details>
<summary>Other installation paths (install script, published image, prebuilt releases)</summary>

#### Install script

```bash
git clone https://github.com/itskaism/kudeta.git
cd kudeta
./install.sh
```

Detects Docker and offers a local source build or an all-Docker path (the all-Docker pull applies once GHCR images are published).

#### Docker Compose with published image

```bash
cp .env.example .env                 # set POSTGRES_PASSWORD
docker compose up -d                 # pulls ghcr.io/itskaism/kudeta -> http://localhost:8787
```

#### Prebuilt binary archive

Download a platform zip from [Releases](https://github.com/itskaism/kudeta/releases), fill in `config.json`, and run `./start.sh` (`start.bat` on Windows).

</details>

## Configure

Database settings live in `config.json` or `KUDETA_PG_DSN`:

```json
{
  "database": {
    "host": "127.0.0.1", "port": 5432,
    "user": "kudeta", "password": "yourpass",
    "dbname": "kudeta", "sslmode": "disable"
  }
}
```

Connect an LLM provider from **Settings -> Models & agents -> LLM -> Sign in with provider** (OAuth PKCE, Device-Code, or 1-click presets), or set `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, or a local Ollama URL (`http://127.0.0.1:11434/v1`). `KUDETA_LLM_PROVIDER`, `KUDETA_LLM_MODEL`, `KUDETA_LLM_BASE_URL`, and `KUDETA_LLM_PROXY` override stored provider settings. Workers per task default to 3 under System Settings. Pass `-addr :8787 -proxy :8788` through `./start.sh` to customize ports.

### Reverse proxy

The UI, JSON API, and SSE stream share port `8787`. Expose TLS on 443, keep 8787 private, and disable response buffering so SSE events stream cleanly:

<details>
<summary>Nginx and Caddy reverse-proxy configurations</summary>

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

```caddyfile
{$KUDETA_DOMAIN:kudeta.example.com} {
	reverse_proxy 127.0.0.1:8787 { flush_interval -1 }
}
```

Set `NEXT_PUBLIC_SSE_BASE` at build time only when SSE needs a separate origin.

</details>

## Operate

Back up PostgreSQL and the data directory together:

```bash
scripts/backup.sh --with-data          # database dump plus data archive, keep 14
scripts/backup.sh --keep 7             # database only, keep 7
```

Stored secrets (`llm_profiles.api_key`, `llm_oauth_accounts`, `llm_oauth_pool_accounts`, task credentials, notification settings) are sealed with AES-256-GCM using `KUDETA_SECRET_KEY` or `<data-dir>/secret.key` (mode `0600`). Row-bound `enc:v2:` AAD protects against cross-row ciphertext transplants, and startup automatically upgrades legacy `enc:v1:` rows on existing databases. Keep the key off-host; a restored database without its matching key cannot decrypt stored secret rows. Restore steps are in [`deploy/RESTORE.md`](deploy/RESTORE.md). Administrative security events are recorded in PostgreSQL (`GET /api/system/audit-events`), non-secret configuration snapshots export and restore via `/api/system/config-snapshot`, and operational Prometheus metrics are served at `GET /api/system/metrics`.

Upgrade with `./update.sh` or replace the container image and restart (`docker compose up -d kudeta`). Startup skips redundant DDL via `schema_digest` when the embedded `schema.sql` has not changed, and migrates automatically when it has. Keep `jwt.key` if active sessions must survive container replacement.

## Contribute

Contributors do **not** need the full runtime Docker image to work on Go packages, the Next.js console, detection rules, arsenal parsers, or benchmark fixtures.

### Repository layout

| Path | Responsibility | Local verification |
|---|---|---|
| `cmd/` | Entrypoints: `kudeta` (server + `scan` CLI), `kudeta-egress-relay`, `kudeta-files`, `kudeta-mcp-server` | `go build ./cmd/...` |
| `agent/` | Planner, workers, `compactor`, tool catalog, browser isolation, vision, output shaping | `go test -race ./agent` |
| `llmauth/`, `llmpool/` | 99-provider catalog, OAuth PKCE, Device-Code, callback listener, credential pool | `go test -race ./llmauth ./llmpool` |
| `server/`, `db/` | REST/SSE API, HTTP gzip/ETag, task budgets, audit events, PostgreSQL persistence | `KUDETA_PG_DSN=... go test ./db ./server` |
| `scope/`, `egress/`, `guard/` | Scope guard, IP-pinned egress relay, execution boundaries | `go test -race ./scope ./egress ./guard` |
| `traffic/`, `intercept/`, `enrich/` | Recording MITM proxy, HAR 1.2, passive scanner, identity diffing, HTTP enrichment | `go test -race ./traffic ./intercept ./enrich` |
| `report/`, `notify/` | SARIF 2.1.0, self-contained HTML, Markdown/CSV/JSON exports, alert notifications | `go test -race ./report ./notify` |
| `web/` | Next.js 16 calm console UI (TypeScript, Tailwind, shadcn/ui, Vitest) | `cd web && npm run check && npx tsc --noEmit && npx vitest run` |
| `detections/` | Sigma, Suricata, ATT&CK layer, MISP indicators and tests | `detections/tests/run-all.sh` |
| `deploy/arsenal/`, `scripts/benchmark/` | Arsenal wrappers and model-free benchmark fixtures | `python3 -m unittest discover -s deploy/arsenal -q` |

### Four-step contributor workflow

1. **Fork and branch.** Open an issue first for architectural changes; create a focused branch (`feat/...`, `fix/...`, `docs/...`).
2. **Run a fast local loop.** Launch live backend + frontend with `./dev.sh` (`:8787` API, `:8788` proxy, `:5173` web), or work on UI standalone without a backend via `cd web && NEXT_PUBLIC_MOCK=1 npm run dev`.
3. **Verify before opening a PR.** Run the checks covering your files:

```bash
go build ./... && go vet ./... && go test -p 1 ./...
cd web && npm run check && npx tsc --noEmit && npx vitest run && npm run build:static && cd ..
python3 -m unittest discover -s deploy/arsenal -q
python3 -m unittest discover -s scripts/benchmark -p 'test_*.py' -q
python3 scripts/benchmark/pair_bench.py --runs 2
python3 -I scripts/check-doc-links.py
python3 scripts/check-web-english.py
```

4. **Open a pull request.** Fill out `.github/PULL_REQUEST_TEMPLATE.md`, add one bullet under `## Unreleased` in [`CHANGELOG.md`](CHANGELOG.md) for user-facing changes, and attach screenshots for UI updates.

Good starting points include new parsers in `deploy/arsenal/`, Sigma or Suricata rules with tests in `detections/`, provider catalog entries in `llmauth/catalog.go`, UI accessibility and test coverage in `web/`, and benchmark controls in `scripts/benchmark/`.

Full rules, commit format, isolated PostgreSQL recipes, and detection-test contracts live in [`CONTRIBUTING.md`](CONTRIBUTING.md). Maintainer steps are in [`MAINTAINING.md`](MAINTAINING.md), and brand mark masters and usage rules live in [`assets/brand/BRAND.md`](assets/brand/BRAND.md). Report security issues privately through [`SECURITY.md`](SECURITY.md). See also [`docs/defense.md`](docs/defense.md) and [`docs/finding-traffic-evidence.md`](docs/finding-traffic-evidence.md).

## License and attribution

Kudeta is licensed under **AGPL-3.0-or-later**. The codebase began from [ARTEX](https://github.com/Autumn-27/ARTEX), an autonomous pentesting project by Autumn-27. You may run, modify, and host it; if you expose a modified version over a network, publish its source. The CLA lets a contributor grant relicensing rights for their own contribution without replacing inherited or third-party license terms.

The approval-detail layout follows [AegisHook](https://github.com/RuoJi6/AegisHook/blob/main/web/src/components/CallDetail.vue). ScopeSentry sync targets [Autumn-27/ScopeSentry](https://github.com/Autumn-27/ScopeSentry); agent tooling builds on the [norma SDK](https://github.com/Autumn-27/norma) via the maintained [BaaRai/Norma](https://github.com/BaaRai/Norma) `v0.4.14` fork in `go.mod`. Third-party tool licenses stay with their packages.
