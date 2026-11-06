// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Locale key parity gate: `npm run check:i18n`.
 *
 * Compares the flattened key set of every target locale against `ko.json` in
 * both directions. Any missing or extra key fails the process.
 */

import { diffKeys, flattenKeys, isInSync } from "./i18n-keys";
import fs from "node:fs";
import path from "node:path";

const MESSAGES_DIR = path.resolve(__dirname, "../../messages");
const BASELINE = "ko";
const LOCALES = ["en", "zh", "es", "ja"] as const;
const PREVIEW_LIMIT = 20;
const RULE = "─".repeat(64);

function readLocale(locale: string): Set<string> {
  const tree = JSON.parse(fs.readFileSync(path.join(MESSAGES_DIR, `${locale}.json`), "utf8")) as unknown;
  return flattenKeys(tree);
}

function preview(keys: string[]): string {
  const shown = keys.slice(0, PREVIEW_LIMIT).join(", ");
  return keys.length > PREVIEW_LIMIT ? `${shown} …` : shown;
}

const baseline = readLocale(BASELINE);
let failed = false;

console.log(RULE);
console.log(`i18n 키 정합성 검사 (기준: ${BASELINE}.json, ${baseline.size} 키)`);
console.log(RULE);

for (const locale of LOCALES) {
  const diff = diffKeys(baseline, readLocale(locale));
  if (isInSync(diff)) {
    console.log(`[OK] ${locale}.json — 일치`);
    continue;
  }
  failed = true;
  console.log(`[FAIL] ${locale}.json — 불일치`);
  if (diff.missing.length) console.log(`   누락 ${diff.missing.length}: ${preview(diff.missing)}`);
  if (diff.extra.length) console.log(`   추가 ${diff.extra.length}: ${preview(diff.extra)}`);
}

console.log(RULE);
if (failed) {
  console.error("i18n 키가 어긋났습니다. 누락/추가 키를 맞춘 뒤 다시 실행하세요.");
  process.exit(1);
}
console.log("모든 로케일의 키 집합이 일치합니다.");
