#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""arsenal — deterministic offensive pipelines with a stealth profile, WAF-aware tamper selection and jittered cadence.

Every action is a fixed tool chain with JSON output, per-tool timeouts, a
global rate limiter and an optional scope contract. The agent chooses an
action and a target; it does not have to rebuild the pipeline each time.
"""

from __future__ import annotations

import argparse
import random
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import time
import uuid
import xml.etree.ElementTree as ET
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any
from urllib.parse import urlparse

try:
    import yaml
except ImportError:  # the image installs it; degrade to "no scope file"
    yaml = None

VERSION = "1.0"
NORMALIZER_VERSION = "1"
DEFAULT_TIMEOUT = 300
MAX_TIMEOUT = 1800
SEVERITIES = {"info", "low", "medium", "high", "critical"}
STEP_STATUSES = {"success", "failed", "timeout", "skipped"}
PIPELINE_STATUSES = {"success", "partial", "failed", "blocked", "dry_run"}
EXIT_CODES = {"success": 0, "dry_run": 0, "partial": 3, "failed": 1, "blocked": 2}

# Every binary an action executes. `arsenal doctor` probes each one (existence
# plus a harmless help/version call) and actions preflight their own list so a
# missing dependency is named instead of silently skipping a stage.
TOOL_CHECKS = {
    "adb": ["adb", "version"],
    "amass": ["amass", "-version"],
    "apkid": ["apkid", "--help"],
    "apksigner": ["apksigner", "--version"],
    "apktool": ["apktool", "--version"],
    "arjun": ["arjun", "--help"],
    "aws": ["aws", "--version"],
    "az": ["az", "version"],
    "binwalk": ["binwalk", "--help"],
    "capa": ["capa", "--version"],
    "checksec": ["checksec", "--file=/bin/ls"],
    "cloudfox": ["cloudfox", "--help"],
    "curl": ["curl", "--version"],
    "dalfox": ["dalfox", "--version"],
    "docker": ["docker", "--version"],
    "enum4linux-ng": ["enum4linux-ng", "--help"],
    "ffuf": ["ffuf", "-V"],
    "file": ["file", "--version"],
    "floss": ["floss", "--version"],
    "frida": ["frida", "--version"],
    "gcloud": ["gcloud", "--version"],
    "gdb": ["gdb", "--version"],
    "gitleaks": ["gitleaks", "version"],
    "grpcurl": ["grpcurl", "--version"],
    "httpx": ["httpx", "-version"],
    "impacket-GetNPUsers": ["impacket-GetNPUsers", "-h"],
    "impacket-secretsdump": ["impacket-secretsdump", "-h"],
    "jadx": ["jadx", "--version"],
    "java": ["java", "-version"],
    "katana": ["katana", "-version"],
    "kube-bench": ["kube-bench", "--help"],
    "kubectl": ["kubectl", "version", "--client"],
    "ldapsearch": ["ldapsearch", "-VV"],
    "mitm6": ["mitm6", "--help"],
    "nmap": ["nmap", "--version"],
    "nmblookup": ["nmblookup", "--version"],
    "net": ["net", "--version"],
    "nuclei": ["nuclei", "-version"],
    "nxc": ["nxc", "--version"],
    "objection": ["objection", "version"],
    "prowler": ["prowler", "--version"],
    "proxy": ["proxy", "-h"],
    "pwn": ["pwn", "version"],
    "radare2": ["radare2", "-v"],
    "readelf": ["readelf", "--version"],
    "responder": ["responder", "-h"],
    "rpcclient": ["rpcclient", "--version"],
    "ROPgadget": ["ROPgadget", "--version"],
    "searchsploit": ["searchsploit", "--help"],
    "smbclient": ["smbclient", "--version"],
    "sqlmap": ["sqlmap", "--version"],
    "strings": ["strings", "--version"],
    "subfinder": ["subfinder", "-version"],
    "theHarvester": ["theHarvester", "-h"],
    "trivy": ["trivy", "--version"],
    "trufflehog": ["trufflehog", "--version"],
    "wafw00f": ["wafw00f", "--help"],
    "websocat": ["websocat", "--version"],
    "wine": ["wine", "--version"],
    "zipalign": ["zipalign", "-h"],
}


@dataclass(frozen=True)
class ProbePolicy:
    """What a healthy tool's harmless check must look like.

    Exit codes are explicit per tool: a bare ``0`` is the norm, and a nonzero
    code is accepted only where the upstream CLI documents help/version misuse
    that way. ``pattern`` is the minimal version/help shape; exit 0 with an
    unrelated error banner is a FAIL, not OK.
    """

    exits: frozenset[int]
    pattern: re.Pattern[str]
    note: str = ""


def _policy(pattern: str, *extra_exits: int, note: str = "") -> ProbePolicy:
    return ProbePolicy(frozenset({0, *extra_exits}), re.compile(pattern, re.IGNORECASE | re.MULTILINE), note)


# One entry per TOOL_CHECKS key; doctor has no generic fallback.
TOOL_POLICIES = {
    "adb": _policy(r"Android Debug Bridge version \d"),
    "amass": _policy(r"(?:^\s*amass\s+)?v?\d+\.\d+\.\d+"),
    "apkid": _policy(r"(?:APKiD|usage:)", 1, 2, note="Click usage exits 2 on misuse"),
    "apksigner": _policy(r"^(?:apksigner\s+)?\d+\.\d+(?:\.\d+)?\s*$"),
    "apktool": _policy(r"^\s*\d+\.\d+"),
    "arjun": _policy(r"(?:arjun|usage:)"),
    "aws": _policy(r"aws-cli/\d"),
    "az": _policy(r"azure-cli"),
    "binwalk": _policy(r"binwalk\s+v?\d"),
    "capa": _policy(r"capa\s+v?\d"),
    "checksec": _policy(r"(?:relro|canary|checksec)"),
    "cloudfox": _policy(r"cloudfox"),
    "curl": _policy(r"^curl \d+\.\d+"),
    "dalfox": _policy(r"dalfox\s+v?\d"),
    "docker": _policy(r"docker version \d"),
    "enum4linux-ng": _policy(r"enum4linux(?:-ng)?"),
    "ffuf": _policy(r"ffuf\s+version"),
    "file": _policy(r"^file-\d"),
    "floss": _policy(r"floss\s+v?\d"),
    "frida": _policy(r"^\s*\d+\.\d+\.\d+"),
    "gcloud": _policy(r"google cloud sdk"),
    "gdb": _policy(r"gnu gdb"),
    "gitleaks": _policy(r"(?:gitleaks|^\s*v?\d+\.\d+\.\d+)"),
    "grpcurl": _policy(r"grpcurl\s+v?\d"),
    "httpx": _policy(r"(?:current version:\s*v?\d+\.\d+|httpx\s+v?\d+\.\d+)"),
    "impacket-GetNPUsers": _policy(r"(?:impacket|usage:)"),
    "impacket-secretsdump": _policy(r"(?:impacket|usage:)"),
    "jadx": _policy(r"^(?:jadx\s+v?)?\d+\.\d+\.\d+\s*$"),
    "java": _policy(r"(?:openjdk|java) version"),
    "katana": _policy(r"(?:katana|current version:\s*v?\d)"),
    "kube-bench": _policy(r"kube-bench"),
    "kubectl": _policy(r"client version"),
    "ldapsearch": _policy(r"(?:ldapsearch|openldap)"),
    "mitm6": _policy(r"mitm6"),
    "nmap": _policy(r"nmap version \d"),
    "nmblookup": _policy(r"^\s*version \d"),
    "net": _policy(r"^\s*version \d"),
    "nuclei": _policy(r"(?:nuclei|current version:\s*v?\d)"),
    "nxc": _policy(r"^\d+\.\d+\.\d+\s+-\s+.+\s+-\s+[0-9a-f]{7,}\s+-\s+\d+\s*$", 1, note="NetExec --version deliberately exits 1 after its version tuple"),
    "objection": _policy(r"objection"),
    "prowler": _policy(r"prowler"),
    "proxy": _policy(r"proxy"),
    "pwn": _policy(r"(?:pwntools|pwn)"),
    "radare2": _policy(r"radare2 \d"),
    "readelf": _policy(r"gnu readelf"),
    "responder": _policy(r"responder", 1, note="responder prints help then exits 1"),
    "rpcclient": _policy(r"^\s*version \d"),
    "ROPgadget": _policy(r"ropgadget"),
    "searchsploit": _policy(r"^\s*Usage: searchsploit \[options\]", 2, note="the pinned SearchSploit help command exits 2"),
    "smbclient": _policy(r"^\s*version \d"),
    "sqlmap": _policy(r"(?:sqlmap|\d+\.\d+[^\n}]*#(?:stable|dev))"),
    "strings": _policy(r"gnu strings"),
    "subfinder": _policy(r"(?:subfinder|current version:\s*v?\d)"),
    "theHarvester": _policy(r"theharvester"),
    "trivy": _policy(r"(?:trivy|version:)"),
    "trufflehog": _policy(r"(?:trufflehog|version)"),
    "wafw00f": _policy(r"(?:wafw00f|usage:)"),
    "websocat": _policy(r"websocat \d"),
    "wine": _policy(r"wine-\d"),
    "zipalign": _policy(r"^Zip alignment utility", 1, 2, note="Android zipalign help exits 1 or 2 depending on its package"),
}

REQUIRED = {
    "recon-web": ["subfinder", "httpx", "nuclei", "curl"],
    "ports": ["nmap"],
    "web": ["katana", "ffuf", "arjun", "nuclei", "curl"],
    "vuln": ["nuclei", "dalfox", "sqlmap", "curl"],
    "evade": ["wafw00f", "curl", "sqlmap"],
    "canary": ["curl"],
    "secrets": ["gitleaks", "trufflehog"],
    "binary": ["file", "readelf", "strings", "checksec", "floss", "capa", "binwalk", "gdb", "radare2", "pwn", "ROPgadget"],
    "apk": ["apktool", "jadx", "apkid", "gitleaks", "java", "adb", "apksigner", "zipalign"],
    "ad": ["nxc", "enum4linux-ng", "smbclient", "nmblookup", "net", "ldapsearch", "rpcclient", "impacket-GetNPUsers", "responder", "mitm6"],
    "exploit": ["searchsploit"],
    "osint": ["theHarvester", "amass"],
    "scope": [],
}
CLOUD_TOOLS = {
    "aws": ["aws", "cloudfox", "prowler"],
    "azure": ["az", "cloudfox", "prowler"],
    "gcp": ["gcloud", "cloudfox", "prowler"],
    "k8s": ["kubectl", "docker", "kube-bench", "trivy"],
}
REQUIRED["cloud"] = sorted({tool for tools in CLOUD_TOOLS.values() for tool in tools})
SECRET_SCANNERS = [["gitleaks"], ["trufflehog"]]
WINDOWS_TOOLS = ["/opt/windows-tools/winPEASx64.exe", "/opt/windows-tools/Rubeus.exe",
                 "/opt/windows-tools/SharpHound.exe", "/opt/windows-tools/Seatbelt.exe"]


PROFILES = {
    # Offensive-first default: low rate, randomized gaps, shallow crawl.
    "stealth": {"rate": 6, "nmap": ["-T2", "--top-ports", "200"], "depth": "2", "ports": "top-200", "jitter": (0.4, 2.0)},
    "safe": {"rate": 5, "nmap": ["-T3", "--top-ports", "100"], "depth": "1", "ports": "top-100"},
    "normal": {"rate": 25, "nmap": ["-T4", "--top-ports", "1000"], "depth": "2", "ports": "top-1000"},
    "aggressive": {"rate": 100, "nmap": ["-T4", "-p-", "--min-rate", "2000"], "depth": "3", "ports": "all"},
}


class RateLimiter:
    def __init__(self, rps: float):
        self.interval = 0.0 if rps <= 0 else 1.0 / rps
        self.last = 0.0

    def wait(self) -> None:
        if self.interval <= 0:
            return
        delta = time.monotonic() - self.last
        if delta < self.interval:
            time.sleep(self.interval - delta)
        self.last = time.monotonic()


@dataclass
class Scope:
    raw: dict[str, Any] = field(default_factory=dict)
    digest: str = ""
    assets: list[dict[str, Any]] = field(default_factory=list)
    exclusions: list[dict[str, Any]] = field(default_factory=list)
    allowed: bool | None = None
    decision: str = "unscoped"
    asset_id: str | None = None
    rule: str = ""
    excluded_categories: list[str] = field(default_factory=list)

    @classmethod
    def load(cls, path: str | None) -> "Scope":
        if not path:
            return cls()
        data = Path(path).read_text(encoding="utf-8")
        doc = yaml.safe_load(data) if yaml else {}
        digest = "sha256:" + hashlib.sha256(data.encode()).hexdigest()
        return cls(
            raw=doc or {},
            digest=digest,
            assets=(doc or {}).get("scope", {}).get("assets", []),
            exclusions=(doc or {}).get("exclusions", []),
        )

    def check(self, target: str) -> None:
        if not self.raw:
            return
        host = normalize_host(target)
        best: tuple[int, dict[str, Any], str] | None = None
        denied: str = ""
        for ex in self.exclusions:
            if ex.get("kind") != "asset":
                continue
            pattern = ex.get("match", {}).get("pattern", "")
            if matches(pattern, host, ex.get("match", {})):
                denied = ex.get("reason", "excluded")
        for asset in self.assets:
            match = asset.get("match", {})
            pattern = match.get("pattern", "")
            if matches(pattern, host, match):
                score = len(pattern) + (50 if match.get("prefix") else 0)
                if best is None or score > best[0]:
                    best = (score, asset, pattern)
        if denied:
            self.allowed, self.decision, self.rule = False, "DENY", denied
            return
        if best is None:
            self.allowed, self.decision = False, "DENY"
            self.rule = "no in-scope asset matches"
            return
        asset = best[1]
        self.allowed, self.decision, self.asset_id = True, "ALLOW", asset.get("id")
        self.rule = f"asset {asset.get('id')} ({best[2]})"
        overrides = {o for o in asset.get("override", [])}
        self.excluded_categories = [
            ex.get("id") for ex in self.exclusions
            if ex.get("kind") == "category" and ex.get("id") not in overrides
        ]
        limits = asset.get("limits") or {}
        self.raw.setdefault("rate_policy", {}).setdefault("global", {})
        if limits.get("rps"):
            self.raw["rate_policy"]["global"]["rps"] = limits["rps"]

    def rps(self, fallback: float) -> float:
        try:
            value = float(self.raw.get("rate_policy", {}).get("global", {}).get("rps", fallback))
            return value if value > 0 else fallback
        except (TypeError, ValueError):
            return fallback


def normalize_host(target: str) -> str:
    value = target.strip().lower().rstrip(".")
    if "://" in value:
        value = urlparse(value).hostname or value
    value = value.split("/")[0]
    if value.startswith("[") and "]" in value:
        return value[1 : value.index("]")]
    return value.split(":")[0]


def matches(pattern: str, host: str, match: dict[str, Any]) -> bool:
    pattern = pattern.strip().lower().rstrip(".")
    if not pattern:
        return False
    if match.get("kind") == "cidr":
        return host_in_cidr(host, pattern)
    if pattern.startswith("*."):
        base = pattern[2:]
        depth = str(match.get("depth", "one"))
        if host == base:
            return bool(match.get("include_apex")) or depth == "any"
        return host.endswith("." + base) and (depth == "any" or host.count(".") == base.count(".") + 1)
    return host == pattern


def host_in_cidr(host: str, cidr: str) -> bool:
    import ipaddress

    try:
        return ipaddress.ip_address(host) in ipaddress.ip_network(cidr, strict=False)
    except ValueError:
        return False


class ToolOutput(str):
    """Captured stdout plus the status of the step that produced it.

    It is a ``str`` so existing write/parse call sites keep working. Output is
    empty unless the step succeeded, which stops a failed stage from being read
    as an authoritative "nothing found".
    """

    def __new__(
        cls,
        value: str = "",
        *,
        status: str = "skipped",
        step_id: int = -1,
        exit_code: int | None = None,
        reason: str = "",
    ) -> "ToolOutput":
        obj = super().__new__(cls, value)
        obj.status = status
        obj.step_id = step_id
        obj.exit_code = exit_code
        obj.reason = reason
        return obj


class Run:
    def __init__(self, args: argparse.Namespace):
        self.action = args.action
        self.target = args.target or ""
        self.profile = args.profile
        self.out = Path(args.out or default_out())
        self.out.mkdir(parents=True, exist_ok=True)
        self.scope = Scope.load(args.scope)
        if self.target:
            self.scope.check(self.target)
        self.limiter = RateLimiter(self.scope.rps(PROFILES[self.profile]["rate"]))
        self.jitter = PROFILES[self.profile].get("jitter")
        self.timeout = min(max(args.timeout, 1), MAX_TIMEOUT)
        self.dry_run = args.dry_run
        self.steps: list[dict[str, Any]] = []
        self.assets: list[dict[str, Any]] = []
        self.findings: list[dict[str, Any]] = []
        self.artifacts: list[str] = []
        self.blocked = False
        self.error = ""
        self.run_id = uuid.uuid4().hex[:16]

    def tool(
        self,
        name: str,
        cmd: list[str],
        timeout: int | None = None,
        stdin: str | None = None,
        required: bool = True,
    ) -> ToolOutput:
        step_id = len(self.steps)
        started = time.monotonic()
        log = self.out / f"{step_id:02d}-{name}.log"
        record: dict[str, Any] = {
            "id": step_id,
            "tool": name,
            "command": cmd,
            "required": required,
            "status": "skipped",
            "exit": None,
            "seconds": 0.0,
        }
        self.steps.append(record)
        if self.dry_run:
            record["reason"] = "dry-run"
            record["skipped"] = "dry-run"
            return ToolOutput("", status="skipped", step_id=step_id, reason="dry-run")
        if shutil.which(cmd[0]) is None:
            record["reason"] = "not installed"
            record["skipped"] = "not installed"
            return ToolOutput("", status="skipped", step_id=step_id, reason="not installed")
        self.limiter.wait()
        if self.jitter:
            lo, hi = self.jitter
            time.sleep(random.uniform(lo, hi))
            if random.random() < 0.04:  # human-sized pause now and then
                time.sleep(random.uniform(2.0, 6.0))
        try:
            proc = subprocess.run(
                cmd,
                input=stdin,
                text=True,
                capture_output=True,
                timeout=min(timeout or self.timeout, self.timeout),
                check=False,
            )
            stdout, stderr, code = proc.stdout, proc.stderr, proc.returncode
            status = "success" if code == 0 else "failed"
        except subprocess.TimeoutExpired as exc:
            raw_out, raw_err = exc.stdout or "", exc.stderr or ""
            stdout, stderr, code = raw_out, raw_err + "\n[timeout]", 124
            status = "timeout"
        except OSError as exc:
            stdout, stderr, code = "", str(exc), 127
            status = "failed"
        log.write_text(f"$ {' '.join(cmd)}\n\n{stdout}\n--- stderr ---\n{stderr}\n", encoding="utf-8", errors="replace")
        self.artifacts.append(str(log))
        record.update(
            {
                "status": status,
                "exit": code,
                "seconds": round(time.monotonic() - started, 2),
                "log": str(log),
                "stderr": stderr,
                "stderr_bytes": len(stderr.encode("utf-8", "replace")),
                "stderr_sha256": hashlib.sha256(stderr.encode("utf-8", "replace")).hexdigest(),
                "stdout_bytes": len(stdout.encode("utf-8", "replace")),
                "stdout_sha256": hashlib.sha256(stdout.encode("utf-8", "replace")).hexdigest(),
            }
        )
        return ToolOutput(
            stdout if status == "success" else "",
            status=status,
            step_id=step_id,
            exit_code=code,
        )

    def skip(self, name: str, reason: str, *, required: bool = True, command: list[str] | None = None) -> ToolOutput:
        step_id = len(self.steps)
        record: dict[str, Any] = {
            "id": step_id,
            "tool": name,
            "command": command or [],
            "required": required,
            "status": "skipped",
            "exit": None,
            "seconds": 0.0,
            "reason": reason,
            "skipped": reason,
        }
        self.steps.append(record)
        return ToolOutput("", status="skipped", step_id=step_id, reason=reason)

    def jsonl(self, tool_name: str, out: str | ToolOutput) -> list[dict[str, Any]]:
        items = []
        for line in out.splitlines():
            line = line.strip()
            if not line.startswith("{"):
                continue
            try:
                items.append(json.loads(line))
            except json.JSONDecodeError:
                continue
        if getattr(out, "status", "success") == "success":
            path = self.out / f"{tool_name}.jsonl"
            path.write_text(out, encoding="utf-8", errors="replace")
            self.artifacts.append(str(path))
        return items

    def _normalize(self, tool: str, artifact: Path, out: ToolOutput, parser: Any) -> list[dict[str, Any]]:
        if not 0 <= out.step_id < len(self.steps):
            raise IndexError(f"{tool}: unknown step id {out.step_id}")
        step = self.steps[out.step_id]
        parse: dict[str, Any] = {
            "tool": tool,
            "parser_version": NORMALIZER_VERSION,
            "artifact": str(artifact),
        }
        try:
            data = Path(artifact).read_bytes()
        except OSError as exc:
            parse.update({"status": "missing-output", "error": str(exc), "emitted": 0})
            step["parse"] = parse
            step["status"] = "failed"
            step["reason"] = "output artifact missing"
            out.status = "failed"
            return []
        parse["input_sha256"] = hashlib.sha256(data).hexdigest()
        try:
            records, stats = parser(data)
        except Exception as exc:  # noqa: BLE001 - a parser bug is stage failure, not a crash
            parse.update({"status": "malformed", "error": f"{type(exc).__name__}: {exc}", "emitted": 0})
            step["parse"] = parse
            step["status"] = "failed"
            step["reason"] = "parser error"
            out.status = "failed"
            return []

        ordered: list[dict[str, Any]] = []
        seen: set[str] = set()
        for record in sorted(records, key=lambda item: json.dumps(item, sort_keys=True, separators=(",", ":"))):
            key = record.pop("_key", "")
            if key in seen:
                stats["duplicates"] += 1
                continue
            seen.add(key)
            ordered.append(record)

        payload_records: list[dict[str, Any]] = []
        for record in ordered:
            record["status"] = "candidate"
            if record.get("kind") == "finding":
                record["target"] = self.target
            record["provenance"] = {
                "tool": tool,
                "input_sha256": parse["input_sha256"],
                "artifact": str(artifact),
                "step_id": out.step_id,
                "parser_version": NORMALIZER_VERSION,
            }
            payload_records.append(record)
        payload = (
            "\n".join(json.dumps(record, sort_keys=True, separators=(",", ":")) for record in payload_records) + "\n"
            if payload_records else ""
        ).encode("utf-8")
        digest = hashlib.sha256(payload).hexdigest()
        normalized = self.out / f"{tool}-normalized.jsonl"
        normalized.write_bytes(payload)
        self.artifacts.append(str(normalized))

        for record in payload_records:
            record["provenance"]["output_sha256"] = digest
            if record.get("kind") == "finding":
                self.findings.append(record)
            else:
                self.assets.append(record)

        parse.update(
            {
                "status": stats["status"],
                "emitted": len(payload_records),
                "rejected": stats["malformed"],
                "duplicates": stats["duplicates"],
                "output_sha256": digest,
                "output_artifact": str(normalized),
            }
        )
        step["parse"] = parse
        if stats["status"] in {"malformed", "missing-output"}:
            step["status"] = "failed"
            step["reason"] = "malformed success output"
            out.status = "failed"
        elif stats["status"] == "partial":
            step["reason"] = "partly malformed output"
        return payload_records

    def normalize_nmap(self, artifact: Path, out: ToolOutput) -> list[dict[str, Any]]:
        return self._normalize("nmap", artifact, out, parse_nmap_xml)

    def normalize_httpx(self, artifact: Path, out: ToolOutput) -> list[dict[str, Any]]:
        return self._normalize("httpx", artifact, out, parse_httpx_jsonl)

    def normalize_nuclei(self, artifact: Path, out: ToolOutput) -> list[dict[str, Any]]:
        return self._normalize("nuclei", artifact, out, parse_nuclei_jsonl)

    def add_finding(self, **kw: Any) -> None:
        finding = {"tool": kw.pop("tool", ""), "target": self.target, "status": "candidate", **kw}
        if finding not in self.findings:
            self.findings.append(finding)

    def pipeline_status(self) -> str:
        if self.dry_run and not self.error:
            return "dry_run"
        if self.blocked:
            return "blocked"
        failed_required = False
        degraded = False
        for step in self.steps:
            status = step["status"]
            parse_status = step.get("parse", {}).get("status", "")
            unusable = parse_status in {"malformed", "missing-output"}
            skipped = status == "skipped"
            if step["required"] and (status in {"failed", "timeout"} or unusable or skipped):
                failed_required = True
            if status in {"failed", "timeout"} or parse_status == "partial" or unusable or skipped:
                degraded = True
        if self.error or failed_required:
            return "failed"
        if degraded:
            return "partial"
        return "success"

    def finish(self) -> dict[str, Any]:
        status = self.pipeline_status()
        return {
            "run_id": self.run_id,
            "version": VERSION,
            "status": status,
            "exit_code": EXIT_CODES[status],
            "action": self.action,
            "target": self.target,
            "profile": self.profile,
            "out": str(self.out),
            "scope": {
                "digest": self.scope.digest,
                "decision": self.scope.decision,
                "asset": self.scope.asset_id,
                "rule": self.scope.rule,
                "excluded_categories": self.scope.excluded_categories,
            },
            "steps": self.steps,
            "assets": self.assets,
            "findings": self.findings,
            "artifacts": self.artifacts,
            "error": self.error or None,
            "finished_at": now(),
        }


def default_out() -> str:
    env = os.environ.get("KUDETA_DATA_DIR")
    root = Path(env) / "arsenal" if env else Path("/app/data/arsenal")
    if not root.parent.exists() and not env:
        root = Path.cwd() / "arsenal"
    return str(root / stamp())


def now() -> str:
    return datetime.now(timezone.utc).isoformat()


def stamp() -> str:
    return datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")


def require(binary: str) -> str:
    path = shutil.which(binary)
    if not path:
        raise SystemExit(f"required tool missing: {binary} — run 'arsenal doctor'")
    return path


def preflight(action: str, target: str = "") -> None:
    """Fail before a run when a tool the chain will exec is absent."""
    if action == "secrets":
        if not any(shutil.which(tool) for group in SECRET_SCANNERS for tool in group):
            raise SystemExit("secrets: no scanner installed (need gitleaks or trufflehog) — run 'arsenal doctor'")
        return
    if action == "cloud":
        tools = CLOUD_TOOLS.get(target.lower(), REQUIRED["cloud"])
    else:
        tools = REQUIRED.get(action, [])
    missing = [tool for tool in tools if shutil.which(tool) is None]
    if missing:
        raise SystemExit(f"{action}: missing required tool(s): {', '.join(missing)} — run 'arsenal doctor'")


def _probe(
    tool: str,
    cmd: list[str],
    policy: ProbePolicy | None = None,
    timeout: float = 15,
) -> tuple[str, str]:
    """Run one harmless check and classify it against an explicit policy."""
    policy = policy or TOOL_POLICIES.get(tool)
    if policy is None:
        return "FAIL", "no probe policy"
    if shutil.which(tool) is None:
        return "MISSING", "not on PATH"
    try:
        proc = subprocess.run(cmd, text=True, capture_output=True, timeout=timeout, check=False)
    except subprocess.TimeoutExpired:
        return "TIMEOUT", f"help check exceeded {timeout:g}s"
    except (OSError, UnicodeError) as exc:
        return "ERROR", f"{type(exc).__name__}: {exc}"
    output = ((proc.stdout or "") + "\n" + (proc.stderr or "")).strip()
    output = re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]", "", output)
    first = output.splitlines()[0][:120] if output else ""
    if proc.returncode not in policy.exits:
        accepted = ",".join(str(code) for code in sorted(policy.exits))
        return "FAIL", f"exit {proc.returncode} (accepted {accepted})" + (f": {first}" if first else "")
    if re.search(r"(?m)^\s*(?:Traceback \(most recent call last\):|(?:ModuleNotFoundError|ImportError|OSError):|(?:Error|Fatal):|\[(?:ERR|FTL)\])", output):
        return "FAIL", f"exit {proc.returncode} included a runtime error"
    if not policy.pattern.search(output):
        return "FAIL", f"exit {proc.returncode} output lacked {policy.pattern.pattern}" + (f": {first}" if first else "")
    return "OK", f"exit {proc.returncode}" + (f": {first}" if first else "")


def doctor(as_json: bool = False) -> int:
    rows = []
    for tool, cmd in sorted(TOOL_CHECKS.items()):
        status, detail = _probe(tool, cmd)
        rows.append({"tool": tool, "status": status, "detail": detail})
    for path in WINDOWS_TOOLS:
        item = Path(path)
        present = item.is_file() and item.stat().st_size > 0
        rows.append(
            {
                "tool": path,
                "status": "PRESENT" if present else "MISSING",
                "detail": f"present ({item.stat().st_size} bytes), not executed" if present else "not installed",
            }
        )
    missing = [row["tool"] for row in rows if row["status"] == "MISSING"]
    timeouts = [row["tool"] for row in rows if row["status"] == "TIMEOUT"]
    failed = [row["tool"] for row in rows if row["status"] == "FAIL"]
    errors = [row["tool"] for row in rows if row["status"] == "ERROR"]
    present = [row["tool"] for row in rows if row["status"] == "PRESENT"]
    result = {
        "checked": len(rows),
        "ok": not (missing or timeouts or failed or errors or present),
        "status": "failed" if (missing or timeouts or failed or errors) else "partial" if present else "success",
        "present": present,
        "missing": missing,
        "timeout": timeouts,
        "failed": failed,
        "error": errors,
        "tools": rows,
    }
    if as_json:
        print(json.dumps(result, indent=1))
    else:
        for row in rows:
            suffix = "" if row["status"] == "OK" else f"  ({row['detail']})"
            print(f"{row['status']:<8}{row['tool']}{suffix}")
        print(
            "\ndoctor: "
            f"{sum(row['status'] == 'OK' for row in rows)} ok, {len(present)} present, "
            f"{len(missing)} missing, {len(failed)} failed, {len(errors)} error, {len(timeouts)} timeout"
        )
    return 0 if result["ok"] else 1


def host_of(target: str) -> str:
    return normalize_host(target)


def url_of(target: str) -> str:
    return target if "://" in target else f"https://{target}"


def action_recon_web(run: Run) -> None:
    domain = host_of(run.target)
    sub_out = run.tool("subfinder", ["subfinder", "-d", domain, "-all", "-silent", "-json"], required=True)
    subs = run.jsonl("subfinder", sub_out)
    hosts = sorted({s.get("host") or s.get("input") for s in subs if s.get("host") or s.get("input")})
    (run.out / "hosts.txt").write_text("\n".join(hosts) + "\n", encoding="utf-8")
    run.artifacts.append(str(run.out / "hosts.txt"))
    httpx_out = run.tool(
        "httpx",
        ["httpx", "-l", str(run.out / "hosts.txt"), "-json", "-silent", "-tech-detect", "-status-code", "-title", "-cdn", "-H", "User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"],
        required=True,
    )
    probes = run.jsonl("httpx", httpx_out)
    if httpx_out.status == "success":
        run.normalize_httpx(run.out / "httpx.jsonl", httpx_out)
    live = [p.get("url") for p in probes if p.get("url")]
    (run.out / "live.txt").write_text("\n".join(live) + "\n", encoding="utf-8")
    run.artifacts.append(str(run.out / "live.txt"))
    if live:
        action_nuclei(run, live, severity="medium,high,critical")


def action_ports(run: Run) -> None:
    host = host_of(run.target)
    artifact = run.out / "nmap.xml"
    out = run.tool("nmap", ["nmap", "-Pn", "-sV", *PROFILES[run.profile]["nmap"], "-oX", str(artifact), host], timeout=run.timeout, required=True)
    run.artifacts.append(str(artifact))
    if out.status == "success":
        run.normalize_nmap(artifact, out)


def action_web(run: Run) -> None:
    url = url_of(run.target)
    crawl = run.tool(
        "katana",
        ["katana", "-u", url, "-jsonl", "-silent", "-d", PROFILES[run.profile]["depth"], "-jc", "-kf", "all"],
        timeout=min(run.timeout, 300),
        required=True,
    )
    urls = sorted({j.get("request", {}).get("endpoint") or j.get("url") for j in run.jsonl("katana", crawl) if j.get("url") or j.get("request")})
    (run.out / "urls.txt").write_text("\n".join(urls) + "\n", encoding="utf-8")
    run.artifacts.append(str(run.out / "urls.txt"))
    wordlist = "/usr/share/seclists/Discovery/Web-Content/raft-small-directories.txt"
    if shutil.which("ffuf") and not Path(wordlist).exists():
        run.skip("ffuf", "wordlist missing", required=True, command=["ffuf"])
    if shutil.which("ffuf") and Path(wordlist).exists():
        # Shuffle so requests do not follow the dictionary's alphabet order, which
        # is the sequence every scanner on earth emits (and WAFs learn).
        lines = Path(wordlist).read_text(encoding="utf-8", errors="replace").splitlines()
        random.shuffle(lines)
        wordlist = str(run.out / "words.shuffled")
        Path(wordlist).write_text("\n".join(lines) + "\n", encoding="utf-8")
        run.tool(
            "ffuf",
            ["ffuf", "-u", f"{url.rstrip('/')}/FUZZ", "-w", wordlist, "-json", "-of", "json", "-o", str(run.out / "ffuf.json"), "-mc", "200,204,301,302,401,403", "-t", str(10 if run.profile == "safe" else 40)],
            timeout=min(run.timeout, 600),
            required=True,
        )
        run.artifacts.append(str(run.out / "ffuf.json"))
    if shutil.which("arjun"):
        run.tool("arjun", ["arjun", "-u", url, "-oJ", str(run.out / "arjun.json")], timeout=min(run.timeout, 300), required=True)
        run.artifacts.append(str(run.out / "arjun.json"))
    action_nuclei(run, [url], severity="medium,high,critical")


def action_vuln(run: Run) -> None:
    action_nuclei(run, [url_of(run.target)], severity="low,medium,high,critical")
    url = url_of(run.target)
    if shutil.which("dalfox"):
        out = run.tool("dalfox", ["dalfox", "url", url, "--silence", "--format", "json"], timeout=min(run.timeout, 600), required=True)
        for entry in parse_maybe_json(out):
            run.add_finding(tool="dalfox", severity="high", name="XSS", url=entry.get("url", url), detail=entry)
    if shutil.which("sqlmap") and "?" in url:
        run.tool("sqlmap", ["sqlmap", "-u", url, "--batch", "--smart", "--level", "2", "--risk", "1", "--output-dir", str(run.out / "sqlmap")], timeout=min(run.timeout, 900), required=True)


def action_nuclei(run: Run, targets: list[str], severity: str) -> None:
    target_file = run.out / "nuclei-targets.txt"
    target_file.write_text("\n".join(targets) + "\n", encoding="utf-8")
    run.artifacts.append(str(target_file))
    out = run.tool(
        "nuclei",
        [
            "nuclei",
            "-l",
            str(target_file),
            "-jsonl",
            "-silent",
            "-severity",
            severity,
            "-tags",
            "cve,exposure,misconfig,default-login,xss,sqli,ssrf,lfi,rce,takeover",
            "-rate-limit",
            str(max(1, int(run.scope.rps(PROFILES[run.profile]["rate"])))),
            "-timeout",
            "10",
            "-retries",
            "1",
            # Experimental client hello randomization: a nuclei-default JA3 is a
            # one-line detection for anyone who looks.
            "-tlsi",
            "-H", "User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36",
            "-H", "Accept-Language: en-US,en;q=0.9",
        ],
        timeout=run.timeout,
        required=True,
    )
    run.jsonl("nuclei", out)
    if out.status == "success":
        run.normalize_nuclei(run.out / "nuclei.jsonl", out)


WAF_TAMPERS = {
    "cloudflare": ["space2comment", "between", "randomcase"],
    "akamai": ["space2comment", "randomcase"],
    "imperva": ["space2comment", "between", "equaltolike"],
    "f5": ["space2comment", "randomcase"],
    "modsecurity": ["space2comment", "between", "randomcase"],
}


def action_evade(run: Run) -> None:
    """Fingerprint the edge, then pick transport and tamper deliberately.

    Order matters: identify the edge once, probe whether HTTP/2 is accepted (a
    browser-looking client that only speaks 1.1 is itself a signal), then run the
    injection pass with a tamper chain chosen from the detected product instead of
    the sqlmap default.
    """
    url = url_of(run.target)
    waf = ""
    if shutil.which("wafw00f"):
        out = run.tool("wafw00f", ["wafw00f", url, "-a", "-o", str(run.out / "waf.json"), "-f", "json"], timeout=180, required=True)
        low = out.lower()
        for name in WAF_TAMPERS:
            if name in low:
                waf = name
                break
        if not waf and "is behind" in low:
            waf = "unknown"
    run.add_finding(tool="wafw00f", severity="info", name="edge fingerprint", waf=waf or "none")

    proto = "h2"
    probe = run.tool("curl", ["curl", "-sS", "-o", "/dev/null", "-w", "%{http_version}", "--http2", url], timeout=30, required=True)
    if probe.strip() not in ("2", "2.0", ""):
        proto = "http1.1"
    run.add_finding(tool="curl", severity="info", name="transport probe", http_version=probe.strip() or "n/a", chosen=proto)

    if not (shutil.which("sqlmap") and "?" in url):
        return
    tamper = WAF_TAMPERS.get(waf)
    cmd = ["sqlmap", "-u", url, "--batch", "--smart", "--level", "3", "--risk", "2",
           "--user-agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36",
           "--delay", "1", "--timeout", "20", "--retries", "2",
           "--output-dir", str(run.out / "sqlmap")]
    if proto == "http1.1":
        cmd += ["--force-ssl"] if url.startswith("https") else []
    if tamper:
        cmd += ["--tamper", ",".join(tamper)]
    run.tool("sqlmap", cmd, timeout=min(run.timeout, 1200), required=True)


CANARIES = [
    ("ja4", "https://tls.peet.ws/api/all"),
    ("ip", "https://ifconfig.me/ip"),
    ("headers", "https://httpbin.org/headers"),
]


def _ua_major(ua: str) -> int:
    m = re.search(r"Chrome/(\d+)", ua or "")
    return int(m.group(1)) if m else 0


def action_canary(run: Run) -> None:
    """Prove the identity the target will actually see.

    Run after a pool change or before an engagement: JA3/JA4, exit IP and the
    header set as an edge sees them. A UA claiming Chrome with a curl JA3, or an
    exit IP equal to the operator's, is the failure this catches.
    """
    seen: dict[str, str] = {}
    for name, url in CANARIES:
        out = run.tool(f"canary-{name}", ["curl", "-sS", "--max-time", "20", url], timeout=40, required=True)
        if not out.strip():
            continue
        path = run.out / f"canary-{name}.txt"
        path.write_text(out, encoding="utf-8", errors="replace")
        run.artifacts.append(str(path))
        run.add_finding(tool=f"canary-{name}", severity="info", name=name, value=out.strip()[:400])
        if name == "headers":
            try:
                h = {k.lower(): v for k, v in json.loads(out).get("headers", {}).items()}
            except (json.JSONDecodeError, AttributeError):
                h = {}
            seen = h
        if name == "ja4":
            # A modern Chrome claim without a post-quantum group is an impossible
            # combination and is scored as such by 2026 bot management.
            low = out.lower()
            if "x25519mlkem768" in low or "x25519kyber768" in low:
                run.add_finding(tool="canary-ja4", severity="info", name="post-quantum", value="present")
            else:
                run.add_finding(tool="canary-ja4", severity="error", name="post-quantum", value="MISSING — UA/JA4 combination is impossible for a modern Chrome; upgrade the profile")
    canary_coherence(run, seen)
    bad = [f for f in run.findings if f.get("severity") == "error"]
    if bad:
        raise SystemExit("incoherent fingerprint: " + ", ".join(sorted({f["name"] for f in bad})))


def canary_coherence(run: Run, h: dict[str, str]) -> None:
    """Cross-check layers a gate cross-checks: UA vs Client-Hints vs key share."""
    ua = h.get("user-agent", "")
    ch = h.get("sec-ch-ua", "")
    mobile = h.get("sec-ch-ua-mobile", "")
    major = _ua_major(ua)
    ch_major = 0
    m = re.search(r'Chromium";v="(\d+)"', ch or "")
    if m:
        ch_major = int(m.group(1))
    if ch and major and ch_major and ch_major != major:
        run.add_finding(tool="canary", severity="error", name="hint-version",
                            value=f"UA says Chrome/{major}, Sec-CH-UA says {ch_major}")
    if "Safari/" in ua and "Chrome/" not in ua and ch:
        run.add_finding(tool="canary", severity="error", name="safari-hints",
                            value="Safari UA must not send Sec-CH-UA")
    is_mobile = "Android" in ua or "iPhone" in ua
    if mobile and (mobile == "?1") != is_mobile:
        run.add_finding(tool="canary", severity="error", name="hint-mobile",
                            value=f"Sec-CH-UA-Mobile={mobile} contradicts UA")


def action_secrets(run: Run) -> None:
    path = run.target or "."
    scanners = [tool for tool in ("gitleaks", "trufflehog") if shutil.which(tool)]
    if not scanners:
        raise SystemExit("secrets: no scanner installed (need gitleaks or trufflehog) — run 'arsenal doctor'")
    for tool in ("gitleaks", "trufflehog"):
        if tool not in scanners:
            run.skip(tool, "not installed", required=False)
    if "gitleaks" in scanners:
        run.tool("gitleaks", ["gitleaks", "detect", "--source", path, "--report-format", "json", "--report-path", str(run.out / "gitleaks.json"), "--no-banner", "--exit-code", "0"], timeout=min(run.timeout, 600), required=True)
        run.artifacts.append(str(run.out / "gitleaks.json"))
    if shutil.which("trufflehog"):
        out = run.tool("trufflehog", ["trufflehog", "filesystem", path, "--json", "--no-update"], timeout=min(run.timeout, 600), required=True)
        for line in out.splitlines():
            try:
                hit = json.loads(line)
            except json.JSONDecodeError:
                continue
            run.add_finding(tool="trufflehog", severity="high", name="secret", url=hit.get("SourceMetadata", {}).get("Data", {}).get("Filesystem", {}).get("file"), detail=hit)


def action_binary(run: Run) -> None:
    path = Path(run.target)
    if not path.is_file():
        raise SystemExit(f"not a file: {path}")
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    meta = {"path": str(path), "sha256": digest, "size": path.stat().st_size}
    for tool_name, cmd in {
        "file": ["file", "-b", str(path)],
        "checksec": ["checksec", "--file", str(path)],
        "readelf": ["readelf", "-h", str(path)],
        "strings": ["strings", "-n", "8", str(path)],
    }.items():
        if shutil.which(cmd[0]):
            out = run.tool(tool_name, cmd, timeout=120, required=True)
            (run.out / f"{tool_name}.txt").write_text(out[: 2_000_000], encoding="utf-8", errors="replace")
            meta[tool_name] = out[: 20_000]
    if shutil.which("floss"):
        out = run.tool("floss", ["floss", "-j", str(path)], timeout=min(run.timeout, 600), required=True)
        (run.out / "floss.json").write_text(out, encoding="utf-8", errors="replace")
        meta["floss_candidates"] = len(parse_maybe_json(out))
    if shutil.which("capa"):
        out = run.tool("capa", ["capa", "-j", str(path)], timeout=min(run.timeout, 600), required=True)
        (run.out / "capa.json").write_text(out, encoding="utf-8", errors="replace")
        for rule in parse_maybe_json(out).get("rules", {}).values() if isinstance(parse_maybe_json(out), dict) else []:
            run.add_finding(tool="capa", severity="info", name=rule.get("meta", {}).get("name", "capability"), detail=rule)
    if shutil.which("binwalk"):
        out = run.tool("binwalk", ["binwalk", str(path)], timeout=120, required=True)
        (run.out / "binwalk.txt").write_text(out, encoding="utf-8", errors="replace")
    out = run.tool("gdb", ["gdb", "-q", "-batch", "-ex", "info files", str(path)], timeout=120, required=True)
    (run.out / "gdb.txt").write_text(out[: 500_000], encoding="utf-8", errors="replace")
    out = run.tool("radare2", ["radare2", "-q", "-e", "scr.color=0", "-c", "iI", "-c", "q", str(path)], timeout=120, required=True)
    (run.out / "radare2.txt").write_text(out[: 500_000], encoding="utf-8", errors="replace")
    meta["pwn"] = run.tool("pwn", ["pwn", "version"], timeout=60, required=True).strip()[:200]
    run.tool("ROPgadget", ["ROPgadget", "--binary", str(path), "--only", "pop|ret", "--silent"], timeout=120, required=True)
    (run.out / "meta.json").write_text(json.dumps(meta, indent=1), encoding="utf-8")
    run.artifacts.append(str(run.out / "meta.json"))


def action_apk(run: Run) -> None:
    path = Path(run.target)
    if not path.is_file():
        raise SystemExit(f"not a file: {path}")
    decoded = run.out / "decoded"
    run.tool("apktool", ["apktool", "d", "-f", "-o", str(decoded), str(path)], timeout=min(run.timeout, 600), required=True)
    jadx = run.out / "jadx"
    run.tool("jadx", ["jadx", "-d", str(jadx), "--no-res", str(path)], timeout=min(run.timeout, 900), required=True)
    out = run.tool("apkid", ["apkid", "-j", str(path)], timeout=min(run.timeout, 300), required=True)
    (run.out / "apkid.json").write_text(out, encoding="utf-8", errors="replace")
    result = parse_maybe_json(out)
    for detail in result.get("files", []) if isinstance(result, dict) else []:
        run.add_finding(tool="apkid", severity="info", name="apk fingerprint", detail=detail)
    manifest = decoded / "AndroidManifest.xml"
    if manifest.exists():
        text = manifest.read_text(encoding="utf-8", errors="replace")
        for m in re.finditer(r'<(activity|service|receiver|provider)[^>]*android:exported="true"[^>]*android:name="([^"]+)"', text):
            run.add_finding(tool="apk", severity="info", name=f"exported {m.group(1)}", detail=m.group(2))
        (run.out / "manifest.xml").write_text(text, encoding="utf-8")
    action_secrets(run) if shutil.which("gitleaks") else None


def action_ad(run: Run) -> None:
    host = host_of(run.target)
    if shutil.which("nxc"):
        out = run.tool("nxc-smb", ["nxc", "smb", host, "--shares"], timeout=min(run.timeout, 300), required=True)
        (run.out / "nxc-smb.txt").write_text(out, encoding="utf-8", errors="replace")
        run.tool("nxc-ldap", ["nxc", "ldap", host], timeout=min(run.timeout, 300), required=True)
    if shutil.which("enum4linux-ng"):
        run.tool("enum4linux-ng", ["enum4linux-ng", "-A", host], timeout=min(run.timeout, 600), required=True)
    if shutil.which("impacket-GetNPUsers"):
        run.tool("asrep", ["impacket-GetNPUsers", f"{host}/", "-no-pass", "-dc-ip", host], timeout=min(run.timeout, 300), required=True)
    out = run.tool("smbclient", ["smbclient", "-L", host, "-N", "-g"], timeout=min(run.timeout, 120), required=True)
    (run.out / "smbclient.txt").write_text(out, encoding="utf-8", errors="replace")
    out = run.tool("ldapsearch", ["ldapsearch", "-x", "-H", f"ldap://{host}", "-s", "base", "-b", "", "(objectclass=*)"], timeout=min(run.timeout, 120), required=True)
    (run.out / "ldapsearch.txt").write_text(out, encoding="utf-8", errors="replace")
    out = run.tool("rpcclient", ["rpcclient", "-U", "", "-N", host, "-c", "enumdomusers"], timeout=min(run.timeout, 120), required=True)
    (run.out / "rpcclient.txt").write_text(out, encoding="utf-8", errors="replace")


def action_cloud(run: Run) -> None:
    provider = run.target.lower()
    if provider not in {"aws", "gcp", "azure", "k8s"}:
        raise SystemExit("cloud target must be aws, gcp, azure or k8s")
    cli = {"aws": ["aws", "--version"], "azure": ["az", "version"],
           "gcp": ["gcloud", "--version"], "k8s": ["kubectl", "version", "--client"]}[provider]
    run.tool(f"{provider}-cli", cli, timeout=120, required=True)
    if provider == "k8s":
        run.tool("docker", ["docker", "--version"], timeout=60, required=True)
    if provider == "k8s":
        run.tool("kube-bench", ["kube-bench", "--json"], timeout=min(run.timeout, 600), required=True)
        run.tool("trivy", ["trivy", "k8s", "--format", "json", "--scanners", "misconfig,vuln"], timeout=min(run.timeout, 900), required=True)
        return
    if shutil.which("cloudfox"):
        run.tool("cloudfox", ["cloudfox", provider, "all-checks", "--outdir", str(run.out / "cloudfox")], timeout=min(run.timeout, 900), required=True)
    if shutil.which("prowler"):
        run.tool("prowler", ["prowler", provider, "-M", "json-ocsf", "-o", str(run.out / "prowler")], timeout=min(run.timeout, 1800), required=True)


def action_exploit(run: Run) -> None:
    require("searchsploit")
    out = run.tool("searchsploit", ["searchsploit", "--json", run.target], timeout=120, required=True)
    (run.out / "searchsploit.json").write_text(out, encoding="utf-8", errors="replace")
    for entry in parse_maybe_json(out).get("RESULTS_EXPLOIT", []) if isinstance(parse_maybe_json(out), dict) else []:
        run.add_finding(tool="searchsploit", severity="info", name=entry.get("Title", "exploit"), detail=entry)


def action_osint(run: Run) -> None:
    domain = host_of(run.target)
    if shutil.which("theHarvester"):
        run.tool("theHarvester", ["theHarvester", "-d", domain, "-b", "all", "-f", str(run.out / "harvester")], timeout=min(run.timeout, 900), required=True)
    if shutil.which("amass"):
        run.tool("amass", ["amass", "enum", "-d", domain, "-json", str(run.out / "amass.jsonl")], timeout=min(run.timeout, 900), required=True)


def action_scope(run: Run) -> None:
    if not run.scope.raw:
        raise SystemExit("--scope FILE is required for scope action")
    (run.out / "scope-decision.json").write_text(
        json.dumps({"target": run.target, "decision": run.scope.decision, "rule": run.scope.rule, "digest": run.scope.digest}, indent=1),
        encoding="utf-8",
    )


ACTIONS = {
    "recon-web": action_recon_web,
    "ports": action_ports,
    "web": action_web,
    "vuln": action_vuln,
    "evade": action_evade,
    "canary": action_canary,
    "secrets": action_secrets,
    "binary": action_binary,
    "apk": action_apk,
    "ad": action_ad,
    "cloud": action_cloud,
    "exploit": action_exploit,
    "osint": action_osint,
    "scope": action_scope,
}


def parse_maybe_json(text: str) -> Any:
    text = text.strip()
    if not text:
        return {}
    try:
        return json.loads(text)
    except json.JSONDecodeError:
        return {}


def _parse_status(stats: dict[str, Any]) -> str:
    if stats["malformed"] and not stats["valid"]:
        return "malformed"
    if stats["malformed"]:
        return "partial"
    return "ok" if stats["valid"] else "empty"


def _local(tag: str) -> str:
    return tag.rsplit("}", 1)[-1]


def parse_nmap_xml(data: bytes) -> tuple[list[dict[str, Any]], dict[str, Any]]:
    stats = {"total": 0, "valid": 0, "malformed": 0, "duplicates": 0, "status": "empty"}
    try:
        root = ET.fromstring(data)
    except ET.ParseError:
        stats["malformed"] = 1
        stats["status"] = "malformed"
        return [], stats
    if _local(root.tag) != "nmaprun":
        stats["malformed"] = 1
        stats["status"] = "malformed"
        return [], stats
    hosts: dict[str, dict[str, Any]] = {}
    for host in (node for node in root.iter() if _local(node.tag) == "host"):
        stats["total"] += 1
        address = ""
        addrtype = ""
        for node in host:
            if _local(node.tag) == "address":
                address = node.get("addr", "")
                addrtype = node.get("addrtype", "")
                if address:
                    break
        if not address:
            stats["malformed"] += 1
            continue
        hostnames = sorted(
            node.get("name", "")
            for node in host.iter()
            if _local(node.tag) == "hostname" and node.get("name")
        )
        ports = []
        for node in host.iter():
            if _local(node.tag) != "port":
                continue
            state = next((child.get("state", "") for child in node if _local(child.tag) == "state"), "")
            if state != "open":
                continue
            service = next((child for child in node if _local(child.tag) == "service"), None)
            ports.append(
                {
                    "port": int(node.get("portid", "0") or 0),
                    "protocol": node.get("protocol", ""),
                    "service": service.get("name", "") if service is not None else "",
                    "product": service.get("product", "") if service is not None else "",
                    "version": service.get("version", "") if service is not None else "",
                }
            )
        ports.sort(key=lambda port: (port["port"], port["protocol"]))
        unique_ports = []
        seen_ports: set[tuple[int, str]] = set()
        for port in ports:
            port_key = (port["port"], port["protocol"])
            if port_key in seen_ports:
                stats["duplicates"] += 1
                continue
            seen_ports.add(port_key)
            unique_ports.append(port)
        ports = unique_ports
        if address in hosts:
            stats["duplicates"] += 1
            known = {(port["port"], port["protocol"]) for port in hosts[address]["ports"]}
            hosts[address]["ports"].extend(port for port in ports if (port["port"], port["protocol"]) not in known)
            hosts[address]["hostnames"] = sorted(set(hosts[address]["hostnames"]) | set(hostnames))
            continue
        hosts[address] = {
            "_key": address,
            "kind": "asset",
            "tool": "nmap",
            "source": "nmap",
            "address": address,
            "addrtype": addrtype,
            "hostnames": hostnames,
            "ports": ports,
        }
    records = [hosts[address] for address in sorted(hosts)]
    stats["valid"] = len(records)
    stats["status"] = _parse_status(stats)
    return records, stats


def parse_httpx_jsonl(data: bytes) -> tuple[list[dict[str, Any]], dict[str, Any]]:
    stats = {"total": 0, "valid": 0, "malformed": 0, "duplicates": 0, "status": "empty"}
    records = []
    for line in data.decode("utf-8", "replace").splitlines():
        line = line.strip()
        if not line:
            continue
        stats["total"] += 1
        try:
            item = json.loads(line)
        except json.JSONDecodeError:
            stats["malformed"] += 1
            continue
        if not isinstance(item, dict) or not item.get("url"):
            stats["malformed"] += 1
            continue
        url = str(item["url"])
        tech = item.get("tech") or []
        if isinstance(tech, str):
            tech = [tech]
        parsed = urlparse(url)
        record = {
            "_key": url,
            "kind": "asset",
            "tool": "httpx",
            "source": "httpx",
            "url": url,
            "host": item.get("host") or parsed.hostname or "",
            "scheme": parsed.scheme,
            "port": item.get("port") or parsed.port,
            "status_code": item.get("status_code"),
            "title": item.get("title", ""),
            "webserver": item.get("webserver", ""),
            "cdn": item.get("cdn", ""),
            "tech": sorted(str(value) for value in tech),
        }
        records.append(record)
    records.sort(key=lambda record: record["_key"])
    stats["valid"] = len(records)
    stats["status"] = _parse_status(stats)
    return records, stats


def parse_nuclei_jsonl(data: bytes) -> tuple[list[dict[str, Any]], dict[str, Any]]:
    stats = {"total": 0, "valid": 0, "malformed": 0, "duplicates": 0, "status": "empty"}
    records = []
    for line in data.decode("utf-8", "replace").splitlines():
        line = line.strip()
        if not line:
            continue
        stats["total"] += 1
        try:
            item = json.loads(line)
        except json.JSONDecodeError:
            stats["malformed"] += 1
            continue
        if not isinstance(item, dict):
            stats["malformed"] += 1
            continue
        url = item.get("matched-at") or item.get("host") or ""
        template = item.get("template-id") or item.get("templateID") or ""
        if not url and not template:
            stats["malformed"] += 1
            continue
        info = item.get("info") if isinstance(item.get("info"), dict) else {}
        cve = info.get("classification", {}).get("cve-id") if isinstance(info.get("classification"), dict) else []
        if cve is None:
            cve = []
        elif not isinstance(cve, list):
            cve = [cve]
        record = {
            "_key": "\x1f".join([str(template), str(url), str(info.get("name", "")), str(info.get("severity", "info"))]),
            "kind": "finding",
            "tool": "nuclei",
            "source": "nuclei",
            "severity": info.get("severity", "info"),
            "name": info.get("name") or template or "finding",
            "url": url,
            "template": template,
            "cve": cve or [],
            "detail": item,
        }
        records.append(record)
    records.sort(key=lambda record: record["_key"])
    stats["valid"] = len(records)
    stats["status"] = _parse_status(stats)
    return records, stats


def main() -> int:
    parser = argparse.ArgumentParser(prog="arsenal", description=__doc__)
    parser.add_argument("action", choices=sorted([*ACTIONS, "doctor"]))
    parser.add_argument("target", nargs="?", default="")
    parser.add_argument("--profile", choices=sorted(PROFILES), default="stealth")
    parser.add_argument("--scope")
    parser.add_argument("--out")
    parser.add_argument("--timeout", type=int, default=DEFAULT_TIMEOUT)
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--json", action="store_true", help="doctor: machine-readable output")
    parser.add_argument("--version", action="version", version=VERSION)
    args = parser.parse_args()

    if args.action == "doctor":
        return doctor(args.json)

    run = Run(args)
    started = now()
    summary = run.out / "summary.json"
    if run.scope.allowed is False and not args.dry_run:
        run.blocked = True
        result = run.finish() | {"blocked": run.scope.rule, "started_at": started}
        summary.write_text(json.dumps(result, indent=1), encoding="utf-8")
        print(json.dumps(result, indent=1))
        return EXIT_CODES[result["status"]]
    error = None
    try:
        preflight(args.action, args.target)
        ACTIONS[args.action](run)
    except SystemExit as exc:
        error = str(exc)
    except Exception as exc:  # noqa: BLE001 - a partial run is still useful output
        error = f"{type(exc).__name__}: {exc}"
    if error:
        run.error = error
        print(f"arsenal: {error}", file=sys.stderr)
    result = run.finish() | {"started_at": started}
    summary.write_text(json.dumps(result, indent=1), encoding="utf-8")
    print(json.dumps(result, indent=1))
    return EXIT_CODES[result["status"]]


if __name__ == "__main__":
    sys.exit(main())
