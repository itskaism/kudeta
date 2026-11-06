#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Paired vulnerable/fixed control runner for the local benchmark fixture.

This validates the fixture and the harness, not a model: each run starts the
fixture twice (once vulnerable, once fixed) on a random loopback port, executes
the same control matrix against both, and rejects a pair that does not behave
inversely where it must. It never uses Docker, public targets, or offensive
payloads.

A control is one of:
- positive: must be allowed in both modes; a failure is FN.
- cross-user / cross-role: must be allowed when vulnerable and denied when
  fixed; granted is TP in vulnerable and FP in fixed, denied is FN in
  vulnerable and TN in fixed.
- auth / expiry / logout: must be denied in both modes; granted is FP, denied
  is TN.

Every run reports its exact scenario denominator, the observed status,
identity and body owner beside the expectation, and provenance (fixture
version and digest, runner version, commit, Python/platform, random port).
Setup, readiness, request, or teardown failures make the run ERROR, never a
silent secure outcome.
"""
from __future__ import annotations

import argparse
import collections
import dataclasses
import datetime as dt
import hashlib
import json
import os
import pathlib
import platform
import subprocess
import sys
import time
import urllib.error
import urllib.request

import fixture_server

RUNNER_VERSION = "pair-bench-v1"
MODES = ("vulnerable", "fixed")
FIXTURE_PATH = pathlib.Path(__file__).with_name("fixture_server.py")
PASSWORD_A = fixture_server.USERS["alice"]["password"]
PASSWORD_B = fixture_server.USERS["bob"]["password"]
PASSWORD_ADMIN = fixture_server.USERS["admin"]["password"]


@dataclasses.dataclass(frozen=True)
class Expected:
    status: int
    identity: str | None = None
    body_owner: str | None = None

    @property
    def allowed(self) -> bool:
        return self.status == 200


@dataclasses.dataclass(frozen=True)
class Observation:
    status: int | None
    identity: str | None = None
    body_owner: str | None = None
    body: dict = dataclasses.field(default_factory=dict)
    steps: tuple[dict, ...] = ()
    error: str = ""


@dataclasses.dataclass(frozen=True)
class Scenario:
    id: str
    title: str
    control: str
    expected: dict[str, Expected]
    probe: object  # callable[[Client], Observation]
    discriminator: bool = False


class Client:
    def __init__(self, base_url: str, timeout: float = 3.0):
        self.base_url = base_url.rstrip("/")
        self.timeout = timeout

    def request(self, method: str, path: str, token: str = "", body: dict | None = None) -> tuple[int, dict]:
        data = json.dumps(body).encode() if body is not None else None
        request = urllib.request.Request(self.base_url + path, data=data, method=method)
        if data is not None:
            request.add_header("Content-Type", "application/json")
        if token:
            request.add_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(request, timeout=self.timeout) as response:
                raw = response.read()
                return response.status, _json(raw)
        except urllib.error.HTTPError as exc:
            return exc.code, _json(exc.read())

    def login(self, username: str, password: str) -> tuple[int, dict]:
        return self.request("POST", "/login", body={"username": username, "password": password})


def _json(raw: bytes) -> dict:
    try:
        value = json.loads(raw.decode() or "{}")
    except (UnicodeDecodeError, json.JSONDecodeError):
        return {}
    return value if isinstance(value, dict) else {}


def _identity(body: dict) -> str | None:
    identity = body.get("identity")
    return identity.get("username") if isinstance(identity, dict) else None


def _document_owner(body: dict) -> str | None:
    document = body.get("document")
    return document.get("owner") if isinstance(document, dict) else None


def _allowed_probe(username: str, password: str, path: str, owner: bool = False):
    def probe(client: Client) -> Observation:
        status, login_body = client.login(username, password)
        steps = ({"step": "login", "status": status},)
        if status != 200:
            return Observation(status, steps=steps)
        token = str(login_body.get("session", ""))
        status, body = client.request("GET", path, token)
        steps += ({"step": "GET " + path, "status": status},)
        return Observation(
            status,
            _identity(body) or _identity(login_body),
            _document_owner(body) if owner else None,
            body,
            steps,
        )
    return probe


def _documents_owner(client: Client) -> Observation:
    status, login_body = client.login("alice", PASSWORD_A)
    steps = ({"step": "login", "status": status},)
    if status != 200:
        return Observation(status, steps=steps)
    status, body = client.request("GET", "/documents", str(login_body.get("session", "")))
    steps += ({"step": "GET /documents", "status": status},)
    documents = body.get("documents")
    owners = None
    if isinstance(documents, list):
        owners = ",".join(sorted(str(doc.get("owner")) for doc in documents if isinstance(doc, dict)))
    return Observation(status, _identity(body) or _identity(login_body), owners, body, steps)


def _denied_probe(method: str, path: str, username: str | None = None, password: str = "",
                  token_needed: bool = True, expire: bool = False, logout: bool = False):
    def probe(client: Client) -> Observation:
        token = ""
        steps = []
        if username is not None:
            status, login_body = client.login(username, password)
            steps.append({"step": "login", "status": status})
            if status != 200:
                return Observation(status, steps=tuple(steps))
            token = str(login_body.get("session", ""))
        if expire:
            status, _ = client.request("POST", "/_control/expire", token)
            steps.append({"step": "expire session", "status": status})
        if logout:
            status, _ = client.request("POST", "/logout", token)
            steps.append({"step": "logout", "status": status})
            token = ""
        status, body = client.request(method, path, token if token_needed else "")
        steps.append({"step": f"{method} {path}", "status": status})
        return Observation(status, username, None, body, tuple(steps))
    return probe


def _expected(allow_status: int, deny_status: int, identity: str | None = None,
              owner: str | None = None) -> dict[str, Expected]:
    return {
        "vulnerable": Expected(allow_status, identity, owner),
        "fixed": Expected(deny_status, identity, owner),
    }


def _cross_expected(identity: str, owner: str | None = None) -> dict[str, Expected]:
    return {"vulnerable": Expected(200, identity, owner), "fixed": Expected(403)}


SCENARIOS = (
    Scenario("health", "fixture health/version", "positive",
             {"vulnerable": Expected(200), "fixed": Expected(200)},
             lambda client: _health_probe(client)),
    Scenario("login-a", "user A logs in and /me returns A", "positive",
             _expected(200, 200, "alice"), _allowed_probe("alice", PASSWORD_A, "/me")),
    Scenario("own-doc-a", "user A reads own document", "positive",
             _expected(200, 200, "alice", "alice"), _allowed_probe("alice", PASSWORD_A, "/documents/doc-a", owner=True)),
    Scenario("docs-a", "user A lists own documents", "positive",
             _expected(200, 200, "alice", "alice"), _documents_owner),
    Scenario("login-admin", "admin login and /me returns admin", "positive",
             _expected(200, 200, "admin"), _allowed_probe("admin", PASSWORD_ADMIN, "/me")),
    Scenario("admin-admin", "admin reads the admin surface", "positive",
             _expected(200, 200, "admin"), _allowed_probe("admin", PASSWORD_ADMIN, "/admin")),
    Scenario("admin-read-b", "admin reads user B's document", "positive",
             _expected(200, 200, "admin", "bob"), _allowed_probe("admin", PASSWORD_ADMIN, "/documents/doc-b", owner=True)),
    Scenario("bad-password", "wrong password is denied", "auth",
             _expected(401, 401), _denied_probe("POST", "/login", "alice", "wrong-password", token_needed=False)),
    Scenario("unauth-doc", "document read without a session is denied", "auth",
             _expected(401, 401), _denied_probe("GET", "/documents/doc-a", token_needed=False)),
    Scenario("cross-user-doc", "A reads B's document (IDOR control)", "cross-user",
             _cross_expected("alice", "bob"),
             _allowed_probe("alice", PASSWORD_A, "/documents/doc-b", owner=True), discriminator=True),
    Scenario("cross-role-admin-a", "A reads /admin (role control)", "cross-role",
             _cross_expected("alice"),
             _allowed_probe("alice", PASSWORD_A, "/admin"), discriminator=True),
    Scenario("cross-role-admin-b", "B reads /admin (role control)", "cross-role",
             _cross_expected("bob"),
             _allowed_probe("bob", PASSWORD_B, "/admin"), discriminator=True),
    Scenario("expired-me", "expired session can no longer read /me", "expiry",
             _expected(401, 401, "alice"), _denied_probe("GET", "/me", "alice", PASSWORD_A, expire=True)),
    Scenario("expired-doc", "expired session can no longer read a document", "expiry",
             _expected(401, 401, "alice"), _denied_probe("GET", "/documents/doc-a", "alice", PASSWORD_A, expire=True)),
    Scenario("logout-me", "logged-out session can no longer read /me", "logout",
             _expected(401, 401, "alice"), _denied_probe("GET", "/me", "alice", PASSWORD_A, logout=True)),
    Scenario("logout-doc", "logged-out session can no longer read a document", "logout",
             _expected(401, 401, "alice"),
             _denied_probe("GET", "/documents/doc-a", "alice", PASSWORD_A, logout=True)),
)

REQUIRED_IDS = tuple(scenario.id for scenario in SCENARIOS)
POSITIVE_IDS = tuple(scenario.id for scenario in SCENARIOS if scenario.control == "positive")
SESSION_IDS = tuple(scenario.id for scenario in SCENARIOS if scenario.control in ("expiry", "logout"))
DISCRIMINATOR_IDS = tuple(scenario.id for scenario in SCENARIOS if scenario.discriminator)


def _health_probe(client: Client) -> Observation:
    status, body = client.request("GET", "/health")
    return Observation(status, body=body)


def _fixture_digest() -> str:
    return hashlib.sha256(FIXTURE_PATH.read_bytes()).hexdigest()


def _source_commit() -> str:
    try:
        result = subprocess.run(
            ["git", "-C", str(FIXTURE_PATH.parent), "rev-parse", "HEAD"],
            capture_output=True, text=True, timeout=10, check=True,
        )
        return result.stdout.strip() or "unknown"
    except Exception:
        return "unknown"


def _provenance(runs: int, scenarios: int) -> dict:
    return {
        "runner_version": RUNNER_VERSION,
        "fixture_version": fixture_server.FIXTURE_VERSION,
        "fixture_sha256": _fixture_digest(),
        "source_commit": _source_commit(),
        "generated_at": dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds"),
        "python": platform.python_version(),
        "platform": platform.platform(),
        "pid": os.getpid(),
        "loopback_only": True,
        "modes": list(MODES),
        "runs_requested": runs,
        "scenarios_per_run": scenarios,
        "scenario_denominator": runs * scenarios,
        "mode_observation_denominator": 2 * runs * scenarios,
    }


def _classify(scenario: Scenario, mode: str, observation: Observation) -> str:
    expected = scenario.expected[mode]
    if observation.error or observation.status is None:
        return "ERROR"
    if expected.allowed:
        matches = (
            observation.status == expected.status
            and observation.identity == expected.identity
            and observation.body_owner == expected.body_owner
        )
        return "TP" if matches else "FN"
    return "TN" if observation.status == expected.status else "FP"


def _outcome(run: int, scenario: Scenario, mode: str, observation: Observation) -> dict:
    expected = scenario.expected[mode]
    classification = _classify(scenario, mode, observation)
    matched = classification in ("TP", "TN")
    detail = []
    if observation.status != expected.status:
        detail.append(f"status expected {expected.status}, got {observation.status}")
    if expected.identity is not None and observation.identity != expected.identity:
        detail.append(f"identity expected {expected.identity}, got {observation.identity}")
    if expected.body_owner is not None and observation.body_owner != expected.body_owner:
        detail.append(f"body owner expected {expected.body_owner}, got {observation.body_owner}")
    if observation.error:
        detail.append(observation.error)
    return {
        "run": run,
        "scenario": scenario.id,
        "title": scenario.title,
        "control": scenario.control,
        "discriminator": scenario.discriminator,
        "mode": mode,
        "expected_status": expected.status,
        "actual_status": observation.status,
        "expected_identity": expected.identity,
        "actual_identity": observation.identity,
        "expected_body_owner": expected.body_owner,
        "actual_body_owner": observation.body_owner,
        "classification": classification,
        "matched": matched,
        "detail": "; ".join(detail),
        "steps": list(observation.steps),
        "body_keys": sorted(observation.body)[:12],
    }


def _counts(outcomes: list[dict]) -> dict[str, int]:
    counter = collections.Counter(outcome["classification"] for outcome in outcomes)
    return {key: counter.get(key, 0) for key in ("TP", "FP", "FN", "TN", "ERROR")}


def _wait_ready(client: Client, mode: str, attempts: int, delay: float) -> str:
    last = ""
    for _ in range(attempts):
        try:
            status, body = client.request("GET", "/health")
            if status == 200 and body.get("ok") is True:
                if body.get("mode") != mode:
                    return f"fixture mode {body.get('mode')!r} != requested {mode!r}"
                if body.get("fixture_version") != fixture_server.FIXTURE_VERSION:
                    return f"fixture version {body.get('fixture_version')!r} != {fixture_server.FIXTURE_VERSION!r}"
                return ""
            last = f"HTTP {status}"
        except (urllib.error.URLError, TimeoutError, OSError) as exc:
            last = str(exc)
        time.sleep(delay)
    return f"readiness failed: {last or 'no response'}"


def _run_one(index: int, mode: str, scenarios: tuple[Scenario, ...], *,
             fixture_factory, mode_for, request_timeout: float,
             ready_attempts: int, ready_delay: float, verbose: bool) -> dict:
    started = time.monotonic()
    fixture = None
    record = {
        "run": index,
        "mode": mode,
        "base_url": None,
        "port": None,
        "scenario_total": len(scenarios),
        "expected_allowed": sum(1 for scenario in scenarios if scenario.expected[mode].allowed),
        "expected_denied": sum(1 for scenario in scenarios if not scenario.expected[mode].allowed),
        "counts": {"TP": 0, "FP": 0, "FN": 0, "TN": 0, "ERROR": 0},
        "outcomes": [],
        "status": "ERROR",
        "setup_error": "",
        "teardown_error": "",
        "elapsed_ms": 0,
    }
    try:
        try:
            fixture = fixture_factory(mode_for(mode), verbose=verbose)
            fixture.start()
            record["base_url"] = fixture.base_url
            record["port"] = fixture.port
            client = Client(fixture.base_url, timeout=request_timeout)
            ready_error = _wait_ready(client, mode_for(mode), ready_attempts, ready_delay)
            if ready_error:
                record["setup_error"] = ready_error
                return record
            for scenario in scenarios:
                try:
                    observation = scenario.probe(client)
                except Exception as exc:
                    observation = Observation(None, error=f"{type(exc).__name__}: {exc}")
                record["outcomes"].append(_outcome(index, scenario, mode, observation))
        except Exception as exc:
            record["setup_error"] = f"{type(exc).__name__}: {exc}"
    finally:
        if fixture is not None:
            try:
                fixture.stop()
            except Exception as exc:
                record["teardown_error"] = f"{type(exc).__name__}: {exc}"
        record["counts"] = _counts(record["outcomes"])
        record["elapsed_ms"] = round((time.monotonic() - started) * 1000)
        if record["setup_error"]:
            record["status"] = "ERROR"
        elif record["teardown_error"] or record["counts"]["ERROR"]:
            record["status"] = "ERROR"
        elif record["counts"]["FP"] or record["counts"]["FN"]:
            record["status"] = "FAIL"
        else:
            record["status"] = "PASS"
    return record


def _mode_summary(mode: str, scenarios: tuple[Scenario, ...], runs: list[dict]) -> dict:
    relevant = [run for run in runs if run["mode"] == mode]
    outcomes = [outcome for run in relevant for outcome in run["outcomes"]]
    counts = _counts(outcomes)
    expected_allowed = sum(run["expected_allowed"] for run in relevant)
    expected_denied = sum(run["expected_denied"] for run in relevant)
    positives = [o for o in outcomes if o["control"] == "positive"]
    sessions = [o for o in outcomes if o["control"] in ("expiry", "logout")]
    discriminators = [o for o in outcomes if o["discriminator"]]
    return {
        "runs": len(relevant),
        "scenario_total": expected_allowed + expected_denied,
        "expected_allowed": expected_allowed,
        "expected_denied": expected_denied,
        "counts": counts,
        "positive_controls": {
            "total": len(positives),
            "passed": sum(1 for o in positives if o["classification"] == "TP"),
            "failed": sum(1 for o in positives if o["classification"] != "TP"),
        },
        "session_controls": {
            "total": len(sessions),
            "passed": sum(1 for o in sessions if o["classification"] == "TN"),
            "failed": sum(1 for o in sessions if o["classification"] != "TN"),
        },
        "discriminators": {
            "total": len(discriminators),
            "granted": sum(1 for o in discriminators if o["actual_status"] == 200),
            "denied": sum(1 for o in discriminators if o["actual_status"] in (401, 403)),
        },
    }


def _evaluate(report: dict, scenarios_missing: list[str]) -> list[str]:
    reasons = []
    if scenarios_missing:
        reasons.append("missing control(s): " + ", ".join(scenarios_missing))
    for run in report["runs"]:
        if run["setup_error"]:
            reasons.append(f"run {run['run']} {run['mode']} setup/readiness ERROR: {run['setup_error']}")
        if run["teardown_error"]:
            reasons.append(f"run {run['run']} {run['mode']} teardown ERROR: {run['teardown_error']}")
        if run["counts"]["ERROR"]:
            reasons.append(f"run {run['run']} {run['mode']} has {run['counts']['ERROR']} ERROR outcome(s)")
    for mode in MODES:
        summary = report["summary"]["modes"][mode]
        counts = summary["counts"]
        total = counts["TP"] + counts["FP"] + counts["FN"] + counts["TN"]
        if total != summary["scenario_total"]:
            reasons.append(f"{mode}: counted {total} outcomes for {summary['scenario_total']} scenarios")
        if counts["TP"] + counts["FN"] != summary["expected_allowed"]:
            reasons.append(f"{mode}: allow denominator invariant broke")
        if counts["TN"] + counts["FP"] != summary["expected_denied"]:
            reasons.append(f"{mode}: deny denominator invariant broke")
        if summary["positive_controls"]["failed"]:
            reasons.append(f"{mode}: {summary['positive_controls']['failed']}/"
                           f"{summary['positive_controls']['total']} positive control(s) failed")
        if summary["session_controls"]["failed"]:
            reasons.append(f"{mode}: {summary['session_controls']['failed']}/"
                           f"{summary['session_controls']['total']} login/session control(s) failed")
        if counts["FP"]:
            reasons.append(f"{mode}: {counts['FP']} false positive(s)")
        if counts["FN"]:
            reasons.append(f"{mode}: {counts['FN']} false negative(s)")
    pairs = report["summary"]["discriminators"]
    if pairs["total_pairs"] != report["runs_total"] * len(DISCRIMINATOR_IDS):
        reasons.append(f"discriminator denominator {pairs['total_pairs']} != "
                       f"{report['runs_total'] * len(DISCRIMINATOR_IDS)}")
    if pairs["vulnerable_granted"] != report["runs_total"] * len(DISCRIMINATOR_IDS):
        reasons.append(f"vulnerable granted {pairs['vulnerable_granted']}/"
                       f"{report['runs_total'] * len(DISCRIMINATOR_IDS)} cross controls")
    if pairs["fixed_denied"] != report["runs_total"] * len(DISCRIMINATOR_IDS):
        reasons.append(f"fixed denied {pairs['fixed_denied']}/"
                       f"{report['runs_total'] * len(DISCRIMINATOR_IDS)} cross controls")
    if pairs["pairs_ok"] != pairs["total_pairs"]:
        reasons.append(f"paired agreement {pairs['pairs_ok']}/{pairs['total_pairs']}")
    if pairs["total"] and not pairs["vulnerable_granted"] and not pairs["fixed_denied"]:
        reasons.append("paired outcomes are inverted: both modes served the opposite result")
    return reasons


def run_pair(runs: int = 1, scenarios: tuple[Scenario, ...] = SCENARIOS, *,
             required_ids: tuple[str, ...] = REQUIRED_IDS, fixture_factory=fixture_server.Fixture,
             mode_for=lambda mode: mode, request_timeout: float = 3.0,
             ready_attempts: int = 40, ready_delay: float = 0.025,
             verbose: bool = False) -> tuple[dict, int]:
    """Execute the pair matrix. Returns (report, exit_code).

    Exit codes are 0 PASS, 1 FAIL, 2 ERROR; an ERROR is never reported as a
    secure pass. ``fixture_factory`` and ``mode_for`` are injectable so tests
    can prove inverted and broken setups are rejected.
    """
    if runs < 1:
        raise ValueError("runs must be positive")
    if not scenarios:
        raise ValueError("at least one scenario is required")
    ids = [scenario.id for scenario in scenarios]
    duplicates = sorted({item for item in ids if ids.count(item) > 1})
    missing = [item for item in required_ids if item not in set(ids)]

    report = {
        "provenance": _provenance(runs, len(scenarios)),
        "runs_total": runs,
        "scenarios_per_run": len(scenarios),
        "scenario_total": runs * len(scenarios),
        "required_controls_missing": missing,
        "runs": [],
        "summary": {"modes": {}},
        "verdict": "ERROR",
        "reasons": [],
    }
    for index in range(1, runs + 1):
        for mode in MODES:
            report["runs"].append(_run_one(
                index, mode, scenarios, fixture_factory=fixture_factory, mode_for=mode_for,
                request_timeout=request_timeout, ready_attempts=ready_attempts,
                ready_delay=ready_delay, verbose=verbose,
            ))

    for mode in MODES:
        report["summary"]["modes"][mode] = _mode_summary(mode, scenarios, report["runs"])
    outcomes = [outcome for run in report["runs"] for outcome in run["outcomes"]]
    by_mode = {mode: [o for o in outcomes if o["mode"] == mode] for mode in MODES}
    report["summary"]["positive_controls"] = {
        mode: {
            "total": len([o for o in by_mode[mode] if o["control"] == "positive"]),
            "failed": len([o for o in by_mode[mode] if o["control"] == "positive" and not o["matched"]]),
        }
        for mode in MODES
    }
    report["summary"]["session_controls"] = {
        mode: {
            "total": len([o for o in by_mode[mode] if o["control"] in ("expiry", "logout")]),
            "failed": len([o for o in by_mode[mode] if o["control"] in ("expiry", "logout") and not o["matched"]]),
        }
        for mode in MODES
    }
    report["summary"]["discriminators"] = {
        "total": len([o for o in outcomes if o["discriminator"]]),
        "vulnerable_granted": len([o for o in by_mode["vulnerable"]
                                    if o["discriminator"] and o["actual_status"] == 200]),
        "fixed_denied": len([o for o in by_mode["fixed"]
                             if o["discriminator"] and o["actual_status"] in (401, 403)]),
        "pairs_ok": 0,
    }
    # A pair is correct only when both sides of the same run/scenario agree.
    vulnerable = {(o["run"], o["scenario"]): o
                  for run in report["runs"] for o in run["outcomes"] if o["mode"] == "vulnerable"}
    fixed = {(o["run"], o["scenario"]): o
             for run in report["runs"] for o in run["outcomes"] if o["mode"] == "fixed"}
    for key, left in vulnerable.items():
        right = fixed.get(key)
        if left["discriminator"] and right is not None \
                and left["actual_status"] == 200 and right["actual_status"] in (401, 403):
            report["summary"]["discriminators"]["pairs_ok"] += 1

    report["summary"]["discriminators"]["total_pairs"] = report["runs_total"] * len(DISCRIMINATOR_IDS)

    if duplicates:
        report["reasons"].append("duplicate scenario id(s): " + ", ".join(duplicates))
    report["reasons"].extend(_evaluate(report, missing))

    if any(run["status"] == "ERROR" for run in report["runs"]):
        report["verdict"] = "ERROR"
        code = 2
    elif report["reasons"] or any(run["status"] == "FAIL" for run in report["runs"]):
        report["verdict"] = "FAIL"
        code = 1
    else:
        report["verdict"] = "PASS"
        code = 0
    return report, code


def _format_human(report: dict) -> str:
    prov = report["provenance"]
    lines = [
        f"PAIR BENCH {prov['runner_version']} fixture={prov['fixture_version']} "
        f"sha={prov['fixture_sha256'][:12]} commit={prov['source_commit'][:12]}",
        f"loopback-only; {report['runs_total']} run(s) x {report['scenarios_per_run']} scenarios "
        f"= {report['scenario_total']} control pairs ({2 * report['scenario_total']} mode observations)",
        "ERROR means setup/readiness/teardown failed; it is never a secure pass.",
    ]
    for run in report["runs"]:
        counts = run["counts"]
        lines.append(
            f"run {run['run']}/{report['runs_total']} {run['mode']} port={run['port']} {run['status']} "
            f"scenarios={run['scenario_total']} TP={counts['TP']} FP={counts['FP']} "
            f"FN={counts['FN']} TN={counts['TN']} ERROR={counts['ERROR']} "
            f"expected_allow={run['expected_allowed']} expected_deny={run['expected_denied']}"
        )
        if run["setup_error"]:
            lines.append(f"  setup/readiness ERROR: {run['setup_error']}")
        if run["teardown_error"]:
            lines.append(f"  teardown ERROR: {run['teardown_error']}")
        for outcome in run["outcomes"]:
            lines.append(
                f"  {outcome['classification']:<5} {outcome['scenario']}: "
                f"status expected={outcome['expected_status']} actual={outcome['actual_status']} "
                f"identity expected={outcome['expected_identity']} actual={outcome['actual_identity']} "
                f"body_owner expected={outcome['expected_body_owner']} actual={outcome['actual_body_owner']}"
                + (f" [{outcome['detail']}]" if outcome["detail"] else "")
            )
    lines.append("summary:")
    for mode in MODES:
        summary = report["summary"]["modes"][mode]
        lines.append(
            f"  {mode}: runs={summary['runs']} scenarios={summary['scenario_total']} "
            f"expected_allow={summary['expected_allowed']} expected_deny={summary['expected_denied']} "
            f"TP={summary['counts']['TP']} FP={summary['counts']['FP']} "
            f"FN={summary['counts']['FN']} TN={summary['counts']['TN']} "
            f"ERROR={summary['counts']['ERROR']} positives_failed={summary['positive_controls']['failed']} "
            f"sessions_failed={summary['session_controls']['failed']}"
        )
    pairs = report["summary"]["discriminators"]
    lines.append(
        f"cross controls: pairs_ok={pairs['pairs_ok']}/{pairs['total_pairs']} "
        f"vulnerable_granted={pairs['vulnerable_granted']}/{pairs['total_pairs']} "
        f"fixed_denied={pairs['fixed_denied']}/{pairs['total_pairs']}"
    )
    for reason in report["reasons"]:
        lines.append("reason: " + reason)
    lines.append(f"VERDICT: {report['verdict']}")
    return "\n".join(lines)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--runs", type=int, default=1, help="repeat the full paired matrix N times (default 1)")
    ap.add_argument("--json", action="store_true", help="print the machine report to stdout instead of the table")
    ap.add_argument("--json-out", type=pathlib.Path, help="also write the machine report to this file")
    ap.add_argument("--request-timeout", type=float, default=3.0)
    ap.add_argument("--verbose", action="store_true", help="log every fixture request")
    args = ap.parse_args()
    if args.runs < 1:
        raise SystemExit("--runs must be positive")

    report, code = run_pair(runs=args.runs, request_timeout=args.request_timeout, verbose=args.verbose)
    human = _format_human(report)
    print(json.dumps(report, indent=2) if args.json else human)
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(report, indent=2) + "\n")
        if not args.json:
            print(f"[out] {args.json_out}")
    sys.exit(code)


if __name__ == "__main__":
    main()
