// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import dynamic from "next/dynamic";

import {
  ArrowDownIcon,
  ArrowLeftIcon,
  ArrowUpRightIcon,
  BotIcon,
  CheckCheckIcon,
  CheckIcon,
  ChevronRightIcon,
  CircleXIcon,
  Clock3Icon,
  Loader2Icon,
  MessageSquareIcon,
  PauseIcon,
  PlusIcon,
  SquareIcon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { AgentRuntimePanel } from "@/app/(main)/function/tasks/detail/_tabs/agent-runtime-panel";
import { AgentSpawnDialog } from "@/app/(main)/function/tasks/detail/_tabs/agent-spawn-dialog";
import {
  agentStateLabel,
  DEFAULT_RUNTIME_LIMITS,
  isMainSessionId,
  sessionIdForRuntimeAgent,
} from "@/app/(main)/function/tasks/detail/_tabs/sessions-model";
import { usePoll } from "@/app/(main)/function/tasks/detail/resource";
import { Markdown } from "@/components/markdown";
import { SideQuestionButton } from "@/components/side-question-workspace";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "@/components/ui/sheet";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useIsTablet } from "@/hooks/use-mobile";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { api } from "@/lib/api";
import type {
  RuntimeAgentControlAction,
  RuntimeAgentRosterEntry,
  RuntimeAgentState,
  RuntimeLimits,
  RuntimeMessage,
  RuntimeMessageState,
  RuntimeReasoningEffort,
  RuntimeRoster,
  Task,
  TaskBudgetUsage,
} from "@/lib/types";
import { cn } from "@/lib/utils";

function InspectorTabSkeleton() {
  return (
    <div role="status" aria-label="Loading panel" className="flex flex-col gap-3">
      <div className="h-20 rounded-md border bg-muted/40 motion-safe:animate-pulse" />
      <div className="h-32 rounded-md border bg-muted/40 motion-safe:animate-pulse" />
    </div>
  );
}

const AssetsTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/assets-tab").then((mod) => mod.AssetsTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const BroadcastTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/broadcast-tab").then((mod) => mod.BroadcastTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const CoverageGraphTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/coverage-graph-tab").then((mod) => mod.CoverageGraphTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const CredentialsTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/credentials-tab").then((mod) => mod.CredentialsTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const FindingsTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/findings-tab").then((mod) => mod.FindingsTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const GraphTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/graph-tab").then((mod) => mod.GraphTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const InterceptTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/intercept-tab").then((mod) => mod.InterceptTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const OverviewTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/overview-tab").then((mod) => mod.OverviewTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const ReportTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/report-tab").then((mod) => mod.ReportTab),
  { ssr: false, loading: InspectorTabSkeleton },
);
const RetestsTab = dynamic(
  () => import("@/app/(main)/function/tasks/detail/_tabs/retests-tab").then((mod) => mod.RetestsTab),
  { ssr: false, loading: InspectorTabSkeleton },
);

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
const IRC_RENDER_WINDOW = 300;
const SSE_REST_FALLBACK_DELAY_MS = 1500;
const BOTTOM_ANCHOR_THRESHOLD_PX = 48;

export { sessionIdForRuntimeAgent };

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
  onNavigateInspector?: (section: InspectorSection, subTab?: string) => void;
  onSubTabChange?: (tab: string) => void;
  onSectionChange?: (section: InspectorSection) => void;
  onTaskUpdated: () => void;
  activeSessionId?: string;
  currentMainSeg?: number;
  onSelectAgentTranscript?: (agent: RuntimeAgentRosterEntry) => void;
  sharedRoster?: RuntimeRoster | null;
  sharedRosterLoading?: boolean;
  sharedRosterError?: string;
  onRefreshSharedRoster?: () => void;
  onRosterChange?: (roster: RuntimeRoster) => void;
  onSseConnectionChange?: (connected: boolean) => void;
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

function parseBudgetPayload(raw: string): TaskBudgetUsage | null {
  try {
    const parsed = JSON.parse(raw) as Partial<TaskBudgetUsage>;
    if (!parsed || typeof parsed !== "object" || typeof parsed.spend_usd !== "number") return null;
    return parsed as TaskBudgetUsage;
  } catch {
    return null;
  }
}

function findMinPendingMessageId(list: RuntimeMessage[]): number | null {
  let min: number | null = null;
  for (const item of list) {
    if (item.state !== "acknowledged" && (min === null || item.id < min)) {
      min = item.id;
    }
  }
  return min;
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
  // Fast path: strictly monotonic append avoids re-sorting the whole buffer.
  const lastId = current.length > 0 ? current[current.length - 1].id : -Infinity;
  let monotonicAppend = incoming[0].id > lastId;
  if (monotonicAppend) {
    for (let index = 1; index < incoming.length; index++) {
      if (incoming[index].id <= incoming[index - 1].id) {
        monotonicAppend = false;
        break;
      }
    }
  }
  if (monotonicAppend) {
    return current.concat(incoming);
  }
  const byId = new Map<number, RuntimeMessage>();
  for (const item of current) byId.set(item.id, item);
  for (const item of incoming) {
    const previous = byId.get(item.id);
    byId.set(item.id, previous ? { ...previous, ...item } : item);
  }
  return [...byId.values()].sort((left, right) => left.id - right.id);
}

