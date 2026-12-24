# Contributing

Thanks for contributing to Kudeta. Read [Authorized use and legal responsibility](#authorized-use-and-legal-responsibility) and [Language](#language) before sending a pull request.

- Report bugs or propose features through the [issue templates](https://github.com/itskaism/kudeta/issues/new/choose).
- Report incorrect English copy through an issue naming the screen or file and the proposed wording.
- Report security vulnerabilities privately via [SECURITY.md](SECURITY.md), never in a public issue.
- Follow the [Code of Conduct](CODE_OF_CONDUCT.md) in all interactions.

## Quickstart for contributors

You do **not** need to build the full runtime Docker image to contribute to Go packages, the Next.js console, detection rules, arsenal parsers, or benchmark fixtures.

1. Fork the repository and create a topic branch (`feat/...`, `fix/...`, `docs/...`, `refactor/...`, `test/...`).
2. Check the repository map below to locate your area and its local verification command.
3. For interactive UI work without running Go or PostgreSQL, run `cd web && npm ci && NEXT_PUBLIC_MOCK=1 npm run dev`.
4. For full-stack local development, run `./dev.sh` (backend `:8787`, traffic proxy `:8788`, frontend `:5173`).
5. Run the checks for your changed areas, update `CHANGELOG.md` under `## Unreleased` for user-facing changes, and open a PR using [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md).

### Repository map

| Area | Path | PostgreSQL needed? | Fast local check |
|---|---|---|---|
| Agent runtime & vision | `agent/`, `sidequestion/` | Partial (`KUDETA_PG_DSN`) | `go test -race ./agent ./sidequestion` |
| LLM auth & pools | `llmauth/`, `llmpool/` | No | `go test -race ./llmauth ./llmpool` |
| Scope & egress isolation | `scope/`, `egress/`, `guard/`, `workspacepath/` | Partial (`guard`) | `go test -race ./scope ./egress ./guard` |
| API server & persistence | `server/`, `db/`, `config/`, `evidence/`, `llmrec/` | Yes | `KUDETA_PG_DSN=... go test -p 1 ./db ./server` |
| Operator console UI | `web/` | No | `cd web && npm run check && npx tsc --noEmit && npx vitest run` |
| Detection pack | `detections/` | No (Docker) | `detections/tests/run-all.sh` |
| Arsenal & benchmarks | `deploy/arsenal/`, `scripts/benchmark/` | No | `python3 -m unittest discover -s deploy/arsenal -q` |
| Documentation | `README.md`, `docs/`, `*.md` | No | `python3 -I scripts/check-doc-links.py` |

Changes touching security-critical paths (`scope/`, `egress/`, `guard/`, `cmd/kudeta-files/`, `deploy/opsec/`, `server/auth.go`, `.github/`) require review from the owners listed in [`.github/CODEOWNERS`](.github/CODEOWNERS).

## Authorized use and legal responsibility

Kudeta is an offensive-security tool in which an LLM multi-agent system performs penetration testing **autonomously**. Contributors are bound by the same scope limits as users.

- When you verify code, run the tool only against a target you own or have explicit written authorization for, or against a locally isolated environment (such as OWASP Juice Shop or DVWA launched in local Docker).
- Do not submit code that scans, probes, or exploits real, production, or remote systems outside the authorized scope, or changes that encourage such use.
- In the Republic of Korea, intruding into another party's information and communications network without authorization, or disrupting it, violates the Act on Promotion of Information and Communications Network Utilization and Information Protection, and personal data falls under the Personal Information Protection Act. The full notice is in the [README](README.md#authorized-use-and-legal-notice).

Legal responsibility for how contributed code or documentation is used rests with the operator who runs it. This repository is provided "AS IS."

## Language

The repository is English. Documentation, UI strings, and user-facing agent output all use English.

- Prompts stay in English. Treat changes to `agent/promptcatalog.go` and the `agent_prompts` seed as behavior changes and verify the affected workflow.
- User-facing output is forced to English (`report_finding`, `record_fact`, reports, and chat replies) via `langDirective()` in `agent/outputlang.go`.
- Commands, payloads, code, URLs, and log text remain verbatim so results stay reproducible.
- Shared UI labels live in `web/messages/en.json`. Page-specific copy may stay beside its component. Do not add another locale.
- Confirm exported HTML stays English-only with `python3 scripts/check-web-english.py` after `npm run build:static`.
- Original sync procedures and drift checks live in [MAINTAINING.md](MAINTAINING.md).

## Development environment

Kudeta combines a Go backend (which embeds the exported frontend via `-tags embedui`) with a Next.js 16 static-export console and PostgreSQL 16.

Design documents live under `docs/`. Before editing finding-to-traffic evidence binding (`report_finding`, `traffic_refs`, report generation), read [`docs/finding-traffic-evidence.md`](docs/finding-traffic-evidence.md). For UI work, read [`DESIGN.md`](DESIGN.md) first (Calm Console direction, WCAG AA contrast >= 4.5:1, responsive 320-1440 px).

### Required versions

- Go 1.26.12 or later (per `go.mod`)
- Node.js 22.12+ or 24 LTS (CI runs Node 24)
- Python 3.12 or later (for `deploy/arsenal`, `scripts/benchmark`, and doc checks)
- PostgreSQL 16 (local or Docker) for database integration tests
- Linux `bubblewrap` for sandbox execution tests (or Docker for containerized builds)

Run the model-free Python fixture and benchmark checks anytime without Docker or LLM keys:

```bash
python3 -m unittest discover -s deploy/arsenal -q
python3 -m unittest discover -s scripts/benchmark -p 'test_*.py' -q
python3 scripts/benchmark/pair_bench.py --runs 2
```

### Backend (Go)

From the repository root:

```bash
go build ./...
go vet ./...
go test ./llmauth ./llmpool ./scope ./egress
```

If Go is not installed locally, run the same checks in Docker with persistent module caches:

```bash
docker run --rm -v "$PWD":/src -w /src \
  -v kudeta-gomod:/go/pkg/mod -v kudeta-gocache:/root/.cache/go-build \
  golang:1.26.12 sh -c 'go build ./... && go vet ./... && go test ./agent/'
```

#### DB integration tests (postgres required)

Running `go test ./agent/` without a PostgreSQL connection skips DB integration tests across `agent`, `config`, `db`, `evidence`, `guard`, `llmrec`, and `server` with `--- SKIP`, so a broken query can appear green locally and fail CI's `go` job.

To run the full database suite locally against the same `postgres:16-alpine` image used in CI:

```bash
# 1) Start an isolated PostgreSQL 16 container
docker network create kudeta-db 2>/dev/null || true
docker run -d --name kudeta-pg --network kudeta-db \
  -e POSTGRES_USER=kudeta -e POSTGRES_PASSWORD=kudeta -e POSTGRES_DB=kudetatest \
  postgres:16-alpine
until docker exec kudeta-pg pg_isready -U kudeta -d kudetatest >/dev/null 2>&1; do sleep 1; done

# 2) Run the Go test suite serially (-p 1 keeps shared DB state deterministic)
docker run --rm --network kudeta-db -v "$PWD":/src -w /src \
  -v kudeta-gomod:/go/pkg/mod -v kudeta-gocache:/root/.cache/go-build \
  -e KUDETA_PG_DSN='postgres://kudeta:kudeta@kudeta-pg:5432/kudetatest?sslmode=disable' \
  golang:1.26.12 sh -c 'go test -p 1 ./... && go test -race -p 1 -count=1 ./llmauth ./llmpool ./scope ./egress ./guard ./sidequestion ./agent'

# 3) Clean up
docker rm -f kudeta-pg && docker network rm kudeta-db
```

### Frontend (web)

```bash
cd web
npm ci
npm run dev          # live dev server (add NEXT_PUBLIC_MOCK=1 for backend-free preview)
npm run check        # Biome lint and format check (CI gate)
npm run check:fix    # Biome auto-fix
npx tsc --noEmit     # TypeScript check (CI gate)
npx vitest run       # unit and component tests (CI gate)
npm run build:static # static export into web/out/ (CI gate)
```

Using Docker when local Node 22.12+/24 is unavailable (named `node_modules` volume prevents host native binary clashes):

```bash
docker run --rm -v "$PWD":/src -w /src/web \
  -v kudeta-web-nm:/src/web/node_modules \
  node:24 bash -c 'npm ci && npm audit --audit-level=high && npm run check && npx tsc --noEmit && npx vitest run && npm run build:static'
```

`lint-staged` automatically runs `biome check --write` on staged web files at commit time.

For UI, user-facing copy, accessibility, responsive layout, or code-comment changes, follow [`DESIGN.md`](DESIGN.md) together with the bundled Anti Slop v4.1.2 skill suite under [`.agents/skills/`](.agents/skills/antislop/SKILL.md) (referenced in [`AGENTS.md`](AGENTS.md); update with `npx antislop-ai --update`).

### Full stack (Docker Compose)

```bash
cp .env.example .env     # set POSTGRES_PASSWORD
docker compose up -d     # starts kudeta + postgres on http://localhost:8787
```

For fast local image iterations without the 64-binary arsenal, build with `Dockerfile.slim`:

```bash
docker build -f Dockerfile.slim -t kudeta:slim .
KUDETA_IMAGE=kudeta:slim docker compose up -d
```

## Contribution process

1. **Align early on large changes.** Open an issue before starting architectural or schema work. Small bug fixes, typo fixes, and targeted tests can go straight to a PR.
2. **Keep commits scoped.** Split unrelated changes into separate commits or PRs.
3. **Run local verification and CI gates.** Every push and PR runs six CI jobs in [`.github/workflows/ci.yml`](.github/workflows/ci.yml), plus `docs` and `detections`:

| CI job | Checks enforced |
|---|---|
| `go` | `go build ./...`, `go vet ./...`, `go test -p 1 ./...` (PostgreSQL 16 + `bubblewrap`), targeted `go test -race` |
| `web` | `biome check`, `tsc --noEmit`, `vitest run`, `npm run build:static`, `scripts/check-web-english.py` |
| `python` | `deploy/arsenal` unit tests, `scripts/benchmark` unit tests |
| `gitleaks` | Full-history secret scan (`gitleaks 8.30.1`); never commit real keys, tokens, or scan logs |
| `govulncheck` | Reachable Go vulnerability scan on source and built binary |
| `image-pins` | Verifies every `FROM` in `Dockerfile` and `Dockerfile.slim` carries an `@sha256:` digest |
| `docs` | `python3 -I scripts/check-doc-links.py` on every tracked Markdown link, image, and heading anchor |
| `detections` | Eight Sigma, Suricata, ATT&CK, indicator, and MISP test suites |

Install the local pre-commit hooks (`pip install pre-commit && pre-commit install`) defined in [`.pre-commit-config.yaml`](.pre-commit-config.yaml) to catch broken doc links and stale detection indicators before pushing.
4. **Open a pull request.** Follow [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md) with what changed, why, and the exact commands you verified. Attach screenshots for UI updates.
5. **Update the changelog.** Add one bullet under `## Unreleased` in [`CHANGELOG.md`](CHANGELOG.md) for any user-facing change.

### Commit messages

Use `type(scope): description` in English:

- `type`: `feat`, `fix`, `docs`, `perf`, `refactor`, `test`, `chore`, `ci`
- `scope`: changed package or subsystem (`agent`, `llmauth`, `server`, `db`, `web`, `detections`), optional

```text
feat(llmauth): add loopback auto-callback capture for PKCE flows
fix(web): reset credentials state after creating a task
docs(contributing): document local PostgreSQL and slim Docker workflows
```

## Contributing detection rules and detection tests

[`detections/`](detections/) holds defensive rules for detecting autonomous AI attacks: [Sigma](https://sigmahq.io) rules ([`detections/sigma/`](detections/sigma/)), [Suricata](https://suricata.io) network rules ([`detections/suricata/`](detections/suricata/)), a [MITRE ATT&CK](https://attack.mitre.org/) navigator layer ([`detections/attack/`](detections/attack/)), and reproducible tests ([`detections/tests/`](detections/tests/)). Eight automated suites enforce the rules below.

- **Ground every indicator in source.** Every string, User-Agent, or behavioral threshold must appear in this repository's source and cite its file (for example `kudeta-enrich/1.0` in `enrich/enrich.go`). [`detections/tests/indicators/`](detections/tests/indicators/) verifies bidirectional indicator parity. If you update [`detections/indicators/kudeta_indicators.csv`](detections/indicators/kudeta_indicators.csv), update [`detections/indicators/kudeta_indicators.misp.json`](detections/indicators/kudeta_indicators.misp.json) to match; [`detections/tests/misp/`](detections/tests/misp/) validates row-by-row parity with `pymisp`.
- **State limitations plainly.** Document false-positive risks and blind spots in the Sigma `description` and Suricata comments. Distinguish generic hunting leads from Kudeta-specific signatures.
- **Pass static validation.** Sigma rules must pass `sigma check --validation-config detections/tests/sigma_lint/validators.yml` (documented exceptions live in [`detections/tests/sigma_lint/validators.yml`](detections/tests/sigma_lint/validators.yml)). Suricata rules must load cleanly with `suricata -T`.
- **Ship reproducible tests.** Generate test inputs deterministically under [`detections/tests/`](detections/tests/) without committing binary pcaps. For Sigma correlation rules, verify multi-backend conversion with [`detections/tests/sigma_backends/`](detections/tests/sigma_backends/) and keep [`detections/README.md`](detections/README.md) aligned.
- **Keep the ATT&CK layer in sync.** Every `attack.*` tag change must update [`detections/attack/kudeta_navigator_layer.json`](detections/attack/kudeta_navigator_layer.json).
- **Keep detection material defensive only.** Do not include exploit walkthroughs or evasion advice.

Run individual suites or all eight together via Docker:

```bash
detections/tests/sigma/run.sh           # Sigma schema + backend conversion + indicator preservation
detections/tests/sigma_match/run.sh     # Atomic rules fire on malicious samples, stay quiet on benign
detections/tests/sigma_lint/run.sh      # Full SigmaHQ-convention validators
detections/tests/sigma_backends/run.sh  # Correlation rule portability across backends
detections/tests/suricata/run.sh        # Synthesize pcap -> suricata -r -> assert alert counts
detections/tests/attack/run.sh          # Bidirectional ATT&CK layer <-> rule tag check
detections/tests/indicators/run.sh      # Bidirectional indicator <-> source code check
detections/tests/misp/run.sh            # CSV <-> MISP event sync + pymisp validation

detections/tests/run-all.sh             # Run all eight suites in CI order
```

These suites run in [`.github/workflows/detections.yml`](.github/workflows/detections.yml) whenever `detections/` or the pinned source paths (`enrich/`, `selfupdate/`, `guard/`, `db/`, `cmd/kudeta/main.go`) change. See [`detections/README.md`](detections/README.md) and [`detections/tests/README.md`](detections/tests/README.md) for the rule index and assertion details.

## AI-assisted contributions and anti-slop policy

Contributors may use AI coding assistants, but every pull request, issue, and security report remains the human author's full responsibility.

- **Disclose AI assistance** in the pull request template when AI generated or substantially edited code, tests, or documentation.
- **Understand and verify every line.** Do not submit unreviewed bulk changes, speculative refactors, or boilerplate wrappers. Every PR must include the exact commands you ran locally and their observed pass output.
- **Keep tests behavioral.** Tests must verify real invariants or bug reproductions, not mirror implementation internals or weaken assertions to pass.
- **Respect repository boundaries and voice.** Follow [`AGENTS.md`](AGENTS.md) and [`DESIGN.md`](DESIGN.md) for UI/copy craft, avoid AI filler in docs and comments, and keep diffs tightly scoped to the stated issue.
- **Zero tolerance for automated slop submissions.** Unverified, hallucinated, or mass-generated pull requests and security advisories will be closed without review.

## License

Kudeta is distributed under the **GNU Affero General Public License v3.0 or later (AGPL-3.0-or-later)**. By submitting a contribution, you agree that your contribution is released under the same license. If you modify Kudeta and provide it to users over a network, you must make the complete corresponding source code available to those users. Full terms are in [`LICENSE`](LICENSE).
