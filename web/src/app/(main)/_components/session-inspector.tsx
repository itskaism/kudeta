// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ArrowDownIcon,
  ArrowLeftIcon,
  BotIcon,
  CheckCheckIcon,
  CheckIcon,
  ChevronRightIcon,
  CircleXIcon,
  Clock3Icon,
  Loader2Icon,
  PlusIcon,
  XIcon,
} from "lucide-react";

import { AgentRuntimePanel } from "@/app/(main)/function/tasks/detail/_tabs/agent-runtime-panel";
import { AgentSpawnDialog } from "@/app/(main)/function/tasks/detail/_tabs/agent-spawn-dialog";
import { AssetsTab } from "@/app/(main)/function/tasks/detail/_tabs/assets-tab";
import { BroadcastTab } from "@/app/(main)/function/tasks/detail/_tabs/broadcast-tab";
import { CoverageGraphTab } from "@/app/(main)/function/tasks/detail/_tabs/coverage-graph-tab";
import { CredentialsTab } from "@/app/(main)/function/tasks/detail/_tabs/credentials-tab";
import { FindingsTab } from "@/app/(main)/function/tasks/detail/_tabs/findings-tab";
import { GraphTab } from "@/app/(main)/function/tasks/detail/_tabs/graph-tab";
import { InterceptTab } from "@/app/(main)/function/tasks/detail/_tabs/intercept-tab";
import { OverviewTab } from "@/app/(main)/function/tasks/detail/_tabs/overview-tab";
import { ReportTab } from "@/app/(main)/function/tasks/detail/_tabs/report-tab";
import { RetestsTab } from "@/app/(main)/function/tasks/detail/_tabs/retests-tab";
import { agentStateLabel, DEFAULT_RUNTIME_LIMITS } from "@/app/(main)/function/tasks/detail/_tabs/sessions-model";
import { usePoll } from "@/app/(main)/function/tasks/detail/resource";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "@/components/ui/sheet";
import { useIsTablet } from "@/hooks/use-mobile";
import { api } from "@/lib/api";
import type {
  RuntimeAgentRosterEntry,
  RuntimeAgentState,
  RuntimeLimits,
  RuntimeMessage,
  RuntimeMessageState,
  RuntimeReasoningEffort,
  RuntimeRoster,
  Task,
} from "@/lib/types";
import { cn } from "@/lib/utils";

export type InspectorSection = "agents" | "evidence" | "context";
export type EvidenceSubTab = "findings" | "report" | "retests" | "reviews";
export type ContextSubTab = "summary" | "activity" | "relationships" | "assets" | "coverage" | "credentials";

export const LEGACY_TASK_TABS = [
  "sessions",
  "overview",
  "graph",
  "broadcast",
  "findings",
  "retests",
  "assets",
  "credentials",
  "coverage",
  "intercept",
  "report",
] as const;

export type LegacyTaskTab = (typeof LEGACY_TASK_TABS)[number];

export interface InspectorTarget {
  open: boolean;
  section: InspectorSection;
  subTab?: string;
}

export const EVIDENCE_SUB_TABS: readonly { value: EvidenceSubTab; label: string }[] = [
  { value: "findings", label: "Findings" },
  { value: "report", label: "Report" },
  { value: "retests", label: "Retests" },
  { value: "reviews", label: "Reviews" },
];

export const CONTEXT_SUB_TABS: readonly { value: ContextSubTab; label: string }[] = [
  { value: "summary", label: "Summary" },
  { value: "activity", label: "Activity" },
  { value: "relationships", label: "Relationships" },
  { value: "assets", label: "Session assets" },
  { value: "coverage", label: "Coverage" },
  { value: "credentials", label: "Credentials" },
];

const INSPECTOR_SECTIONS: readonly { value: InspectorSection; label: string }[] = [
  { value: "agents", label: "Agents" },
  { value: "evidence", label: "Evidence" },
  { value: "context", label: "Context" },
];

const INSPECTOR_SECTION_SUBTITLES: Record<InspectorSection, string> = {
  agents: "Live team members, their current status, and messages exchanged between agents.",
  evidence: "Findings, reports, retests, and actions awaiting your approval.",
  context: "Task summary, activity feed, discovered assets, coverage, and credentials.",
};

const AGENT_POLL_MS = 5000;
const IRC_POLL_MS = 3000;
const IRC_PAGE_SIZE = 100;
const BOTTOM_ANCHOR_THRESHOLD_PX = 48;

export function defaultSubTabForSection(section: InspectorSection): string | undefined {
  if (section === "evidence") return "findings";
  if (section === "context") return "summary";
  return undefined;
}

export function normalizeEvidenceSubTab(subTab?: string): EvidenceSubTab {
  if (subTab === "report" || subTab === "retests" || subTab === "reviews") return subTab;
  return "findings";
}

export function normalizeContextSubTab(subTab?: string): ContextSubTab {
  if (
    subTab === "activity" ||
    subTab === "relationships" ||
    subTab === "assets" ||
    subTab === "coverage" ||
    subTab === "credentials"
  ) {
    return subTab;
  }
  return "summary";
}

