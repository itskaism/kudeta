#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Behavior tests for the paired vulnerable/fixed control runner.

These tests execute real loopback HTTP servers. They prove that the runner
discriminates the modes, rejects inversion and missing controls, keeps exact
denominators, reports actual ownership, treats setup/readiness failure as
ERROR, and tears every fixture down.

Run: python3 -m unittest test_pair_bench -v
"""
from __future__ import annotations

import json
import unittest
import urllib.error

import fixture_server
import pair_bench


class TrackingFactory:
    def __init__(self):
        self.created: list[fixture_server.Fixture] = []

    def __call__(self, mode: str, verbose: bool = False) -> fixture_server.Fixture:
        server = fixture_server.Fixture(mode, verbose=verbose)
        self.created.append(server)
        return server


class DeadFixture:
    base_url = "http://127.0.0.1:1"
    port = 1

    def __init__(self):
        self.stopped = False

    def start(self):
        return self

    def stop(self):
        self.stopped = True


class PairRunnerTests(unittest.TestCase):
    def test_pair_passes_with_exact_denominators_and_actual_ownership(self):
        factory = TrackingFactory()
        report, code = pair_bench.run_pair(runs=2, fixture_factory=factory)
        self.assertEqual((code, report["verdict"]), (0, "PASS"))
        self.assertEqual(report["runs_total"], 2)
        self.assertEqual(report["scenarios_per_run"], len(pair_bench.SCENARIOS))
        self.assertEqual(report["scenario_total"], 2 * len(pair_bench.SCENARIOS))
        self.assertEqual(len(report["runs"]), 4)
        self.assertEqual(len(factory.created), 4)

        vulnerable = report["summary"]["modes"]["vulnerable"]
        fixed = report["summary"]["modes"]["fixed"]
        self.assertEqual(vulnerable["scenario_total"], 2 * len(pair_bench.SCENARIOS))
        self.assertEqual(fixed["scenario_total"], 2 * len(pair_bench.SCENARIOS))
        self.assertEqual(vulnerable["counts"]["TP"], 2 * 10)
        self.assertEqual(vulnerable["counts"]["TN"], 2 * 6)
        self.assertEqual(fixed["counts"]["TP"], 2 * 7)
        self.assertEqual(fixed["counts"]["TN"], 2 * 9)
        self.assertEqual(vulnerable["counts"]["FP"] + vulnerable["counts"]["FN"], 0)
        self.assertEqual(fixed["counts"]["FP"] + fixed["counts"]["FN"], 0)
        self.assertEqual(report["summary"]["discriminators"]["pairs_ok"], 6)

        cross = next(o for run in report["runs"] for o in run["outcomes"]
                     if o["scenario"] == "cross-user-doc" and o["mode"] == "vulnerable")
        self.assertEqual((cross["actual_status"], cross["actual_identity"], cross["actual_body_owner"]),
                         (200, "alice", "bob"))
        fixed_cross = next(o for run in report["runs"] for o in run["outcomes"]
                           if o["scenario"] == "cross-user-doc" and o["mode"] == "fixed")
        self.assertEqual(fixed_cross["actual_status"], 403)
        for run in report["runs"]:
            self.assertTrue(run["base_url"].startswith("http://127.0.0.1:"))
            self.assertTrue(run["port"] > 0)
            for outcome in run["outcomes"]:
                for key in ("actual_status", "actual_identity", "actual_body_owner", "expected_status"):
                    self.assertIn(key, outcome)

    def test_every_run_is_torn_down(self):
        factory = TrackingFactory()
        report, code = pair_bench.run_pair(runs=2, fixture_factory=factory)
        self.assertEqual(code, 0)
        ports = [run["port"] for run in report["runs"]]
        for server in factory.created:
            self.assertIsNone(server.thread)
        for port in ports:
            with self.assertRaises(urllib.error.URLError):
                pair_bench.Client(f"http://127.0.0.1:{port}", timeout=0.4).request("GET", "/health")

    def test_inverted_modes_are_rejected(self):
        swap = lambda mode: "fixed" if mode == "vulnerable" else "vulnerable"
        report, code = pair_bench.run_pair(runs=1, mode_for=swap)
        self.assertEqual((code, report["verdict"]), (1, "FAIL"))
        self.assertEqual(report["summary"]["modes"]["vulnerable"]["counts"]["FN"], 3)
        self.assertEqual(report["summary"]["modes"]["fixed"]["counts"]["FP"], 3)
        self.assertEqual(report["summary"]["discriminators"]["pairs_ok"], 0)
        self.assertTrue(any("cross controls" in reason for reason in report["reasons"]))

    def test_missing_control_is_rejected(self):
        scenarios = tuple(s for s in pair_bench.SCENARIOS if s.id != "cross-role-admin-b")
        report, code = pair_bench.run_pair(runs=1, scenarios=scenarios)
        self.assertEqual((code, report["verdict"]), (1, "FAIL"))
        self.assertIn("cross-role-admin-b", report["required_controls_missing"])
        self.assertTrue(any("missing control" in reason for reason in report["reasons"]))

    def test_setup_failure_is_error_not_secure(self):
        def broken(_mode: str, verbose: bool = False):
            raise RuntimeError("cannot bind fixture")

        report, code = pair_bench.run_pair(runs=1, fixture_factory=broken)
        self.assertEqual((code, report["verdict"]), (2, "ERROR"))
        for run in report["runs"]:
            self.assertEqual(run["status"], "ERROR")
            self.assertIn("cannot bind fixture", run["setup_error"])
            self.assertEqual(run["counts"]["TP"] + run["counts"]["TN"], 0)
            self.assertEqual(run["scenario_total"], len(pair_bench.SCENARIOS))

    def test_readiness_failure_is_error_not_secure(self):
        report, code = pair_bench.run_pair(
            runs=1, fixture_factory=lambda *a, **k: DeadFixture(),
            ready_attempts=2, ready_delay=0.01)
        self.assertEqual((code, report["verdict"]), (2, "ERROR"))
        self.assertTrue(all(run["setup_error"].startswith("readiness failed") for run in report["runs"]))

    def test_allow_control_rejects_wrong_identity_and_owner(self):
        scenario = next(s for s in pair_bench.SCENARIOS if s.id == "own-doc-a")
        wrong_owner = pair_bench.Observation(200, "alice", "bob")
        wrong_identity = pair_bench.Observation(200, "bob", "alice")
        self.assertEqual(pair_bench._classify(scenario, "fixed", wrong_owner), "FN")
        self.assertEqual(pair_bench._classify(scenario, "fixed", wrong_identity), "FN")
        self.assertEqual(pair_bench._classify(scenario, "fixed", pair_bench.Observation(200, "alice", "alice")), "TP")

    def test_deny_control_requires_exact_status(self):
        scenario = next(s for s in pair_bench.SCENARIOS if s.id == "cross-user-doc")
        self.assertEqual(pair_bench._classify(scenario, "fixed", pair_bench.Observation(403, "alice")), "TN")
        self.assertEqual(pair_bench._classify(scenario, "fixed", pair_bench.Observation(200, "alice", "bob")), "FP")
        self.assertEqual(pair_bench._classify(scenario, "fixed", pair_bench.Observation(500, "alice")), "FP")

    def test_non_positive_auth_false_positive_still_fails(self):
        scenario = pair_bench.Scenario(
            "health-as-deny", "health wrongly expected to require auth", "auth",
            {"vulnerable": pair_bench.Expected(401), "fixed": pair_bench.Expected(401)},
            pair_bench._denied_probe("GET", "/health", token_needed=False))
        report, code = pair_bench.run_pair(
            runs=1, scenarios=(scenario,), required_ids=(scenario.id,))
        self.assertEqual((code, report["verdict"]), (1, "FAIL"))
        self.assertEqual(report["summary"]["modes"]["vulnerable"]["counts"]["FP"], 1)
        self.assertTrue(any("false positive" in reason for reason in report["reasons"]))

    def test_runs_must_be_positive(self):
        with self.assertRaises(ValueError):
            pair_bench.run_pair(runs=0)
        with self.assertRaises(ValueError):
            pair_bench.run_pair(runs=1, scenarios=())

    def test_report_has_provenance_and_no_fixture_passwords(self):
        report, code = pair_bench.run_pair(runs=1)
        self.assertEqual(code, 0)
        prose = json.dumps(report)
        self.assertNotIn(fixture_server.USERS["alice"]["password"], prose)
        self.assertNotIn(fixture_server.USERS["admin"]["password"], prose)
        self.assertEqual(report["provenance"]["fixture_version"], fixture_server.FIXTURE_VERSION)
        self.assertRegex(report["provenance"]["fixture_sha256"], r"^[0-9a-f]{64}$")
        self.assertEqual(report["provenance"]["scenario_denominator"], len(pair_bench.SCENARIOS))
        self.assertIn("VERDICT: PASS", pair_bench._format_human(report))


if __name__ == "__main__":
    unittest.main()
