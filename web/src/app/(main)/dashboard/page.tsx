// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import Link from "next/link";

import { ActivityIcon, ArrowUpRightIcon, BugIcon, ClockIcon, NetworkIcon, ShieldCheckIcon } from "lucide-react";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import type { ChartConfig } from "@/components/ui/chart";
import { Progress } from "@/components/ui/progress";
import { Table } from "@/components/ui/table";
import { api } from "@/lib/api";
import type {
  Activity,
  ConvTokenSummary,
  Finding,
  InterceptPending,
  LLMProfile,
  Settings,
  Stats,
  Task,
  TrafficExchange,
  UsageStats,
} from "@/lib/types";
import { cn } from "@/lib/utils";

const dailyTrendConfig = {
  input: { label: "Input", color: "hsl(217 91% 60%)" },
  output: { label: "Output", color: "hsl(263 70% 60%)" },
  cacheRead: { label: "Cache read", color: "hsl(160 60% 45%)" },
} satisfies ChartConfig;

const DailyTrend = dynamic(() => import("./daily-trend"), {
  ssr: false,
  loading: () => (
    <div role="status" className="min-h-[200px] text-sm text-muted-foreground">
      Loading usage chart…
    </div>
  ),
});

function fmtRel(timestamp?: string | number): string {
  if (!timestamp) return "-";
  const elapsed = Date.now() - (typeof timestamp === "number" ? timestamp * 1000 : Date.parse(timestamp));
  const seconds = Math.floor(elapsed / 1000);
  if (seconds < 60) return `${seconds}s ago`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  return `${Math.floor(hours / 24)}d ago`;
}