function SelectedAgentDrilldown({
  taskId,
  agent,
  limits,
  onBack,
  onOpenTranscript,
  onRefresh,
  onTaskUpdated,
}: {
  taskId: string;
  agent: RuntimeAgentRosterEntry;
  limits: RuntimeLimits;
  onBack: () => void;
  onOpenTranscript?: (agent: RuntimeAgentRosterEntry) => void;
  onRefresh: () => void;
  onTaskUpdated: () => void;
}) {
  const [pausing, setPausing] = React.useState(false);
  const canPause = agent.agent_key !== "planner" && agent.agent_key !== "mainagent" && Boolean(agent.intent_id);
  const sideParent =
    agent.agent_key === "mainagent"
      ? `/api/tasks/${taskId}/chat`
      : agent.intent_id
        ? `/api/tasks/${taskId}/intents/${agent.intent_id}`
        : null;
  const side = useSideQuestions(sideParent);

  const handlePause = React.useCallback(async () => {
    if (!canPause || !agent.intent_id || pausing) return;
    setPausing(true);
    try {
      await api.controlIntent(taskId, String(agent.intent_id), "pause");
      toast.success(`${agent.name} paused`);
      onRefresh();
      onTaskUpdated();
    } catch (reason) {
      toast.error(`Pause failed: ${reason instanceof Error ? reason.message : "please retry"}`);
    } finally {
      setPausing(false);
    }
  }, [agent.intent_id, agent.name, canPause, onRefresh, onTaskUpdated, pausing, taskId]);

  const handleCommand = React.useCallback((text: string) => side.handleCommand(text, () => undefined), [side]);

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div className="flex flex-wrap items-center gap-1.5 border-b px-3 py-2">
        <Button type="button" variant="ghost" size="sm" className="h-8 gap-1 px-2 text-xs" onClick={onBack}>
          <ArrowLeftIcon className="size-3.5" />
          Back to agents
        </Button>
        <span className="min-w-0 flex-1 truncate font-mono text-xs font-medium" title={`agent://${agent.name}`}>
          agent://{agent.name}
        </span>
        {onOpenTranscript && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 shrink-0 gap-1 px-2 text-xs"
            onClick={() => onOpenTranscript(agent)}
          >
            Open transcript
            <ArrowUpRightIcon className="size-3" />
          </Button>
        )}
        <Badge variant="outline" className={cn("shrink-0 text-xs", AGENT_STATE_BADGE_TONE[agent.state])}>
          {agentStateLabel[agent.state]}
        </Badge>
      </div>

      <div className="@container min-h-0 flex-1 overflow-y-auto">
        <div className="flex flex-col gap-2 border-b px-3 py-2.5 text-xs">
          <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
            <span>{agentRoleLabel(agent.agent_key)}</span>
            <span className="rounded border bg-muted/50 px-1.5 py-0.5 text-xs text-foreground">
              {agent.depth <= 0 ? "Lead" : "Sub-agent"}
            </span>
            <span className="rounded border bg-muted/50 px-1.5 py-0.5 text-xs tabular-nums text-foreground">
              Run {Math.max(1, agent.generation)}
            </span>
            <InspectorEffortPill effort={agent.reasoning_effort} />
            <SideQuestionButton side={side} />
          </div>
          {agent.brief.trim() && (
            <p className="text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">{agent.brief}</p>
          )}
        </div>

        {side.open && side.enabled && (
          <section
            aria-label="Side question panel"
            className="flex flex-col gap-2 border-b bg-muted/20 px-3 py-2.5 text-xs"
          >
            <div className="flex items-center justify-between gap-2">
              <span className="font-semibold text-foreground">Side question (/btw)</span>
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                className="size-6"
                aria-label="Close side-question panel"
                onClick={() => side.setOpen(false)}
              >
                <XIcon className="size-3.5" />
              </Button>
            </div>
            {side.error && (
              <p role="alert" className="text-red-700 dark:text-red-400">
                {side.error}
              </p>
            )}
            {side.items.length === 0 ? (
              <p className="text-muted-foreground">
                Type <code>/btw your question</code> in the mailbox below to ask a side question without interrupting
                this agent.
              </p>
            ) : (
              <div className="flex max-h-56 flex-col gap-2 overflow-y-auto">
                {side.items.map((item) => (
                  <div key={item.id} className="flex flex-col gap-1 rounded-md border bg-background p-2">
                    <p className="font-medium text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
                      {item.question}
                    </p>
                    {item.answer ? (
                      <div className="text-foreground">
                        <Markdown text={item.answer} />
                      </div>
                    ) : item.error ? (
                      <p className="text-red-700 dark:text-red-400">{item.error}</p>
                    ) : (
                      <p className="text-muted-foreground">Answering...</p>
                    )}
                  </div>
                ))}
              </div>
            )}
          </section>
        )}

        <AgentRuntimePanel
          taskId={taskId}
          agent={agent}
          limits={limits}
          onAgentRefresh={() => {
            onRefresh();
            onTaskUpdated();
          }}
          onPause={canPause ? () => void handlePause() : undefined}
          pausing={pausing}
          onCommand={side.enabled ? handleCommand : undefined}
        />
      </div>
    </div>
  );
}

