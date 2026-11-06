// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Locale key-set parity helpers.
 *
 * `ko` is the baseline. Flattened key sets are compared both ways so a locale
 * can be checked for dropped and for surplus keys. The CLI and the Vitest
 * guard share this module, keeping one definition of the comparison.
 */

export interface KeyDiff {
  missing: string[];
  extra: string[];
}

/** Flatten a nested object into `a.b.c` keys. Arrays and primitives are leaves. */
export function flattenKeys(tree: unknown, prefix = ""): Set<string> {
  const keys = new Set<string>();
  if (tree === null || typeof tree !== "object" || Array.isArray(tree)) {
    if (prefix) keys.add(prefix);
    return keys;
  }
  for (const [name, child] of Object.entries(tree as Record<string, unknown>)) {
    const path = prefix ? `${prefix}.${name}` : name;
    for (const leaf of flattenKeys(child, path)) keys.add(leaf);
  }
  return keys;
}

/** Baseline-relative missing and extra keys, both sorted. */
export function diffKeys(baseline: Set<string>, target: Set<string>): KeyDiff {
  return {
    missing: [...baseline].filter((key) => !target.has(key)).sort(),
    extra: [...target].filter((key) => !baseline.has(key)).sort(),
  };
}

export function isInSync(diff: KeyDiff): boolean {
  return diff.missing.length === 0 && diff.extra.length === 0;
}
