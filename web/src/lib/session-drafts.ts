// SPDX-License-Identifier: AGPL-3.0-or-later

export const MAX_SESSION_DRAFT_KEYS = 64;
export const MAX_SESSION_DRAFT_BYTES = 32 * 1024;

const drafts = new Map<string, string>();

// Truncate text to at most maxBytes UTF-8 bytes without splitting surrogate pairs.
function truncateUtf8(text: string, maxBytes: number): string {
  if (text.length * 3 <= maxBytes) return text;
  let bytes = 0;
  let index = 0;
  while (index < text.length) {
    const codePoint = text.codePointAt(index);
    if (codePoint === undefined) break;
    let charBytes = 1;
    let step = 1;
    if (codePoint > 0xffff) {
      charBytes = 4;
      step = 2;
    } else if (codePoint > 0x7ff) {
      charBytes = 3;
    } else if (codePoint > 0x7f) {
      charBytes = 2;
    }
    if (bytes + charBytes > maxBytes) break;
    bytes += charBytes;
    index += step;
  }
  return index === text.length ? text : text.slice(0, index);
}

export function getSessionDraft(key: string): string {
  if (!key) return "";
  const value = drafts.get(key);
  if (value === undefined) return "";
  // Promote on read so LRU eviction drops the least-recently-used key.
  drafts.delete(key);
  drafts.set(key, value);
  return value;
}

export function setSessionDraft(key: string, text: string): void {
  if (!key) return;
  if (!text.trim()) {
    drafts.delete(key);
    return;
  }
  const bounded = truncateUtf8(text, MAX_SESSION_DRAFT_BYTES);
  if (!bounded.trim()) {
    drafts.delete(key);
    return;
  }
  drafts.delete(key);
  drafts.set(key, bounded);
  while (drafts.size > MAX_SESSION_DRAFT_KEYS) {
    const oldest = drafts.keys().next().value;
    if (oldest === undefined) break;
    drafts.delete(oldest);
  }
}

export function clearSessionDraft(key: string): void {
  if (!key) return;
  drafts.delete(key);
}

export function clearAllSessionDrafts(): void {
  drafts.clear();
}
