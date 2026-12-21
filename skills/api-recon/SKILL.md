---
name: api-recon
description: Invoke this skill when collecting a website's API endpoints.
---

# API Recon (frontend API reconnaissance)

Under an **authorized** engagement, map backend APIs (paths, methods, parameters, response shapes), frontend routes, and UI triggers (tabs, modals, table actions). Full phase appendices, grep recipes, `config.json` / `site_map.json` templates, and troubleshooting live in [reference.md](reference.md).

## Boundaries

API and parameter-surface reconnaissance only (no exploitation):
- **Allowed**: enumerate paths, methods, parameters, routes, and UI triggers; stub/mock client-side auth and query responses so the SPA renders post-login views and emits outbound requests.
- **Prohibited**: SQLi/XSS/privilege-escalation/brute-force/fuzzing, destructive operations, guessing credentials, real login attempts, or flows requiring a real backend session.
- **Mock rule**: empty tables and placeholder UI are expected under stubs; record outbound XHR/fetch/WS requests only.

## Scripts, gates, and output limits

Scripts under `<skill-dir>/scripts/` (use the skill base path reported by `Skill`, never a relative `skills/api-recon/...` path from a task workdir) are reference templates. Copy into a local `OUTDIR` (for example `./recon/`), adapt to the target, and log changes in `OUTDIR/CHANGES.md`.

- **Gate A (static, right after Phase 0)**: copy `harvest_static.py` (SPA) or `spider_mpa.py` (MPA) into `OUTDIR`, adjust regex/publicPath only if needed, and run immediately. Never `curl`/`grep`/`Read` >100 KB `index-*.js` bundles or hand-write ad-hoc extractors before Phase 1 completes.
- **Gate B (runtime, right after Phase 2)**: copy `runtime_harvest.js` / `preload.js` into `OUTDIR` and write `OUTDIR/config.json` (cookies/localStorage keys, neutralize fields/values, stubs, API prefix, routing mode).
- **Output limits**: bound greps (`| head -20` or `-m 5`), check counts with `wc -l`, and switch strategy after >=2 repeated failures.

## Roadmap (complete in order)

See [reference.md](reference.md) sections A through K for commands and templates:

1. **Phase 0 (Classify)**: inspect entry HTML, create `OUTDIR`. MPA (`<form>`, SSR) runs `spider_mpa.py`; SPA runs Phases 1-5.
2. **Gate A + Phase 1 (Static)**: run `python3 recon/harvest_static.py <BASE_URL> recon`; verify `api_static.txt`, `routes.txt`, and `js/` via `wc -l`.
3. **Phase 1b (Parameters)**: anchor window expansion + UI binding chains -> `param_candidates.json` (reference J & K).
4. **Phase 2 (Three auth gates)**: map render, interceptor, and content gates -> `config.json` (reference A).
5. **Gate B + Phase 3 (Runtime)**: run `depth` (`runtime_harvest.js`), `coverage` (`preload.js` + clicking nav/tabs/tables/toolbars), or `both`; complete the parameter trigger matrix -> `param_samples.json`.
6. **Phase 4 (Permission tree, if modules stay blank)**: run `extract_route_map.py` and `build_perm_tree.py`, update stubs, rerun Phase 3.
7. **Phase 5 (Merge & persist)**: merge `params_merged.json`, `api_merged.txt`, and `site_map.json`; persist all discovered services and endpoints with `insert_assets`.

## Definition of done

- Static harvest produced `api_static.txt`, `routes.txt`, and `js/`.
- Runtime rendered inside the post-login shell without redirecting to `/login`.
- Multi-sample trigger matrix + diff produced `params_merged.json` (never infer required/optional from one sample).
- All discovered services and endpoints persisted via `insert_assets`.

## Smoke path

Use `<skill-dir>` from the `Skill` tool output (worker CWD is `<dataDir>/tasks/<id>/i<intentID>`):

```sh
mkdir -p recon && cp "<skill-dir>/scripts/harvest_static.py" recon/
python3 recon/harvest_static.py <BASE_URL> recon
wc -l recon/api_static.txt recon/routes.txt
```