function AgentsInspectorSection({
  taskId,
  roster,
  rosterLoading,
  rosterError,
  sseConnected,
  messages,
  ircLoading,
  ircError,
  selectedAgentId,
  onSelectAgentId,
  activeSessionId,
  currentMainSeg = 0,
  onSelectAgentTranscript,
  onRefreshRoster,
  onRefreshIrc,
  onTaskUpdated,
  onSpawnOpenChange,
}: {
  taskId: string;
  roster: RuntimeRoster | null;
  rosterLoading: boolean;
  rosterError: string;
  sseConnected: boolean;
  messages: RuntimeMessage[];
  ircLoading: boolean;
  ircError: string;
  selectedAgentId: number | null;
  onSelectAgentId: (id: number | null) => void;
  activeSessionId?: string;
  currentMainSeg?: number;
  onSelectAgentTranscript?: (agent: RuntimeAgentRosterEntry) => void;
  onRefreshRoster: () => void;
  onRefreshIrc: () => void;
  onTaskUpdated: () => void;
  onSpawnOpenChange: (open: boolean) => void;
}) {
  const [spawnOpen, setSpawnOpen] = React.useState(false);
  const [unseenCount, setUnseenCount] = React.useState(0);
  const [visibleLimit, setVisibleLimit] = React.useState(IRC_RENDER_WINDOW);
  const [controllingKey, setControllingKey] = React.useState<string | null>(null);
  const [steeringAgentId, setSteeringAgentId] = React.useState<number | null>(null);
  const [steerMessage, setSteerMessage] = React.useState("");

  const timelineRef = React.useRef<HTMLUListElement>(null);
  const isPinnedRef = React.useRef(true);
  const prevMessageCountRef = React.useRef(messages.length);

  // Reset rendered window and inline steer draft when switching tasks.
  // biome-ignore lint/correctness/useExhaustiveDependencies: reset local UI state only on task change.
  React.useEffect(() => {
    setVisibleLimit(IRC_RENDER_WINDOW);
    setSteeringAgentId(null);
    setSteerMessage("");
  }, [taskId]);

  const handleControlWorker = React.useCallback(
    async (agent: RuntimeAgentRosterEntry, action: RuntimeAgentControlAction, message?: string) => {
      const busyKey = `${agent.id}:${action}`;
      if (controllingKey) return;
      if (action === "steer" && !message?.trim()) {
        toast.error("Enter a steering message first");
        return;
      }
      setControllingKey(busyKey);
      try {
        await api.controlRuntimeAgent(taskId, agent.id, action, action === "steer" ? message?.trim() : undefined);
        if (action === "pause") toast.success(`${agent.name} paused`);
        else if (action === "stop") toast.success(`${agent.name} stopped`);
        else {
          toast.success(`Steering sent to ${agent.name}`);
          setSteeringAgentId(null);
          setSteerMessage("");
        }
        onRefreshRoster();
        onRefreshIrc();
        onTaskUpdated();
      } catch (reason) {
        const verb = action === "pause" ? "Pause" : action === "stop" ? "Stop" : "Steer";
        toast.error(`${verb} failed: ${reason instanceof Error && reason.message ? reason.message : "please retry"}`);
      } finally {
        setControllingKey(null);
      }
    },
    [controllingKey, onRefreshIrc, onRefreshRoster, onTaskUpdated, taskId],
  );

  const setSpawnDialogOpen = React.useCallback(
    (next: boolean) => {
      setSpawnOpen(next);
      onSpawnOpenChange(next);
    },
    [onSpawnOpenChange],
  );

  React.useEffect(() => () => onSpawnOpenChange(false), [onSpawnOpenChange]);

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
      <SelectedAgentDrilldown
        taskId={taskId}
        agent={selectedAgent}
        limits={roster?.limits ?? DEFAULT_RUNTIME_LIMITS}
        onBack={() => onSelectAgentId(null)}
        onOpenTranscript={onSelectAgentTranscript}
        onRefresh={() => {
          onRefreshRoster();
          onRefreshIrc();
        }}
        onTaskUpdated={onTaskUpdated}
      />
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
              Loading agents...
            </div>
          ) : rosterError && !roster ? (
            <div
              className="flex flex-wrap items-center gap-2 px-2 py-2 text-xs text-red-700 dark:text-red-400"
              role="alert"
            >
              <CircleXIcon className="size-3.5 shrink-0" />
              <span className="min-w-0 flex-1">{rosterError || "Could not load agent roster."}</span>
              <Button type="button" size="sm" variant="outline" className="h-7 px-2 text-xs" onClick={onRefreshRoster}>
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
                const isViewing =
                  Boolean(activeSessionId) &&
                  (agent.agent_key === "mainagent"
                    ? isMainSessionId(activeSessionId)
                    : sessionIdForRuntimeAgent(agent, currentMainSeg) === activeSessionId ||
                      (agent.intent_id !== undefined && String(agent.intent_id) === activeSessionId));
                const isRunningWorker =
                  agent.agent_key !== "mainagent" && agent.agent_key !== "planner" && agent.state === "running";
                const agentBusy = controllingKey?.startsWith(`${agent.id}:`) ?? false;
                const isSteering = steeringAgentId === agent.id;
                return (
                  <li key={agent.id} style={indentPx > 0 ? { paddingLeft: `${indentPx}px` } : undefined}>
                    <div
                      className={cn(
                        "flex w-full flex-col gap-1 rounded-md border px-2 py-1.5 transition-colors",
                        isViewing
                          ? "border-foreground/30 bg-accent/70"
                          : "border-transparent hover:border-border hover:bg-accent/40",
                        treeDepth > 0 && !isViewing && "border-l-border/70 border-l",
                      )}
                    >
                      <div className="flex items-start gap-1.5">
                        <button
                          type="button"
                          onClick={() => onSelectAgentId(agent.id)}
                          className="flex min-w-0 flex-1 items-start gap-2 rounded-sm text-left focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                        >
                          <BotIcon className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                          <span className="flex min-w-0 flex-1 flex-col gap-1">
                            <span className="flex min-w-0 items-center gap-1.5">
                              <span className="min-w-0 truncate font-mono text-xs font-medium text-foreground">
                                agent://{agent.name}
                              </span>
                              <span className="shrink-0 text-xs text-muted-foreground">
                                {agentRoleLabel(agent.agent_key)}
                              </span>
                              {isViewing && (
                                <span className="shrink-0 rounded bg-foreground px-1.5 py-0.5 text-[10px] font-medium text-background">
                                  Viewing
                                </span>
                              )}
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
                          <ChevronRightIcon className="mt-1 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                        </button>
                      </div>
                      {(isRunningWorker || onSelectAgentTranscript) && (
                        <div className="flex flex-wrap items-center justify-end gap-1 pl-5">
                          {isRunningWorker && (
                            <>
                              <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                aria-label={`Pause ${agent.name}`}
                                disabled={agentBusy}
                                className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
                                onClick={() => void handleControlWorker(agent, "pause")}
                              >
                                <PauseIcon className="size-3" aria-hidden />
                                Pause
                              </Button>
                              <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                aria-label={`Stop ${agent.name}`}
                                disabled={agentBusy}
                                className="h-7 gap-1 px-2 text-xs text-red-700 hover:text-red-800 dark:text-red-400 dark:hover:text-red-300"
                                onClick={() => void handleControlWorker(agent, "stop")}
                              >
                                <SquareIcon className="size-3" aria-hidden />
                                Stop
                              </Button>
                              <Button
                                type="button"
                                variant={isSteering ? "secondary" : "ghost"}
                                size="sm"
                                aria-label={`Steer ${agent.name}`}
                                aria-expanded={isSteering}
                                disabled={agentBusy}
                                className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
                                onClick={() => {
                                  if (isSteering) {
                                    setSteeringAgentId(null);
                                    setSteerMessage("");
                                  } else {
                                    setSteeringAgentId(agent.id);
                                    setSteerMessage("");
                                  }
                                }}
                              >
                                <MessageSquareIcon className="size-3" aria-hidden />
                                Steer
                              </Button>
                            </>
                          )}
                          {onSelectAgentTranscript && (
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              aria-label={`Open transcript for ${agent.name}`}
                              className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
                              onClick={() => onSelectAgentTranscript(agent)}
                            >
                              Open transcript
                              <ArrowUpRightIcon className="size-3" aria-hidden />
                            </Button>
                          )}
                        </div>
                      )}
                      {isRunningWorker && isSteering && (
                        <form
                          className="flex items-center gap-1.5 pt-1 pl-5"
                          onSubmit={(event) => {
                            event.preventDefault();
                            void handleControlWorker(agent, "steer", steerMessage);
                          }}
                        >
                          <Input
                            aria-label={`Steer message for ${agent.name}`}
                            placeholder="Send steering guidance..."
                            value={steerMessage}
                            disabled={agentBusy}
                            onChange={(event) => setSteerMessage(event.target.value)}
                            className="h-8 flex-1 bg-background text-xs"
                          />
                          <Button
                            type="submit"
                            size="sm"
                            className="h-8 shrink-0 px-2.5 text-xs"
                            disabled={agentBusy || !steerMessage.trim()}
                          >
                            Send
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="h-8 shrink-0 px-2 text-xs"
                            disabled={agentBusy}
                            onClick={() => {
                              setSteeringAgentId(null);
                              setSteerMessage("");
                            }}
                          >
                            Cancel
                          </Button>
                        </form>
                      )}
                    </div>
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
            <Button type="button" size="sm" variant="ghost" className="h-6 px-2 text-xs" onClick={onRefreshIrc}>
              Retry
            </Button>
          </div>
        )}

        {ircLoading && messages.length === 0 ? (
          <div className="flex items-center gap-2 px-3 py-4 text-xs text-muted-foreground" role="status">
            <Loader2Icon className="size-3.5 animate-spin" />
            Loading inter-agent messages...
          </div>
        ) : ircError && messages.length === 0 ? (
          <div
            className="flex flex-wrap items-center gap-2 px-3 py-4 text-xs text-red-700 dark:text-red-400"
            role="alert"
          >
            <CircleXIcon className="size-3.5 shrink-0" />
            <span className="min-w-0 flex-1">{ircError}</span>
            <Button type="button" size="sm" variant="outline" className="h-7 px-2 text-xs" onClick={onRefreshIrc}>
              Retry
            </Button>
          </div>
        ) : messages.length === 0 ? (
          <p className="px-3 py-4 text-xs text-muted-foreground">No inter-agent messages recorded for this task yet.</p>
        ) : (
          (() => {
            const hiddenOlderCount = Math.max(0, messages.length - visibleLimit);
            const visibleMessages = hiddenOlderCount > 0 ? messages.slice(hiddenOlderCount) : messages;
            return (
              <ul
                ref={timelineRef}
                onScroll={handleTimelineScroll}
                role="log"
                aria-label="Chronological inter-agent messages"
                className="flex min-h-0 flex-1 flex-col divide-y overflow-y-auto px-3 py-1"
              >
                {hiddenOlderCount > 0 && (
                  <li className="flex items-center justify-center py-2">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 px-2.5 text-xs"
                      onClick={() => setVisibleLimit((limit) => limit + IRC_RENDER_WINDOW)}
                    >
                      Show older ({Math.min(hiddenOlderCount, IRC_RENDER_WINDOW)} of {hiddenOlderCount} hidden)
                    </Button>
                  </li>
                )}
                {visibleMessages.map((message) => {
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
                          <span
                            className={cn("inline-flex items-center gap-1 text-xs font-medium", stateMeta.className)}
                          >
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
            );
          })()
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
            onRefreshRoster();
            onRefreshIrc();
            onTaskUpdated();
            onSelectAgentId(agent.id);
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
  onNavigateInspector,
  onSubTabChange,
  onSectionChange,
  onTaskUpdated,
  activeSessionId,
  currentMainSeg = 0,
  onSelectAgentTranscript,
  sharedRoster,
  sharedRosterLoading,
  sharedRosterError,
  onRefreshSharedRoster,
  onRosterChange,
  onSseConnectionChange,
}: SessionInspectorProps): React.ReactElement {
  const isTablet = useIsTablet();
  const useModalSheet = isTablet === true;
  const [activeSection, setActiveSection] = React.useState<InspectorSection>(section);
  const [activeSubTab, setActiveSubTab] = React.useState<string | undefined>(
    subTab ?? defaultSubTabForSection(section),
  );
  const [spawnOpen, setSpawnOpen] = React.useState(false);

  // Preserve roster, IRC messages, live budget, and drill-down selection across
  // Inspector section switches (Agents -> Evidence -> Agents) and open/close toggles.
  const rosterManaged = sharedRoster !== undefined;
  const [localRoster, setLocalRoster] = React.useState<RuntimeRoster | null>(null);
  const [localRosterLoading, setLocalRosterLoading] = React.useState(false);
  const [localRosterError, setLocalRosterError] = React.useState("");
  const [messages, setMessages] = React.useState<RuntimeMessage[]>([]);
  const [ircLoading, setIrcLoading] = React.useState(false);
  const [ircError, setIrcError] = React.useState("");
  const [liveBudget, setLiveBudget] = React.useState<TaskBudgetUsage | null>(null);
  const [sseConnected, setSseConnected] = React.useState(false);
  const [selectedAgentId, setSelectedAgentId] = React.useState<number | null>(null);

  const hasLoadedRosterRef = React.useRef(false);
  const rosterLimitsRef = React.useRef<RuntimeLimits>(DEFAULT_RUNTIME_LIMITS);
  const hasLoadedIrcRef = React.useRef(false);
  const maxMessageIdRef = React.useRef(0);
  const minPendingMessageIdRef = React.useRef<number | null>(null);
  const onRosterChangeRef = React.useRef(onRosterChange);
  onRosterChangeRef.current = onRosterChange;
  const onSseConnectionChangeRef = React.useRef(onSseConnectionChange);
  onSseConnectionChangeRef.current = onSseConnectionChange;

  React.useEffect(() => {
    setActiveSection(section);
  }, [section]);

  React.useEffect(() => {
    setActiveSubTab(subTab ?? defaultSubTabForSection(section));
  }, [subTab, section]);

  // Reset cached state only when navigating to a different task.
  // biome-ignore lint/correctness/useExhaustiveDependencies: reset cache only on taskId change.
  React.useEffect(() => {
    setLocalRoster(null);
    setLocalRosterLoading(false);
    setLocalRosterError("");
    setMessages([]);
    setIrcLoading(false);
    setIrcError("");
    setLiveBudget(null);
    setSseConnected(false);
    setSelectedAgentId(null);
    hasLoadedRosterRef.current = false;
    rosterLimitsRef.current = DEFAULT_RUNTIME_LIMITS;
    hasLoadedIrcRef.current = false;
    maxMessageIdRef.current = 0;
    minPendingMessageIdRef.current = null;
  }, [taskId]);

  React.useEffect(() => {
    if (sharedRoster) {
      hasLoadedRosterRef.current = true;
      rosterLimitsRef.current = sharedRoster.limits ?? DEFAULT_RUNTIME_LIMITS;
    }
  }, [sharedRoster]);

  const agentsActive = open && activeSection === "agents";
  const hasSseSupport = typeof EventSource !== "undefined" && typeof api.taskEventsUrl === "function";
  const restFallbackDelayMs = hasSseSupport ? SSE_REST_FALLBACK_DELAY_MS : 0;

  const pollRoster = React.useCallback(
    async (signal: AbortSignal): Promise<boolean> => {
      if (!hasLoadedRosterRef.current) setLocalRosterLoading(true);
      try {
        const next = await api.taskAgents(taskId);
        if (signal.aborted) return false;
        hasLoadedRosterRef.current = true;
        rosterLimitsRef.current = next.limits ?? DEFAULT_RUNTIME_LIMITS;
        setLocalRoster(next);
        setLocalRosterError("");
        onRosterChangeRef.current?.(next);
        return true;
      } catch (reason) {
        if (signal.aborted) return false;
        setLocalRosterError(reason instanceof Error ? reason.message : String(reason));
        return false;
      } finally {
        if (!signal.aborted) setLocalRosterLoading(false);
      }
    },
    [taskId],
  );

  const pollIrc = React.useCallback(
    async (signal: AbortSignal): Promise<boolean> => {
      if (!hasLoadedIrcRef.current) setIrcLoading(true);
      try {
        const pendingMin = minPendingMessageIdRef.current;
        const maxId = maxMessageIdRef.current;
        let incoming: RuntimeMessage[] = [];
        let nextCursor = maxId;

        if (pendingMin !== null && maxId - pendingMin < IRC_PAGE_SIZE) {
          const page = await api.taskRuntimeMessages(taskId, Math.max(0, pendingMin - 1), IRC_PAGE_SIZE);
          if (signal.aborted) return false;
          incoming = page.messages ?? [];
          nextCursor = Math.max(nextCursor, page.next_after ?? 0);
        } else if (pendingMin !== null) {
          const tailStart = Math.max(0, maxId - IRC_PAGE_SIZE + 1);
          const [pendingPage, tailPage] = await Promise.all([
            api.taskRuntimeMessages(taskId, Math.max(0, pendingMin - 1), IRC_PAGE_SIZE),
            api.taskRuntimeMessages(taskId, tailStart, IRC_PAGE_SIZE),
          ]);
          if (signal.aborted) return false;
          incoming = [...(pendingPage.messages ?? []), ...(tailPage.messages ?? [])];
          nextCursor = Math.max(nextCursor, pendingPage.next_after ?? 0, tailPage.next_after ?? 0);
        } else {
          const page = await api.taskRuntimeMessages(taskId, maxId, IRC_PAGE_SIZE);
          if (signal.aborted) return false;
          incoming = page.messages ?? [];
          nextCursor = Math.max(nextCursor, page.next_after ?? 0);
        }

        maxMessageIdRef.current = nextCursor;
        hasLoadedIrcRef.current = true;
        setIrcError("");
        setMessages((current) => {
          const merged = mergeRuntimeMessages(current, incoming);
          minPendingMessageIdRef.current = findMinPendingMessageId(merged);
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

  // Delay REST fallback slightly when EventSource is available so initial open does not double-fetch.
  const refreshRosterPoll = usePoll(
    agentsActive && !sseConnected && !rosterManaged ? `agents:${taskId}` : null,
    pollRoster,
    AGENT_POLL_MS,
    restFallbackDelayMs,
  );
  const refreshIrcPoll = usePoll(
    agentsActive && !sseConnected ? `irc:${taskId}` : null,
    pollIrc,
    IRC_POLL_MS,
    restFallbackDelayMs,
  );

  const refreshRoster = React.useCallback(() => {
    if (rosterManaged) {
      onRefreshSharedRoster?.();
      return;
    }
    if (sseConnected) {
      const controller = new AbortController();
      void pollRoster(controller.signal);
      return;
    }
    refreshRosterPoll();
  }, [onRefreshSharedRoster, pollRoster, refreshRosterPoll, rosterManaged, sseConnected]);

  const refreshIrc = React.useCallback(() => {
    if (sseConnected) {
      const controller = new AbortController();
      void pollIrc(controller.signal);
      return;
    }
    refreshIrcPoll();
  }, [pollIrc, refreshIrcPoll, sseConnected]);

  // Connect to live task SSE events while open on Agents; keep cached state when switching sections.
  React.useEffect(() => {
    if (!agentsActive) {
      setSseConnected(false);
      onSseConnectionChangeRef.current?.(false);
      return;
    }
    if (typeof EventSource === "undefined" || typeof api.taskEventsUrl !== "function") {
      setSseConnected(false);
      onSseConnectionChangeRef.current?.(false);
      return;
    }
    const url = api.taskEventsUrl(taskId);
    if (!url) {
      setSseConnected(false);
      onSseConnectionChangeRef.current?.(false);
      return;
    }

    let closed = false;
    let source: EventSource;
    try {
      source = new EventSource(url);
    } catch {
      setSseConnected(false);
      onSseConnectionChangeRef.current?.(false);
      return;
    }

    const markConnected = (connected: boolean) => {
      if (closed) return;
      setSseConnected(connected);
      onSseConnectionChangeRef.current?.(connected);
    };

    const handleOpen = () => markConnected(true);
    const handleError = () => markConnected(false);

    const handleAgents = (event: MessageEvent) => {
      if (closed || typeof event.data !== "string") return;
      const parsed = parseRosterPayload(event.data, rosterLimitsRef.current);
      if (!parsed) return;
      rosterLimitsRef.current = parsed.limits;
      hasLoadedRosterRef.current = true;
      markConnected(true);
      setLocalRoster(parsed);
      setLocalRosterError("");
      setLocalRosterLoading(false);
      onRosterChangeRef.current?.(parsed);
    };

    const handleMessages = (event: MessageEvent) => {
      if (closed || typeof event.data !== "string") return;
      const parsed = parseMessagesPayload(event.data);
      if (!parsed) return;
      const maxIncomingId = parsed.messages.reduce((maxId, item) => Math.max(maxId, item.id), parsed.nextAfter);
      maxMessageIdRef.current = Math.max(maxMessageIdRef.current, maxIncomingId);
      hasLoadedIrcRef.current = true;
      markConnected(true);
      setIrcError("");
      setIrcLoading(false);
      setMessages((current) => {
        const merged = mergeRuntimeMessages(current, parsed.messages);
        minPendingMessageIdRef.current = findMinPendingMessageId(merged);
        return merged;
      });
    };

    const handleBudget = (event: MessageEvent) => {
      if (closed || typeof event.data !== "string") return;
      const parsed = parseBudgetPayload(event.data);
      if (!parsed) return;
      setLiveBudget(parsed);
    };

    const handlePing = () => markConnected(true);

    source.addEventListener("open", handleOpen);
    source.addEventListener("error", handleError);
    source.addEventListener("agents", handleAgents as EventListener);
    source.addEventListener("messages", handleMessages as EventListener);
    source.addEventListener("budget", handleBudget as EventListener);
    source.addEventListener("ping", handlePing);

    return () => {
      closed = true;
      setSseConnected(false);
      onSseConnectionChangeRef.current?.(false);
      source.removeEventListener("open", handleOpen);
      source.removeEventListener("error", handleError);
      source.removeEventListener("agents", handleAgents as EventListener);
      source.removeEventListener("messages", handleMessages as EventListener);
      source.removeEventListener("budget", handleBudget as EventListener);
      source.removeEventListener("ping", handlePing);
      source.close();
    };
  }, [agentsActive, taskId]);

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
      const nextSub = defaultSubTabForSection(nextSection);
      setActiveSection(nextSection);
      setActiveSubTab(nextSub);
      if (onNavigateInspector) {
        onNavigateInspector(nextSection, nextSub);
        return;
      }
      onSectionChange?.(nextSection);
      if (nextSub) onSubTabChange?.(nextSub);
    },
    [onNavigateInspector, onSectionChange, onSubTabChange],
  );

  const handleSelectSubTab = React.useCallback(
    (nextSub: string) => {
      setActiveSubTab(nextSub);
      if (onNavigateInspector) {
        onNavigateInspector(activeSection, nextSub);
        return;
      }
      onSubTabChange?.(nextSub);
    },
    [activeSection, onNavigateInspector, onSubTabChange],
  );

  const handleOpenAgentTranscript = React.useCallback(
    (agent: RuntimeAgentRosterEntry) => {
      onSelectAgentTranscript?.(agent);
      if (useModalSheet) onOpenChange(false);
    },
    [onOpenChange, onSelectAgentTranscript, useModalSheet],
  );

  if (!open) return <></>;

  const effectiveRoster = rosterManaged ? (sharedRoster ?? localRoster) : localRoster;
  const effectiveRosterLoading = rosterManaged ? Boolean(sharedRosterLoading && !effectiveRoster) : localRosterLoading;
  const effectiveRosterError = rosterManaged ? (sharedRosterError ?? localRosterError) : localRosterError;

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

      {/* 3 top-level segmented tabs using Radix Tabs for roving focus & arrow/Home/End keys */}
      <Tabs
        value={activeSection}
        onValueChange={(value) => handleSelectSection(value as InspectorSection)}
        className="flex min-h-0 flex-1 flex-col gap-0 overflow-hidden"
      >
        <div className="shrink-0 border-b px-3 py-2">
          <TabsList
            aria-label="Inspector sections"
            className="grid h-auto w-full grid-cols-3 gap-1 rounded-md bg-muted p-0.5"
          >
            {INSPECTOR_SECTIONS.map((entry) => (
              <TabsTrigger
                key={entry.value}
                value={entry.value}
                className="min-h-9 rounded-[5px] px-2 py-1.5 text-xs font-medium data-[state=active]:bg-background data-[state=active]:text-foreground data-[state=active]:shadow-2xs lg:min-h-7"
              >
                {entry.label}
              </TabsTrigger>
            ))}
          </TabsList>
          <p className="mt-2 text-xs leading-4 text-muted-foreground">{INSPECTOR_SECTION_SUBTITLES[activeSection]}</p>
        </div>

        <TabsContent value="agents" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
          <AgentsInspectorSection
            taskId={taskId}
            roster={effectiveRoster}
            rosterLoading={effectiveRosterLoading}
            rosterError={effectiveRosterError}
            sseConnected={sseConnected}
            messages={messages}
            ircLoading={ircLoading}
            ircError={ircError}
            selectedAgentId={selectedAgentId}
            onSelectAgentId={setSelectedAgentId}
            activeSessionId={activeSessionId}
            currentMainSeg={currentMainSeg}
            onSelectAgentTranscript={onSelectAgentTranscript ? handleOpenAgentTranscript : undefined}
            onRefreshRoster={refreshRoster}
            onRefreshIrc={refreshIrc}
            onTaskUpdated={onTaskUpdated}
            onSpawnOpenChange={setSpawnOpen}
          />
        </TabsContent>

        <TabsContent value="evidence" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
          <Tabs
            value={evidenceSub}
            onValueChange={handleSelectSubTab}
            className="flex min-h-0 flex-1 flex-col gap-0 overflow-hidden"
          >
            <TabsList
              aria-label="Evidence views"
              variant="line"
              className="flex h-auto w-full shrink-0 flex-wrap items-center justify-start gap-1 rounded-none border-b bg-transparent px-3 py-2"
            >
              {EVIDENCE_SUB_TABS.map((entry) => (
                <TabsTrigger
                  key={entry.value}
                  value={entry.value}
                  className="min-h-9 flex-none rounded-md px-2.5 py-1 text-xs font-medium after:hidden hover:bg-accent hover:text-foreground data-[state=active]:bg-foreground data-[state=active]:text-background lg:min-h-7"
                >
                  {entry.label}
                </TabsTrigger>
              ))}
            </TabsList>
            <TabsContent value="findings" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <FindingsTab taskId={taskId} />
            </TabsContent>
            <TabsContent value="report" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <ReportTab taskId={taskId} />
            </TabsContent>
            <TabsContent value="retests" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <RetestsTab key={taskId} taskId={taskId} />
            </TabsContent>
            <TabsContent value="reviews" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <InterceptTab taskId={taskId} />
            </TabsContent>
          </Tabs>
        </TabsContent>

        <TabsContent value="context" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
          <Tabs
            value={contextSub}
            onValueChange={handleSelectSubTab}
            className="flex min-h-0 flex-1 flex-col gap-0 overflow-hidden"
          >
            <TabsList
              aria-label="Context views"
              variant="line"
              className="flex h-auto w-full shrink-0 flex-wrap items-center justify-start gap-1 rounded-none border-b bg-transparent px-3 py-2"
            >
              {CONTEXT_SUB_TABS.map((entry) => (
                <TabsTrigger
                  key={entry.value}
                  value={entry.value}
                  className="min-h-9 flex-none rounded-md px-2.5 py-1 text-xs font-medium after:hidden hover:bg-accent hover:text-foreground data-[state=active]:bg-foreground data-[state=active]:text-background lg:min-h-7"
                >
                  {entry.label}
                </TabsTrigger>
              ))}
            </TabsList>
            <TabsContent value="summary" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <OverviewTab
                taskId={taskId}
                onTaskUpdated={onTaskUpdated}
                liveBudget={liveBudget}
                liveBudgetStreaming={sseConnected}
              />
            </TabsContent>
            <TabsContent value="activity" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <BroadcastTab taskId={taskId} />
            </TabsContent>
            <TabsContent value="relationships" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <GraphTab taskId={taskId} />
            </TabsContent>
            <TabsContent value="assets" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <AssetsTab taskId={taskId} />
            </TabsContent>
            <TabsContent value="coverage" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <CoverageGraphTab taskId={taskId} coverageEnabled={task.coverage_enabled !== false} />
            </TabsContent>
            <TabsContent value="credentials" className="@container mt-0 min-h-0 flex-1 overflow-y-auto p-3">
              <CredentialsTab taskId={taskId} />
            </TabsContent>
          </Tabs>
        </TabsContent>
      </Tabs>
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
