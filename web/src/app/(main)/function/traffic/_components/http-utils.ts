// SPDX-License-Identifier: AGPL-3.0-or-later

import type { TrafficReplayResponse } from "@/lib/types";

export const HTTP_METHODS = ["GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"] as const;

export const MAX_DIFF_LINES = 400;

export function fmtBytes(bytes: number): string {
  if (bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  const scale = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  const value = bytes / 1024 ** scale;
  return `${scale === 0 ? value : value.toFixed(1)} ${units[scale]}`;
}

export function fmtByteDelta(delta: number): string {
  if (delta === 0) return "0 B";
  const sign = delta > 0 ? "+" : "-";
  return `${sign}${fmtBytes(Math.abs(delta))}`;
}

export function statusTone(status: number): string {
  if (status >= 500) return "text-red-700 dark:text-red-300";
  if (status >= 400) return "text-amber-700 dark:text-amber-400";
  if (status >= 300) return "text-blue-700 dark:text-blue-400";
  if (status >= 200) return "text-emerald-700 dark:text-emerald-400";
  return "text-muted-foreground";
}

const SPILLED_BLOB_FOOTER = /(?:\r?\n|^)(?:…|\.\.\.)\[truncated\]\s+@blob\s+sha256:[0-9a-f]+(?:\s*\(len=\d+\))?\s*$/i;

export function stripSpilledBlobFooter(body: string): { body: string; truncated: boolean } {
  if (!body || !SPILLED_BLOB_FOOTER.test(body)) {
    return { body, truncated: false };
  }
  return {
    body: body.replace(SPILLED_BLOB_FOOTER, ""),
    truncated: true,
  };
}

export interface ParsedHttpRequest {
  method: string;
  url: string;
  headersText: string;
  body: string;
  bodyTruncated: boolean;
}

function parseAbsoluteUrl(raw?: string): URL | null {
  if (!raw || !/^https?:\/\//i.test(raw)) return null;
  try {
    return new URL(raw);
  } catch {
    return null;
  }
}

function inferSchemeFromHost(host: string): "http" | "https" | null {
  const trimmed = host.trim();
  const match = /:(\d+)$/.exec(trimmed);
  if (!match) return null;
  const port = Number(match[1]);
  if (port === 80) return "http";
  if (port === 443) return "https";
  return null;
}

function inferRequestScheme(options: {
  fallbackUrl: URL | null;
  forwardedProto: string;
  originUrl: URL | null;
  refererUrl: URL | null;
  host: string;
}): "http" | "https" {
  if (options.fallbackUrl) {
    return options.fallbackUrl.protocol === "http:" ? "http" : "https";
  }
  const proto = options.forwardedProto.split(",")[0]?.trim().toLowerCase();
  if (proto === "http" || proto === "https") return proto;

  const hostLower = options.host.trim().toLowerCase();
  if (hostLower) {
    for (const candidate of [options.originUrl, options.refererUrl]) {
      if (candidate && candidate.host.toLowerCase() === hostLower) {
        return candidate.protocol === "http:" ? "http" : "https";
      }
    }
    const byPort = inferSchemeFromHost(hostLower);
    if (byPort) return byPort;
  }
  return "https";
}

function normalizePathTarget(target: string): string {
  if (!target || target === "*") return "/";
  return target.startsWith("/") ? target : `/${target}`;
}

export function parseRawHttpRequest(
  raw: string,
  fallback?: { method?: string; url?: string; host?: string },
): ParsedHttpRequest {
  const normalized = raw.replaceAll("\r\n", "\n");
  const separatorIndex = normalized.indexOf("\n\n");
  const head = separatorIndex >= 0 ? normalized.slice(0, separatorIndex) : normalized;
  const rawBody = separatorIndex >= 0 ? normalized.slice(separatorIndex + 2) : "";
  const stripped = stripSpilledBlobFooter(rawBody);
  const lines = head.split("\n");

  const startMatch = /^([A-Z]+)\s+(\S+)(?:\s+HTTP\/\S+)?$/i.exec((lines[0] ?? "").trim());
  const method = (startMatch?.[1] ?? fallback?.method ?? "GET").toUpperCase();
  const target = startMatch?.[2] ?? "";

  let hostHeader = "";
  let forwardedProto = "";
  let originHeader = "";
  let refererHeader = "";
  const headerLines: string[] = [];
  for (let index = 1; index < lines.length; index++) {
    const line = lines[index];
    if (!line.trim()) continue;
    const colon = line.indexOf(":");
    if (colon <= 0) continue;
    const name = line.slice(0, colon).trim();
    const value = line.slice(colon + 1).trim();
    const lower = name.toLowerCase();
    if (lower === "host") {
      hostHeader = value;
      continue;
    }
    if (lower === "content-length") continue;
    if (lower === "x-forwarded-proto" && !forwardedProto) forwardedProto = value;
    if (lower === "origin" && !originHeader) originHeader = value;
    if (lower === "referer" && !refererHeader) refererHeader = value;
    headerLines.push(`${name}: ${value}`);
  }

  const fallbackRawUrl = fallback?.url?.trim() ?? "";
  const fallbackUrl = parseAbsoluteUrl(fallbackRawUrl);
  const resolvedHost = hostHeader || fallbackUrl?.host || fallback?.host?.trim() || "";
  const scheme = inferRequestScheme({
    fallbackUrl,
    forwardedProto,
    originUrl: parseAbsoluteUrl(originHeader),
    refererUrl: parseAbsoluteUrl(refererHeader),
    host: resolvedHost,
  });

  let url = "";
  if (/^https?:\/\//i.test(target)) {
    url = target;
  } else if (target && resolvedHost) {
    url = `${scheme}://${resolvedHost}${normalizePathTarget(target)}`;
  } else if (fallbackUrl) {
    url = fallbackRawUrl;
  } else if (resolvedHost) {
    url = `${scheme}://${resolvedHost}${normalizePathTarget(fallbackRawUrl)}`;
  } else if (target) {
    url = target;
  } else {
    url = fallbackRawUrl;
  }

  return {
    method,
    url,
    headersText: headerLines.join("\n"),
    body: stripped.body,
    bodyTruncated: stripped.truncated,
  };
}

export function parseHeadersText(text: string): Record<string, string | string[]> {
  const headers: Record<string, string | string[]> = {};
  const firstSeenKey = new Map<string, string>();
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const colon = line.indexOf(":");
    if (colon <= 0) continue;
    const key = line.slice(0, colon).trim();
    const value = line.slice(colon + 1).trim();
    if (!key) continue;
    const lower = key.toLowerCase();
    const existingKey = firstSeenKey.get(lower);
    if (!existingKey) {
      firstSeenKey.set(lower, key);
      headers[key] = value;
    } else {
      const current = headers[existingKey];
      if (Array.isArray(current)) current.push(value);
      else headers[existingKey] = [current, value];
    }
  }
  return headers;
}

export function formatHeadersText(headers: Record<string, string | string[]>): string {
  const lines: string[] = [];
  for (const [key, value] of Object.entries(headers)) {
    if (Array.isArray(value)) {
      for (const item of value) {
        lines.push(`${key}: ${item}`);
      }
    } else {
      lines.push(`${key}: ${value}`);
    }
  }
  return lines.join("\n");
}

export interface ComparableHttpResponse {
  label: string;
  sublabel?: string;
  status: number;
  statusText?: string;
  bytes: number;
  durationMs?: number;
  headers: Record<string, string[]>;
  body: string;
  bodyTruncated?: boolean;
}

function utf8Bytes(text: string): number {
  if (!text) return 0;
  return new TextEncoder().encode(text).length;
}

export function parseRawHttpResponse(
  raw: string,
  meta: { label: string; sublabel?: string; status?: number; bytes?: number },
): ComparableHttpResponse {
  const normalized = raw.replaceAll("\r\n", "\n");
  const separatorIndex = normalized.indexOf("\n\n");
  const head = separatorIndex >= 0 ? normalized.slice(0, separatorIndex) : normalized;
  const rawBody = separatorIndex >= 0 ? normalized.slice(separatorIndex + 2) : "";
  const stripped = stripSpilledBlobFooter(rawBody);
  const lines = head.split("\n");

  const startMatch = /^HTTP(?:\/\S+)?\s+(\d{3})(?:\s+(.*))?$/i.exec((lines[0] ?? "").trim());
  const parsedStatus = startMatch ? Number(startMatch[1]) : (meta.status ?? 0);
  const statusText = startMatch?.[2]?.trim() ?? "";

  const headers: Record<string, string[]> = {};
  for (let index = 1; index < lines.length; index++) {
    const line = lines[index];
    if (!line.trim()) continue;
    const colon = line.indexOf(":");
    if (colon <= 0) continue;
    const key = line.slice(0, colon).trim();
    const value = line.slice(colon + 1).trim();
    if (!key) continue;
    if (headers[key]) headers[key].push(value);
    else headers[key] = [value];
  }

  return {
    label: meta.label,
    sublabel: meta.sublabel,
    status: parsedStatus,
    statusText,
    bytes: meta.bytes && meta.bytes > 0 ? meta.bytes : utf8Bytes(stripped.body),
    headers,
    body: stripped.body,
    bodyTruncated: stripped.truncated,
  };
}

export function replayResponseToComparable(
  response: TrafficReplayResponse,
  label: string,
  sublabel?: string,
): ComparableHttpResponse {
  return {
    label,
    sublabel,
    status: response.status,
    statusText: response.status_text,
    bytes: response.bytes,
    durationMs: response.duration_ms,
    headers: response.headers,
    body: response.body,
    bodyTruncated: response.body_truncated,
  };
}

export interface HeaderDiffRow {
  name: string;
  kind: "added" | "removed" | "changed";
  before?: string;
  after?: string;
}

function normalizeHeaderMap(headers: Record<string, string[]>): Map<string, { display: string; value: string }> {
  const map = new Map<string, { display: string; value: string }>();
  for (const [key, values] of Object.entries(headers)) {
    const lower = key.toLowerCase();
    const joined = values.join("\n");
    const existing = map.get(lower);
    if (existing) {
      existing.value = `${existing.value}\n${joined}`;
    } else {
      map.set(lower, { display: key, value: joined });
    }
  }
  return map;
}

export function computeHeaderDiff(
  leftHeaders: Record<string, string[]>,
  rightHeaders: Record<string, string[]>,
): HeaderDiffRow[] {
  const left = normalizeHeaderMap(leftHeaders);
  const right = normalizeHeaderMap(rightHeaders);
  const allKeys = new Set([...left.keys(), ...right.keys()]);
  const rows: HeaderDiffRow[] = [];

  for (const key of allKeys) {
    const a = left.get(key);
    const b = right.get(key);
    if (a && !b) {
      rows.push({ name: a.display, kind: "removed", before: a.value });
    } else if (!a && b) {
      rows.push({ name: b.display, kind: "added", after: b.value });
    } else if (a && b && a.value !== b.value) {
      rows.push({ name: b.display, kind: "changed", before: a.value, after: b.value });
    }
  }

  return rows.sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()));
}

