// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  BrainIcon,
  CircleCheckIcon,
  CircleDotIcon,
  CircleSlashIcon,
  CircleXIcon,
  ClockIcon,
  HistoryIcon,
  Loader2Icon,
  PauseIcon,
  RadioIcon,
  UserIcon,
  ZapOffIcon,
} from "lucide-react";

import { Badge } from "@/components/ui/badge";
import type {
  Activity,
  RuntimeAgentRosterEntry,
  RuntimeAgentState,
  RuntimeLimits,
  RuntimeMessageState,
  Session,
  SessionStatus,
  TaskLLMResolution,
  TaskNode,
  TokenTotal,
} from "@/lib/types";
import { cn } from "@/lib/utils";

export const PAGE = 200;
export const SYSTEM_SCAN_PAGE = 500;
export const MAX_KEEP = 4000;
export const STREAM_WINDOW_MS = 5000;
export const DEFAULT_MAX_MESSAGE_BYTES = 8192;
export const DEFAULT_MAX_CONTEXT_BYTES = 16384;
export const MAX_CONTEXT_NODES = 64;
export const DEFAULT_RUNTIME_LIMITS: RuntimeLimits = {
  max_concurrent_workers: 4,
  max_depth: 2,
  max_lifetime_instances: 32,
  max_turns: 12,
  max_generations: 4,
  max_message_bytes: DEFAULT_MAX_MESSAGE_BYTES,
  max_context_bytes: DEFAULT_MAX_CONTEXT_BYTES,
  max_admitted_messages: 200,
  max_reply_hops: 8,
};

export type SessionState = {
  items: Activity[];
  loaded: boolean;
  loading: boolean;
  loadingMore: boolean;
  hasMore: boolean;
  earliestSeq: number;
  unread: number;
  lastTs: string;
  error?: string;
};
export type SessionStore = Record<string, SessionState>;

export function emptyState(): SessionState {
  return {
    items: [],
    loaded: false,
    loading: false,
    loadingMore: false,
    hasMore: false,
    earliestSeq: 0,
    unread: 0,
    lastTs: "",
  };
}

// worker="planner" covers the Goal Agent's round-0 decomposition and the planner.
export function sessionKeyOf(activity: Activity): string {
  if (activity.worker === "system" || activity.kind === "llm_switch" || activity.kind === "llm_failover") {
    return "system";
  }
  if (activity.worker === "mainagent") return `main:${activity.main_seg ?? 0}`;
  if (activity.worker === "planner") return "plan";
  if (activity.intent_id) return `intent:${activity.intent_id}`;
  return "unknown";
}

// Return the earliest persisted sequence number, skipping ephemeral progress entries.
export function firstDurableSeq(items: Activity[]): number {
  for (const item of items) {
    if (item.kind !== "progress" && item.seq > 0) return item.seq;
  }
  return 0;
}

function trimWithProgress(items: Activity[], keep: number): { items: Activity[]; trimmed: boolean } {
  if (items.length <= keep) return { items, trimmed: false };
  const durable: Activity[] = [];
  const progress: Activity[] = [];
  for (const item of items) {
    if (item.kind === "progress") progress.push(item);
    else durable.push(item);
  }
  const keepDurable = Math.max(0, keep - progress.length);
  if (durable.length <= keepDurable) return { items, trimmed: false };
  const sliced = durable.slice(durable.length - keepDurable);
  return { items: progress.length ? sliced.concat(progress) : sliced, trimmed: true };
}