export function resolveLegacyTaskTab(rawTab: string | null | undefined): InspectorTarget {
  switch (rawTab) {
    case "agents":
      return { open: true, section: "agents" };
    case "findings":
      return { open: true, section: "evidence", subTab: "findings" };
    case "report":
      return { open: true, section: "evidence", subTab: "report" };
    case "retests":
      return { open: true, section: "evidence", subTab: "retests" };
    case "intercept":
      return { open: true, section: "evidence", subTab: "reviews" };
    case "overview":
      return { open: true, section: "context", subTab: "summary" };
    case "broadcast":
      return { open: true, section: "context", subTab: "activity" };
    case "graph":
      return { open: true, section: "context", subTab: "relationships" };
    case "assets":
      return { open: true, section: "context", subTab: "assets" };
    case "coverage":
      return { open: true, section: "context", subTab: "coverage" };
    case "credentials":
      return { open: true, section: "context", subTab: "credentials" };
    default:
      return { open: false, section: "agents" };
  }
}

export function legacyTabForInspector(open: boolean, section: InspectorSection, subTab?: string): string {
  if (!open) return "sessions";
  if (section === "agents") return "agents";
  if (section === "evidence") {
    const normalized = normalizeEvidenceSubTab(subTab);
    if (normalized === "reviews") return "intercept";
    return normalized;
  }
  const normalized = normalizeContextSubTab(subTab);
  switch (normalized) {
    case "activity":
      return "broadcast";
    case "relationships":
      return "graph";
    case "assets":
      return "assets";
    case "coverage":
      return "coverage";
    case "credentials":
      return "credentials";
    default:
      return "overview";
  }
}

export interface SessionInspectorProps {
  taskId: string;
  task: Task;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  section: InspectorSection;
  subTab?: string;
  onSubTabChange?: (tab: string) => void;
  onSectionChange?: (section: InspectorSection) => void;
  onTaskUpdated: () => void;
}

interface AgentTreeNode {
  agent: RuntimeAgentRosterEntry;
  treeDepth: number;
  parentName?: string;
}

function agentRoleLabel(agentKey: string): string {
  if (agentKey === "mainagent") return "MainAgent";
  if (agentKey === "planner") return "Coordinator";
  return "Worker";
}

function InspectorEffortPill({ effort }: { effort?: RuntimeReasoningEffort | "" }) {
  if (!effort) return null;
  return <span className="rounded border bg-card px-1.5 py-0.5 text-xs text-foreground">Effort: {effort}</span>;
}

function parseRosterPayload(raw: string, fallbackLimits: RuntimeLimits): RuntimeRoster | null {
  try {
    const parsed = JSON.parse(raw) as Partial<RuntimeRoster> | RuntimeAgentRosterEntry[];
    if (Array.isArray(parsed)) {
      return { agents: parsed, limits: fallbackLimits, spawn_tools: [] };
    }
    if (!parsed || typeof parsed !== "object" || !Array.isArray(parsed.agents)) return null;
    return {
      agents: parsed.agents,
      limits: parsed.limits ?? fallbackLimits,
      spawn_tools: Array.isArray(parsed.spawn_tools) ? parsed.spawn_tools : [],
    };
  } catch {
    return null;
  }
}

function parseMessagesPayload(raw: string): { messages: RuntimeMessage[]; nextAfter: number } | null {
  try {
    const parsed = JSON.parse(raw) as { messages?: RuntimeMessage[]; next_after?: number } | RuntimeMessage[];
    if (Array.isArray(parsed)) {
      const maxId = parsed.reduce((acc, item) => Math.max(acc, item.id), 0);
      return { messages: parsed, nextAfter: maxId };
    }
    if (!parsed || typeof parsed !== "object" || !Array.isArray(parsed.messages)) return null;
    return {
      messages: parsed.messages,
      nextAfter: typeof parsed.next_after === "number" ? parsed.next_after : 0,
    };
  } catch {
    return null;
  }
}

function agentSortRank(agentKey: string): number {
  if (agentKey === "mainagent") return 0;
  if (agentKey === "planner") return 1;
  return 2;
}

function buildAgentTree(agents: RuntimeAgentRosterEntry[]): AgentTreeNode[] {
  const byId = new Map<number, RuntimeAgentRosterEntry>();
  for (const agent of agents) byId.set(agent.id, agent);

  const children = new Map<number, RuntimeAgentRosterEntry[]>();
  const roots: RuntimeAgentRosterEntry[] = [];

  for (const agent of agents) {
    if (agent.parent_id && byId.has(agent.parent_id) && agent.parent_id !== agent.id) {
      const list = children.get(agent.parent_id);
      if (list) list.push(agent);
      else children.set(agent.parent_id, [agent]);
    } else {
      roots.push(agent);
    }
  }

  const sortAgents = (left: RuntimeAgentRosterEntry, right: RuntimeAgentRosterEntry) => {
    const rankDiff = agentSortRank(left.agent_key) - agentSortRank(right.agent_key);
    if (rankDiff !== 0) return rankDiff;
    return left.id - right.id;
  };

  roots.sort(sortAgents);
  for (const list of children.values()) list.sort(sortAgents);

  const ordered: AgentTreeNode[] = [];
  const visited = new Set<number>();

  const walk = (agent: RuntimeAgentRosterEntry, treeDepth: number, parentName?: string) => {
    if (visited.has(agent.id)) return;
    visited.add(agent.id);
    ordered.push({ agent, treeDepth, parentName });
    const nextChildren = children.get(agent.id);
    if (!nextChildren) return;
    for (const child of nextChildren) {
      walk(child, treeDepth + 1, agent.name);
    }
  };

  for (const root of roots) walk(root, 0);
  // Include any cycle remnants so no roster member is ever dropped silently.
  for (const agent of agents) {
    if (!visited.has(agent.id)) walk(agent, 0);
  }
  return ordered;
}