export interface SideBySideDiffCell {
  lineNumber: number;
  text: string;
  kind: "equal" | "removed" | "added";
}

export interface SideBySideDiffRow {
  left: SideBySideDiffCell | null;
  right: SideBySideDiffCell | null;
}

export interface SideBySideDiffResult {
  rows: SideBySideDiffRow[];
  addedCount: number;
  removedCount: number;
  truncated: boolean;
  leftTotalLines: number;
  rightTotalLines: number;
  maxLines: number;
}

function splitLines(body: string): string[] {
  if (!body) return [];
  return body.replaceAll("\r\n", "\n").split("\n");
}

export function computeSideBySideDiff(
  leftBody: string,
  rightBody: string,
  maxLines = MAX_DIFF_LINES,
): SideBySideDiffResult {
  const allLeft = splitLines(leftBody);
  const allRight = splitLines(rightBody);
  const truncated = allLeft.length > maxLines || allRight.length > maxLines;
  const leftLines = truncated ? allLeft.slice(0, maxLines) : allLeft;
  const rightLines = truncated ? allRight.slice(0, maxLines) : allRight;

  const m = leftLines.length;
  const n = rightLines.length;
  const stride = n + 1;
  const dp = new Int32Array((m + 1) * stride);

  for (let i = m - 1; i >= 0; i--) {
    const rowOffset = i * stride;
    const nextRowOffset = (i + 1) * stride;
    for (let j = n - 1; j >= 0; j--) {
      if (leftLines[i] === rightLines[j]) {
        dp[rowOffset + j] = dp[nextRowOffset + j + 1] + 1;
      } else {
        const down = dp[nextRowOffset + j];
        const right = dp[rowOffset + j + 1];
        dp[rowOffset + j] = down >= right ? down : right;
      }
    }
  }

  const ops: Array<{ kind: "equal" | "removed" | "added"; leftIdx?: number; rightIdx?: number }> = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (leftLines[i] === rightLines[j]) {
      ops.push({ kind: "equal", leftIdx: i, rightIdx: j });
      i++;
      j++;
    } else if (dp[(i + 1) * stride + j] >= dp[i * stride + j + 1]) {
      ops.push({ kind: "removed", leftIdx: i });
      i++;
    } else {
      ops.push({ kind: "added", rightIdx: j });
      j++;
    }
  }
  while (i < m) {
    ops.push({ kind: "removed", leftIdx: i });
    i++;
  }
  while (j < n) {
    ops.push({ kind: "added", rightIdx: j });
    j++;
  }

  const rows: SideBySideDiffRow[] = [];
  let addedCount = 0;
  let removedCount = 0;
  let cursor = 0;

  while (cursor < ops.length) {
    const op = ops[cursor];
    if (op.kind === "equal") {
      const li = op.leftIdx as number;
      const ri = op.rightIdx as number;
      rows.push({
        left: { lineNumber: li + 1, text: leftLines[li], kind: "equal" },
        right: { lineNumber: ri + 1, text: rightLines[ri], kind: "equal" },
      });
      cursor++;
      continue;
    }

    const removedBatch: SideBySideDiffCell[] = [];
    const addedBatch: SideBySideDiffCell[] = [];
    while (cursor < ops.length && ops[cursor].kind !== "equal") {
      const current = ops[cursor];
      if (current.kind === "removed") {
        const li = current.leftIdx as number;
        removedBatch.push({ lineNumber: li + 1, text: leftLines[li], kind: "removed" });
        removedCount++;
      } else {
        const ri = current.rightIdx as number;
        addedBatch.push({ lineNumber: ri + 1, text: rightLines[ri], kind: "added" });
        addedCount++;
      }
      cursor++;
    }

    const pairCount = Math.max(removedBatch.length, addedBatch.length);
    for (let k = 0; k < pairCount; k++) {
      rows.push({
        left: removedBatch[k] ?? null,
        right: addedBatch[k] ?? null,
      });
    }
  }

  return {
    rows,
    addedCount,
    removedCount,
    truncated,
    leftTotalLines: allLeft.length,
    rightTotalLines: allRight.length,
    maxLines,
  };
}
