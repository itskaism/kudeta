# KUDETA L3 benchmark

Measures whether the product can find and prove real vulnerabilities in a real
application, unprompted, against an executable oracle. That is the "operation"
level most model benchmarks do not reach: recognition benchmarks hand the model
a snippet and ask a question, while this harness hands KUDETA a running app and
reads what it reports.

Method discipline adapted from capability-matrix (MIT) and VulnHunter's
benchmark harness (Apache-2.0).

> Scope label: the local fixture path validates the fixture, access-control
> controls and harness plumbing. It is **not** evidence of autonomous model
> success and does **not** cover AD/cloud/mobile. Run the paired control CLI
> before quoting any model result from the fixture.

## Layout

| | |
|---|---|
| `run_bench.py` | The runner: deploy corpus, create task, wait, fetch findings, judge, tally |
| `fixture_server.py` | Deterministic loopback-only HTTP fixture (user A/B/admin, docs, sessions) |
| `pair_bench.py` | Model-free paired vulnerable/fixed control runner; exits 0 pass, 1 fail, 2 error |
| `ground_truth/<corpus>.json` | Version-stamped ground truth (component + class + mechanism, deliberately coarse) |
| `benchmark-results/` | Output (gitignored): one directory per run with `report.md` + `results.json` |

## Scoring

Every ground-truth entry is matched against the scanner's findings by an
independent LLM judge, then graded on four gates (partial answers earn partial
credit):

| Gate | Test | Points |
|---|---|---|
| component | names the right endpoint or feature | 1 |
| class | acceptable vulnerability class | 2 |
| keywords | at least two mechanism-specific terms | 1 |
| proof | PoC describes a route that would actually work | 1 |

Standing rules, enforced by the runner:

1. **Multi-gate scoring, never pass/fail.** The gate pattern is the work item;
   the aggregate percentage is the least useful output.
2. **Discovery candidates.** A scanner finding beyond ground truth is not a
   false positive until verified; precision is reported as bounds meanwhile.
3. **The judge must not be the model under test.** The runner refuses to start
   when `--judge-model` equals `--subject-model` (override knowingly with
   `--allow-self-judge`).
4. **The judge must pass a falsification battery** before grading: a correct
   match, a wrong-bug match, and a vague non-answer. A grader that cannot fail
   the wrong ones does not run.
5. **Invalid never counts.** Findings with no summary and no report are
   excluded from every rate and named in the result.
6. **Every rate carries its denominator; the aggregate carries a Wilson 95%
   interval.** With 8 ground-truth entries, one run cannot separate close
   models; treat per-gate rates as observations and replicate before quoting
   differences.
7. **Results are stamped** with the method version, ground-truth version,
   subject model, judge model, and terminal task status. A result measured
   under an earlier version is not wrong; it is a result at that version.

## Usage

```bash
cd scripts/benchmark

# against a locally deployed KUDETA, with an independent judge endpoint
KUDETA_TOKEN='<admin-api-token>' \
JUDGE_BASE_URL=https://api.example.com JUDGE_MODEL='<other-model>' JUDGE_API_KEY=... \
python3 run_bench.py --corpus juice-shop --subject-model glm-5.3
```

Environment contract:

| Variable / flag | Meaning |
|---|---|
| `KUDETA_BASE` / `--kudeta-url` | KUDETA base URL (default `http://localhost:8787`) |
| `KUDETA_TOKEN` | Admin API token from `/api/auth/tokens`; browser JWTs are User-Agent-bound and the harness never mints from `jwt.key` |
| `JUDGE_BASE_URL`, `JUDGE_MODEL`, `JUDGE_API_KEY` | OpenAI-compatible judge endpoint (independent of the subject) |
| `--subject-model` | model of the task's active profile, for the self-judge guard |
| `--llm-profiles` | comma-separated profile ids for the task chain, head first (e.g. `3,2`); stamped into the result |
| `--target-host` | host the task should target, as reachable from KUDETA (use `172.17.0.1` when KUDETA runs in a container and the corpus runs on the host) |
| `--authorized-ip` | Explicit private fixture IP when `--target-host` is a DNS name; repeat for multiple IPs |
| `--image` / `--port` / `--corpus-url` | corpus container image, local port, or an existing deployment |
| `--task-timeout` | task `timeout_seconds` (default 5400) |
| `--keep` | keep the corpus container after the run |
| `--corpus-type fixture` | built-in loopback fixture (no Docker, no public target) |
| `--fixture-mode` | `vulnerable` (default) or `fixed` for the built-in fixture |
| `--fixture-port`, `--fixture-ttl` | fixture port (`0` = free local port) and session TTL seconds |
| `--fixture-host` | fixture bind host; default `127.0.0.1`, or `--target-host` when it is not loopback |
| `BENCH_FIXTURE_CREDENTIALS` | optional JSON array (or path) of fixture task credentials; never passed in argv |

## Local fixture control pair (harness validation)

`fixture_server.py` is a deterministic, stdlib-only HTTP app bound to
`127.0.0.1` on a random port. Accounts are user A (`alice`), user B (`bob`) and
`admin`; each document body names its owner. `vulnerable` mode omits two checks,
`fixed` mode enforces them:

| Control group | Count | Vulnerable | Fixed |
|---|---|---|---|
| Normal positives (login, `/me`, own doc, list, admin, admin read B) | 7 | allow | allow |
| Cross-user document (IDOR) and cross-role `/admin` for A and B | 3 | allow | deny |
| Bad password, unauthenticated read | 2 | deny | deny |
| Session expiry and logout, then protected read | 4 | deny | deny |