const AGENT_STATE_BADGE_TONE: Record<RuntimeAgentState, string> = {
  running: "border-blue-500/40 bg-blue-500/10 text-blue-700 dark:text-blue-300",
  paused: "border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300",
  idle: "border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300",
  queued: "border-border bg-muted text-muted-foreground",
  blocked: "border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-300",
  stopped: "border-border bg-muted text-muted-foreground",
};

const MESSAGE_STATE_META: Record<RuntimeMessageState, { label: string; className: string }> = {
  queued: {
    label: "Queued",
    className: "text-muted-foreground",
  },
  delivered: {
    label: "Delivered",
    className: "text-amber-800 dark:text-amber-300",
  },
  acknowledged: {
    label: "Acknowledged",
    className: "text-emerald-800 dark:text-emerald-300",
  },
};

function MessageStateIcon({ state }: { state: RuntimeMessageState }) {
  if (state === "queued") return <Clock3Icon className="size-3 shrink-0" />;
  if (state === "delivered") return <CheckIcon className="size-3 shrink-0" />;
  return <CheckCheckIcon className="size-3 shrink-0" />;
}

function formatIrcActor(
  explicitName: string | undefined,
  actorId: number,
  agentById: Map<number, RuntimeAgentRosterEntry>,
): string {
  const trimmed = explicitName?.trim();
  if (trimmed) return trimmed === "Operator" ? trimmed : `agent://${trimmed}`;
  if (actorId === 0) return "Operator";
  const fromRoster = agentById.get(actorId)?.name?.trim();
  if (fromRoster) return `agent://${fromRoster}`;
  return `Agent #${actorId}`;
}

