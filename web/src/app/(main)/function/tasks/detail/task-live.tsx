// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";

import { api } from "@/lib/api";
import type { InterceptApprovalRow, OperatorQuestion, Stats, Task } from "@/lib/types";

import { failed, ReadStatus, type Snapshot, usePoll } from "./resource";

const FALLBACK_POLL_MS = 5000;
const SSE_ACTIVE_POLL_MS = 15_000;
const SSE_IDLE_POLL_MS = 30_000;

type SseSource = "activity" | "inspector";

type LiveData = {
  task: Snapshot<Task>;
  stats: Snapshot<Stats>;
  intercept: Snapshot<InterceptApprovalRow[]>;
  questions: Snapshot<OperatorQuestion[]>;
};

type LiveTask = {
  task: Task;
  stats?: Stats;
  pending: InterceptApprovalRow[];
  questions: OperatorQuestion[];
  pollInterval: number;
  sseConnected: boolean;
  reportSseConnection: (source: SseSource, connected: boolean) => void;
  refreshQuestions: () => void;
  retry: () => void;
};

const LiveContext = React.createContext<LiveTask | null>(null);

export function useLiveTask() {
  const value = React.useContext(LiveContext);
  if (!value) throw new Error("Missing task provider");
  return value;
}

function settle<T>(old: Snapshot<T>, result: PromiseSettledResult<T>, updatedAt: number): Snapshot<T> {
  return result.status === "fulfilled" ? { data: result.value, updatedAt } : failed(old, result.reason);
}

function isTaskActive(task: Task | undefined): boolean {
  if (!task) return true;
  if (task.paused || task.status === "paused") return false;
  return task.status === "running" || task.status === "queued" || task.status === "created" || Boolean(task.active);
}

export function TaskLiveProvider({ id, children }: { id: string; children: React.ReactNode }) {
  const [data, setData] = React.useState<LiveData>({ task: {}, stats: {}, intercept: {}, questions: {} });
  const [sseSources, setSseSources] = React.useState<{ activity: boolean; inspector: boolean }>({
    activity: false,
    inspector: false,
  });
  const hasLoadedRef = React.useRef(false);

  const reportSseConnection = React.useCallback((source: SseSource, connected: boolean) => {
    setSseSources((current) => (current[source] === connected ? current : { ...current, [source]: connected }));
  }, []);

  const sseConnected = sseSources.activity || sseSources.inspector;
  const activeTaskState = isTaskActive(data.task.data);
  const pollInterval = sseConnected ? (activeTaskState ? SSE_ACTIVE_POLL_MS : SSE_IDLE_POLL_MS) : FALLBACK_POLL_MS;
  // Delay interval switches after initial load so SSE handoff never triggers a duplicate burst fetch.
  const initialDelay = hasLoadedRef.current ? pollInterval : 0;

  const retryCore = usePoll(
    id,
    async (signal) => {
      const hasQuestionsApi = typeof api.operatorQuestions === "function";
      const [task, stats, intercept, questions] = await Promise.allSettled([
        api.task(id),
        api.stats(id),
        api.interceptTask(id),
        hasQuestionsApi
          ? api.operatorQuestions("tasks", id, signal).then((result) => result.questions ?? [])
          : Promise.resolve<OperatorQuestion[]>([]),
      ]);
      const now = Date.now();
      if (!signal.aborted) {
        hasLoadedRef.current = true;
        setData((old) => ({
          task: settle(old.task, task, now),
          stats: settle(old.stats, stats, now),
          intercept: settle(old.intercept, intercept, now),
          questions: hasQuestionsApi ? settle(old.questions, questions, now) : old.questions,
        }));
      }
      return task.status === "fulfilled" && stats.status === "fulfilled" && intercept.status === "fulfilled";
    },
    pollInterval,
    initialDelay,
  );

  const refreshQuestions = React.useCallback(() => {
    if (typeof api.operatorQuestions !== "function") return;
    void api
      .operatorQuestions("tasks", id)
      .then((result) => {
        setData((old) => ({
          ...old,
          questions: { data: result.questions ?? [], updatedAt: Date.now() },
        }));
      })
      .catch(() => {
        // Keep the last known snapshot; the periodic poll retries automatically.
      });
  }, [id]);

  const base = data.task.data;
  const stats = data.stats.data;
  const active = data.stats.error ? undefined : stats?.active_task;
  const pending = React.useMemo(
    () => data.intercept.data?.filter((row) => row.status === "pending") ?? [],
    [data.intercept.data],
  );
  const questions = React.useMemo(() => data.questions.data ?? [], [data.questions.data]);

  if (!base)
    return (
      <div className="p-4">
        <Link className="text-sm underline" href="/function/tasks">
          Back to tasks
        </Link>
        <ReadStatus label={`Task ${id}`} resource={{ ...data.task, retry: retryCore, loading: !data.task.error }} />
      </div>
    );
  const task = active
    ? {
        ...base,
        in_flight: active.in_flight,
        goals_total: active.goals_total,
        goals_met: active.goals_met,
        engine_mode: stats?.engine_mode ?? active.engine_mode,
        paused: active.paused,
      }
    : base;
  return (
    <LiveContext.Provider
      value={{
        task,
        stats,
        pending,
        questions,
        pollInterval,
        sseConnected,
        reportSseConnection,
        refreshQuestions,
        retry: retryCore,
      }}
    >
      <div className="flex h-[100dvh] min-h-0 w-full flex-col overflow-hidden bg-background">
        {(data.task.error || data.stats.error || data.intercept.error) && (
          <div className="shrink-0 border-b bg-amber-500/10 px-4 py-1 text-amber-950 dark:text-amber-200">
            <ReadStatus label={`Task ${id}`} resource={{ ...data.task, retry: retryCore }} />
            <ReadStatus label="task statistics" resource={{ ...data.stats, retry: retryCore }} />
            <ReadStatus label="interception requests" resource={{ ...data.intercept, retry: retryCore }} />
          </div>
        )}
        <div className="flex min-h-0 flex-1 overflow-hidden">{children}</div>
      </div>
    </LiveContext.Provider>
  );
}
