// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * UI string extractor: `npm run extract:i18n`.
 *
 * Walks `src/**\/*.ts|tsx` (parser and build output excluded) and records every
 * user-facing Han string from string literals, substitution templates and JSX
 * text. Outputs live in `web/messages/`:
 *   - zh.json         namespace-nested original text
 *   - ko.json         same skeleton, values empty
 *   - zh.sources.json per-key source, kind and placeholders
 *
 * Re-extraction is non-destructive: namespaces produced by this scan are
 * replaced, while curated top-level namespaces absent from the scan survive.
 */

import * as ts from "typescript";

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

const SRC_DIR = path.resolve(__dirname, "..");
const MESSAGES_DIR = path.resolve(__dirname, "../../messages");
const REPO_WEB_DIR = path.resolve(__dirname, "../..");
const HAN = /\p{Script=Han}/u;
const SKIP_DIRS = new Set(["scripts", "node_modules", ".next"]);

type Kind = "string" | "template" | "jsx";

interface Message {
  ns: string;
  key: string;
  text: string;
  kind: Kind;
  placeholders: string[];
  occurrences: string[];
}

type Tree = { [key: string]: Tree | string };

function toNamespace(file: string): string {
  return path
    .relative(SRC_DIR, file)
    .replace(/\.[tj]sx?$/, "")
    .split(path.sep)
    .map((segment) =>
      segment
        .replace(/^\((.*)\)$/, "$1")
        .replace(/^_/, "")
        .replace(/[^A-Za-z0-9가-힣]+/g, "-")
        .replace(/^-+|-+$/g, ""),
    )
    .filter(Boolean)
    .join(".");
}

function collectFiles(dir: string, found: string[] = []): string[] {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (!SKIP_DIRS.has(entry.name)) collectFiles(path.join(dir, entry.name), found);
    } else if (/\.(ts|tsx)$/.test(entry.name)) {
      found.push(path.join(dir, entry.name));
    }
  }
  return found;
}

/** Rebuild a template with `{varN}` markers for each interpolation. */
function reconstructTemplate(node: ts.TemplateExpression): { text: string; placeholders: string[] } | null {
  let text = node.head.text;
  const placeholders: string[] = [];
  node.templateSpans.forEach((span, index) => {
    placeholders.push(span.expression.getText());
    text += `{var${index}}${span.literal.text}`;
  });
  const hasHan = HAN.test(node.head.text) || node.templateSpans.some((span) => HAN.test(span.literal.text));
  return hasHan ? { text, placeholders } : null;
}

const messages = new Map<string, Message>();
const scannedFiles = collectFiles(SRC_DIR).sort();
const capturedLines = new Map<string, Set<number>>();
let filesWithHan = 0;

function record(
  ns: string,
  text: string,
  kind: Kind,
  placeholders: string[],
  relativeFile: string,
  line: number,
): void {
  const key = crypto.createHash("sha1").update(text).digest("hex").slice(0, 8);
  const id = `${ns}\u0000${key}`;
  let message = messages.get(id);
  if (!message) {
    message = { ns, key, text, kind, placeholders, occurrences: [] };
    messages.set(id, message);
  }
  const occurrence = `${relativeFile}:${line}`;
  if (!message.occurrences.includes(occurrence)) message.occurrences.push(occurrence);
}