// Deduplicate and order by seq. Every source (history, compensation, live tail)
// passes through here so a late history page cannot clobber live records.
// Ephemeral progress entries (seq === 0) are keyed by tool_use_id, kept at the tail
// behind durable records, and evicted once a matching tool_result arrives.
export function mergeBySeq(current: Activity[], incoming: Activity[]): Activity[] {
  if (!incoming.length) return current;

  const currentHasProgress = current.some((item) => item.kind === "progress");
  const incomingHasProgress = incoming.some((item) => item.kind === "progress");

  if (!currentHasProgress && !incomingHasProgress) {
    const last = current.at(-1)?.seq ?? -Infinity;
    if (incoming[0].seq > last && incoming.every((item, index) => index === 0 || item.seq > incoming[index - 1].seq)) {
      return current.concat(incoming);
    }
    const bySeq = new Map<number, Activity>();
    for (const activity of current) bySeq.set(activity.seq, activity);
    for (const activity of incoming) bySeq.set(activity.seq, activity);
    return [...bySeq.values()].sort((left, right) => left.seq - right.seq);
  }

  const bySeq = new Map<number, Activity>();
  const progressByToolID = new Map<string, Activity>();
  const completedToolIDs = new Set<string>();

  const ingest = (list: Activity[]) => {
    for (const activity of list) {
      if (activity.kind === "progress") {
        if (activity.tool_use_id) {
          progressByToolID.set(activity.tool_use_id, activity);
        }
        continue;
      }
      bySeq.set(activity.seq, activity);
      if (activity.kind === "tool_result" && activity.tool_use_id) {
        completedToolIDs.add(activity.tool_use_id);
      }
    }
  };

  ingest(current);
  ingest(incoming);

  for (const toolID of completedToolIDs) {
    progressByToolID.delete(toolID);
  }

  const durable = [...bySeq.values()].sort((left, right) => left.seq - right.seq);
  if (progressByToolID.size === 0) return durable;
  return durable.concat([...progressByToolID.values()]);
}

// Apply a coalesced SSE batch in one store update. Returns the previous store
// reference when nothing visible changes (for example, background usage ticks).
export function applyActivityBatch(
  current: SessionStore,
  batch: Activity[],
  activeKey: string,
  atBottom: boolean,
): SessionStore {
  if (!batch.length) return current;
  const grouped = new Map<string, Activity[]>();
  for (const activity of batch) {
    const key = sessionKeyOf(activity);
    const bucket = grouped.get(key);
    if (bucket) bucket.push(activity);
    else grouped.set(key, [activity]);
  }

  let next = current;
  for (const [key, incoming] of grouped) {
    const state = next[key] ?? emptyState();
    let lastDurableSeq = 0;
    for (let index = state.items.length - 1; index >= 0; index--) {
      if (state.items[index].kind !== "progress") {
        lastDurableSeq = state.items[index].seq;
        break;
      }
    }
    const existingSeqs =
      lastDurableSeq > 0 && incoming.some((item) => item.kind !== "progress" && item.seq <= lastDurableSeq)
        ? new Set(state.items.filter((item) => item.kind !== "progress").map((item) => item.seq))
        : null;

    const seenBatch = new Set<number>();
    const fresh: Activity[] = [];
    for (const item of incoming) {
      if (item.kind === "progress") {
        if (item.tool_use_id) fresh.push(item);
        continue;
      }
      if (seenBatch.has(item.seq) || existingSeqs?.has(item.seq)) continue;
      seenBatch.add(item.seq);
      fresh.push(item);
    }
    if (!fresh.length) continue;

    if (key !== activeKey) {
      const visible = fresh.filter((item) => item.kind !== "usage" && item.kind !== "progress");
      // Usage ticks do not render rows or change unread/status metadata on background sessions.
      if (!visible.length) {
        const progressOnly = fresh.filter((item) => item.kind === "progress");
        if (!state.loaded || !progressOnly.length) continue;
        const items = mergeBySeq(state.items, progressOnly);
        if (next === current) next = { ...current };
        next[key] = { ...state, items };
        continue;
      }

      const lastTs = visible[visible.length - 1].ts;
      if (!state.loaded && !state.loading) {
        const accountingIncoming = fresh.filter((item) => item.kind === "usage" || item.kind === "result");
        const accounting = accountingIncoming.length
          ? mergeBySeq(state.items, accountingIncoming).slice(-4)
          : state.items;
        if (next === current) next = { ...current };
        next[key] = { ...state, items: accounting, lastTs, unread: state.unread + visible.length };
        continue;
      }

      const merged = mergeBySeq(state.items, fresh);
      const { items, trimmed } = trimWithProgress(merged, MAX_KEEP);
      const hasMore = trimmed || state.hasMore;
      const earliestSeq = trimmed ? firstDurableSeq(items) : state.earliestSeq || firstDurableSeq(items);
      if (next === current) next = { ...current };
      next[key] = { ...state, items, lastTs, unread: state.unread + visible.length, hasMore, earliestSeq };
      continue;
    }

    const merged = mergeBySeq(state.items, fresh);
    let items = merged;
    let hasMore = state.hasMore;
    let earliestSeq = state.earliestSeq || firstDurableSeq(items);
    if (atBottom && items.length > MAX_KEEP) {
      const result = trimWithProgress(items, MAX_KEEP);
      items = result.items;
      hasMore = result.trimmed || hasMore;
      earliestSeq = firstDurableSeq(items);
    }
    const lastDurable = fresh.findLast((item) => item.kind !== "progress");
    const lastTs = lastDurable?.ts || fresh[fresh.length - 1].ts || state.lastTs;
    if (next === current) next = { ...current };
    next[key] = { ...state, items, lastTs, unread: 0, hasMore, earliestSeq };
  }

  return next;
}

