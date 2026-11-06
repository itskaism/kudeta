#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Tests for fixture lifecycle and optional credential handoff in run_bench.

Run: python3 -m unittest test_run_bench -v
"""
from __future__ import annotations

import json
import tempfile
import types
import unittest
import urllib.error
import urllib.request

import fixture_server
import run_bench




class CredentialEnvTests(unittest.TestCase):
    def test_unset_is_empty(self):
        self.assertEqual(run_bench.fixture_credentials({}), [])

    def test_json_array_is_parsed(self):
        raw = json.dumps([{"domain": "fixture.local", "username": "alice",
                           "password": "secret", "note": "A"}])
        self.assertEqual(run_bench.fixture_credentials({"BENCH_FIXTURE_CREDENTIALS": raw}), [
            {"domain": "fixture.local", "username": "alice", "password": "secret", "note": "A"},
        ])

    def test_json_file_is_read(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = f"{tmp}/credentials.json"
            with open(path, "w") as handle:
                json.dump({"credentials": [{"domain": "fixture.local", "username": "bob",
                                            "password": "secret2", "note": ""}]}, handle)
            credentials = run_bench.fixture_credentials({"BENCH_FIXTURE_CREDENTIALS": path})
        self.assertEqual(len(credentials), 1)
        self.assertEqual(credentials[0]["username"], "bob")

    def test_large_json_value_is_not_treated_as_a_path(self):
        raw = json.dumps([{"domain": "fixture.local", "username": "u" * 400,
                           "password": "secret", "note": ""}])
        self.assertEqual(len(run_bench.fixture_credentials({"BENCH_FIXTURE_CREDENTIALS": raw})), 1)

    def test_bad_shapes_fail_without_secret_values(self):
        canary = "SENSITIVE-CREDENTIAL-CANARY"
        for value in ('{"password":"' + canary + '"', json.dumps([{"domain": "d", "password": canary}]),
                      json.dumps({"nope": [canary]})):
            with self.assertRaises(SystemExit) as caught:
                run_bench.fixture_credentials({"BENCH_FIXTURE_CREDENTIALS": value})
            self.assertNotIn(canary, str(caught.exception))



class FixtureDeployTests(unittest.TestCase):
    def test_deploy_uses_existing_fixture_url_and_reports_actual_mode(self):
        server = fixture_server.Fixture("fixed").start()
        try:
            args = types.SimpleNamespace(corpus_type="fixture", fixture_mode="vulnerable",
                                         fixture_port=0, fixture_ttl=5, corpus_url=server.base_url)
            dep = run_bench.deploy_corpus(args)
            self.assertEqual(dep["url"], server.base_url)
            self.assertIsNone(dep["fixture"])
            self.assertEqual(args.fixture_mode, "fixed")
        finally:
            server.stop()

    def test_deploy_returns_ready_loopback_fixture_and_stops(self):
        args = types.SimpleNamespace(corpus_type="fixture", fixture_mode="fixed",
                                     fixture_port=0, fixture_ttl=5, corpus_url=None)
        dep = run_bench.deploy_corpus(args)
        try:
            self.assertTrue(dep["url"].startswith("http://127.0.0.1:"))
            self.assertEqual(dep["fixture"].mode, "fixed")
            with urllib.request.urlopen(dep["url"] + "/health", timeout=2) as response:
                self.assertEqual(json.loads(response.read())["mode"], "fixed")
        finally:
            port = dep["fixture"].port
            dep["fixture"].stop()
        with self.assertRaises(urllib.error.URLError):
            urllib.request.urlopen(f"http://127.0.0.1:{port}/health", timeout=0.4)


if __name__ == "__main__":
    unittest.main()