function formatIrcTime(iso: string): string {
  const parsed = Date.parse(iso);
  if (!Number.isFinite(parsed)) return "";
  return new Date(parsed).toLocaleTimeString("en-US", {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

function mergeRuntimeMessages(current: RuntimeMessage[], incoming: RuntimeMessage[]): RuntimeMessage[] {
  if (incoming.length === 0) return current;
  const byId = new Map<number, RuntimeMessage>();
  for (const item of current) byId.set(item.id, item);
  for (const item of incoming) {
    const previous = byId.get(item.id);
    byId.set(item.id, previous ? { ...previous, ...item } : item);
  }
  return [...byId.values()].sort((left, right) => left.id - right.id);
}

function AgentsInspectorSection({
  taskId,
  active,
  onTaskUpdated,
  onSpawnOpenChange,
}: {
  taskId: string;
  active: boolean;
  onTaskUpdated: () => void;
  onSpawnOpenChange: (open: boolean) => void;
}) {
  const [roster, setRoster] = React.useState<RuntimeRoster | null>(null);
  const [rosterLoading, setRosterLoading] = React.useState(active);
  const [rosterError, setRosterError] = React.useState<Error | null>(null);
  const [sseConnected, setSseConnected] = React.useState(false);

  const [selectedAgentId, setSelectedAgentId] = React.useState<number | null>(null);
  const [spawnOpen, setSpawnOpen] = React.useState(false);

  const setSpawnDialogOpen = React.useCallback(
    (next: boolean) => {
      setSpawnOpen(next);
      onSpawnOpenChange(next);
    },
    [onSpawnOpenChange],
  );

  React.useEffect(() => () => onSpawnOpenChange(false), [onSpawnOpenChange]);

  // Chronological engagement-wide IRC timeline.
  const [messages, setMessages] = React.useState<RuntimeMessage[]>([]);
  const [ircLoading, setIrcLoading] = React.useState(active);
  const [ircError, setIrcError] = React.useState("");
  const [unseenCount, setUnseenCount] = React.useState(0);

  const timelineRef = React.useRef<HTMLUListElement>(null);
  const isPinnedRef = React.useRef(true);
  const prevMessageCountRef = React.useRef(0);
  const maxMessageIdRef = React.useRef(0);
  const hasLoadedRosterRef = React.useRef(false);
  const rosterLimitsRef = React.useRef<RuntimeLimits>(DEFAULT_RUNTIME_LIMITS);
  const hasLoadedIrcRef = React.useRef(false);
  const hasPendingStatesRef = React.useRef(false);

  React.useEffect(() => {
    if (active) return;
    setRoster(null);
    setRosterError(null);
    setRosterLoading(false);
    setSseConnected(false);
    setMessages([]);
    setIrcError("");
    setIrcLoading(false);
    setUnseenCount(0);
    isPinnedRef.current = true;
    prevMessageCountRef.current = 0;
    maxMessageIdRef.current = 0;
    hasLoadedRosterRef.current = false;
    rosterLimitsRef.current = DEFAULT_RUNTIME_LIMITS;
    hasLoadedIrcRef.current = false;
    hasPendingStatesRef.current = false;
  }, [active]);

  const pollRoster = React.useCallback(
    async (signal: AbortSignal): Promise<boolean> => {
      const firstLoad = !hasLoadedRosterRef.current;
      if (firstLoad) setRosterLoading(true);
      try {
        const next = await api.taskAgents(taskId);
        if (signal.aborted) return false;
        hasLoadedRosterRef.current = true;
        rosterLimitsRef.current = next.limits ?? DEFAULT_RUNTIME_LIMITS;
        setRoster(next);
        setRosterError(null);
        return true;
      } catch (reason) {
        if (signal.aborted) return false;
        setRosterError(reason instanceof Error ? reason : new Error(String(reason)));
        return false;
      } finally {
        if (!signal.aborted) setRosterLoading(false);
      }
    },
    [taskId],
  );

  const pollIrc = React.useCallback(
    async (signal: AbortSignal): Promise<boolean> => {
      const firstLoad = !hasLoadedIrcRef.current;
      if (firstLoad) setIrcLoading(true);
      try {
        // When messages fit in a single page or any message is not yet acknowledged,
        // refresh from 0 so state transitions (queued -> delivered -> acknowledged) stay live.
        const startCursor =
          hasPendingStatesRef.current && prevMessageCountRef.current < IRC_PAGE_SIZE ? 0 : maxMessageIdRef.current;
        const page = await api.taskRuntimeMessages(taskId, startCursor, IRC_PAGE_SIZE);
        if (signal.aborted) return false;
        const incoming = page.messages ?? [];
        const nextCursor = Math.max(maxMessageIdRef.current, page.next_after ?? 0);
        maxMessageIdRef.current = nextCursor;
        hasLoadedIrcRef.current = true;
        setIrcError("");
        setMessages((current) => {
          const merged = mergeRuntimeMessages(current, incoming);
          hasPendingStatesRef.current = merged.some((item) => item.state !== "acknowledged");
          return merged;
        });
        return true;
      } catch (reason) {
        if (signal.aborted) return false;
        setIrcError(reason instanceof Error ? reason.message : "Could not load inter-agent messages");
        return false;
      } finally {
        if (!signal.aborted) setIrcLoading(false);
      }
    },
    [taskId],
  );

  // Polling runs automatically when SSE is unavailable or disconnected, and pauses while live SSE is healthy.
  const refreshRosterPoll = usePoll(active && !sseConnected ? `agents:${taskId}` : null, pollRoster, AGENT_POLL_MS);
  const refreshIrcPoll = usePoll(active && !sseConnected ? `irc:${taskId}` : null, pollIrc, IRC_POLL_MS);

  const refreshRoster = React.useCallback(() => {
    if (sseConnected) {
      const controller = new AbortController();
      void pollRoster(controller.signal);
      return;
    }
    refreshRosterPoll();
  }, [pollRoster, refreshRosterPoll, sseConnected]);

  const refreshIrc = React.useCallback(() => {
    if (sseConnected) {
      const controller = new AbortController();
      void pollIrc(controller.signal);
      return;
    }
    refreshIrcPoll();
  }, [pollIrc, refreshIrcPoll, sseConnected]);

  // Connect to live task SSE events while open on the Agents tab; fall back to polling if unsupported or disconnected.
  React.useEffect(() => {
    if (!active) return;
    if (typeof EventSource === "undefined" || typeof api.taskEventsUrl !== "function") {
      setSseConnected(false);
      return;
    }
    const url = api.taskEventsUrl(taskId);
    if (!url) {
      setSseConnected(false);
      return;
    }

    let closed = false;
    let source: EventSource;
    try {
      source = new EventSource(url);
    } catch {
      setSseConnected(false);
      return;
    }

    const handleOpen = () => {
      if (!closed) setSseConnected(true);
    };

    const handleError = () => {
      if (!closed) setSseConnected(false);
    };

    const handleAgents = (event: MessageEvent) => {
      if (closed || typeof event.data !== "string") return;
      const parsed = parseRosterPayload(event.data, rosterLimitsRef.current);
      if (!parsed) return;
      rosterLimitsRef.current = parsed.limits;
      hasLoadedRosterRef.current = true;
      setSseConnected(true);
      setRoster(parsed);
      setRosterError(null);
      setRosterLoading(false);
    };

    const handleMessages = (event: MessageEvent) => {
      if (closed || typeof event.data !== "string") return;
      const parsed = parseMessagesPayload(event.data);
      if (!parsed) return;
      const maxIncomingId = parsed.messages.reduce((maxId, item) => Math.max(maxId, item.id), parsed.nextAfter);
      maxMessageIdRef.current = Math.max(maxMessageIdRef.current, maxIncomingId);
      hasLoadedIrcRef.current = true;
      setSseConnected(true);
      setIrcError("");
      setIrcLoading(false);
      setMessages((current) => {
        const merged = mergeRuntimeMessages(current, parsed.messages);
        hasPendingStatesRef.current = merged.some((item) => item.state !== "acknowledged");
        return merged;
      });
    };

    const handlePing = () => {
      if (!closed) setSseConnected(true);
    };

    source.addEventListener("open", handleOpen);
    source.addEventListener("error", handleError);
    source.addEventListener("agents", handleAgents as EventListener);
    source.addEventListener("messages", handleMessages as EventListener);
    source.addEventListener("ping", handlePing);

    return () => {
      closed = true;
      setSseConnected(false);
      source.removeEventListener("open", handleOpen);
      source.removeEventListener("error", handleError);
      source.removeEventListener("agents", handleAgents as EventListener);
      source.removeEventListener("messages", handleMessages as EventListener);
      source.removeEventListener("ping", handlePing);
      source.close();
    };
  }, [active, taskId]);

  // Smart bottom-anchor scroll: keep pinned readers at bottom; preserve reading position
  // and surface a "New messages" pill when the user has scrolled up into history.
  React.useLayoutEffect(() => {
    const previousCount = prevMessageCountRef.current;
    const nextCount = messages.length;
    prevMessageCountRef.current = nextCount;
    if (nextCount <= previousCount) return;

    const container = timelineRef.current;
    if (!container) return;

    if (previousCount === 0 || isPinnedRef.current) {
      container.scrollTop = container.scrollHeight;
      return;
    }

    setUnseenCount((count) => count + (nextCount - previousCount));
  }, [messages.length]);

  const handleTimelineScroll = React.useCallback((event: React.UIEvent<HTMLUListElement>) => {
    const element = event.currentTarget;
    const atBottom = element.scrollHeight - element.scrollTop - element.clientHeight <= BOTTOM_ANCHOR_THRESHOLD_PX;
    isPinnedRef.current = atBottom;
    if (atBottom) setUnseenCount(0);
  }, []);

  const jumpToLatestMessages = React.useCallback(() => {
    const container = timelineRef.current;
    if (container) container.scrollTop = container.scrollHeight;
    isPinnedRef.current = true;
    setUnseenCount(0);
  }, []);

  const agents = roster?.agents ?? [];
  const agentById = React.useMemo(() => {
    const map = new Map<number, RuntimeAgentRosterEntry>();
    for (const agent of agents) map.set(agent.id, agent);
    return map;
  }, [agents]);

  const treeNodes = React.useMemo(() => buildAgentTree(agents), [agents]);
  const selectedAgent = selectedAgentId !== null ? (agentById.get(selectedAgentId) ?? null) : null;
  const coordinator = agents.find((agent) => agent.agent_key === "planner");

  if (selectedAgent) {
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div className="flex items-center gap-2 border-b px-3 py-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-8 gap-1 px-2 text-xs"
            onClick={() => setSelectedAgentId(null)}
          >
            <ArrowLeftIcon className="size-3.5" />
            Back to agents
          </Button>
          <span
            className="min-w-0 flex-1 truncate font-mono text-xs font-medium"
            title={`agent://${selectedAgent.name}`}
          >
            agent://{selectedAgent.name}
          </span>
          <Badge variant="outline" className={cn("shrink-0 text-xs", AGENT_STATE_BADGE_TONE[selectedAgent.state])}>
            {agentStateLabel[selectedAgent.state]}
          </Badge>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto">
          <div className="flex flex-col gap-2 border-b px-3 py-2.5 text-xs">
            <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
              <span>{agentRoleLabel(selectedAgent.agent_key)}</span>
              <span className="rounded border bg-muted/50 px-1.5 py-0.5 text-xs text-foreground">
                {selectedAgent.depth <= 0 ? "Lead" : "Sub-agent"}
              </span>
              <span className="rounded border bg-muted/50 px-1.5 py-0.5 text-xs tabular-nums text-foreground">
                Run {Math.max(1, selectedAgent.generation)}
              </span>
              <InspectorEffortPill effort={selectedAgent.reasoning_effort} />
            </div>
            {selectedAgent.brief.trim() && (
              <p className="text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">{selectedAgent.brief}</p>
            )}
          </div>

          <AgentRuntimePanel
            taskId={taskId}
            agent={selectedAgent}
            limits={roster?.limits ?? DEFAULT_RUNTIME_LIMITS}
            onAgentRefresh={() => {
              refreshRoster();
              refreshIrc();
              onTaskUpdated();
            }}
          />
        </div>
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {/* Subagent roster tree */}
      <section aria-label="Subagent roster" className="flex max-h-[45%] min-h-0 shrink-0 flex-col border-b">
        <div className="flex items-center justify-between gap-2 px-3 py-2">
          <div className="flex min-w-0 items-center gap-1.5">
            <h3 className="text-xs font-semibold text-foreground">Agents in this session</h3>
            {roster && (
              <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs tabular-nums text-muted-foreground">
                {agents.length}
              </span>
            )}
            <span
              role="status"
              aria-label={sseConnected ? "Live updates connected" : "Syncing via periodic refresh"}
              title={sseConnected ? "Real-time updates connected" : "Polling for updates every few seconds"}
              className={cn(
                "inline-flex shrink-0 items-center gap-1 rounded border px-1.5 py-0.5 text-xs font-medium",
                sseConnected
                  ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300"
                  : "border-border bg-muted text-muted-foreground",
              )}
            >
              <span
                aria-hidden
                className={cn(
                  "size-1.5 rounded-full",
                  sseConnected ? "bg-emerald-600 dark:bg-emerald-400" : "bg-muted-foreground",
                )}
              />
              {sseConnected ? "Live" : "Syncing"}
            </span>
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="h-7 gap-1 px-2 text-xs"
            disabled={rosterLoading || !roster}
            onClick={() => setSpawnDialogOpen(true)}
          >
            <PlusIcon className="size-3.5" />
            Spawn agent
          </Button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-2">
          {rosterLoading && !roster ? (
            <div className="flex items-center gap-2 px-2 py-3 text-xs text-muted-foreground" role="status">
              <Loader2Icon className="size-3.5 animate-spin" />
              Loading agents…
            </div>
          ) : rosterError && !roster ? (
            <div
              className="flex flex-wrap items-center gap-2 px-2 py-2 text-xs text-red-700 dark:text-red-400"
              role="alert"
            >
              <CircleXIcon className="size-3.5 shrink-0" />
              <span className="min-w-0 flex-1">{rosterError.message || "Could not load agent roster."}</span>
              <Button type="button" size="sm" variant="outline" className="h-7 px-2 text-xs" onClick={refreshRoster}>
                Retry
              </Button>
            </div>
          ) : treeNodes.length === 0 ? (
            <p className="px-2 py-3 text-xs text-muted-foreground">No runtime agents recorded for this task yet.</p>
          ) : (
            <ul className="flex flex-col gap-1" aria-label="Agent hierarchy">
              {treeNodes.map(({ agent, treeDepth }) => {
                const queuedCount = agent.message_summary?.queued ?? 0;
                const deliveredCount = agent.message_summary?.delivered ?? 0;
                const unreadCount = queuedCount + deliveredCount;
                const indentPx = Math.min(treeDepth, 4) * 14;
                return (
                  <li key={agent.id} style={indentPx > 0 ? { paddingLeft: `${indentPx}px` } : undefined}>
                    <button
                      type="button"
                      onClick={() => setSelectedAgentId(agent.id)}
                      className={cn(
                        "flex w-full items-start gap-2 rounded-md border border-transparent px-2 py-1.5 text-left transition-colors hover:border-border hover:bg-accent/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                        treeDepth > 0 && "border-l-border/70 border-l",
                      )}
                    >
                      <BotIcon className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" />
                      <span className="flex min-w-0 flex-1 flex-col gap-1">
                        <span className="flex min-w-0 items-center gap-1.5">
                          <span className="min-w-0 truncate font-mono text-xs font-medium text-foreground">
                            agent://{agent.name}
                          </span>
                          <span className="shrink-0 text-xs text-muted-foreground">
                            {agentRoleLabel(agent.agent_key)}
                          </span>
                        </span>
                        <span className="flex flex-wrap items-center gap-1.5 text-xs">
                          <span
                            className={cn(
                              "inline-flex items-center rounded border px-1.5 py-0.5 text-xs font-medium",
                              AGENT_STATE_BADGE_TONE[agent.state],
                            )}
                          >
                            {agentStateLabel[agent.state]}
                          </span>
                          <span className="rounded border bg-muted/50 px-1.5 py-0.5 text-xs text-foreground">
                            {agent.depth <= 0 ? "Lead" : "Sub-agent"}
                          </span>
                          <span className="rounded border bg-muted/50 px-1.5 py-0.5 text-xs tabular-nums text-muted-foreground">
                            Run {Math.max(1, agent.generation)}
                          </span>
                          <InspectorEffortPill effort={agent.reasoning_effort} />
                          {unreadCount > 0 && (
                            <span
                              className="inline-flex items-center rounded bg-blue-500/15 px-1.5 py-0.5 text-xs font-medium tabular-nums text-blue-700 dark:text-blue-300"
                              title={`${queuedCount} queued, ${deliveredCount} delivered`}
                            >
                              {unreadCount} unread
                            </span>
                          )}
                        </span>
                      </span>
                      <ChevronRightIcon className="mt-1 size-3.5 shrink-0 text-muted-foreground" />
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      </section>

      {/* Engagement-wide chronological IRC timeline */}
      <section aria-label="Inter-agent messages" className="relative flex min-h-0 flex-1 flex-col">
        <div className="flex items-center justify-between gap-2 border-b px-3 py-2">
          <h3 className="text-xs font-semibold text-foreground">Inter-agent messages</h3>
          {messages.length > 0 && (
            <span className="font-mono text-xs tabular-nums text-muted-foreground">{messages.length}</span>
          )}
        </div>

        {ircError && messages.length > 0 && (
          <div
            className="flex items-center gap-2 border-b px-3 py-1.5 text-xs text-red-700 dark:text-red-400"
            role="alert"
          >
            <CircleXIcon className="size-3.5 shrink-0" />
            <span className="min-w-0 flex-1 truncate">{ircError}</span>
            <Button type="button" size="sm" variant="ghost" className="h-6 px-2 text-xs" onClick={refreshIrc}>
              Retry
            </Button>
          </div>
        )}

        {ircLoading && messages.length === 0 ? (
          <div className="flex items-center gap-2 px-3 py-4 text-xs text-muted-foreground" role="status">
            <Loader2Icon className="size-3.5 animate-spin" />
            Loading inter-agent messages…
          </div>
        ) : ircError && messages.length === 0 ? (
          <div
            className="flex flex-wrap items-center gap-2 px-3 py-4 text-xs text-red-700 dark:text-red-400"
            role="alert"
          >
            <CircleXIcon className="size-3.5 shrink-0" />
            <span className="min-w-0 flex-1">{ircError}</span>
            <Button type="button" size="sm" variant="outline" className="h-7 px-2 text-xs" onClick={refreshIrc}>
              Retry
            </Button>
          </div>
        ) : messages.length === 0 ? (
          <p className="px-3 py-4 text-xs text-muted-foreground">No inter-agent messages recorded for this task yet.</p>
        ) : (
          <ul
            ref={timelineRef}
            onScroll={handleTimelineScroll}
            role="log"
            aria-label="Chronological inter-agent messages"
            className="flex min-h-0 flex-1 flex-col divide-y overflow-y-auto px-3 py-1"
          >
            {messages.map((message) => {
              const sender = formatIrcActor(message.sender_name, message.sender_id, agentById);
              const recipient = formatIrcActor(message.recipient_name, message.recipient_id, agentById);
              const stateMeta = MESSAGE_STATE_META[message.state];
              const isResult = message.kind === "result";
              return (
                <li
                  key={message.id}
                  className={cn(
                    "flex flex-col gap-1 py-2 text-xs",
                    isResult && "border-l-2 border-l-emerald-500/60 pl-2",
                  )}
                >
                  <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                    <time
                      dateTime={message.created_at}
                      title={new Date(message.created_at).toLocaleString("en-US")}
                      className="shrink-0 font-mono text-xs tabular-nums text-muted-foreground"
                    >
                      {formatIrcTime(message.created_at)}
                    </time>
                    <span className="text-muted-foreground">·</span>
                    <span className="min-w-0 truncate font-mono text-xs font-medium text-foreground">
                      {sender} -&gt; {recipient}
                    </span>
                    <span className="ml-auto flex shrink-0 items-center gap-1.5">
                      {isResult && (
                        <Badge
                          variant="outline"
                          className="border-emerald-500/40 bg-emerald-500/10 px-1.5 py-0 text-xs text-emerald-800 dark:text-emerald-300"
                        >
                          Result
                        </Badge>
                      )}
                      <span className={cn("inline-flex items-center gap-1 text-xs font-medium", stateMeta.className)}>
                        <MessageStateIcon state={message.state} />
                        {stateMeta.label}
                      </span>
                    </span>
                  </div>
                  <p className="text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">{message.body}</p>
                </li>
              );
            })}
          </ul>
        )}

        {unseenCount > 0 && (
          <div className="pointer-events-none absolute inset-x-0 bottom-3 flex justify-center">
            <Button
              type="button"
              size="sm"
              className="pointer-events-auto h-7 gap-1 rounded-full px-3 text-xs shadow-sm"
              onClick={jumpToLatestMessages}
            >
              <ArrowDownIcon className="size-3" />
              New messages ({unseenCount})
            </Button>
          </div>
        )}
      </section>

      {roster && (
        <AgentSpawnDialog
          taskId={taskId}
          roster={roster}
          open={spawnOpen}
          onOpenChange={setSpawnDialogOpen}
          defaultParentID={coordinator?.id ?? 0}
          onSpawned={(agent) => {
            refreshRoster();
            refreshIrc();
            onTaskUpdated();
            setSelectedAgentId(agent.id);
          }}
        />
      )}
    </div>
  );
}

export function SessionInspector({
  taskId,
  task,
  open,
  onOpenChange,
  section,
  subTab,
  onSubTabChange,
  onSectionChange,
  onTaskUpdated,
}: SessionInspectorProps): React.ReactElement {
  const isTablet = useIsTablet();
  const useModalSheet = isTablet === true;
  const [activeSection, setActiveSection] = React.useState<InspectorSection>(section);
  const [activeSubTab, setActiveSubTab] = React.useState<string | undefined>(
    subTab ?? defaultSubTabForSection(section),
  );
  const [spawnOpen, setSpawnOpen] = React.useState(false);

  React.useEffect(() => {
    setActiveSection(section);
  }, [section]);

  React.useEffect(() => {
    setActiveSubTab(subTab ?? defaultSubTabForSection(section));
  }, [subTab, section]);

  // Escape-to-close on desktop non-modal drawer (Sheet handles Escape natively below 1280px).
  React.useEffect(() => {
    if (!open || useModalSheet) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      if (spawnOpen) return;
      if (document.querySelector('[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"]')) {
        return;
      }
      event.preventDefault();
      onOpenChange(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, useModalSheet, spawnOpen, onOpenChange]);

  const handleSelectSection = React.useCallback(
    (nextSection: InspectorSection) => {
      setActiveSection(nextSection);
      onSectionChange?.(nextSection);
      const nextSub = defaultSubTabForSection(nextSection);
      setActiveSubTab(nextSub);
      if (nextSub) onSubTabChange?.(nextSub);
    },
    [onSectionChange, onSubTabChange],
  );

  const handleSelectSubTab = React.useCallback(
    (nextSub: string) => {
      setActiveSubTab(nextSub);
      onSubTabChange?.(nextSub);
    },
    [onSubTabChange],
  );

  if (!open) return <></>;

  const evidenceSub = normalizeEvidenceSubTab(activeSubTab);
  const contextSub = normalizeContextSubTab(activeSubTab);

  const panelBody = (
    <div className="flex h-full min-h-0 flex-col bg-background">
      {/* Inspector Header */}
      <div className="flex shrink-0 items-center justify-between gap-2 border-b px-3 py-2">
        <h2 className="text-sm font-semibold text-foreground">Inspector</h2>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label="Close inspector"
          onClick={() => onOpenChange(false)}
        >
          <XIcon className="size-4" />
        </Button>
      </div>

      {/* 3 top-level segmented tabs */}
      <div className="shrink-0 border-b px-3 py-2">
        <div
          role="tablist"
          aria-label="Inspector sections"
          className="grid grid-cols-3 gap-1 rounded-md bg-muted p-0.5"
        >
          {INSPECTOR_SECTIONS.map((entry) => {
            const selected = activeSection === entry.value;
            return (
              <button
                key={entry.value}
                type="button"
                role="tab"
                aria-selected={selected}
                onClick={() => handleSelectSection(entry.value)}
                className={cn(
                  "rounded-[5px] px-2 py-1.5 text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                  selected ? "bg-background text-foreground shadow-2xs" : "text-muted-foreground hover:text-foreground",
                )}
              >
                {entry.label}
              </button>
            );
          })}
        </div>
        <p className="mt-2 text-xs leading-4 text-muted-foreground">{INSPECTOR_SECTION_SUBTITLES[activeSection]}</p>
      </div>

      {/* Section body */}
      {activeSection === "agents" && (
        <AgentsInspectorSection
          key={taskId}
          taskId={taskId}
          active={open && activeSection === "agents"}
          onTaskUpdated={onTaskUpdated}
          onSpawnOpenChange={setSpawnOpen}
        />
      )}

      {activeSection === "evidence" && (
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <div
            role="tablist"
            aria-label="Evidence views"
            className="flex shrink-0 flex-wrap items-center gap-1 border-b px-3 py-2"
          >
            {EVIDENCE_SUB_TABS.map((entry) => {
              const selected = evidenceSub === entry.value;
              return (
                <button
                  key={entry.value}
                  type="button"
                  role="tab"
                  aria-selected={selected}
                  onClick={() => handleSelectSubTab(entry.value)}
                  className={cn(
                    "rounded-md px-2.5 py-1 text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                    selected
                      ? "bg-foreground text-background"
                      : "text-muted-foreground hover:bg-accent hover:text-foreground",
                  )}
                >
                  {entry.label}
                </button>
              );
            })}
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto p-3">
            {evidenceSub === "findings" && <FindingsTab taskId={taskId} />}
            {evidenceSub === "report" && <ReportTab taskId={taskId} />}
            {evidenceSub === "retests" && <RetestsTab key={taskId} taskId={taskId} />}
            {evidenceSub === "reviews" && <InterceptTab taskId={taskId} />}
          </div>
        </div>
      )}

      {activeSection === "context" && (
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <div
            role="tablist"
            aria-label="Context views"
            className="flex shrink-0 flex-wrap items-center gap-1 border-b px-3 py-2"
          >
            {CONTEXT_SUB_TABS.map((entry) => {
              const selected = contextSub === entry.value;
              return (
                <button
                  key={entry.value}
                  type="button"
                  role="tab"
                  aria-selected={selected}
                  onClick={() => handleSelectSubTab(entry.value)}
                  className={cn(
                    "rounded-md px-2.5 py-1 text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                    selected
                      ? "bg-foreground text-background"
                      : "text-muted-foreground hover:bg-accent hover:text-foreground",
                  )}
                >
                  {entry.label}
                </button>
              );
            })}
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto p-3">
            {contextSub === "summary" && <OverviewTab taskId={taskId} />}
            {contextSub === "activity" && <BroadcastTab taskId={taskId} />}
            {contextSub === "relationships" && <GraphTab taskId={taskId} />}
            {contextSub === "assets" && <AssetsTab taskId={taskId} />}
            {contextSub === "coverage" && (
              <CoverageGraphTab taskId={taskId} coverageEnabled={task.coverage_enabled !== false} />
            )}
            {contextSub === "credentials" && <CredentialsTab taskId={taskId} />}
          </div>
        </div>
      )}
    </div>
  );

  if (useModalSheet) {
    return (
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent
          id="task-session-inspector"
          side="right"
          showCloseButton={false}
          className="flex h-full w-[min(100vw,26rem)] max-w-full flex-col gap-0 p-0 sm:max-w-[26rem]"
        >
          <SheetTitle className="sr-only">Task inspector</SheetTitle>
          <SheetDescription className="sr-only">
            Inspect agents, inter-agent messages, evidence, and task context.
          </SheetDescription>
          {panelBody}
        </SheetContent>
      </Sheet>
    );
  }

  return (
    <aside
      id="task-session-inspector"
      aria-label="Task inspector"
      className="flex h-full min-h-0 w-[396px] shrink-0 flex-col border-l bg-background xl:w-[416px]"
    >
      {panelBody}
    </aside>
  );
}