for (const file of scannedFiles) {
  const source = fs.readFileSync(file, "utf8");
  if (!HAN.test(source)) continue;
  filesWithHan++;

  const relativeFile = path.relative(REPO_WEB_DIR, file);
  const ns = toNamespace(file);
  const scriptKind = file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const sourceFile = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, scriptKind);
  const lineOf = (position: number) => sourceFile.getLineAndCharacterOfPosition(position).line + 1;
  const markLine = (position: number) => {
    const lines = capturedLines.get(relativeFile) ?? new Set<number>();
    lines.add(lineOf(position));
    capturedLines.set(relativeFile, lines);
  };

  const visit = (node: ts.Node): void => {
    if (ts.isStringLiteralLike(node) && !ts.isTemplateExpression(node.parent)) {
      if (HAN.test(node.text)) {
        const start = node.getStart(sourceFile);
        record(ns, node.text, "string", [], relativeFile, lineOf(start));
        markLine(start);
      }
    } else if (ts.isTemplateExpression(node)) {
      const template = reconstructTemplate(node);
      if (template) {
        const start = node.getStart(sourceFile);
        record(ns, template.text, "template", template.placeholders, relativeFile, lineOf(start));
        markLine(start);
      }
    } else if (ts.isJsxText(node)) {
      // Collapse whitespace the way the browser renders JSX text, then trim.
      const text = node.text.replace(/\s+/g, " ").trim();
      if (text && HAN.test(text)) {
        const start = node.getStart(sourceFile);
        record(ns, text, "jsx", [], relativeFile, lineOf(start));
        markLine(start);
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sourceFile);
}

function setNested(root: Tree, namespace: string, key: string, value: string): void {
  let node = root;
  for (const segment of namespace.split(".")) {
    if (typeof node[segment] !== "object") node[segment] = {};
    node = node[segment] as Tree;
  }
  node[key] = value;
}

function sortTree(tree: Tree): Tree {
  const sorted: Tree = {};
  for (const key of Object.keys(tree).sort()) {
    const value = tree[key];
    sorted[key] = typeof value === "string" ? value : sortTree(value);
  }
  return sorted;
}

const zhTree: Tree = {};
const koTree: Tree = {};
const sources: Record<string, { text: string; kind: Kind; placeholders: string[]; occurrences: string[] }> = {};

for (const message of messages.values()) {
  setNested(zhTree, message.ns, message.key, message.text);
  setNested(koTree, message.ns, message.key, "");
  sources[`${message.ns}.${message.key}`] = {
    text: message.text,
    kind: message.kind,
    placeholders: message.placeholders,
    occurrences: message.occurrences.sort(),
  };
}

const sortedSources: typeof sources = {};
for (const key of Object.keys(sources).sort()) sortedSources[key] = sources[key];

fs.mkdirSync(MESSAGES_DIR, { recursive: true });
const write = (name: string, data: unknown) =>
  fs.writeFileSync(path.join(MESSAGES_DIR, name), `${JSON.stringify(data, null, 2)}\n`, "utf8");

function readTree(name: string): Tree {
  try {
    return JSON.parse(fs.readFileSync(path.join(MESSAGES_DIR, name), "utf8")) as Tree;
  } catch {
    return {};
  }
}

/**
 * Keep every fresh namespace from the scan and every existing namespace the
 * scan no longer produces. Stale keys inside scanned namespaces drop out.
 */
function mergeCurated(fresh: Tree, existing: Tree): Tree {
  const extracted = new Set(Object.keys(fresh));
  const merged: Tree = { ...fresh };
  for (const [namespace, subtree] of Object.entries(existing)) {
    if (!extracted.has(namespace)) merged[namespace] = subtree;
  }
  return merged;
}

write("zh.json", sortTree(mergeCurated(zhTree, readTree("zh.json"))));
write("ko.json", sortTree(mergeCurated(koTree, readTree("ko.json"))));
write("zh.sources.json", sortedSources);

const byKind: Record<Kind, number> = { string: 0, template: 0, jsx: 0 };
const byNamespace = new Map<string, number>();
let totalOccurrences = 0;
for (const message of messages.values()) {
  byKind[message.kind]++;
  byNamespace.set(message.ns, (byNamespace.get(message.ns) ?? 0) + 1);
  totalOccurrences += message.occurrences.length;
}

let hanLines = 0;
let capturedHanLines = 0;
for (const file of scannedFiles) {
  const relativeFile = path.relative(REPO_WEB_DIR, file);
  const captured = capturedLines.get(relativeFile) ?? new Set<number>();
  fs.readFileSync(file, "utf8")
    .split(/\r?\n/)
    .forEach((line, index) => {
      if (!HAN.test(line)) return;
      hanLines++;
      if (captured.has(index + 1)) capturedHanLines++;
    });
}

const topNamespaces = [...byNamespace.entries()].sort((a, b) => b[1] - a[1]).slice(0, 15);

console.log("─".repeat(64));
console.log("KUDETA i18n 추출 완료");
console.log("─".repeat(64));
console.log(`스캔한 파일            : ${scannedFiles.length} (src/ 아래 .ts/.tsx, scripts 제외)`);
console.log(`한자 포함 파일         : ${filesWithHan}`);
console.log(`고유 메시지(키)        : ${messages.size}`);
console.log(`  ├─ 문자열 리터럴      : ${byKind.string}`);
console.log(`  ├─ 템플릿 리터럴      : ${byKind.template}`);
console.log(`  └─ JSX 텍스트         : ${byKind.jsx}`);
console.log(`총 출현 위치           : ${totalOccurrences} (중복 사용 포함)`);
console.log(`네임스페이스 수        : ${byNamespace.size}`);
console.log("");
console.log(`한자 포함 소스 줄       : ${hanLines}`);
console.log(`  └─ 추출로 포착된 줄   : ${capturedHanLines} (${((capturedHanLines / hanLines) * 100).toFixed(1)}%)`);
console.log(`     나머지 ${hanLines - capturedHanLines} 줄은 대부분 코드 주석(번역 비대상)`);
console.log("");
console.log("메시지 많은 네임스페이스 상위 15:");
for (const [namespace, count] of topNamespaces) console.log(`  ${String(count).padStart(4)}  ${namespace}`);
console.log("");
console.log("출력: web/messages/{zh.json, ko.json, zh.sources.json}");
console.log("─".repeat(64));
