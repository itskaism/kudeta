// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";

import {
  ActivityIcon,
  ArrowUpRightIcon,
  BugIcon,
  ClockIcon,
  NetworkIcon,
  ShieldCheckIcon,
  TargetIcon,
  ZapIcon,
} from "lucide-react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart";
import { Progress } from "@/components/ui/progress";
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
  if (code < 300) return "text-emerald-500";
  if (code < 400) return "text-blue-400";
  if (code < 500) return "text-amber-400";
  return "text-red-400";
}

function statusBg(code: number): string {
  if (code < 300) return "bg-emerald-500";
  if (code < 400) return "bg-blue-400";
  if (code < 500) return "bg-amber-400";
  return "bg-red-400";
}

function LiveDot({ className }: { className?: string }) {
  return <span className={cn("inline-block size-1.5 shrink-0 animate-pulse rounded-full bg-blue-400", className)} />;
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
      <div className="flex items-center gap-1.5 text-xs font-semibold">
        <Icon className="size-3.5 text-muted-foreground" />
        {children}
      </div>
      {sub && <span className="text-[10px] text-muted-foreground">{sub}</span>}
    </div>
  );
}

type Bucket = { input: number; output: number; cacheRead: number; cacheWrite: number; taskCount: number };

const EMPTY_BUCKET: Bucket = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, taskCount: 0 };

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

  // The task list is the heaviest source; it polls alone so it cannot delay
  // every other panel. Identical JSON snapshots skip state updates.
  React.useEffect(() => {
    let alive = true;
    let loading = false;
    let signature = "";
    const load = async () => {
      if (loading) return;
      loading = true;
      try {
        const result = await api.tasks();
        if (!alive) return;
        const nextSignature = JSON.stringify(result.tasks);
        if (nextSignature !== signature) {
          signature = nextSignature;
          setTasks(result.tasks);
        }
      } catch {
        /* transient */
      } finally {
        loading = false;
      }
    };
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, []);

  // Fast sources share one poll so a tick renders once.
  React.useEffect(() => {
    let alive = true;
    let loading = false;
    const load = async () => {
      if (loading) return;
      loading = true;
      try {
        const [nextFindings, nextStats, nextSettings, nextPending, nextActivity, nextConversationTokens] =
          await Promise.all([
            api.findings(),
            api.stats(),
            api.settings(),
            api.interceptPending(),
            api.activity(undefined, { limit: 30 }),
            api.conversationTokens(),
          ]);
        if (!alive) return;
        setFindings(nextFindings);
        setStats(nextStats);
        setSettings(nextSettings);
        setPending(nextPending);
        setActivity(nextActivity.items);
        setConversationTokens(nextConversationTokens);
      } catch {
        /* keep stale data */
      } finally {
        loading = false;
      }
    };
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, []);

  // Slow sources poll every 15s.
  React.useEffect(() => {
    let alive = true;
    const load = async () => {
      try {
        const [nextTraffic, nextCounts, , , , , nextProfiles, nextUsage] = await Promise.all([
          api.traffic(0, 50),
          api.assetCounts(),
          api.agents(),
          api.mcpServers(),
          api.skills(),
          api.tools(),
          api.llmProfiles(),
          api.usageStats(365),
        ]);
        if (!alive) return;
        setTraffic(nextTraffic.exchanges ?? []);
        setAssetCounts(nextCounts ?? {});
        setLLMProfiles(nextProfiles);
        setUsageStats(nextUsage);
      } catch {
        /* transient */
      }
    };
    void load();
    const timer = setInterval(load, 15000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, []);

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
  const defaultProfileId = activeProfile ? Number(activeProfile.id) : null;

  const [tokenVersion, setTokenVersion] = React.useState<"old" | "new">("old");
  const [tokenTab, setTokenTab] = React.useState<number | null | "all">("all");
  const [tokenDays, setTokenDays] = React.useState<7 | 30 | 90 | 180 | 365>(30);

  const profileIdByName = React.useMemo(() => {
    const map = new Map<string, number>();
    for (const profile of llmProfiles) map.set(profile.name, Number(profile.id));
    return map;
  }, [llmProfiles]);

  // "Old" buckets task/activity token totals by profile.
  const tokenByProfileOld = React.useMemo<Map<number | null, Bucket>>(() => {
    const map = new Map<number | null, Bucket>();
    const fold = (
      key: number | null,
      input: number,
      output: number,
      cacheRead: number,
      cacheWrite: number,
      task: boolean,
    ) => {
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
        task.llm_profile_id ?? defaultProfileId,
        task.tokens?.input_tokens ?? 0,
        task.tokens?.output_tokens ?? 0,
        task.tokens?.cache_read_tokens ?? 0,
        task.tokens?.cache_write_tokens ?? 0,
        true,
      );
    }
    for (const conversation of conversationTokens) {
      fold(
        conversation.llm_profile_id ?? defaultProfileId,
        conversation.input_tokens,
        conversation.output_tokens,
        conversation.cache_read_tokens,
        conversation.cache_write_tokens,
        false,
      );
    }
    return map;
  }, [tasks, conversationTokens, defaultProfileId]);

  // "New" uses the llm_usage ledger, exact per call. Unmatched profile names
  // fall into the default bucket but still count toward "All".
  const tokenByProfileNew = React.useMemo<Map<number | null, Bucket>>(() => {
    const map = new Map<number | null, Bucket>();
    for (const profile of usageStats?.by_profile ?? []) {
      const key = profileIdByName.get(profile.profile_name) ?? defaultProfileId;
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
  }, [usageStats, profileIdByName, defaultProfileId]);

  const tokenByProfile = tokenVersion === "new" ? tokenByProfileNew : tokenByProfileOld;

  const displayedTokens = React.useMemo(() => {
    if (tokenTab !== "all") return tokenByProfile.get(tokenTab as number | null) ?? EMPTY_BUCKET;
    const total = { ...EMPTY_BUCKET };
    for (const bucket of tokenByProfile.values()) {
      total.input += bucket.input;
      total.output += bucket.output;
      total.cacheRead += bucket.cacheRead;
      total.cacheWrite += bucket.cacheWrite;
      total.taskCount += bucket.taskCount;
    }
    return total;
  }, [tokenTab, tokenByProfile]);

  const cutoffDate = React.useMemo(() => {
    const cutoff = new Date();
    cutoff.setDate(cutoff.getDate() - tokenDays);
    return cutoff.toISOString().slice(0, 10);
  }, [tokenDays]);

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
      if (tokenTab !== "all" && (task.llm_profile_id ?? defaultProfileId) !== tokenTab) continue;
      fold(
        task.created_at.slice(0, 10),
        task.tokens?.input_tokens ?? 0,
        task.tokens?.output_tokens ?? 0,
        task.tokens?.cache_read_tokens ?? 0,
      );
    }
    for (const conversation of conversationTokens) {
      if (tokenTab !== "all" && (conversation.llm_profile_id ?? defaultProfileId) !== tokenTab) continue;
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
  }, [tasks, conversationTokens, cutoffDate, tokenTab, defaultProfileId]);

  const dailyTokenDataNew = React.useMemo(() => {
    const map = new Map<string, { input: number; output: number; cacheRead: number }>();
    for (const day of usageStats?.daily ?? []) {
      if (day.date < cutoffDate) continue;
      if (tokenTab !== "all" && (profileIdByName.get(day.profile_name) ?? defaultProfileId) !== tokenTab) continue;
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
  }, [usageStats, cutoffDate, tokenTab, profileIdByName, defaultProfileId]);

  const dailyTokenData = tokenVersion === "new" ? dailyTokenDataNew : dailyTokenDataOld;

  function kindLabel(entry: Activity): string {
    if (entry.kind === "tool_use") return entry.tool ?? "tool_use";
    if (entry.kind === "tool_result") return "tool_result";
    return entry.kind;
  }

  function workerBg(worker: string): string {
    if (worker === "planner") return "bg-violet-500/10 text-violet-400 border-violet-500/20";
    if (worker === "mainagent") return "bg-cyan-500/10 text-cyan-400 border-cyan-500/20";
    return "bg-blue-500/10 text-blue-400 border-blue-500/20";
  }

  const tokenTotal = fmtTokens(displayedTokens.input + displayedTokens.output);
  const uncachedInput = displayedTokens.input - displayedTokens.cacheRead;
  const barTotal = displayedTokens.input + displayedTokens.output;
  const cacheHitRate =
    displayedTokens.input > 0 ? Math.round((displayedTokens.cacheRead / displayedTokens.input) * 100) : 0;

  return (
    <div className="flex flex-1 flex-col gap-4 pb-6">
      <div>
        <h1 className="text-lg font-semibold tracking-tight">Overview</h1>
        <p className="text-xs text-muted-foreground">System-wide status · live refresh</p>
      </div>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
        <Card className="gap-1">
          <CardHeader className="pb-0">
            <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
              <TargetIcon className="size-3" /> Active tasks
            </div>
            <div className="flex items-baseline gap-1.5">
              <span className="text-2xl font-semibold tabular-nums">{tasksByStatus.running ?? 0}</span>
              <span className="text-xs text-muted-foreground">/ {tasks.length}</span>
            </div>
          </CardHeader>
          <CardContent className="flex flex-wrap gap-x-2.5 gap-y-0.5 text-[10px]">
            {(tasksByStatus.running ?? 0) > 0 && (
              <span className="text-blue-400">Exploring {tasksByStatus.running}</span>
            )}
            {(tasksByStatus.paused ?? 0) > 0 && <span className="text-amber-400">Paused {tasksByStatus.paused}</span>}
            {(tasksByStatus.done ?? 0) > 0 && <span className="text-emerald-400">Completed {tasksByStatus.done}</span>}
            {tasks.length === 0 && <span className="text-muted-foreground">No tasks</span>}
          </CardContent>
        </Card>

        <Card className="gap-1">
          <CardHeader className="pb-0">
            <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
              <BugIcon className="size-3" /> Confirmed findings
            </div>
            <div className="text-2xl font-semibold tabular-nums">{findings.length}</div>
          </CardHeader>
          <CardContent className="flex flex-wrap gap-2.5 text-[10px]">
            <span className="text-rose-500">Critical {findingsBySeverity.critical}</span>
            <span className="text-red-400">High {findingsBySeverity.high}</span>
            <span className="text-amber-400">Medium {findingsBySeverity.medium}</span>
            <span className="text-slate-400">Low {findingsBySeverity.low}</span>
          </CardContent>
        </Card>

        <Card className="gap-1">
          <CardHeader className="pb-0">
            <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
              <NetworkIcon className="size-3" /> Asset nodes
            </div>
            <div className="text-2xl font-semibold tabular-nums">{totalAssets}</div>
          </CardHeader>
          <CardContent className="text-[10px] text-muted-foreground">Shared across tasks</CardContent>
        </Card>

        <Card className="gap-1">
          <CardHeader className="pb-0">
            <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
              <ActivityIcon className="size-3" /> Traffic exchanges
            </div>
            <div className="text-2xl font-semibold tabular-nums">{traffic.length}</div>
          </CardHeader>
          <CardContent className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
            {settings?.traffic_capture ? (
              <>
                <LiveDot />
                <span>Recording</span>
              </>
            ) : (
              <span>Capture is off</span>
            )}
          </CardContent>
        </Card>

        <Card className="gap-1">
          <CardHeader className="pb-0">
            <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
              <ZapIcon className="size-3" /> Token usage
            </div>
            <div className="text-2xl font-semibold tabular-nums">{tokenTotal || "-"}</div>
          </CardHeader>
          <CardContent className="text-[10px] text-muted-foreground">
            In {fmtTokens(displayedTokens.input)} (incl. cache {fmtTokens(displayedTokens.cacheRead)}) · Out{" "}
            {fmtTokens(displayedTokens.output)}
          </CardContent>
        </Card>
      </div>

      <Card className="p-4">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-xs font-semibold">
            <ZapIcon className="size-3.5 text-muted-foreground" />
            LLM token usage
            <div className="ml-1 flex gap-0.5 rounded-md border bg-muted/30 p-0.5">
              {(
                [
                  { value: "old", label: "Old" },
                  { value: "new", label: "New" },
                ] as const
              ).map(({ value, label }) => (
                <button
                  type="button"
                  key={value}
                  onClick={() => setTokenVersion(value)}
                  title={
                    value === "new"
                      ? "New: from the llm_usage metering ledger, exact per call and including aborted runs; only covers data since it was enabled"
                      : "Old: from activity stats (includes historical tasks); aborted runs are not counted and it cannot break down by model"
                  }
                  className={cn(
                    "rounded px-2 py-0.5 text-[9px] font-medium transition-colors",
                    tokenVersion === value
                      ? "bg-background text-foreground shadow-sm"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
            <span className="text-[10px] font-normal text-muted-foreground">
              {tokenVersion === "new" ? "llm_usage" : "activity"}
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() => setTokenTab("all")}
              className={cn(
                "rounded-md px-2.5 py-1 text-[10px] font-medium transition-colors",
                tokenTab === "all"
                  ? "bg-foreground text-background"
                  : "bg-muted/30 text-muted-foreground hover:text-foreground",
              )}
            >
              All
            </button>
            {llmProfiles.map((profile) => {
              const key = Number(profile.id);
              const hasData = tokenByProfile.has(key) || (profile.is_default && tokenByProfile.has(defaultProfileId));
              const resolvedKey = tokenByProfile.has(key) ? key : profile.is_default ? defaultProfileId : key;
              return (
                <button
                  type="button"
                  key={profile.id}
                  onClick={() => setTokenTab(resolvedKey)}
                  className={cn(
                    "flex items-center gap-1 rounded-md px-2.5 py-1 text-[10px] font-medium transition-colors",
                    tokenTab === resolvedKey
                      ? "bg-foreground text-background"
                      : "bg-muted/30 text-muted-foreground hover:text-foreground",
                    !hasData && "opacity-40",
                  )}
                >
                  {profile.name}
                  {profile.is_default && (
                    <span
                      className={cn(
                        "rounded px-1 py-0 text-[8px]",
                        tokenTab === resolvedKey
                          ? "bg-background/20 text-background"
                          : "bg-emerald-500/20 text-emerald-400",
                      )}
                    >
                      Default
                    </span>
                  )}
                </button>
              );
            })}
          </div>
        </div>

        <div className="grid grid-cols-1 gap-6 lg:grid-cols-[220px_1fr]">
          <div className="flex flex-col gap-4">
            <div>
              <div className="text-[10px] text-muted-foreground">Total (input+output)</div>
              <div className="mt-0.5 text-3xl font-bold tabular-nums tracking-tight">{tokenTotal || "-"}</div>
              <div className="mt-0.5 text-[10px] text-muted-foreground">{displayedTokens.taskCount} tasks</div>
            </div>

            <div className="space-y-3">
              {/* Input includes cache; the segments are non-overlapping and sum to the total. */}
              {[
                {
                  label: "Input (uncached)",
                  value: uncachedInput,
                  barColor: dailyTrendConfig.input.color,
                  text: "text-blue-400",
                },
                {
                  label: "Cache hits",
                  value: displayedTokens.cacheRead,
                  barColor: dailyTrendConfig.cacheRead.color,
                  text: "text-emerald-400",
                },
                {
                  label: "Output",
                  value: displayedTokens.output,
                  barColor: dailyTrendConfig.output.color,
                  text: "text-violet-400",
                },
              ].map(({ label, value, barColor, text }) => {
                const percent = barTotal > 0 ? (value / barTotal) * 100 : 0;
                return (
                  <div key={label}>
                    <div className="mb-1 flex items-center justify-between text-[10px]">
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

            <div className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2 text-[10px]">
              <span className="text-muted-foreground">Cache hit rate</span>
              <span
                className={cn("font-semibold tabular-nums", cacheHitRate > 50 ? "text-emerald-400" : "text-amber-400")}
              >
                {cacheHitRate}%
              </span>
            </div>
          </div>

          <div className="flex min-h-0 flex-col">
            <div className="mb-2 flex items-center justify-between">
              <div className="flex gap-3 text-[9px] text-muted-foreground">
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
              <div className="flex gap-0.5 rounded-md border bg-muted/30 p-0.5">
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
                    className={cn(
                      "rounded px-2.5 py-0.5 text-[9px] font-medium transition-colors",
                      tokenDays === days
                        ? "bg-background text-foreground shadow-sm"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>

            {dailyTokenData.length === 0 ? (
              <div
                className="flex flex-1 items-center justify-center rounded-lg border bg-muted/10 text-xs text-muted-foreground"
                style={{ minHeight: 180 }}
              >
                No data
              </div>
            ) : (
              <ChartContainer config={dailyTrendConfig} className="h-[200px] w-full">
                <BarChart data={dailyTokenData} margin={{ top: 4, right: 4, bottom: 0, left: 0 }} maxBarSize={40}>
                  <CartesianGrid vertical={false} />
                  <XAxis
                    dataKey="date"
                    tickLine={false}
                    axisLine={false}
                    tick={{ fontSize: 10 }}
                    tickMargin={6}
                    interval="preserveStartEnd"
                  />
                  <YAxis
                    tickFormatter={(value) => fmtTokens(Number(value))}
                    tickLine={false}
                    axisLine={false}
                    tick={{ fontSize: 10 }}
                    width={44}
                  />
                  <ChartTooltip
                    cursor={false}
                    content={
                      <ChartTooltipContent
                        indicator="line"
                        formatter={(value, name) => (
                          <div className="flex w-full items-center justify-between gap-4">
                            <span>
                              {(dailyTrendConfig as Record<string, { label: string }>)[String(name)]?.label ??
                                String(name)}
                            </span>
                            <span className="font-mono font-semibold tabular-nums">{fmtTokens(Number(value))}</span>
                          </div>
                        )}
                      />
                    }
                  />
                  <Bar dataKey="input" stackId="1" fill="var(--color-input)" radius={[0, 0, 0, 0]} />
                  <Bar dataKey="output" stackId="1" fill="var(--color-output)" radius={[0, 0, 0, 0]} />
                  <Bar dataKey="cacheRead" stackId="1" fill="var(--color-cacheRead)" radius={[4, 4, 0, 0]} />
                </BarChart>
              </ChartContainer>
            )}
          </div>
        </div>
      </Card>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
        <Card className="p-4">
          <div className="mb-3 flex items-center justify-between">
            <div className="flex items-center gap-1.5 text-xs font-semibold">
              <ActivityIcon className="size-3.5 text-muted-foreground" />
              Activity feed
            </div>
            <div className="flex items-center gap-2">
              <span className="text-[10px] text-muted-foreground">
                {activity.filter((entry) => entry.kind !== "usage").length} events
              </span>
              <Link
                href="/function/tasks"
                className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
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
                <span key={kind} className="rounded border bg-muted/20 px-1.5 py-0.5 text-[9px] text-muted-foreground">
                  {kind} <strong className="text-foreground/70">{count}</strong>
                </span>
              );
            })}
          </div>

          <div className="divide-y">
            {recentActivity.length === 0 ? (
              <div className="py-4 text-center text-xs text-muted-foreground">No activity records</div>
            ) : (
              recentActivity.map((entry) => (
                <div key={entry.seq} className="flex gap-2.5 py-2">
                  <span
                    className={cn(
                      "shrink-0 self-start rounded border px-1.5 py-0.5 font-mono text-[9px]",
                      workerBg(entry.worker),
                    )}
                  >
                    {entry.worker}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="text-[11px] font-medium">{kindLabel(entry)}</div>
                    <div className="mt-0.5 truncate text-[10px] text-muted-foreground">{entry.summary}</div>
                  </div>
                  <div className="shrink-0 text-right">
                    <Badge variant="outline" className="px-1.5 py-0 text-[9px] text-muted-foreground">
                      {entry.kind}
                    </Badge>
                    <div className="mt-0.5 text-[9px] tabular-nums text-muted-foreground">{fmtRel(entry.ts)}</div>
                  </div>
                </div>
              ))
            )}
          </div>
        </Card>

        <Card className="p-4">
          <div className="mb-3 flex items-center justify-between">
            <div className="flex items-center gap-1.5 text-xs font-semibold">
              <BugIcon className="size-3.5 text-muted-foreground" />
              Findings
            </div>
            <Link
              href="/function/findings"
              className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
            >
              All <ArrowUpRightIcon className="size-3" />
            </Link>
          </div>

          <div className="divide-y">
            {recentFindings.length === 0 ? (
              <div className="py-4 text-center text-xs text-muted-foreground">No findings</div>
            ) : (
              recentFindings.map((finding) => (
                <div key={finding.id} className="flex items-start gap-2 py-2">
                  <StatusBadge
                    domain="severity"
                    value={finding.severity}
                    className="mt-0.5 shrink-0 px-1.5 py-0 text-[10px]"
                  />
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-[11px] font-semibold">{finding.vulnclass}</span>
                      {finding.task_description && (
                        <span className="truncate text-[10px] text-muted-foreground">{finding.task_description}</span>
                      )}
                    </div>
                    <div className="mt-0.5 line-clamp-2 text-[10px] leading-snug text-muted-foreground">
                      {finding.summary}
                    </div>
                  </div>
                  <span className="shrink-0 text-[9px] tabular-nums text-muted-foreground">{fmtRel(finding.ts)}</span>
                </div>
              ))
            )}
          </div>
        </Card>
      </div>

      <Card className="overflow-hidden p-0">
        <div className="flex items-center justify-between border-b px-4 py-3">
          <div className="flex items-center gap-1.5 text-xs font-semibold">
            <ClockIcon className="size-3.5 text-muted-foreground" />
            Tasks
          </div>
          <div className="flex items-center gap-2">
            <span className="text-[10px] text-muted-foreground">{tasks.length} tasks</span>
            <Link
              href="/function/tasks"
              className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
            >
              All <ArrowUpRightIcon className="size-3" />
            </Link>
          </div>
        </div>
        <table className="w-full border-collapse text-xs">
          <thead>
            <tr className="border-b">
              {["Task", "Status", "Engine", "Goal progress", "In flight", "Last activity"].map((heading) => (
                <th
                  key={heading}
                  className="px-4 py-2 text-left text-[9px] font-semibold uppercase tracking-widest text-muted-foreground first:pl-4"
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
                  No tasks
                </td>
              </tr>
            ) : (
              sortedTasks.map((task) => {
                const goalsPercent = task.goals_total
                  ? Math.round(((task.goals_met ?? 0) / task.goals_total) * 100)
                  : null;
                return (
                  <tr key={task.id} className="border-b last:border-0 transition-colors hover:bg-muted/30">
                    <td className="max-w-xs px-4 py-3">
                      <Link href={`/function/tasks/detail?id=${task.id}`} className="group flex flex-col">
                        <span className="truncate font-medium group-hover:underline">{task.description}</span>
                        <span className="mt-0.5 truncate font-mono text-[10px] text-muted-foreground">{task.id}</span>
                      </Link>
                    </td>
                    <td className="px-4 py-3">
                      <StatusBadge domain="task" value={task.status} dot className="px-1.5 py-0 text-[10px]" />
                    </td>
                    <td className="px-4 py-3">
                      <StatusBadge
                        domain="engine"
                        value={task.engine_mode ?? "idle"}
                        className="px-1.5 py-0 text-[10px]"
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
        </table>
      </Card>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
        <Card className="p-4">
          <SectionTitle icon={NetworkIcon} sub="By type">
            Asset distribution
          </SectionTitle>

          {assetByType.length === 0 ? (
            <div className="py-6 text-center text-xs text-muted-foreground">No asset data</div>
          ) : (
            <div className="flex flex-col gap-2">
              {assetByType.map(([type, count]) => (
                <div key={type} className="flex items-center gap-2 text-xs">
                  <span className="w-8 shrink-0 text-right text-[10px] text-muted-foreground">
                    {ASSET_TYPE_LABELS[type] ?? type}
                  </span>
                  <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
                    <div
                      className={cn("h-full rounded-full", ASSET_COLORS[type] ?? "bg-slate-400")}
                      style={{ width: `${(count / assetMax) * 100}%` }}
                    />
                  </div>
                  <span className="w-4 text-right tabular-nums">{count}</span>
                </div>
              ))}
            </div>
          )}

          <div className="mt-3 border-t pt-3 text-[10px] text-muted-foreground">{totalAssets} nodes in total</div>
        </Card>

        <Card className="p-4">
          <SectionTitle icon={ActivityIcon} sub={`${traffic.length} requests`}>
            Traffic status codes
          </SectionTitle>

          {trafficByCodes.length === 0 ? (
            <div className="py-6 text-center text-xs text-muted-foreground">No traffic data</div>
          ) : (
            <>
              <div className="mb-3 flex items-end gap-2" style={{ height: 52 }}>
                {trafficByCodes.map(({ code, count }) => (
                  <div key={code} className="flex flex-1 flex-col items-center gap-1">
                    <span className="text-[9px] tabular-nums text-muted-foreground">{count}</span>
                    <div
                      className={cn("w-full min-h-1 rounded-sm", statusBg(code), "opacity-80")}
                      style={{ height: Math.max(4, (count / trafficMax) * 36) }}
                    />
                    <span className={cn("text-[9px] font-mono", statusColor(code))}>{code}</span>
                  </div>
                ))}
              </div>

              <div className="border-t pt-2.5">
                <div className="mb-1.5 text-[10px] text-muted-foreground">Recent requests</div>
                <div className="flex flex-col gap-1.5">
                  {recentTraffic.map((exchange) => (
                    <div key={exchange.id} className="flex items-center gap-1.5 text-[10px]">
                      <span
                        className={cn(
                          "shrink-0 rounded border px-1 py-0 font-mono text-[9px]",
                          exchange.method === "GET"
                            ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-400"
                            : "border-blue-500/30 bg-blue-500/10 text-blue-400",
                        )}
                      >
                        {exchange.method}
                      </span>
                      <span className="min-w-0 flex-1 truncate text-muted-foreground">
                        {exchange.host}
                        {exchange.url.replace(/^https?:\/\/[^/]+/, "").substring(0, 30)}
                      </span>
                      <span className={cn("shrink-0 font-mono text-[9px]", statusColor(exchange.status))}>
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
              <div className="text-[10px] text-muted-foreground">LLM config</div>
              <Badge
                variant="outline"
                className={cn(
                  "text-[10px]",
                  stats?.llm_configured
                    ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-400"
                    : "border-red-500/30 bg-red-500/10 text-red-400",
                )}
              >
                {stats?.llm_configured ? "Configured" : "Not configured"}
              </Badge>
            </div>

            <div className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2">
              <div className="text-[10px] text-muted-foreground">Traffic capture</div>
              <Badge
                variant="outline"
                className={cn(
                  "text-[10px]",
                  settings?.traffic_capture
                    ? "border-violet-500/30 bg-violet-500/10 text-violet-400"
                    : "text-muted-foreground",
                )}
              >
                {settings?.traffic_capture ? "On" : "Off"}
              </Badge>
            </div>

            {activeProfile && (
              <div className="flex items-center justify-between rounded-lg border bg-muted/20 px-3 py-2">
                <div className="text-[10px] text-muted-foreground">Active model</div>
                <span className="font-mono text-[10px]">{activeProfile.model}</span>
              </div>
            )}
          </div>

          {pendingCount > 0 && (
            <div className="mt-3">
              <div className="mb-1.5 text-[10px] font-medium text-amber-400">Pending approvals ({pendingCount})</div>
              <div className="flex flex-col gap-1.5">
                {pending.slice(0, 3).map((item) => (
                  <Link
                    key={item.id}
                    href="/system/intercept/approvals"
                    className="flex items-center justify-between rounded-lg border border-amber-500/20 bg-amber-500/5 px-2.5 py-2 hover:bg-amber-500/10"
                  >
                    <div className="min-w-0">
                      <div className="text-[10px] font-medium">{item.tool_name}</div>
                      <div className="text-[9px] text-muted-foreground">{item.agent_name}</div>
                    </div>
                    <ArrowUpRightIcon className="size-3 shrink-0 text-amber-400" />
                  </Link>
                ))}
                {pendingCount > 3 && (
                  <Link
                    href="/system/intercept/approvals"
                    className="text-center text-[10px] text-muted-foreground hover:text-foreground"
                  >
                    {pendingCount - 3} more…
                  </Link>
                )}
              </div>
            </div>
          )}

          {pendingCount === 0 && (
            <div className="mt-3 rounded-lg border bg-muted/10 px-3 py-3 text-center text-[10px] text-muted-foreground">
              <ShieldCheckIcon className="mx-auto mb-1 size-4 text-emerald-500/50" />
              No pending interception approvals
            </div>
          )}
        </Card>
      </div>
    </div>
  );
}