export function statusIcon(status: SessionStatus) {
  switch (status) {
    case "running":
      return <Loader2Icon className="size-3.5 animate-spin text-blue-500" />;
    case "queued":
      return <ClockIcon className="text-muted-foreground size-3.5" />;
    case "idle":
      return <CircleDotIcon className="size-3.5 text-emerald-500" />;
    case "paused":
      return <PauseIcon className="size-3.5 text-amber-500" />;
    case "pending":
      return <ClockIcon className="text-muted-foreground size-3.5" />;
    case "done":
      return <CircleCheckIcon className="size-3.5 text-emerald-500" />;
    case "stopped":
      return <CircleSlashIcon className="size-3.5 text-amber-500" />;
    case "blocked":
      return <CircleXIcon className="size-3.5 text-red-500" />;
    case "exhausted":
      return <ZapOffIcon className="size-3.5 text-violet-500" />;
    case "deleted":
      return <CircleSlashIcon className="text-muted-foreground size-3.5" />;
  }
}

export function fmtTokens(value: number): string {
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(value >= 10_000_000 ? 0 : 1)}M`;
  if (value >= 1000) return `${(value / 1000).toFixed(value >= 10000 ? 0 : 1)}k`;
  return String(value);
}

export function fmtBytes(value: number): string {
  if (value >= 1 << 20) return `${(value / (1 << 20)).toFixed(1)} MB`;
  if (value >= 1 << 10) return `${(value / (1 << 10)).toFixed(1)} KB`;
  return `${value} B`;
}

export function fmtDuration(ms: number): string {
  const seconds = Math.floor(ms / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m${String(seconds % 60).padStart(2, "0")}s`;
  const hours = Math.floor(minutes / 60);
  return `${hours}h${String(minutes % 60).padStart(2, "0")}m`;
}

export const roleMeta = {
  mainagent: { label: "Main Agent", icon: UserIcon },
  planner: { label: "Coordinator", icon: BrainIcon },
  worker: { label: "Workers", icon: RadioIcon },
  system: { label: "System audit", icon: HistoryIcon },
} as const;

export const mainSessionId = (segment: number) => `s-main-${segment}`;
export const mainSessionKey = (segment: number) => `main:${segment}`;
export const mainSessionTitle = (segment: number) => `Main Agent · Session #${segment + 1}`;
export const isMainSessionId = (id: string | undefined) => Boolean(id?.startsWith("s-main-"));
export const MAIN_ID = mainSessionId(0);
export const MAIN_SESSION: Session = {
  id: MAIN_ID,
  role: "mainagent",
  title: mainSessionTitle(0),
  status: "running",
  live: true,
  last_activity: "",
  seg: 0,
};
export const PLANNER_ID = "s-planner";
export const PLANNER_SESSION: Session = {
  id: PLANNER_ID,
  role: "planner",
  title: "Coordinator · situational analysis",
  status: "running",
  live: true,
  last_activity: "",
};
export const SYSTEM_ID = "s-system";
export const SYSTEM_SESSION: Session = {
  id: SYSTEM_ID,
  role: "system",
  title: "System events · LLM failover",
  status: "done",
  live: false,
  last_activity: "",
};