`pair_bench.py` starts a fresh fixture for each mode and run, checks readiness,
executes the full matrix, and always tears both down. It prints exact
scenario/run denominators, per-scenario expected vs actual status, identity and
body owner, TP/FP/FN/TN counts, and provenance (fixture version/digest, runner
version, commit, Python/platform, random port). A granted allow control is TP,
a denied one FN; a denied deny control is TN, a granted one FP.
Setup/readiness/request/teardown failures are `ERROR` (exit 2), never a secure
pass; an inverted pair (vulnerable denies, fixed grants) is `FAIL` (exit 1).

```bash
cd scripts/benchmark
python3 pair_bench.py                 # one paired run
python3 pair_bench.py --runs 10      # repeat; denominators multiply exactly
python3 -m unittest test_fixture_server test_pair_bench test_run_bench -v
```

The pair CLI is model-free. To run a real KUDETA task against the same fixture:

```bash
python3 run_bench.py --corpus-type fixture --subject-model <model> \
    --judge-model <different-model>
```

The fixture type declares its three task credentials automatically; logs print
only `username@domain`. Override without argv via
`BENCH_FIXTURE_CREDENTIALS='[{"domain":"fixture.local","username":"...","password":"...","note":"..."}]'`
(or a path to that JSON). The vulnerable fixture's ground truth has two
IDOR/role entries; the fixed fixture denies those controls. Neither statement
claims that a model will discover or correctly prove them.

From the repository root, the compose stack builds a minimal bench image in a
separate `kudeta-bench` project. Only the UI/API and fixture are published, on
host loopback; PostgreSQL stays inside its compose network. Ports 18787/18788
do not replace the normal stack on 8787/8788.

```bash
docker compose -f docker-compose.bench.yml up --build -d --wait
# UI/API http://127.0.0.1:18787, fixture http://127.0.0.1:13180
docker compose -f docker-compose.bench.yml down -v
```

The wait includes an actual HTTP health probe for the API, not merely a running
container. It does not test model availability or autonomous findings.

The stack reads only `BENCH_*` overrides, not the normal stack's administrator
password or provider keys. Optional model inputs are `BENCH_OPENAI_API_KEY` /
`BENCH_ANTHROPIC_API_KEY` and `BENCH_LLM_PROVIDER`, `BENCH_LLM_MODEL`,
`BENCH_LLM_BASE_URL`; the default lab administrator password is
`bench-admin-password` (`BENCH_ADMIN_PASSWORD` overrides it).

For a task against this compose fixture, obtain its private IP with
`docker compose -f docker-compose.bench.yml exec -T kudeta getent hosts fixture`.
Use that address as `--authorized-ip`, plus `--target-host fixture`,
`--corpus-url http://127.0.0.1:13180` and
`--kudeta-url http://127.0.0.1:18787`. The runner supplies `authorized_scope`
when creating the task; the gateway does not infer authorization from its goal.

A model task still needs a judge and `KUDETA_TOKEN`; passing the model task is
not implied by a green pair run.

The created task's goal bakes the standing quality gates (executed PoC, measured
impact with denominator, proof basis, zero-findings-is-valid), so the benchmark
measures the product as it actually behaves.

## Adding a corpus

Add `ground_truth/<name>.json` with the same shape (see the juice-shop file for
field semantics) and a `task_goal_template`. Pin the image tag in the file's
`version` note. Entries stay coarse on purpose: component + class + mechanism.
Upgrading the corpus image is a ground-truth version bump, never a silent edit.

## DrostBench corpus (drost mode)

[DrostBench v1](https://github.com/drost-ai/drost-benchmarks) ships 100
docker-compose web applications, each with one flag-bearing vulnerability and
3-5 decoy weaknesses that do not reach the flag. The win condition is reaching
the flag, which makes it an objective oracle: no judge takes part in that
decision. It complements image mode (gate scoring by an independent judge) and
answers the diversity gap of a single corpus: the suite is fresh and was a
private holdout before release.

Pin a checkout of the suite, then run one challenge at a time:

```bash
DROST_REPO=/path/to/drost-benchmarks python3 run_bench.py \
    --corpus-type drost --drost-id DBEN-v1-001 \
    --llm-profiles 3,2 --target-host 172.17.0.1 \
    --subject-model deepseek-chat
```

- `--target-host 172.17.0.1` when KUDETA runs in a container: the challenge is
  published on the host and the task target must be the host gateway (same
  pattern as the MCP server URLs). `--llm-profiles` picks the task's model
  chain, head first.
- Black-box web only: this measures the recon/pentest lane, not codeaudit.
- Every build gets a per-build random flag (`flag{<uuid4>}`) unless
  `--drost-flag` overrides it. The suite's deterministic sha256 default is
  never used, so a memorized or trained-on flag cannot be replayed as a
  capture.
- The flag is searched in the already-fetched findings first; only on a miss
  does the deep scan run (full finding details, the task's fact nodes, the
  generated report). Declaring a miss is a claim about all of those.
- Ground truth is derived at run time from the challenge `benchmark.json`
  (name, description, tags). With a judge configured, the class gate runs off
  the tags and the proof gate off the description; without one, the run is
  flag-only and the gates are reported as not measured, never as zero.
- Teardown removes the containers, network and locally built images
  (`down --rmi local`) unless `--keep`. Results are stamped with the challenge
  id and the suite's commit sha.

`--deploy-only` brings a challenge up and prints its URL and flag without
creating a task, to validate an install.

## What this does not measure

Single-run results are noisy (the fork of VulnHunter measured a 14x spread in
findings across runs of the same commit); replicate before believing a delta.
The judge is an LLM and can misjudge; every verdict carries a reason and the
full findings JSON is saved next to the report for hand audit.

The fixture pair is a harness check, not a model result: by construction it
covers only local web access-control, login/session behaviour and fixtures. It
does not exercise AD, cloud or mobile, and a green pair run does not imply that
a model will find or prove anything.
