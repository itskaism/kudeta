// SPDX-License-Identifier: AGPL-3.0-or-later

export type SessionOwner = { kind: "conversation"; id: string } | { kind: "task"; id: string };

export const MAX_DRAFT_ENTRIES = 64;

const drafts = new Map<string, string>();

export function sessionKey(owner: SessionOwner): string {
  return `${owner.kind}:${owner.id}`;
}

export function parseSessionKey(key: string): SessionOwner | null {
  const separator = key.indexOf(":");
  if (separator <= 0) return null;
  const kind = key.slice(0, separator);
  const id = key.slice(separator + 1);
  if (!id.trim()) return null;
  if (kind === "conversation") return { kind: "conversation", id };
  if (kind === "task") return { kind: "task", id };
  return null;
}

export function sessionHref(owner: SessionOwner, opts?: { tab?: string; approval?: string }): string {
  if (owner.kind === "conversation") {
    const params = new URLSearchParams({ c: owner.id });
    if (opts?.approval) params.set("approval", opts.approval);
    return `/chat?${params.toString()}`;
  }
  const params = new URLSearchParams({ id: owner.id });
  if (opts?.tab) params.set("tab", opts.tab);
  if (opts?.approval) params.set("approval", opts.approval);
  return `/function/tasks/detail?${params.toString()}`;
}

export function draftScopeKey(owner: SessionOwner | "draft", chapter?: string | number | null): string {
  const base = owner === "draft" ? "draft" : sessionKey(owner);
  if (chapter !== undefined && chapter !== null && String(chapter) !== "") {
    return `${base}#${String(chapter)}`;
  }
  return base;
}

export function getDraft(scopeKey: string): string {
  if (!scopeKey) return "";
  return drafts.get(scopeKey) ?? "";
}

export function setDraft(scopeKey: string, text: string): void {
  if (!scopeKey) return;
  if (text === "") {
    drafts.delete(scopeKey);
    return;
  }
  // Re-insert so recently updated entries stay at the newest end of the Map.
  drafts.delete(scopeKey);
  drafts.set(scopeKey, text);
  while (drafts.size > MAX_DRAFT_ENTRIES) {
    const oldest = drafts.keys().next().value;
    if (oldest === undefined) break;
    drafts.delete(oldest);
  }
}

export function clearDraft(scopeKey: string): void {
  if (!scopeKey) return;
  drafts.delete(scopeKey);
}

export function clearAllDrafts(): void {
  drafts.clear();
}