export function sessionIdForRuntimeAgent(
  agent: Pick<RuntimeAgentRosterEntry, "id" | "agent_key">,
  currentMainSeg = 0,
): string {
  if (agent.agent_key === "mainagent") return mainSessionId(currentMainSeg);
  if (agent.agent_key === "planner") return PLANNER_ID;
  return `agent-${agent.id}`;
}

export function keyForSession(session: Session): string {
  if (session.role === "mainagent") return `main:${session.seg ?? 0}`;
  if (session.role === "planner") return "plan";
  if (session.role === "system") return "system";
  if (session.intent_id) return `intent:${session.intent_id}`;
  return `agent:${session.runtime?.id ?? session.id}`;
}

export function agentStatus(state: RuntimeAgentState): SessionStatus {
  switch (state) {
    case "queued":
      return "queued";
    case "running":
      return "running";
    case "idle":
      return "idle";
    case "paused":
      return "paused";
    case "blocked":
      return "blocked";
    case "stopped":
      return "stopped";
  }
}

export const agentStateLabel: Record<RuntimeAgentState, string> = {
  queued: "Queued",
  running: "Running",
  idle: "Idle",
  paused: "Paused",
  blocked: "Blocked",
  stopped: "Stopped",
};

export const messageStateLabel: Record<RuntimeMessageState, string> = {
  queued: "Waiting",
  delivered: "Delivered",
  acknowledged: "Acknowledged",
};

export function utf8Bytes(value: string): number {
  return new TextEncoder().encode(value).length;
}

export function newRuntimeClientID(prefix: string): string {
  return (
    globalThis.crypto?.randomUUID?.() ??
    `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
  );
}

export function intentStatus(state: string): SessionStatus {
  switch (state) {
    case "done":
      return "done";
    case "blocked":
      return "blocked";
    case "exhausted":
      return "exhausted";
    case "stopped":
      return "stopped";
    case "paused":
      return "paused";
    case "open":
      return "pending";
    case "deleted":
      return "deleted";
    default:
      return "running";
  }
}

export function intentToSession(node: TaskNode): Session {
  const label = (node.payload ?? "").trim();
  const state = intentStatus(node.state);
  return {
    id: node.id,
    role: "worker",
    title: label || `Intent ${node.id}`,
    status: state,
    live: !node.inherited && state === "running",
    last_activity: node.ts,
    intent_id: node.id,
    source_task_id: node.source_task_id,
    inherited: node.inherited,
  };
}

export function resolutionLabel(resolution: TaskLLMResolution): string {
  return resolution.name || resolution.model || "Unnamed config";
}

export function truncateWorkerAssetLabel(value: string, maxChars = 30): string {
  const chars = Array.from(value.trim());
  if (chars.length <= maxChars) return chars.join("");
  return `${chars.slice(0, Math.max(0, maxChars - 1)).join("")}…`;
}

export function emptyTokenTotal(): TokenTotal {
  return { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 };
}

const TokenMetrics = React.forwardRef<
  HTMLSpanElement,
  React.ComponentPropsWithoutRef<"span"> & { input: number; cache: number; output: number; labels?: "short" | "long" }
>(({ input, cache, output, labels = "short", className, ...props }, ref) => {
  const names = labels === "short" ? ["In", "Cache", "Out"] : ["input", "cache", "output"];
  const values = [input, cache, output];
  return (
    <span
      ref={ref}
      className={cn("text-muted-foreground inline-flex min-w-0 flex-wrap items-center gap-1", className)}
      {...props}
    >
      {values.map((value, index) => (
        <React.Fragment key={names[index]}>
          <span>{names[index]}</span>
          <Badge variant="secondary" className="h-5 px-1.5 font-mono tabular-nums">
            {fmtTokens(value)}
          </Badge>
        </React.Fragment>
      ))}
    </span>
  );
});
TokenMetrics.displayName = "TokenMetrics";

export { TokenMetrics };
