// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ChatAttachment } from "@/lib/types";

export const MAX_SESSION_DRAFT_KEYS = 64;
export const MAX_SESSION_DRAFT_BYTES = 32 * 1024;
export const MAX_SESSION_DRAFT_ATTACHMENTS = 50;

export interface SessionDraftState {
  text: string;
  attachments: ChatAttachment[];
}

const drafts = new Map<string, SessionDraftState>();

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

function normalizeAttachments(attachments: ChatAttachment[]): ChatAttachment[] {
  if (!attachments.length) return [];
  const seen = new Set<string>();
  const unique: ChatAttachment[] = [];
  for (const attachment of attachments) {
    if (!attachment?.path || seen.has(attachment.path)) continue;
    seen.add(attachment.path);
    unique.push({ ...attachment });
    if (unique.length >= MAX_SESSION_DRAFT_ATTACHMENTS) break;
  }
  return unique;
}

function promoteAndRead(key: string): SessionDraftState | undefined {
  if (!key) return undefined;
  const entry = drafts.get(key);
  if (entry === undefined) return undefined;
  // Promote on read so LRU eviction drops the least-recently-used key.
  drafts.delete(key);
  drafts.set(key, entry);
  return entry;
}

function writeEntry(key: string, text: string, attachments: ChatAttachment[]): void {
  if (!key) return;
  const boundedText = text.trim() ? truncateUtf8(text, MAX_SESSION_DRAFT_BYTES) : "";
  const normalizedText = boundedText.trim() ? boundedText : "";
  const normalizedAttachments = normalizeAttachments(attachments);

  if (!normalizedText && normalizedAttachments.length === 0) {
    drafts.delete(key);
    return;
  }

  drafts.delete(key);
  drafts.set(key, { text: normalizedText, attachments: normalizedAttachments });
  while (drafts.size > MAX_SESSION_DRAFT_KEYS) {
    const oldest = drafts.keys().next().value;
    if (oldest === undefined) break;
    drafts.delete(oldest);
  }
}

export function getSessionDraft(key: string): string {
  return promoteAndRead(key)?.text ?? "";
}

export function setSessionDraft(key: string, text: string): void {
  if (!key) return;
  const existing = drafts.get(key);
  writeEntry(key, text, existing?.attachments ?? []);
}

export function getSessionDraftAttachments(key: string): ChatAttachment[] {
  const entry = promoteAndRead(key);
  return entry ? entry.attachments.map((attachment) => ({ ...attachment })) : [];
}

export function setSessionDraftAttachments(key: string, attachments: ChatAttachment[]): void {
  if (!key) return;
  const existing = drafts.get(key);
  writeEntry(key, existing?.text ?? "", attachments);
}

export function getSessionDraftState(key: string): SessionDraftState {
  const entry = promoteAndRead(key);
  if (!entry) return { text: "", attachments: [] };
  return {
    text: entry.text,
    attachments: entry.attachments.map((attachment) => ({ ...attachment })),
  };
}

export function setSessionDraftState(key: string, text: string, attachments: ChatAttachment[]): void {
  writeEntry(key, text, attachments);
}

export function clearSessionDraft(key: string): void {
  if (!key) return;
  drafts.delete(key);
}

export function clearAllSessionDrafts(): void {
  drafts.clear();
}
