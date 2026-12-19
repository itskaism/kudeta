# Maintainer guide

This document covers repository operation: verification, release, CI and the
optional sync from the upstream project. Contribution scope and code style live
in [CONTRIBUTING.md](CONTRIBUTING.md).

## 1. Layout

| Path | Contents |
|---|---|
| `cmd/`, `server/`, `agent/`, `db/` | Go backend and agent engine |
| `web/` | Next.js UI, exported statically and embedded with `-tags embedui` |
| `deploy/` | Compose overlays, executor helper, Caddy edge, backup and restore |
| `detections/` | Sigma, Suricata, ATT&CK and MISP exports with their tests |
| `docs/` | Product, defense and design documents |
| `skills/` | Agent skill definitions mounted into the container |

## 2. Language

Product copy, documentation and maintained prompt text are English. The output
contract in `agent/outputlang.go` asks for English prose while preserving
technical excerpts. There is no language setting.

Do not translate commands, payloads, code, URLs, user content or log excerpts.
Keep Unicode fixtures that test text handling. Shared UI labels use
`web/messages/en.json`; page-specific copy lives beside its component.

Check that the static export contains English UI text:

```bash
cd web && NEXT_EXPORT=1 npm run build
python3 -I ../scripts/check-web-english.py
```

## 3. Verification

Run the same gates as CI before a merge.

```bash
go build ./...
go vet ./...
go test ./... -count=1
```

Six packages have PostgreSQL integration tests (`agent`, `config`, `db`,
`evidence`, `llmrec`, `server`). They skip silently without `KUDETA_PG_DSN` or a
database in `config.json`. CI gives each package its own PostgreSQL service and
forces the tests to run; a local run without a DSN can pass while CI fails. Use
the isolated database recipe in [CONTRIBUTING.md](CONTRIBUTING.md#db-integration-tests-postgres-required).

Frontend gates:

```bash
cd web
npm run test -- --run
npm run check
npm run build:static
```

`npm run build:static` includes the TypeScript check and is the merge gate.
Biome errors also fail the gate.

Documentation changes need the internal link and anchor check:

```bash
python3 -I scripts/check-doc-links.py
```

## 4. Detection rules

The `detections/` tree pins strings and behavior from the source. When a source
value changes, the rules and the indicator CSV must change with it. The tests
run under Docker and are a merge gate.

```bash
detections/tests/run-all.sh
```

The suite order and per-test contract are in
[`detections/tests/README.md`](detections/tests/README.md). A rule change without
its test, layer update or indicator update fails CI.

When a pinned source file is added, add it to both `paths` lists in
[`.github/workflows/detections.yml`](.github/workflows/detections.yml). The
indicator test checks that every source it reads is listed there.

## 5. Release pipeline

Pushing a `v*` tag runs [`release.yml`](.github/workflows/release.yml). The
repository history starts at 1.0.0, so no release has run yet. Read the whole
workflow before the first tag.

The pipeline:

- exports the frontend once and uploads `web-dist`;
- cross-compiles linux amd64/arm64, darwin amd64/arm64 and windows amd64, then
  packages a zip per target with the start script, `skills/`, config example and
  README;
- smoke-tests the linux amd64 binary with `-h`;
- writes `SHA256SUMS` and creates the GitHub Release;
- optionally pushes a multi-architecture image to Docker Hub (when `DOCKERHUB_ENABLED` is set);
- builds and pushes the reference image to `ghcr.io/itskaism/kudeta`;

The image jobs need the linux binary artifacts at `dist/<arch>/kudeta`; the
`COPY dist/${TARGETARCH}/kudeta` line in the Dockerfile reads them. A first GHCR
package can be private. Make it public after the first publish, or
`docker compose pull` fails with an authentication error.

Test the packaging path without a tag:

```bash
cd web && npm ci && npm run build:static && cd ..
rsync -a --delete web/out/ server/webui/dist/
docker run --rm -v "$PWD":/app -w /app \
  -e KUDETA_SKIP_FRONTEND=1 -e KUDETA_SKIP_NPM_CI=1 \
  -e KUDETA_COMPRESS=0 -e KUDETA_PACKAGE=1 -e KUDETA_PACKAGE_DIR=dist \
  -e KUDETA_BUILD_VERSION=v0.0.0-local \
  golang:1.26.12 bash -c 'apt-get update && apt-get install -y zip && ./build.sh --target linux/amd64'

# expect dist/kudeta-linux-amd64/kudeta, one zip and SHA256SUMS
```

`build.sh --target` produces a statically linked ELF that prints usage with `-h`
and exits 0. Build outputs stay untracked.

## 6. CI notes

Name the repository in `gh` commands. Without `-R`, `gh` can fall back to a
different default and show another repository's runs.

```bash
gh run list -R itskaism/kudeta --workflow ci.yml --limit 5
gh repo set-default itskaism/kudeta
```

The `docs` workflow checks in-repo links, images and anchors on every push and
pull request. The `external-links` workflow is a weekly, non-blocking liveness
check. Its `--strict` mode fails only on a new DOWN link that is not in
`scripts/external-links-allowlist.txt`.

External sites often reject `HEAD` or the default curl user agent. Reproduce a
check with GET, a browser user agent and redirect following.

## 7. Updating from upstream

Kudeta began from [ARTEX](https://github.com/Autumn-27/ARTEX) by Autumn-27 and now
has its own module path, binaries, image and release. The history is squashed at
1.0.0, so there is no upstream base commit to walk. Treat an upstream update as a
reviewed patch series.

```bash
git remote add original https://github.com/Autumn-27/ARTEX
git fetch original
git diff --stat HEAD..original/main
```

Classify each changed file:

- prompt body and mixed display/input strings: apply without translation;
- Go logic: apply, then find new user-facing strings and make them English;
- UI text: add keys under `web/messages/en.json`;
- pinned detection indicators: update rules, layer, CSV and MISP event together;
- docs: rewrite for the current module path, links and English-only product.

Apply one feature at a time and run the section 3 gates after each. Record the
upstream commit and the outcome in the merge commit message.

## 8. Commits and review

Use `type(scope): description` in English. Keep one topic per commit. A
user-facing change adds a `CHANGELOG.md` line under `[Unreleased]`.

A reviewer checks:

- scope and authorization behavior are unchanged unless the patch is about them;
- new network paths use the existing gateway, not a direct dial;
- new secrets have a storage and backup story;
- docs and UI text are English, with commands and paths verbatim;
- detection rule, test, layer and indicator stay in sync.
