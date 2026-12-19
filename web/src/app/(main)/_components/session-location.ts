// SPDX-License-Identifier: AGPL-3.0-or-later

export type SessionOwner = { kind: "conversation"; id: string } | { kind: "task"; id: string };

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
