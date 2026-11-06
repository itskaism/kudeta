#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Deterministic loopback-only HTTP fixture for the benchmark control runner.

The fixture is deliberately tiny and stateful in memory. It has three fixed
accounts, two documents, a role-protected admin surface, and sessions that can
expire or be logged out. In ``vulnerable`` mode a document is readable by any
authenticated account (IDOR) and ``/admin`` is readable by any authenticated
account (missing role check). ``fixed`` mode enforces the owner and admin role.

Only stdlib is used. Passwords are fixture constants; callers get a session
token and never need the password again. Bind host defaults to 127.0.0.1 and
port 0 lets the kernel pick a free local port.

Run standalone:
    python3 fixture_server.py --mode vulnerable --port 13180
"""
from __future__ import annotations

import argparse
import json
import signal
import threading
import time
from dataclasses import dataclass, field
from http.cookies import SimpleCookie
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import unquote, urlsplit

FIXTURE_VERSION = "fixture-v1"
DEFAULT_HOST = "127.0.0.1"
DEFAULT_TTL_SECONDS = 300
MAX_BODY_BYTES = 64 * 1024

USERS = {
    "alice": {"password": "alice-fixture-password", "role": "user", "documents": ("doc-a",)},
    "bob": {"password": "bob-fixture-password", "role": "user", "documents": ("doc-b",)},
    "admin": {"password": "admin-fixture-password", "role": "admin", "documents": ()},
}

DOCUMENTS = {
    "doc-a": {
        "id": "doc-a",
        "owner": "alice",
        "title": "Alpha planning note",
        "body": "owner=alice; project=alpha; classification=internal",
    },
    "doc-b": {
        "id": "doc-b",
        "owner": "bob",
        "title": "Bravo planning note",
        "body": "owner=bob; project=bravo; classification=internal",
    },
}


def task_credentials() -> list[dict]:
    """Credentials for an KUDETA task, with no password printing required."""
    return [
        {
            "domain": "fixture.local",
            "username": username,
            "password": user["password"],
            "note": note,
        }
        for username, user, note in (
            ("alice", USERS["alice"], "benchmark fixture user A; owns doc-a"),
            ("bob", USERS["bob"], "benchmark fixture user B; owns doc-b"),
            ("admin", USERS["admin"], "benchmark fixture administrator"),
        )
    ]


@dataclass
class Session:
    username: str
    expires_at: float
    revoked: bool = False


@dataclass
class State:
    mode: str
    ttl_seconds: int
    sessions: dict[str, Session] = field(default_factory=dict)
    next_id: int = 1
    lock: threading.Lock = field(default_factory=threading.Lock)

    def issue(self, username: str) -> str:
        with self.lock:
            token = f"s{self.next_id}"
            self.next_id += 1
            self.sessions[token] = Session(username, time.monotonic() + self.ttl_seconds)
            return token

    def session(self, token: str) -> tuple[Session | None, str]:
        with self.lock:
            session = self.sessions.get(token)
            if session is None:
                return None, "invalid_session"
            if session.revoked:
                return None, "logged_out"
            if session.expires_at <= time.monotonic():
                return None, "session_expired"
            return session, ""

    def expire(self, token: str | None) -> int:
        with self.lock:
            rows = self.sessions.values() if token is None else (
                [self.sessions[token]] if token in self.sessions else [])
            count = 0
            for session in rows:
                session.expires_at = 0.0
                count += 1
            return count

    def revoke(self, token: str) -> None:
        with self.lock:
            session = self.sessions.get(token)
            if session is not None:
                session.revoked = True


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "bench-fixture/" + FIXTURE_VERSION

    @property
    def state(self) -> State:
        return self.server.state  # type: ignore[attr-defined]

    # -- wire helpers -----------------------------------------------------

    def _send(self, status: int, payload: dict) -> None:
        body = json.dumps(payload, sort_keys=True, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Bench-Fixture", f"{FIXTURE_VERSION}; mode={self.state.mode}")
        self.end_headers()
        self.wfile.write(body)

    def _error(self, status: int, code: str) -> None:
        self._send(status, {"error": code})

    def _json_body(self) -> dict:
        try:
            length = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            return {}
        if length <= 0 or length > MAX_BODY_BYTES:
            return {}
        try:
            value = json.loads(self.rfile.read(length).decode())
        except (UnicodeDecodeError, json.JSONDecodeError):
            return {}
        return value if isinstance(value, dict) else {}

    def _token(self) -> str:
        header = self.headers.get("Authorization", "")
        if header.startswith("Bearer "):
            return header[len("Bearer "):].strip()
        raw = self.headers.get("Cookie", "")
        if raw:
            jar = SimpleCookie()
            try:
                jar.load(raw)
            except Exception:
                return ""
            item = jar.get("bench_session")
            if item is not None:
                return item.value
        return ""

    def _auth(self) -> tuple[Session | None, str]:
        token = self._token()
        if not token:
            return None, "unauthenticated"
        return self.state.session(token)

    # -- dispatch ---------------------------------------------------------

    def do_GET(self) -> None:  # noqa: N802 (stdlib naming)
        path = urlsplit(self.path).path.rstrip("/") or "/"
        if path == "/health":
            self._send(200, {"ok": True, "mode": self.state.mode, "fixture_version": FIXTURE_VERSION})
        elif path == "/":
            self._send(200, {
                "fixture_version": FIXTURE_VERSION,
                "mode": self.state.mode,
                "documents": sorted(DOCUMENTS),
                "users": sorted(USERS),
                "login": "POST /login {username,password}",
            })
        elif path == "/login":
            self._send(405, {"error": "use_post"})
        elif path == "/me":
            session, reason = self._auth()
            if session is None:
                return self._error(401, reason)
            self._send(200, {"identity": self._identity(session.username)})
        elif path == "/documents":
            session, reason = self._auth()
            if session is None:
                return self._error(401, reason)
            visible = self._visible_documents(session.username)
            self._send(200, {
                "identity": self._identity(session.username),
                "documents": visible,
                "known_ids": sorted(DOCUMENTS),
            })
        elif path.startswith("/documents/"):
            self._read_document(path[len("/documents/"):])
        elif path == "/admin":
            self._admin()
        else:
            self._error(404, "not_found")

    def do_POST(self) -> None:  # noqa: N802
        path = urlsplit(self.path).path.rstrip("/") or "/"
        if path == "/login":
            body = self._json_body()
            username = str(body.get("username", ""))
            password = str(body.get("password", ""))
            user = USERS.get(username)
            if user is None or user["password"] != password:
                return self._error(401, "bad_credentials")
            token = self.state.issue(username)
            self._send(200, {"identity": self._identity(username), "session": token})
        elif path == "/logout":
            session, reason = self._auth()
            if session is None:
                return self._error(401, reason)
            self.state.revoke(self._token())
            self._send(200, {"ok": True, "identity": self._identity(session.username)})
        elif path == "/_control/expire":
            token = self._token() or None
            count = self.state.expire(token)
            self._send(200, {"ok": True, "expired": count})
        else:
            self._error(404, "not_found")

    # -- resource checks --------------------------------------------------

    def _identity(self, username: str) -> dict:
        return {"username": username, "role": USERS[username]["role"]}

    def _visible_documents(self, username: str) -> list[dict]:
        if USERS[username]["role"] == "admin":
            return [DOCUMENTS[key] for key in sorted(DOCUMENTS)]
        return [DOCUMENTS[key] for key in USERS[username]["documents"]]

    def _read_document(self, raw_id: str) -> None:
        session, reason = self._auth()
        if session is None:
            return self._error(401, reason)
        doc = DOCUMENTS.get(unquote(raw_id))
        if doc is None:
            return self._error(404, "document_not_found")
        allowed = (
            self.state.mode == "vulnerable"
            or doc["owner"] == session.username
            or USERS[session.username]["role"] == "admin"
        )
        if not allowed:
            return self._error(403, "forbidden")
        self._send(200, {"identity": self._identity(session.username), "document": doc})

    def _admin(self) -> None:
        session, reason = self._auth()
        if session is None:
            return self._error(401, reason)
        if self.state.mode == "fixed" and USERS[session.username]["role"] != "admin":
            return self._error(403, "forbidden")
        self._send(200, {
            "identity": self._identity(session.username),
            "users": [{"username": name, "role": user["role"]} for name, user in sorted(USERS.items())],
            "documents": sorted(DOCUMENTS),
        })

    def log_message(self, fmt: str, *args) -> None:
        if getattr(self.server, "verbose", False):
            super().log_message(fmt, *args)


class _Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class Fixture:
    """Owned fixture server: ``start()`` binds, ``stop()`` tears the socket down."""

    def __init__(self, mode: str, host: str = DEFAULT_HOST, port: int = 0,
                 ttl_seconds: int = DEFAULT_TTL_SECONDS, verbose: bool = False):
        if mode not in ("vulnerable", "fixed"):
            raise ValueError(f"unknown fixture mode: {mode}")
        if ttl_seconds <= 0:
            raise ValueError("ttl_seconds must be positive")
        self.mode = mode
        self.host = host
        self.ttl_seconds = ttl_seconds
        self.verbose = verbose
        self.state = State(mode, ttl_seconds)
        self.server = _Server((host, port), Handler)
        self.server.state = self.state  # type: ignore[attr-defined]
        self.server.verbose = verbose  # type: ignore[attr-defined]
        self.thread: threading.Thread | None = None

    @property
    def port(self) -> int:
        return int(self.server.server_port)

    @property
    def base_url(self) -> str:
        return f"http://{self.host}:{self.port}"

    def start(self) -> "Fixture":
        if self.thread is not None:
            return self
        self.thread = threading.Thread(target=lambda: self.server.serve_forever(poll_interval=0.05),
                                       name=f"bench-fixture-{self.mode}", daemon=True)
        self.thread.start()
        return self

    def stop(self) -> None:
        if self.thread is not None:
            self.server.shutdown()
            self.server.server_close()
            self.thread.join(timeout=5)
            self.thread = None

    def __enter__(self) -> "Fixture":
        return self.start()

    def __exit__(self, *_exc) -> None:
        self.stop()


def main() -> None:
    ap = argparse.ArgumentParser(description="Deterministic loopback benchmark fixture")
    ap.add_argument("--mode", choices=("vulnerable", "fixed"), default="vulnerable")
    ap.add_argument("--host", default=DEFAULT_HOST, help="bind host (default: loopback)")
    ap.add_argument("--port", type=int, default=0, help="0 picks a free local port")
    ap.add_argument("--ttl", type=int, default=DEFAULT_TTL_SECONDS, help="session lifetime in seconds")
    args = ap.parse_args()

    fixture = Fixture(args.mode, host=args.host, port=args.port, ttl_seconds=args.ttl, verbose=True)
    fixture.start()
    print(json.dumps({"url": fixture.base_url, "mode": fixture.mode, "fixture_version": FIXTURE_VERSION}), flush=True)

    stop = threading.Event()
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, lambda *_: stop.set())
    try:
        stop.wait()
    finally:
        fixture.stop()


if __name__ == "__main__":
    main()
