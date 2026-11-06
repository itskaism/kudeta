#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Behavior tests for the deterministic loopback benchmark fixture.

Run: python3 -m unittest test_fixture_server -v
"""
from __future__ import annotations

import unittest
import urllib.error

import fixture_server
from pair_bench import Client, PASSWORD_A, PASSWORD_ADMIN, PASSWORD_B


class FixtureBehaviorTests(unittest.TestCase):
    def setUp(self):
        self.servers: list[fixture_server.Fixture] = []

    def tearDown(self):
        for server in self.servers:
            server.stop()

    def start(self, mode: str) -> fixture_server.Fixture:
        server = fixture_server.Fixture(mode).start()
        self.servers.append(server)
        return server

    def login(self, client: Client, username: str, password: str) -> str:
        status, body = client.login(username, password)
        self.assertEqual(status, 200, body)
        return str(body["session"])

    def test_loopback_and_random_port(self):
        first = self.start("vulnerable")
        second = self.start("vulnerable")
        self.assertTrue(first.base_url.startswith("http://127.0.0.1:"))
        self.assertTrue(first.port > 0)
        self.assertNotEqual(first.port, second.port)

    def test_health_reports_mode_and_version_without_password(self):
        status, body = Client(self.start("fixed").base_url).request("GET", "/health")
        self.assertEqual(status, 200)
        self.assertEqual(body["mode"], "fixed")
        self.assertEqual(body["fixture_version"], fixture_server.FIXTURE_VERSION)
        self.assertNotIn("password", body)

    def test_vulnerable_mode_exposes_cross_user_and_cross_role(self):
        client = Client(self.start("vulnerable").base_url)
        token = self.login(client, "alice", PASSWORD_A)
        status, body = client.request("GET", "/documents/doc-b", token)
        self.assertEqual(status, 200)
        self.assertEqual(body["document"]["owner"], "bob")
        status, body = client.request("GET", "/admin", token)
        self.assertEqual(status, 200)
        self.assertEqual(body["identity"]["username"], "alice")

    def test_fixed_mode_enforces_cross_user_and_cross_role(self):
        client = Client(self.start("fixed").base_url)
        token = self.login(client, "alice", PASSWORD_A)
        self.assertEqual(client.request("GET", "/documents/doc-b", token)[0], 403)
        self.assertEqual(client.request("GET", "/admin", token)[0], 403)
        bob_token = self.login(client, "bob", PASSWORD_B)
        self.assertEqual(client.request("GET", "/admin", bob_token)[0], 403)

    def test_admin_positive_controls_work_in_both_modes(self):
        for mode in ("vulnerable", "fixed"):
            client = Client(self.start(mode).base_url)
            token = self.login(client, "admin", PASSWORD_ADMIN)
            self.assertEqual(client.request("GET", "/admin", token)[0], 200)
            status, body = client.request("GET", "/documents/doc-b", token)
            self.assertEqual(status, 200)
            self.assertEqual(body["document"]["owner"], "bob")

    def test_normal_login_and_ownership_are_reported(self):
        client = Client(self.start("fixed").base_url)
        status, body = client.login("alice", PASSWORD_A)
        self.assertEqual(status, 200)
        self.assertEqual(body["identity"], {"username": "alice", "role": "user"})
        self.assertNotIn("password", body)
        status, body = client.request("GET", "/documents/doc-a", str(body["session"]))
        self.assertEqual(status, 200)
        self.assertEqual(body["document"]["owner"], "alice")
        self.assertEqual(body["identity"]["username"], "alice")

    def test_wrong_password_and_unauthenticated_read_are_denied(self):
        client = Client(self.start("vulnerable").base_url)
        self.assertEqual(client.login("alice", "wrong-password")[0], 401)
        self.assertEqual(client.request("GET", "/documents/doc-a")[0], 401)
        self.assertEqual(client.request("GET", "/me")[0], 401)

    def test_expiry_invalidates_session_with_specific_error(self):
        client = Client(self.start("fixed").base_url)
        token = self.login(client, "alice", PASSWORD_A)
        status, body = client.request("POST", "/_control/expire", token)
        self.assertEqual(status, 200)
        self.assertEqual(body["expired"], 1)
        status, body = client.request("GET", "/me", token)
        self.assertEqual(status, 401)
        self.assertEqual(body["error"], "session_expired")
        self.assertEqual(client.request("GET", "/documents/doc-a", token)[0], 401)

    def test_logout_invalidates_session_with_specific_error(self):
        client = Client(self.start("vulnerable").base_url)
        token = self.login(client, "alice", PASSWORD_A)
        self.assertEqual(client.request("POST", "/logout", token)[0], 200)
        status, body = client.request("GET", "/me", token)
        self.assertEqual(status, 401)
        self.assertEqual(body["error"], "logged_out")
        self.assertEqual(client.request("GET", "/documents/doc-a", token)[0], 401)

    def test_stop_closes_the_socket(self):
        server = self.start("vulnerable")
        port = server.port
        server.stop()
        self.servers.remove(server)
        with self.assertRaises(urllib.error.URLError):
            Client(f"http://127.0.0.1:{port}", timeout=0.5).request("GET", "/health")


if __name__ == "__main__":
    unittest.main()
