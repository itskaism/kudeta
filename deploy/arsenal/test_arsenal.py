#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Behavioral regression tests for arsenal, local and network-free.

Fake executables are real local processes; output parsers run against fixture
files. No target is scanned.
"""

from __future__ import annotations

import argparse
import contextlib
import hashlib
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import arsenal  # noqa: E402


class ArsenalCase(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.empty = self.root / "empty"
        self.empty.mkdir()
        self.out = self.root / "out"
        self.old_path = os.environ.get("PATH", "")
        self.env = mock.patch.dict(os.environ, {"PATH": f"{self.bin}{os.pathsep}{self.old_path}"})
        self.env.start()
        self.addCleanup(self.env.stop)

    def script(self, name: str, body: str, mode: int = 0o755) -> Path:
        path = self.bin / name
        path.write_text(f"#!/bin/sh\n{body}\n", encoding="utf-8")
        path.chmod(mode)
        return path

    def make_run(self, action: str = "ports", dry_run: bool = False) -> arsenal.Run:
        args = argparse.Namespace(
            action=action,
            target="127.0.0.1",
            profile="normal",
            out=str(self.out),
            scope=None,
            timeout=5,
            dry_run=dry_run,
        )
        return arsenal.Run(args)

    def successful_step(self, run: arsenal.Run, name: str = "nmap") -> arsenal.ToolOutput:
        out = run.tool(name, ["/bin/true"], timeout=5, required=True)
        self.assertEqual(out.status, "success")
        return out


class ProbeTests(ArsenalCase):
    def test_projectdiscovery_current_version_banner_is_ok(self) -> None:
        for tool in ("httpx", "subfinder", "nuclei", "katana"):
            with self.subTest(tool=tool):
                cmd = self.script(tool, 'echo "[INF] Current Version: v1.2.3"')
                status, detail = arsenal._probe(tool, [str(cmd)], timeout=2)
                self.assertEqual(status, "OK", detail)

    def test_sqlmap_version_banner_is_ok(self) -> None:
        cmd = self.script("sqlmap", "echo '{1.8.7#stable}'")
        status, detail = arsenal._probe("sqlmap", [str(cmd)], timeout=2)
        self.assertEqual(status, "OK", detail)

    def test_exit_zero_with_expected_shape_is_ok(self) -> None:
        cmd = self.script("nmap", 'echo "Nmap version 7.95"\nexit 0')
        status, detail = arsenal._probe("nmap", [str(cmd)], timeout=2)
        self.assertEqual(status, "OK", detail)
        self.assertIn("exit 0", detail)

    def test_exit_one_is_fail_without_explicit_policy(self) -> None:
        cmd = self.script("nmap", 'echo "Nmap version 7.95"\nexit 1')
        status, detail = arsenal._probe("nmap", [str(cmd)], timeout=2)
        self.assertEqual(status, "FAIL", detail)
        self.assertIn("exit 1", detail)

    def test_exit_forty_two_is_fail(self) -> None:
        cmd = self.script("nmap", 'echo "Nmap version 7.95"\nexit 42')
        status, detail = arsenal._probe("nmap", [str(cmd)], timeout=2)
        self.assertEqual(status, "FAIL", detail)
        self.assertIn("exit 42", detail)

    def test_documented_nonzero_policy_accepts_exit_one_with_shape(self) -> None:
        cmd = self.script("zipalign", 'echo "Zip alignment utility"\nexit 1')
        status, detail = arsenal._probe("zipalign", [str(cmd)], timeout=2)
        self.assertEqual(status, "OK", detail)
        self.assertIn("exit 1", detail)

    def test_missing_executable_is_missing_even_with_policy(self) -> None:
        with mock.patch.dict(os.environ, {"PATH": str(self.empty)}):
            status, detail = arsenal._probe("nmap", ["nmap", "--version"], timeout=2)
        self.assertEqual(status, "MISSING")

    def test_timeout_is_not_ok(self) -> None:
        cmd = self.script("nmap", 'echo "Nmap version 7.95"\nsleep 5')
        status, detail = arsenal._probe("nmap", [str(cmd)], timeout=0.1)
        self.assertEqual(status, "TIMEOUT", detail)

    def test_exit_zero_with_wrong_shape_is_fail(self) -> None:
        cmd = self.script("nmap", 'echo "something unrelated"\nexit 0')
        status, detail = arsenal._probe("nmap", [str(cmd)], timeout=2)
        self.assertEqual(status, "FAIL", detail)

    def test_runtime_exec_error_is_error_not_ok(self) -> None:
        path = self.bin / "nmap"
        path.write_text("echo no shebang\n", encoding="utf-8")
        path.chmod(0o755)
        status, detail = arsenal._probe("nmap", [str(path)], timeout=2)
        self.assertEqual(status, "ERROR", detail)

    def test_doctor_marks_pe_copy_present_separately(self) -> None:
        self.script("nmap", 'echo "Nmap version 7.95"')
        pe = self.root / "Rubeus.exe"
        pe.write_bytes(b"MZ" + b"\0" * 32)
        stream = io.StringIO()
        with (
            mock.patch.object(arsenal, "TOOL_CHECKS", {"nmap": ["nmap", "--version"]}),
            mock.patch.object(arsenal, "WINDOWS_TOOLS", [str(pe)]),
            contextlib.redirect_stdout(stream),
        ):
            code = arsenal.doctor(as_json=True)
        result = json.loads(stream.getvalue())
        self.assertEqual(code, 1)
        self.assertFalse(result["ok"])
        self.assertEqual(result["status"], "partial")
        self.assertEqual(result["present"], [str(pe)])
        pe_row = next(row for row in result["tools"] if row["tool"] == str(pe))
        self.assertEqual(pe_row["status"], "PRESENT")
        self.assertEqual(result["missing"], [])

    def test_doctor_missing_pe_is_missing(self) -> None:
        self.script("nmap", 'echo "Nmap version 7.95"')
        stream = io.StringIO()
        with (
            mock.patch.object(arsenal, "TOOL_CHECKS", {"nmap": ["nmap", "--version"]}),
            mock.patch.object(arsenal, "WINDOWS_TOOLS", [str(self.root / "gone.exe")]),
            contextlib.redirect_stdout(stream),
        ):
            code = arsenal.doctor(as_json=True)
        result = json.loads(stream.getvalue())
        self.assertEqual(code, 1)
        self.assertFalse(result["ok"])
        self.assertIn(str(self.root / "gone.exe"), result["missing"])

    def test_doctor_accepts_an_executed_healthy_probe(self) -> None:
        self.script("nmap", 'echo "Nmap version 7.95"')
        stream = io.StringIO()
        with (
            mock.patch.object(arsenal, "TOOL_CHECKS", {"nmap": ["nmap", "--version"]}),
            mock.patch.object(arsenal, "WINDOWS_TOOLS", []),
            contextlib.redirect_stdout(stream),
        ):
            code = arsenal.doctor(as_json=True)
        result = json.loads(stream.getvalue())
        self.assertEqual(code, 0)
        self.assertTrue(result["ok"])
        self.assertEqual(result["status"], "success")

    def test_installed_version_and_help_shapes(self) -> None:
        cases = [
            ("apksigner", "0.9", 0),
            ("jadx", "1.5.6", 0),
            ("nxc", "1.5.1 - Yippie-Ki-Yay - f08f65a4 - 1177", 1),
            ("searchsploit", "Usage: searchsploit [options] term1", 2),
            ("zipalign", "Zip alignment utility", 2),
        ]
        for tool, banner, code in cases:
            with self.subTest(tool=tool):
                cmd = self.script(tool, f"printf '%s\\n' '{banner}'\nexit {code}")
                status, _ = arsenal._probe(tool, [str(cmd)], timeout=2)
                self.assertEqual(status, "OK")

    def test_valid_version_does_not_hide_runtime_error(self) -> None:
        cmd = self.script("nxc", 'echo "1.5.1 - Yippie-Ki-Yay - f08f65a4 - 1177"\necho "Traceback (most recent call last):" >&2\nexit 1')
        status, _ = arsenal._probe("nxc", [str(cmd)], timeout=2)
        self.assertEqual(status, "FAIL")

    def test_python_httpx_collision_is_not_projectdiscovery(self) -> None:
        cmd = self.script("httpx", 'echo "Usage: httpx [OPTIONS] URL"\nexit 0')
        status, _ = arsenal._probe("httpx", [str(cmd)], timeout=2)
        self.assertEqual(status, "FAIL")


class StepStatusTests(ArsenalCase):
    def test_failed_stage_keeps_exit_and_raw_stderr_and_hides_output(self) -> None:
        cmd = self.script("probe", 'echo "looks parsable"\necho "boom on stderr" >&2\nexit 42')
        run = self.make_run()
        out = run.tool("probe", [str(cmd)], timeout=5)
        self.assertEqual(out.status, "failed")
        self.assertEqual(str(out), "")
        step = run.steps[0]
        self.assertEqual(step["status"], "failed")
        self.assertEqual(step["exit"], 42)
        self.assertIn("boom on stderr", step["stderr"])
        self.assertIn("boom on stderr", Path(step["log"]).read_text(encoding="utf-8"))
        self.assertEqual(run.pipeline_status(), "failed")
        self.assertNotEqual(arsenal.EXIT_CODES[run.pipeline_status()], 0)

    def test_timeout_stage_is_timeout_and_fails_required_pipeline(self) -> None:
        cmd = self.script("probe", "sleep 5")
        run = self.make_run()
        out = run.tool("probe", [str(cmd)], timeout=0.1)
        self.assertEqual(out.status, "timeout")
        self.assertEqual(run.steps[0]["exit"], 124)
        self.assertIn("[timeout]", run.steps[0]["stderr"])
        self.assertEqual(run.pipeline_status(), "failed")

    def test_jsonl_requires_successful_stage(self) -> None:
        ok = self.script("ok-tool", 'echo \'{"url": "https://a.example/"}\'')
        bad = self.script("bad-tool", 'echo \'{"url": "https://a.example/"}\'; exit 1')
        run = self.make_run()
        run.jsonl("ok", run.tool("ok", [str(ok)]))
        self.assertTrue((self.out / "ok.jsonl").exists())
        failed = run.tool("bad", [str(bad)])
        self.assertEqual(run.jsonl("bad", failed), [])
        self.assertFalse((self.out / "bad.jsonl").exists())

    def test_missing_required_stage_is_skipped_and_fails(self) -> None:
        run = self.make_run()
        out = run.tool("absent-tool", ["absent-tool"], timeout=1)
        self.assertEqual(out.status, "skipped")
        self.assertEqual(run.steps[0]["reason"], "not installed")
        self.assertEqual(run.steps[0]["skipped"], "not installed")
        self.assertEqual(run.pipeline_status(), "failed")

    def test_skip_helper_records_reason_and_required_failure(self) -> None:
        run = self.make_run()
        out = run.skip("ffuf", "wordlist missing", required=True)
        self.assertEqual(out.status, "skipped")
        self.assertEqual(run.steps[0]["skipped"], "wordlist missing")
        self.assertEqual(run.pipeline_status(), "failed")

    def test_missing_optional_stage_makes_pipeline_partial(self) -> None:
        run = self.make_run()
        run.tool("ok", ["/bin/true"], required=True)
        run.tool("absent-tool", ["absent-tool"], required=False)
        self.assertEqual(run.pipeline_status(), "partial")
        self.assertEqual(arsenal.EXIT_CODES["partial"], 3)

    def test_failed_optional_stage_makes_pipeline_partial(self) -> None:
        cmd = self.script("probe", "exit 9")
        run = self.make_run()
        run.tool("ok", ["/bin/true"], required=True)
        run.tool("probe", [str(cmd)], required=False)
        self.assertEqual(run.pipeline_status(), "partial")

    def test_dry_run_skips_without_running(self) -> None:
        cmd = self.script("probe", "exit 9")
        run = self.make_run(dry_run=True)
        out = run.tool("probe", [str(cmd)])
        self.assertEqual(out.status, "skipped")
        self.assertEqual(out.reason, "dry-run")
        self.assertEqual(run.steps[0]["skipped"], "dry-run")
        self.assertEqual(run.pipeline_status(), "dry_run")
        self.assertEqual(arsenal.EXIT_CODES["dry_run"], 0)

    def test_dry_run_with_config_error_is_failed(self) -> None:
        run = self.make_run(dry_run=True)
        run.error = "bad invocation"
        self.assertEqual(run.pipeline_status(), "failed")

    def test_blocked_wins_over_failure(self) -> None:
        run = self.make_run()
        run.error = "scope"
        run.blocked = True
        self.assertEqual(run.pipeline_status(), "blocked")
        self.assertEqual(arsenal.EXIT_CODES["blocked"], 2)

    def test_clean_pipeline_is_success(self) -> None:
        run = self.make_run()
        run.tool("ok", ["/bin/true"], required=True)
        self.assertEqual(run.pipeline_status(), "success")
        self.assertEqual(arsenal.EXIT_CODES["success"], 0)


class CliStatusTests(ArsenalCase):
    def test_successful_cli_exits_zero_with_candidate_asset(self) -> None:
        self.script(
            "nmap",
            '\nout=""\nprev=""\nfor arg in "$@"; do\n'
            '  if [ "$prev" = "-oX" ]; then out="$arg"; fi\n  prev="$arg"\ndone\n'
            'printf \'<nmaprun><host><address addr="10.0.0.8" addrtype="ipv4"/></host></nmaprun>\' > "$out"\n'
            'exit 0',
        )
        stdout = io.StringIO()
        argv = [
            "arsenal", "ports", "127.0.0.1", "--profile", "normal",
            "--timeout", "5", "--out", str(self.out),
        ]
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
            code = arsenal.main()
        result = json.loads((self.out / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(code, 0)
        self.assertEqual(result["status"], "success")
        self.assertEqual(result["assets"][0]["address"], "10.0.0.8")
        self.assertEqual(result["assets"][0]["status"], "candidate")

    def test_required_failure_returns_nonzero_and_valid_output_is_not_normalized(self) -> None:
        self.script(
            "nmap",
            '\nout=""\nprev=""\nfor arg in "$@"; do\n'
            '  if [ "$prev" = "-oX" ]; then out="$arg"; fi\n  prev="$arg"\ndone\n'
            'printf \'<nmaprun><host><address addr="10.0.0.5" addrtype="ipv4"/></host></nmaprun>\' > "$out"\n'
            'echo "scan failed" >&2\nexit 1',
        )
        stdout, stderr = io.StringIO(), io.StringIO()
        argv = [
            "arsenal", "ports", "127.0.0.1", "--profile", "normal",
            "--timeout", "5", "--out", str(self.out),
        ]
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = arsenal.main()
        self.assertEqual(code, 1)
        result = json.loads((self.out / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(result["status"], "failed")
        self.assertEqual(result["exit_code"], 1)
        self.assertEqual(result["assets"], [])
        self.assertEqual(result["findings"], [])
        self.assertEqual(result["steps"][0]["exit"], 1)
        self.assertIn("scan failed", result["steps"][0]["stderr"])
        self.assertTrue((self.out / "nmap.xml").exists())
        self.assertNotIn("arsenal:", stderr.getvalue())

    def test_dry_run_cli_exits_zero_with_skipped_step(self) -> None:
        self.script("nmap", "exit 9")
        stdout = io.StringIO()
        argv = [
            "arsenal", "ports", "127.0.0.1", "--profile", "normal",
            "--timeout", "5", "--out", str(self.out), "--dry-run",
        ]
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
            code = arsenal.main()
        result = json.loads((self.out / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(code, 0)
        self.assertEqual(result["status"], "dry_run")
        self.assertEqual(result["steps"][0]["status"], "skipped")
        self.assertEqual(result["steps"][0]["skipped"], "dry-run")

    @unittest.skipUnless(arsenal.yaml, "PyYAML not installed in this environment")
    def test_out_of_scope_run_is_blocked_and_exit_two(self) -> None:
        scope = self.root / "scope.yaml"
        scope.write_text(
            "scope:\n  assets:\n    - id: other\n      match:\n        pattern: other.example\n",
            encoding="utf-8",
        )
        stdout = io.StringIO()
        argv = [
            "arsenal", "ports", "127.0.0.1", "--profile", "normal",
            "--timeout", "5", "--out", str(self.out), "--scope", str(scope),
        ]
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
            code = arsenal.main()
        result = json.loads((self.out / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(code, 2)
        self.assertEqual(result["status"], "blocked")
        self.assertEqual(result["steps"], [])
        self.assertTrue(result["blocked"])

    def test_partly_malformed_output_returns_partial_exit(self) -> None:
        self.script(
            "nmap",
            '\nout=""\nprev=""\nfor arg in "$@"; do\n'
            '  if [ "$prev" = "-oX" ]; then out="$arg"; fi\n  prev="$arg"\ndone\n'
            'printf \'<nmaprun><host><address addr="10.0.0.7" addrtype="ipv4"/></host><host/></nmaprun>\' > "$out"\n'
            'exit 0',
        )
        stdout = io.StringIO()
        argv = [
            "arsenal", "ports", "127.0.0.1", "--profile", "normal",
            "--timeout", "5", "--out", str(self.out),
        ]
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
            code = arsenal.main()
        result = json.loads((self.out / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(code, 3)
        self.assertEqual(result["status"], "partial")
        self.assertEqual(result["exit_code"], 3)
        self.assertEqual(len(result["assets"]), 1)
        self.assertEqual(result["steps"][0]["parse"]["status"], "partial")

    def test_malformed_nmap_success_output_fails_the_run(self) -> None:
        self.script(
            "nmap",
            '\nout=""\nprev=""\nfor arg in "$@"; do\n'
            '  if [ "$prev" = "-oX" ]; then out="$arg"; fi\n  prev="$arg"\ndone\n'
            'printf "<nmaprun><host>" > "$out"\nexit 0',
        )
        stdout = io.StringIO()
        argv = [
            "arsenal", "ports", "127.0.0.1", "--profile", "normal",
            "--timeout", "5", "--out", str(self.out),
        ]
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
            code = arsenal.main()
        result = json.loads((self.out / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(code, 1)
        self.assertEqual(result["status"], "failed")
        self.assertEqual(result["steps"][0]["status"], "failed")
        self.assertEqual(result["steps"][0]["parse"]["status"], "malformed")
        self.assertEqual(result["assets"], [])


class NmapNormalizerTests(ArsenalCase):
    def fixture(self, body: str) -> Path:
        path = self.root / "nmap.xml"
        path.write_bytes(body.encode("utf-8"))
        return path

    def test_duplicate_hosts_and_ports_merge_deterministically_with_provenance(self) -> None:
        path = self.fixture(
            '<nmaprun><host><address addr="10.0.0.1" addrtype="ipv4"/>'
            '<hostnames><hostname name="a.example"/></hostnames><ports>'
            '<port protocol="tcp" portid="22"><state state="open"/><service name="ssh"/></port>'
            '<port protocol="tcp" portid="22"><state state="open"/><service name="ssh"/></port>'
            '<port protocol="tcp" portid="443"><state state="closed"/></port>'
            '</ports></host>'
            '<host><address addr="10.0.0.1" addrtype="ipv4"/>'
            '<hostnames><hostname name="b.example"/></hostnames><ports>'
            '<port protocol="tcp" portid="80"><state state="open"/><service name="http"/></port>'
            '</ports></host></nmaprun>'
        )
        run = self.make_run()
        out = self.successful_step(run)
        artifacts = run.normalize_nmap(path, out)
        self.assertEqual(len(artifacts), 1)
        self.assertEqual(artifacts[0]["ports"], [
            {"port": 22, "protocol": "tcp", "service": "ssh", "product": "", "version": ""},
            {"port": 80, "protocol": "tcp", "service": "http", "product": "", "version": ""},
        ])
        self.assertEqual(artifacts[0]["hostnames"], ["a.example", "b.example"])
        parse = run.steps[0]["parse"]
        self.assertEqual(parse["duplicates"], 2)
        self.assertEqual(parse["status"], "ok")
        provenance = artifacts[0]["provenance"]
        self.assertEqual(provenance["tool"], "nmap")
        self.assertEqual(provenance["input_sha256"], hashlib.sha256(path.read_bytes()).hexdigest())
        self.assertEqual(provenance["artifact"], str(path))
        self.assertEqual(provenance["step_id"], 0)
        self.assertEqual(provenance["parser_version"], arsenal.NORMALIZER_VERSION)
        payload = (self.out / "nmap-normalized.jsonl").read_bytes()
        self.assertEqual(provenance["output_sha256"], hashlib.sha256(payload).hexdigest())
        self.assertEqual(artifacts[0]["status"], "candidate")
        self.assertEqual(artifacts[0]["tool"], "nmap")

    def test_same_input_produces_identical_normalized_bytes(self) -> None:
        path = self.fixture('<nmaprun><host><address addr="10.0.0.2" addrtype="ipv4"/></host></nmaprun>')
        hashes = []
        for _ in range(2):
            run = self.make_run()
            out = self.successful_step(run)
            artifacts = run.normalize_nmap(path, out)
            hashes.append(artifacts[0]["provenance"]["output_sha256"])
            hashes.append(hashlib.sha256((self.out / "nmap-normalized.jsonl").read_bytes()).hexdigest())
        self.assertEqual(hashes[0], hashes[2])
        self.assertEqual(hashes[1], hashes[3])

    def test_wrong_root_is_malformed(self) -> None:
        path = self.fixture("<html><body>not a scan</body></html>")
        run = self.make_run()
        out = self.successful_step(run)
        self.assertEqual(run.normalize_nmap(path, out), [])
        self.assertEqual(run.steps[0]["parse"]["status"], "malformed")
        self.assertEqual(run.pipeline_status(), "failed")

    def test_malformed_xml_marks_required_step_failed(self) -> None:
        path = self.fixture("<nmaprun><host>")
        run = self.make_run()
        out = self.successful_step(run)
        artifacts = run.normalize_nmap(path, out)
        self.assertEqual(artifacts, [])
        self.assertEqual(run.steps[0]["status"], "failed")
        self.assertEqual(run.steps[0]["parse"]["status"], "malformed")
        self.assertEqual(run.pipeline_status(), "failed")

    def test_missing_artifact_marks_step_failed(self) -> None:
        run = self.make_run()
        out = self.successful_step(run)
        artifacts = run.normalize_nmap(self.root / "gone.xml", out)
        self.assertEqual(artifacts, [])
        self.assertEqual(run.steps[0]["status"], "failed")
        self.assertEqual(run.steps[0]["parse"]["status"], "missing-output")


class HttpNormalizerTests(ArsenalCase):
    def test_duplicates_and_malformed_lines_are_counted(self) -> None:
        path = self.root / "httpx.jsonl"
        path.write_text(
            '{"url": "https://a.example/", "status_code": 200}\n'
            '{"url": "https://a.example/", "status_code": 200}\n'
            "not json\n"
            '{"url": "https://b.example/", "status_code": 403, "tech": ["nginx"]}\n',
            encoding="utf-8",
        )
        run = self.make_run("recon-web")
        out = run.tool("httpx", ["/bin/true"], required=True)
        artifacts = run.normalize_httpx(path, out)
        self.assertEqual([item["url"] for item in artifacts], ["https://a.example/", "https://b.example/"])
        parse = run.steps[0]["parse"]
        self.assertEqual(parse["duplicates"], 1)
        self.assertEqual(parse["rejected"], 1)
        self.assertEqual(parse["status"], "partial")
        self.assertEqual(run.steps[0]["status"], "success")
        self.assertEqual(run.pipeline_status(), "partial")
        self.assertEqual(artifacts[1]["tech"], ["nginx"])
        self.assertEqual(artifacts[0]["provenance"]["input_sha256"], hashlib.sha256(path.read_bytes()).hexdigest())

    def test_all_malformed_lines_make_step_failed(self) -> None:
        path = self.root / "httpx.jsonl"
        path.write_text("not json\n{}\n", encoding="utf-8")
        run = self.make_run("recon-web")
        out = run.tool("httpx", ["/bin/true"], required=True)
        self.assertEqual(run.normalize_httpx(path, out), [])
        self.assertEqual(run.steps[0]["status"], "failed")
        self.assertEqual(run.pipeline_status(), "failed")

    def test_empty_output_is_valid_and_not_a_failure(self) -> None:
        path = self.root / "httpx.jsonl"
        path.write_text("", encoding="utf-8")
        run = self.make_run("recon-web")
        out = run.tool("httpx", ["/bin/true"], required=True)
        self.assertEqual(run.normalize_httpx(path, out), [])
        self.assertEqual(run.steps[0]["parse"]["status"], "empty")
        self.assertEqual(run.steps[0]["status"], "success")
        self.assertEqual(run.pipeline_status(), "success")


class NucleiNormalizerTests(ArsenalCase):
    def test_duplicates_and_malformed_lines_are_counted_with_provenance(self) -> None:
        entry = {
            "template-id": "CVE-2026-0001",
            "matched-at": "https://a.example/x",
            "info": {"name": "demo", "severity": "high", "classification": {"cve-id": ["CVE-2026-0001"]}},
        }
        path = self.root / "nuclei.jsonl"
        path.write_text(
            json.dumps(entry) + "\n" + json.dumps(entry) + "\n{broken\n",
            encoding="utf-8",
        )
        run = self.make_run("vuln")
        out = run.tool("nuclei", ["/bin/true"], required=True)
        artifacts = run.normalize_nuclei(path, out)
        self.assertEqual(len(artifacts), 1)
        self.assertEqual(artifacts[0]["kind"], "finding")
        self.assertEqual(artifacts[0]["tool"], "nuclei")
        self.assertEqual(artifacts[0]["severity"], "high")
        self.assertEqual(artifacts[0]["target"], "127.0.0.1")
        parse = run.steps[0]["parse"]
        self.assertEqual(parse["duplicates"], 1)
        self.assertEqual(parse["rejected"], 1)
        self.assertEqual(parse["status"], "partial")
        self.assertEqual(artifacts[0]["provenance"]["input_sha256"], hashlib.sha256(path.read_bytes()).hexdigest())
        payload = (self.out / "nuclei-normalized.jsonl").read_bytes()
        self.assertEqual(artifacts[0]["provenance"]["output_sha256"], hashlib.sha256(payload).hexdigest())
        self.assertIs(run.findings[0], artifacts[0])

    def test_all_malformed_lines_make_step_failed(self) -> None:
        path = self.root / "nuclei.jsonl"
        path.write_text("{broken\n[]\n", encoding="utf-8")
        run = self.make_run("vuln")
        out = run.tool("nuclei", ["/bin/true"], required=True)
        self.assertEqual(run.normalize_nuclei(path, out), [])
        self.assertEqual(run.steps[0]["parse"]["status"], "malformed")
        self.assertEqual(run.steps[0]["status"], "failed")


if __name__ == "__main__":
    unittest.main()