function fmtTokens(count: number): string {
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(1)}M`;
  if (count >= 1000) return `${(count / 1000).toFixed(1)}k`;
  return String(count);
}

function utcDateKey(date: Date): string {
  return date.toISOString().slice(0, 10);
}

// Inclusive N-day UTC calendar window ending on todayKey (7d -> 7 exact dates).
function utcCutoffDate(todayKey: string, days: number): string {
  const [year, month, day] = todayKey.split("-").map(Number);
  const cutoff = new Date(Date.UTC(year, month - 1, day));
  cutoff.setUTCDate(cutoff.getUTCDate() - Math.max(0, days - 1));
  return utcDateKey(cutoff);
}

const REMOVED_PROFILE_KEY = "removed:__unknown__";

function profileTabKey(id: number | string): string {
  return `profile:${id}`;
}

function removedNameTabKey(name?: string | null): string {
  const trimmed = name?.trim() ?? "";
  return trimmed ? `removed:${trimmed}` : REMOVED_PROFILE_KEY;
}

const ASSET_TYPE_LABELS: Record<string, string> = {
  root_domain: "Root domain",
  ip: "IP",
  subdomain: "Subdomain",
  app: "App",
  service: "Service",
  endpoint: "Endpoint",
};

const ASSET_COLORS: Record<string, string> = {
  root_domain: "bg-blue-500",
  ip: "bg-indigo-400",
  subdomain: "bg-violet-500",
  app: "bg-orange-400",
  service: "bg-cyan-500",
  endpoint: "bg-emerald-500",
};

function statusColor(code: number): string {
  if (code < 300) return "text-emerald-700 dark:text-emerald-300";
  if (code < 400) return "text-blue-700 dark:text-blue-300";
  if (code < 500) return "text-amber-800 dark:text-amber-300";
  return "text-red-700 dark:text-red-300";
}

function statusBg(code: number): string {
  if (code < 300) return "bg-emerald-500";
  if (code < 400) return "bg-blue-400";
  if (code < 500) return "bg-amber-400";
  return "bg-red-400";
}

function LiveDot({ className }: { className?: string }) {
  return (
    <span
      aria-hidden
      className={cn("inline-block size-1.5 shrink-0 rounded-full bg-blue-600 dark:bg-blue-400", className)}
    />
  );
}

function SectionTitle({
  icon: Icon,
  children,
  sub,
}: {
  icon: React.ElementType;
  children: React.ReactNode;
  sub?: React.ReactNode;
}) {
  return (
    <div className="mb-3 flex items-center justify-between">
      <h2 className="flex items-center gap-2 text-sm font-semibold">
        <Icon aria-hidden className="size-4 text-muted-foreground" />
        {children}
      </h2>
      {sub && <span className="text-xs text-muted-foreground">{sub}</span>}
    </div>
  );
}

type Bucket = { input: number; output: number; cacheRead: number; cacheWrite: number; taskCount: number };

const EMPTY_BUCKET: Bucket = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, taskCount: 0 };
const SOURCE_LABELS = {
  tasks: "tasks",
  findings: "findings",
  stats: "LLM configuration",
  settings: "capture settings",
  pending: "pending approvals",
  activity: "activity",
  conversations: "conversation token usage",
  traffic: "traffic",
  assets: "asset counts",
  profiles: "model profiles",
  usage: "token usage",
};
type Source = keyof typeof SOURCE_LABELS;
type SourceFlags = Partial<Record<Source, boolean>>;

function pollGroup(...requests: (() => Promise<void>)[]) {
  let busy = false;
  return async () => {
    if (document.hidden || busy) return;
    busy = true;
    try {
      await Promise.allSettled(requests.map((request) => request()));
    } finally {
      busy = false;
    }
  };
}

export default function DashboardPage() {
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [findings, setFindings] = React.useState<Finding[]>([]);
  const [stats, setStats] = React.useState<Stats | null>(null);
  const [settings, setSettings] = React.useState<Settings | null>(null);
  const [pending, setPending] = React.useState<InterceptPending[]>([]);
  const [activity, setActivity] = React.useState<Activity[]>([]);
  const [conversationTokens, setConversationTokens] = React.useState<ConvTokenSummary[]>([]);
  const [usageStats, setUsageStats] = React.useState<UsageStats | null>(null);
  const [assetCounts, setAssetCounts] = React.useState<Record<string, number>>({});
  const [traffic, setTraffic] = React.useState<TrafficExchange[]>([]);
  const [llmProfiles, setLLMProfiles] = React.useState<LLMProfile[]>([]);
  const [loaded, setLoaded] = React.useState<SourceFlags>({});
  const [loadErrors, setLoadErrors] = React.useState<SourceFlags>({});
  const [todayKey, setTodayKey] = React.useState(() => utcDateKey(new Date()));
  const [tokenVersion, setTokenVersion] = React.useState<"old" | "new">("old");
  const [tokenTab, setTokenTab] = React.useState<string>("all");
  const [tokenDays, setTokenDays] = React.useState<7 | 30 | 90 | 180 | 365>(30);
  const [usageCoveredDays, setUsageCoveredDays] = React.useState(0);
  const usageCoveredDaysRef = React.useRef(0);
  const loadedUsageRef = React.useRef(false);

  const syncTodayKey = React.useCallback(() => {
    const next = utcDateKey(new Date());
    setTodayKey((prev) => (prev === next ? prev : next));
  }, []);

  React.useEffect(() => {
    let alive = true;
    let signature = "";

    function source<T>(key: Source, request: () => Promise<T>, receive: (value: T) => void) {
      return async () => {
        try {
          const value = await request();
          if (!alive) return;
          receive(value);
          setLoaded((prev) => (prev[key] ? prev : { ...prev, [key]: true }));
          setLoadErrors((prev) => (prev[key] ? { ...prev, [key]: false } : prev));
        } catch {
          if (alive) setLoadErrors((prev) => (prev[key] ? prev : { ...prev, [key]: true }));
        }
      };
    }

    // The task list can take longer than the other five-second sources.
    const loadTasks = pollGroup(
      source(
        "tasks",
        () => api.tasks(),
        (result) => {
          const nextSignature = JSON.stringify(result.tasks);
          if (nextSignature !== signature) {
            signature = nextSignature;
            setTasks(result.tasks);
          }
        },
      ),
    );
    const loadOverview = pollGroup(
      source("findings", () => api.findings(), setFindings),
      source("stats", api.stats, setStats),
      source("settings", api.settings, setSettings),
      source("pending", api.interceptPending, setPending),
      source(
        "activity",
        () => api.activity(undefined, { limit: 30 }),
        (result) => setActivity(result.items),
      ),
      source("conversations", api.conversationTokens, setConversationTokens),
    );
    const loadUsage = pollGroup(
      source(
        "traffic",
        () => api.traffic(0, 50),
        (result) => setTraffic(result.exchanges ?? []),
      ),
      source("assets", api.assetCounts, (result) => setAssetCounts(result ?? {})),
      source("profiles", api.llmProfiles, setLLMProfiles),
    );

    const loadFast = () => {
      syncTodayKey();
      void loadTasks();
      void loadOverview();
    };
    let fastTimer: number | undefined;
    let slowTimer: number | undefined;
    const stop = () => {
      window.clearInterval(fastTimer);
      window.clearInterval(slowTimer);
    };
    const refresh = () => {
      stop();
      if (document.hidden) return;
      loadFast();
      void loadUsage();
      fastTimer = window.setInterval(loadFast, 10000);
      slowTimer = window.setInterval(loadUsage, 45000);
    };
    refresh();
    document.addEventListener("visibilitychange", refresh);
    window.addEventListener("focus", refresh);
    return () => {
      alive = false;
      stop();
      document.removeEventListener("visibilitychange", refresh);
      window.removeEventListener("focus", refresh);
    };
  }, [syncTodayKey]);

  // Defer querying the daily llm_usage ledger until "Metered calls" is active,
  // requesting only the active date window so idle Dashboard loads stay light.
  React.useEffect(() => {
    if (tokenVersion !== "new") return;
    let alive = true;
    let busy = false;
    let timer: number | undefined;
    const requestedDays = Math.max(usageCoveredDaysRef.current, tokenDays);

    const fetchLedger = async () => {
      if (!alive || document.hidden || busy) return;
      busy = true;
      syncTodayKey();
      try {
        const value = await api.usageStats(requestedDays);
        if (!alive) return;
        loadedUsageRef.current = true;
        usageCoveredDaysRef.current = requestedDays;
        setUsageCoveredDays(requestedDays);
        setUsageStats(value);
        setLoaded((prev) => (prev.usage ? prev : { ...prev, usage: true }));
        setLoadErrors((prev) => (prev.usage ? { ...prev, usage: false } : prev));
      } catch {
        if (alive) setLoadErrors((prev) => (prev.usage ? prev : { ...prev, usage: true }));
      } finally {
        busy = false;
      }
    };

    const stop = () => window.clearInterval(timer);
    const sync = (immediate: boolean) => {
      stop();
      if (document.hidden) return;
      if (immediate) void fetchLedger();
      timer = window.setInterval(() => void fetchLedger(), 45_000);
    };

    const needsFetch = !loadedUsageRef.current || usageCoveredDaysRef.current < tokenDays;
    sync(needsFetch);

    const onWake = () => sync(true);
    document.addEventListener("visibilitychange", onWake);
    window.addEventListener("focus", onWake);
    return () => {
      alive = false;
      stop();
      document.removeEventListener("visibilitychange", onWake);
      window.removeEventListener("focus", onWake);
    };
  }, [tokenVersion, tokenDays, syncTodayKey]);

  const tasksByStatus = React.useMemo(() => {
    const counts: Record<string, number> = {};
    for (const task of tasks) counts[task.status] = (counts[task.status] ?? 0) + 1;
    return counts;
  }, [tasks]);

  const findingsBySeverity = React.useMemo(() => {
    const counts = { critical: 0, high: 0, medium: 0, low: 0 };
    for (const finding of findings) {
      if (finding.severity in counts) counts[finding.severity as keyof typeof counts]++;
    }
    return counts;
  }, [findings]);

  const sortedTasks = React.useMemo(
    () =>
      [...tasks]
        .sort(
          (left, right) =>
            (right.last_activity_unix ?? right.created_unix ?? 0) - (left.last_activity_unix ?? left.created_unix ?? 0),
        )
        .slice(0, 5),
    [tasks],
  );

  const recentFindings = React.useMemo(
    () => [...findings].sort((left, right) => Date.parse(right.ts) - Date.parse(left.ts)).slice(0, 8),
    [findings],
  );

  const recentActivity = React.useMemo(
    () =>
      [...activity]
        .filter((entry) => entry.kind !== "usage")
        .sort((left, right) => right.seq - left.seq)
        .slice(0, 6),
    [activity],
  );

  const totalAssets = React.useMemo(
    () => Object.values(assetCounts).reduce((sum, count) => sum + count, 0),
    [assetCounts],
  );

  const assetByType = React.useMemo(
    () =>
      Object.entries(assetCounts)
        .filter(([, count]) => count > 0)
        .sort(([, left], [, right]) => right - left)
        .slice(0, 8),
    [assetCounts],
  );

  const assetMax = assetByType[0]?.[1] ?? 1;

  const trafficByCodes = React.useMemo(() => {
    const counts: Record<number, number> = {};
    for (const exchange of traffic) {
      const bucket = Math.floor(exchange.status / 100) * 100;
      counts[bucket] = (counts[bucket] ?? 0) + 1;
    }
    return Object.entries(counts)
      .sort(([left], [right]) => Number(left) - Number(right))
      .map(([code, count]) => ({ code: Number(code), count }));
  }, [traffic]);

  const trafficMax = Math.max(...trafficByCodes.map((entry) => entry.count), 1);
  const recentTraffic = [...traffic].sort((left, right) => Date.parse(right.ts) - Date.parse(left.ts)).slice(0, 5);

  const activeProfile = llmProfiles.find((profile) => profile.is_default);
  const pendingCount = pending.length;

  const knownProfileIds = React.useMemo(() => new Set(llmProfiles.map((profile) => Number(profile.id))), [llmProfiles]);

  const profileIdByName = React.useMemo(() => {
    const map = new Map<string, number>();
    for (const profile of llmProfiles) map.set(profile.name, Number(profile.id));
    return map;
  }, [llmProfiles]);

  const resolveOldProfileKey = React.useCallback(
    (profileId?: number | null): string =>
      profileId != null && knownProfileIds.has(profileId) ? profileTabKey(profileId) : REMOVED_PROFILE_KEY,
    [knownProfileIds],
  );

  const resolveNewProfileKey = React.useCallback(
    (profileName?: string | null): string => {
      const matchedId = profileName ? profileIdByName.get(profileName) : undefined;
      return matchedId !== undefined ? profileTabKey(matchedId) : removedNameTabKey(profileName);
    },
    [profileIdByName],
  );

  // "Old" buckets task/activity token totals by recorded profile without
  // folding removed or unassigned records into the current default profile.
  const tokenByProfileOld = React.useMemo<Map<string, Bucket>>(() => {
    const map = new Map<string, Bucket>();
    const fold = (key: string, input: number, output: number, cacheRead: number, cacheWrite: number, task: boolean) => {
      const previous = map.get(key) ?? EMPTY_BUCKET;
      map.set(key, {
        input: previous.input + input,
        output: previous.output + output,
        cacheRead: previous.cacheRead + cacheRead,
        cacheWrite: previous.cacheWrite + cacheWrite,
        taskCount: previous.taskCount + (task ? 1 : 0),
      });
    };
    for (const task of tasks) {
      fold(
        resolveOldProfileKey(task.llm_profile_id),
        task.tokens?.input_tokens ?? 0,
        task.tokens?.output_tokens ?? 0,
        task.tokens?.cache_read_tokens ?? 0,
        task.tokens?.cache_write_tokens ?? 0,
        true,
      );
    }
    for (const conversation of conversationTokens) {
      fold(
        resolveOldProfileKey(conversation.llm_profile_id),
        conversation.input_tokens,
        conversation.output_tokens,
        conversation.cache_read_tokens,
        conversation.cache_write_tokens,
        false,
      );
    }
    return map;
  }, [tasks, conversationTokens, resolveOldProfileKey]);

  // "New" uses the llm_usage ledger, exact per call. Deleted or renamed
  // profiles keep their recorded name (or "Removed profile") instead of
  // being merged into the current default profile.
  const tokenByProfileNew = React.useMemo<Map<string, Bucket>>(() => {
    const map = new Map<string, Bucket>();
    for (const profile of usageStats?.by_profile ?? []) {
      const key = resolveNewProfileKey(profile.profile_name);
      const previous = map.get(key) ?? EMPTY_BUCKET;
      map.set(key, {
        input: previous.input + profile.input_tokens,
        output: previous.output + profile.output_tokens,
        cacheRead: previous.cacheRead + profile.cache_read_tokens,
        cacheWrite: previous.cacheWrite + profile.cache_write_tokens,
        taskCount: previous.taskCount + profile.tasks,
      });
    }
    return map;
  }, [usageStats, resolveNewProfileKey]);

  const tokenByProfile = tokenVersion === "new" ? tokenByProfileNew : tokenByProfileOld;

  const extraProfileTabs = React.useMemo(() => {
    const tabs: { key: string; label: string; isNamed: boolean }[] = [];
    const seen = new Set<string>();
    const addKey = (key: string) => {
      if (!key.startsWith("removed:") || seen.has(key)) return;
      seen.add(key);
      if (key === REMOVED_PROFILE_KEY) {
        tabs.push({ key, label: "Removed profile", isNamed: false });
      } else {
        tabs.push({ key, label: key.slice("removed:".length), isNamed: true });
      }
    };
    for (const key of tokenByProfile.keys()) addKey(key);
    if (tokenVersion === "new") {
      for (const day of usageStats?.daily ?? []) addKey(resolveNewProfileKey(day.profile_name));
    }
    return tabs.sort((left, right) => {
      if (left.key === REMOVED_PROFILE_KEY) return 1;
      if (right.key === REMOVED_PROFILE_KEY) return -1;
      return left.label.localeCompare(right.label);
    });
  }, [tokenByProfile, tokenVersion, usageStats, resolveNewProfileKey]);

  const validTabKeys = React.useMemo(() => {
    const keys = new Set<string>(["all"]);
    for (const profile of llmProfiles) keys.add(profileTabKey(profile.id));
    for (const extra of extraProfileTabs) keys.add(extra.key);
    return keys;
  }, [llmProfiles, extraProfileTabs]);

  const effectiveTokenTab = validTabKeys.has(tokenTab) ? tokenTab : "all";

  const displayedTokens = React.useMemo(() => {
    if (effectiveTokenTab !== "all") return tokenByProfile.get(effectiveTokenTab) ?? EMPTY_BUCKET;
    const total = { ...EMPTY_BUCKET };
    for (const bucket of tokenByProfile.values()) {
      total.input += bucket.input;
      total.output += bucket.output;
      total.cacheRead += bucket.cacheRead;
      total.cacheWrite += bucket.cacheWrite;
      total.taskCount += bucket.taskCount;
    }
    return total;
  }, [effectiveTokenTab, tokenByProfile]);

  const cutoffDate = React.useMemo(() => utcCutoffDate(todayKey, tokenDays), [todayKey, tokenDays]);

  const dailyTokenDataOld = React.useMemo(() => {
    const map = new Map<string, { input: number; output: number; cacheRead: number }>();
    const fold = (date: string, input: number, output: number, cacheRead: number) => {
      if (date < cutoffDate) return;
      const previous = map.get(date) ?? { input: 0, output: 0, cacheRead: 0 };
      map.set(date, {
        input: previous.input + input,
        output: previous.output + output,
        cacheRead: previous.cacheRead + cacheRead,
      });
    };
    for (const task of tasks) {
      if (effectiveTokenTab !== "all" && resolveOldProfileKey(task.llm_profile_id) !== effectiveTokenTab) continue;
      fold(
        task.created_at.slice(0, 10),
        task.tokens?.input_tokens ?? 0,
        task.tokens?.output_tokens ?? 0,
        task.tokens?.cache_read_tokens ?? 0,
      );
    }
    for (const conversation of conversationTokens) {
      if (effectiveTokenTab !== "all" && resolveOldProfileKey(conversation.llm_profile_id) !== effectiveTokenTab)
        continue;
      fold(
        conversation.created_at.slice(0, 10),
        conversation.input_tokens,
        conversation.output_tokens,
        conversation.cache_read_tokens,
      );
    }
    return [...map.entries()]
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([date, value]) => ({ date: date.slice(5), ...value }));
  }, [tasks, conversationTokens, cutoffDate, effectiveTokenTab, resolveOldProfileKey]);

  const dailyTokenDataNew = React.useMemo(() => {
    const map = new Map<string, { input: number; output: number; cacheRead: number }>();
    for (const day of usageStats?.daily ?? []) {
      if (day.date < cutoffDate) continue;
      if (effectiveTokenTab !== "all" && resolveNewProfileKey(day.profile_name) !== effectiveTokenTab) continue;
      const previous = map.get(day.date) ?? { input: 0, output: 0, cacheRead: 0 };
      map.set(day.date, {
        input: previous.input + day.input_tokens,
        output: previous.output + day.output_tokens,
        cacheRead: previous.cacheRead + day.cache_read_tokens,
      });
    }
    return [...map.entries()]
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([date, value]) => ({ date: date.slice(5), ...value }));
  }, [usageStats, cutoffDate, effectiveTokenTab, resolveNewProfileKey]);

  const dailyTokenData = tokenVersion === "new" ? dailyTokenDataNew : dailyTokenDataOld;

  function kindLabel(entry: Activity): string {
    if (entry.kind === "tool_use") return entry.tool ?? "tool_use";
    if (entry.kind === "tool_result") return "tool_result";
    return entry.kind;
  }

  function workerBg(worker: string): string {
    if (worker === "planner") return "bg-violet-500/10 text-violet-700 dark:text-violet-300 border-violet-500/20";
    if (worker === "mainagent") return "bg-cyan-500/10 text-cyan-800 dark:text-cyan-300 border-cyan-500/20";
    return "bg-blue-500/10 text-blue-700 dark:text-blue-300 border-blue-500/20";
  }

  const unavailable = (Object.keys(loadErrors) as Source[]).filter(
    (key) => loadErrors[key] && (key !== "usage" || tokenVersion === "new"),
  );
  const usageReady =
    tokenVersion === "new"
      ? Boolean(loaded.usage && loaded.profiles && usageCoveredDays >= tokenDays)
      : Boolean(loaded.tasks && loaded.conversations && loaded.profiles);
  const tokenTotal = fmtTokens(displayedTokens.input + displayedTokens.output);
  const uncachedInput = displayedTokens.input - displayedTokens.cacheRead;
  const barTotal = displayedTokens.input + displayedTokens.output;
  const cacheHitRate =
    displayedTokens.input > 0 ? Math.round((displayedTokens.cacheRead / displayedTokens.input) * 100) : 0;

  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6 pb-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Overview</h1>
          <p className="mt-1 text-sm text-muted-foreground">Task state, recent evidence, and resource usage.</p>
        </div>
        <Button asChild>
          <Link href="/function/tasks">View tasks</Link>
        </Button>
      </div>

      {unavailable.length > 0 && (
        <p role="status" className="rounded-md border border-destructive/40 bg-card px-4 py-3 text-sm">
          Cannot refresh {unavailable.map((key) => SOURCE_LABELS[key]).join(", ")}. Showing previously received data
          where available. Retrying automatically.
        </p>
      )}

      <div className="flex min-w-0 flex-col-reverse gap-6 lg:flex-col">
        <dl className="grid grid-cols-2 gap-x-6 gap-y-4 border-y py-4 text-xs sm:grid-cols-3 xl:grid-cols-5">
          <div className="min-w-0">
            <dt className="text-muted-foreground">Active tasks</dt>
            <dd className="mt-1 text-2xl font-semibold tabular-nums">
              {loaded.tasks ? (tasksByStatus.running ?? 0) : "…"}
              <span className="ml-2 text-xs font-normal text-muted-foreground">
                / {loaded.tasks ? tasks.length : "…"} total
              </span>
            </dd>
            <dd className="mt-1 text-muted-foreground">
              {loaded.tasks
                ? `${tasksByStatus.paused ?? 0} paused · ${tasksByStatus.done ?? 0} completed`
                : "Waiting for tasks"}
            </dd>
          </div>
          <div className="min-w-0">
            <dt className="text-muted-foreground">Confirmed findings</dt>
            <dd className="mt-1 text-2xl font-semibold tabular-nums">{loaded.findings ? findings.length : "…"}</dd>
            <dd className="mt-1 text-muted-foreground">
              {loaded.findings
                ? `${findingsBySeverity.critical} critical · ${findingsBySeverity.high} high · ${findingsBySeverity.medium} medium · ${findingsBySeverity.low} low`
                : "Waiting for findings"}
            </dd>
          </div>
          <div className="min-w-0">
            <dt className="text-muted-foreground">Asset nodes</dt>
            <dd className="mt-1 text-2xl font-semibold tabular-nums">{loaded.assets ? totalAssets : "…"}</dd>
            <dd className="mt-1 text-muted-foreground">Shared across tasks</dd>
          </div>
          <div className="min-w-0">
            <dt className="text-muted-foreground">Recent traffic exchanges</dt>
            <dd className="mt-1 text-2xl font-semibold tabular-nums">{loaded.traffic ? traffic.length : "…"}</dd>
            <dd className="mt-1 flex items-center gap-1.5 text-muted-foreground">
              {!loaded.settings ? (
                "Waiting for capture status"
              ) : settings?.traffic_capture ? (
                <>
                  <LiveDot /> Recording
                </>
              ) : (
                "Capture is off"
              )}
            </dd>
          </div>
          <div className="min-w-0">
            <dt className="text-muted-foreground">Token usage</dt>
            <dd className="mt-1 text-2xl font-semibold tabular-nums">{usageReady ? tokenTotal : "…"}</dd>
            <dd className="mt-1 text-muted-foreground">
              {usageReady
                ? `In ${fmtTokens(displayedTokens.input)} · Out ${fmtTokens(displayedTokens.output)}`
                : "Waiting for usage"}
            </dd>
          </div>
        </dl>

        <Card className="overflow-hidden p-0">
          <div className="flex items-center justify-between border-b px-4 py-3">
            <h2 className="flex items-center gap-2 text-sm font-semibold">
              <ClockIcon aria-hidden className="size-4 text-muted-foreground" />
              Recent tasks
            </h2>
            <div className="flex items-center gap-2">
              <span className="text-xs text-muted-foreground">
                {loaded.tasks ? `${tasks.length} tasks` : "Loading…"}
              </span>
              <Link
                href="/function/tasks"
                className="rounded px-2 py-1 text-xs font-medium hover:bg-muted hover:underline"
              >
                All tasks
              </Link>
            </div>
          </div>
          <div className="min-w-0">
            <Table aria-label="Recent tasks" className="min-w-[760px] border-collapse">
              <thead>
                <tr className="border-b">
                  {["Task", "Status", "Engine", "Goal progress", "In flight", "Last activity"].map((heading) => (
                    <th
                      key={heading}
                      scope="col"
                      className="bg-muted/40 px-4 py-2.5 text-left text-xs font-medium text-muted-foreground"
                    >
                      {heading}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {sortedTasks.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="px-4 py-6 text-center text-xs text-muted-foreground">
                      {!loaded.tasks
                        ? loadErrors.tasks
                          ? "Tasks unavailable. Retrying automatically."
                          : "Loading tasks…"
                        : "No tasks yet. Open Tasks to create a run."}
                    </td>
                  </tr>
                ) : (
                  sortedTasks.map((task) => {
                    const goalsPercent = task.goals_total
                      ? Math.round(((task.goals_met ?? 0) / task.goals_total) * 100)
                      : null;
                    return (
                      <tr key={task.id} className="border-b last:border-0 transition-colors hover:bg-muted/30">
                        <td className="w-40 max-w-40 px-4 py-3 sm:w-72 sm:max-w-72">
                          <Link href={`/function/tasks/detail?id=${task.id}`} className="group flex flex-col">
                            <span
                              title={task.name || task.description}
                              className="truncate font-medium group-hover:underline"
                            >
                              {task.name || task.description}
                            </span>
                            <span className="mt-1 font-mono text-xs text-muted-foreground">#{task.id}</span>
                          </Link>
                        </td>
                        <td className="px-4 py-3">
                          <StatusBadge domain="task" value={task.status} dot className="px-1.5 py-0 text-xs" />
                        </td>
                        <td className="px-4 py-3">
                          <StatusBadge
                            domain="engine"
                            value={task.engine_mode ?? "idle"}
                            className="px-1.5 py-0 text-xs"
                          />
                        </td>
                        <td className="px-4 py-3">
                          {goalsPercent !== null ? (
                            <div className="flex items-center gap-2">
                              <Progress value={goalsPercent} className="h-1 w-14" />
                              <span className="tabular-nums text-muted-foreground">
                                {task.goals_met ?? 0}/{task.goals_total}
                              </span>
                            </div>
                          ) : (
                            <span className="text-muted-foreground">-</span>
                          )}
                        </td>
                        <td className="px-4 py-3 tabular-nums">
                          {(task.in_flight ?? 0) > 0 ? (
                            <span className="font-semibold">{task.in_flight}</span>
                          ) : (
                            <span className="text-muted-foreground">-</span>
                          )}
                        </td>
                        <td className="px-4 py-3 tabular-nums text-muted-foreground">
                          {fmtRel(task.last_activity_unix ?? task.created_unix)}
                        </td>
                      </tr>
                    );
                  })
                )}
              </tbody>
            </Table>
          </div>
        </Card>
      </div>
      <Card className="p-4">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <h2 className="text-sm font-semibold">LLM token usage</h2>
            <fieldset aria-label="Usage source" className="flex min-w-0 gap-0.5 rounded-md border bg-muted/30 p-0.5">
              {(
                [
                  { value: "old", label: "Activity totals" },
                  { value: "new", label: "Metered calls" },
                ] as const
              ).map(({ value, label }) => (
                <button
                  type="button"
                  key={value}
                  onClick={() => setTokenVersion(value)}
                  aria-pressed={tokenVersion === value}
                  title={
                    value === "new"
                      ? "Per-call usage ledger, including aborted runs. Covers calls since metering was enabled."
                      : "Historical task and activity totals. Aborted runs are not counted; no per-model breakdown."
                  }
                  className={cn(
                    "rounded px-2 py-0.5 text-xs font-medium transition-colors",
                    tokenVersion === value
                      ? "bg-background text-foreground shadow-sm"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {label}
                </button>
              ))}
            </fieldset>
          </div>
          <fieldset aria-label="Usage profile" className="flex min-w-0 flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() => setTokenTab("all")}
              aria-pressed={effectiveTokenTab === "all"}
              className={cn(
                "rounded-md px-2.5 py-1 text-xs font-medium transition-colors",
                effectiveTokenTab === "all"
                  ? "bg-foreground text-background"
                  : "bg-muted/30 text-muted-foreground hover:text-foreground",
              )}
            >
              All
            </button>
            {llmProfiles.map((profile) => {
              const key = profileTabKey(profile.id);
              const hasData = tokenByProfile.has(key);
              const active = effectiveTokenTab === key;
              return (
                <button
                  type="button"
                  key={profile.id}
                  onClick={() => setTokenTab(key)}
                  aria-pressed={active}
                  className={cn(
                    "flex min-w-0 max-w-full flex-wrap items-center gap-1 rounded-md px-2.5 py-1 text-left text-xs font-medium break-words transition-colors",
                    active
                      ? "bg-foreground text-background"
                      : "bg-muted/30 text-muted-foreground hover:text-foreground",
                  )}
                >
                  <span className="min-w-0 break-words">{profile.name}</span>
                  {usageReady && !hasData && <span>(no usage)</span>}
                  {profile.is_default && (
                    <span
                      className={cn(
                        "rounded px-1 py-0 text-xs",
                        active
                          ? "bg-background/20 text-background"
                          : "bg-emerald-500/20 text-emerald-800 dark:text-emerald-300",
                      )}
                    >
                      Default
                    </span>
                  )}
                </button>
              );
            })}
            {usageReady &&
              extraProfileTabs.map((extra) => {
                const active = effectiveTokenTab === extra.key;
                return (
                  <button
                    type="button"
                    key={extra.key}
                    onClick={() => setTokenTab(extra.key)}
                    aria-pressed={active}
                    className={cn(
                      "flex min-w-0 max-w-full flex-wrap items-center gap-1 rounded-md px-2.5 py-1 text-left text-xs font-medium break-words transition-colors",
                      active
                        ? "bg-foreground text-background"
                        : "bg-muted/30 text-muted-foreground hover:text-foreground",
                    )}
                  >
                    <span className="min-w-0 break-words">{extra.label}</span>
                    {extra.isNamed && (
                      <span
                        className={cn(
                          "rounded px-1 py-0 text-xs",
                          active ? "bg-background/20 text-background" : "bg-muted text-muted-foreground",
                        )}
                      >
                        Removed
                      </span>
                    )}
                  </button>
                );
              })}
          </fieldset>
        </div>

        {usageReady ? (
          <div className="grid min-w-0 grid-cols-1 gap-6 lg:grid-cols-[220px_minmax(0,1fr)]">
            <div className="flex flex-col gap-4">
              <div>
                <div className="text-xs text-muted-foreground">Total (input+output)</div>
                <div className="mt-1 text-2xl font-semibold tabular-nums tracking-tight">{tokenTotal}</div>
                <div className="mt-1 text-xs text-muted-foreground">{displayedTokens.taskCount} tasks</div>
              </div>

              <div className="space-y-3">
                {/* Input includes cache; the segments are non-overlapping and sum to the total. */}
                {[
                  {
                    label: "Input (uncached)",
                    value: uncachedInput,
                    barColor: dailyTrendConfig.input.color,
                    text: "text-blue-700 dark:text-blue-300",
                  },
                  {
                    label: "Cache hits",
                    value: displayedTokens.cacheRead,
                    barColor: dailyTrendConfig.cacheRead.color,
                    text: "text-emerald-700 dark:text-emerald-300",
                  },
                  {
                    label: "Output",
                    value: displayedTokens.output,
                    barColor: dailyTrendConfig.output.color,
                    text: "text-violet-700 dark:text-violet-300",
                  },
                ].map(({ label, value, barColor, text }) => {
                  const percent = barTotal > 0 ? (value / barTotal) * 100 : 0;
                  return (
                    <div key={label}>
                      <div className="mb-1 flex items-center justify-between text-xs">
                        <span className="text-muted-foreground">{label}</span>
                        <span className={cn("font-mono font-semibold tabular-nums", text)}>{fmtTokens(value)}</span>
                      </div>
                      <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                        <div
                          className="h-full rounded-full transition-all duration-500"
                          style={{ width: `${percent}%`, background: barColor }}
                        />
                      </div>
                    </div>
                  );
                })}
              </div>

              <div className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2 text-xs">
                <span className="text-muted-foreground">Cache hit rate</span>
                <span
                  className={cn(
                    "font-semibold tabular-nums",
                    cacheHitRate > 50 ? "text-emerald-700 dark:text-emerald-300" : "text-amber-800 dark:text-amber-300",
                  )}
                >
                  {cacheHitRate}%
                </span>
              </div>
            </div>

            <div className="flex min-h-0 flex-col">
              <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
                <div className="flex gap-3 text-xs text-muted-foreground">
                  {(["input", "output", "cacheRead"] as const).map((key) => (
                    <span key={key} className="flex items-center gap-1">
                      <span
                        className="inline-block size-2 rounded-sm"
                        style={{ background: dailyTrendConfig[key].color }}
                      />
                      {dailyTrendConfig[key].label}
                    </span>
                  ))}
                </div>
                <fieldset
                  aria-label="Usage period"
                  className="flex min-w-0 gap-0.5 rounded-md border bg-muted/30 p-0.5"
                >
                  {(
                    [
                      { days: 7, label: "7d" },
                      { days: 30, label: "30d" },
                      { days: 90, label: "3mo" },
                      { days: 180, label: "6mo" },
                      { days: 365, label: "1y" },
                    ] as const
                  ).map(({ days, label }) => (
                    <button
                      type="button"
                      key={days}
                      onClick={() => setTokenDays(days)}
                      aria-pressed={tokenDays === days}
                      className={cn(
                        "rounded px-2.5 py-0.5 text-xs font-medium transition-colors",
                        tokenDays === days
                          ? "bg-background text-foreground shadow-sm"
                          : "text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {label}
                    </button>
                  ))}
                </fieldset>
              </div>

              {dailyTokenData.length === 0 ? (
                <div
                  className="flex flex-1 items-center justify-center rounded-lg border bg-muted/10 text-xs text-muted-foreground"
                  style={{ minHeight: 180 }}
                >
                  No usage for this profile and time range.
                </div>
              ) : (
                <DailyTrend dailyTokenData={dailyTokenData} dailyTrendConfig={dailyTrendConfig} fmtTokens={fmtTokens} />
              )}
            </div>
          </div>
        ) : (
          <div role="status" className="flex min-h-[200px] items-center justify-center text-sm text-muted-foreground">
            Waiting for usage data…
          </div>
        )}
      </Card>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
        <Card className="p-4">
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <h2 className="flex items-center gap-2 text-sm font-semibold">
              <ActivityIcon aria-hidden className="size-4 text-muted-foreground" />
              Activity feed
            </h2>
            <div className="flex items-center gap-2">
              <span className="text-xs text-muted-foreground">
                {loaded.activity
                  ? `${activity.filter((entry) => entry.kind !== "usage").length} events`
                  : "Waiting for activity"}
              </span>
              <Link
                href="/function/tasks"
                className="flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
              >
                View tasks <ArrowUpRightIcon className="size-3" />
              </Link>
            </div>
          </div>

          <div className="mb-2.5 flex flex-wrap gap-1.5">
            {(["tool_use", "tool_result", "text", "thinking", "result"] as const).map((kind) => {
              const count = activity.filter((entry) => entry.kind === kind).length;
              if (count === 0) return null;
              return (
                <span key={kind} className="rounded border bg-muted/20 px-1.5 py-0.5 text-xs text-muted-foreground">
                  {kind} <strong className="text-foreground">{count}</strong>
                </span>
              );
            })}
          </div>

          <div className="divide-y">
            {recentActivity.length === 0 ? (
              <div className="py-6 text-center text-sm text-muted-foreground">
                {loaded.activity ? "No activity recorded yet." : "Waiting for activity…"}
              </div>
            ) : (
              recentActivity.map((entry) => (
                <div key={entry.seq} className="flex gap-2.5 py-2">
                  <span
                    className={cn(
                      "shrink-0 self-start rounded border px-1.5 py-0.5 font-mono text-xs",
                      workerBg(entry.worker),
                    )}
                  >
                    {entry.worker}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="text-xs font-medium">{kindLabel(entry)}</div>
                    <div className="mt-0.5 truncate text-xs text-muted-foreground">{entry.summary}</div>
                  </div>
                  <div className="shrink-0 text-right">
                    <Badge variant="outline" className="px-1.5 py-0 text-xs text-muted-foreground">
                      {entry.kind}
                    </Badge>
                    <div className="mt-0.5 text-xs tabular-nums text-muted-foreground">{fmtRel(entry.ts)}</div>
                  </div>
                </div>
              ))
            )}
          </div>
        </Card>

        <Card className="p-4">
          <div className="mb-3 flex items-center justify-between">
            <h2 className="flex items-center gap-2 text-sm font-semibold">
              <BugIcon aria-hidden className="size-4 text-muted-foreground" />
              Findings
            </h2>
            <Link
              href="/function/findings"
              className="flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
            >
              All findings
            </Link>
          </div>

          <div className="divide-y">
            {recentFindings.length === 0 ? (
              <div className="py-6 text-center text-sm text-muted-foreground">
                {loaded.findings ? "No findings recorded yet." : "Waiting for findings…"}
              </div>
            ) : (
              recentFindings.map((finding) => (
                <div key={finding.id} className="flex items-start gap-2 py-2">
                  <StatusBadge
                    domain="severity"
                    value={finding.severity}
                    className="mt-0.5 shrink-0 px-1.5 py-0 text-xs"
                  />
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-xs font-semibold">{finding.vulnclass}</span>
                      {finding.task_description && (
                        <span className="truncate text-xs text-muted-foreground">{finding.task_description}</span>
                      )}
                    </div>
                    <div className="mt-0.5 line-clamp-2 text-xs leading-snug text-muted-foreground">
                      {finding.summary}
                    </div>
                  </div>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{fmtRel(finding.ts)}</span>
                </div>
              ))
            )}
          </div>
        </Card>
      </div>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
        <Card className="p-4">
          <SectionTitle icon={NetworkIcon} sub="By type">
            Asset distribution
          </SectionTitle>

          {assetByType.length === 0 ? (
            <div className="py-6 text-center text-sm text-muted-foreground">
              {loaded.assets ? "No assets recorded yet." : "Waiting for assets…"}
            </div>
          ) : (
            <div className="flex flex-col gap-2">
              {assetByType.map(([type, count]) => (
                <div key={type} className="flex items-center gap-2 text-xs">
                  <span className="w-24 shrink-0 text-xs text-muted-foreground">{ASSET_TYPE_LABELS[type] ?? type}</span>
                  <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
                    <div
                      className={cn("h-full rounded-full", ASSET_COLORS[type] ?? "bg-slate-400")}
                      style={{ width: `${(count / assetMax) * 100}%` }}
                    />
                  </div>
                  <span className="min-w-6 text-right tabular-nums">{count}</span>
                </div>
              ))}
            </div>
          )}

          <div className="mt-3 border-t pt-3 text-xs text-muted-foreground">
            {loaded.assets ? `${totalAssets} nodes in total` : "Waiting for assets"}
          </div>
        </Card>

        <Card className="p-4">
          <SectionTitle icon={ActivityIcon} sub={loaded.traffic ? `${traffic.length} requests` : undefined}>
            Traffic status codes
          </SectionTitle>

          {trafficByCodes.length === 0 ? (
            <div className="py-6 text-center text-sm text-muted-foreground">
              {loaded.traffic ? "No captured traffic." : "Waiting for traffic…"}
            </div>
          ) : (
            <>
              <div className="mb-3 flex items-end gap-2" style={{ height: 52 }}>
                {trafficByCodes.map(({ code, count }) => (
                  <div key={code} className="flex flex-1 flex-col items-center gap-1">
                    <span className="text-xs tabular-nums text-muted-foreground">{count}</span>
                    <div
                      className={cn("w-full min-h-1 rounded-sm", statusBg(code), "opacity-80")}
                      style={{ height: Math.max(4, (count / trafficMax) * 36) }}
                    />
                    <span className={cn("text-xs font-mono", statusColor(code))}>{code}</span>
                  </div>
                ))}
              </div>

              <div className="border-t pt-2.5">
                <div className="mb-1.5 text-xs text-muted-foreground">Recent requests</div>
                <div className="flex flex-col gap-1.5">
                  {recentTraffic.map((exchange) => (
                    <div key={exchange.id} className="flex items-center gap-1.5 text-xs">
                      <span
                        className={cn(
                          "shrink-0 rounded border px-1 py-0 font-mono text-xs",
                          exchange.method === "GET"
                            ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                            : "border-blue-500/30 bg-blue-500/10 text-blue-700 dark:text-blue-300",
                        )}
                      >
                        {exchange.method}
                      </span>
                      <span className="min-w-0 flex-1 truncate text-muted-foreground">
                        {exchange.host}
                        {exchange.url.replace(/^https?:\/\/[^/]+/, "").substring(0, 30)}
                      </span>
                      <span className={cn("shrink-0 font-mono text-xs", statusColor(exchange.status))}>
                        {exchange.status}
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            </>
          )}
        </Card>

        <Card className="p-4">
          <SectionTitle icon={ShieldCheckIcon}>System status</SectionTitle>

          <div className="flex flex-col gap-2">
            <div className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2">
              <div className="text-xs text-muted-foreground">LLM config</div>
              <Badge
                variant="outline"
                className={cn(
                  "text-xs",
                  stats?.llm_configured
                    ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                    : "border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300",
                )}
              >
                {!loaded.stats ? "Not loaded" : stats?.llm_configured ? "Configured" : "Not configured"}
              </Badge>
            </div>

            <div className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2">
              <div className="text-xs text-muted-foreground">Traffic capture</div>
              <Badge
                variant="outline"
                className={cn(
                  "text-xs",
                  settings?.traffic_capture
                    ? "border-violet-500/30 bg-violet-500/10 text-violet-700 dark:text-violet-300"
                    : "text-muted-foreground",
                )}
              >
                {!loaded.settings ? "Not loaded" : settings?.traffic_capture ? "On" : "Off"}
              </Badge>
            </div>

            {activeProfile && (
              <div className="flex min-w-0 items-center justify-between gap-3 rounded-lg border bg-muted/20 px-3 py-2">
                <div className="shrink-0 text-xs text-muted-foreground">Active model</div>
                <span className="min-w-0 break-all text-right font-mono text-xs">{activeProfile.model}</span>
              </div>
            )}
          </div>

          {pendingCount > 0 && (
            <div className="mt-3">
              <div className="mb-1.5 text-xs font-medium text-amber-800 dark:text-amber-300">
                Pending approvals ({pendingCount})
              </div>
              <div className="flex flex-col gap-1.5">
                {pending.slice(0, 3).map((item) => (
                  <Link
                    key={item.id}
                    href="/system/intercept/approvals"
                    className="flex items-center justify-between rounded-lg border border-amber-500/20 bg-amber-500/5 px-2.5 py-2 hover:bg-amber-500/10"
                  >
                    <div className="min-w-0">
                      <div className="text-xs font-medium">{item.tool_name}</div>
                      <div className="text-xs text-muted-foreground">{item.agent_name}</div>
                    </div>
                    <ArrowUpRightIcon className="size-3 shrink-0 text-amber-800 dark:text-amber-300" />
                  </Link>
                ))}
                {pendingCount > 3 && (
                  <Link
                    href="/system/intercept/approvals"
                    className="text-center text-xs text-muted-foreground hover:text-foreground"
                  >
                    {pendingCount - 3} more…
                  </Link>
                )}
              </div>
            </div>
          )}

          {pendingCount === 0 && (
            <div className="mt-3 rounded-lg border bg-muted/10 px-3 py-3 text-center text-xs text-muted-foreground">
              {loaded.pending ? "No pending interception approvals" : "Waiting for approval status…"}
            </div>
          )}
        </Card>
      </div>
    </div>
  );
}
