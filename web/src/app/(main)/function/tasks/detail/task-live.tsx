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

const EMPTY_PENDING: InterceptApprovalRow[] = [];
const EMPTY_QUESTIONS: OperatorQuestion[] = [];

function sameSnapshotValue(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true;
  if (typeof left !== typeof right || left === null || right === null || typeof left !== "object") return false;
  if (Array.isArray(left)) {
    if (!Array.isArray(right) || left.length !== right.length) return false;
    for (let index = 0; index < left.length; index++) {
      if (!sameSnapshotValue(left[index], right[index])) return false;
    }
    return true;
  }
  if (Array.isArray(right)) return false;
  const leftObj = left as Record<string, unknown>;
  const rightObj = right as Record<string, unknown>;
  const leftKeys = Object.keys(leftObj);
  const rightKeys = Object.keys(rightObj);
  if (leftKeys.length !== rightKeys.length) return false;
  for (const key of leftKeys) {
    if (!Object.hasOwn(rightObj, key)) return false;
    if (!sameSnapshotValue(leftObj[key], rightObj[key])) return false;
  }
  return true;
}

function settle<T>(
  old: Snapshot<T>,
  result: PromiseSettledResult<T>,
  updatedAt: number,
  lastSuccessAt?: number,
): Snapshot<T> {
  if (result.status === "fulfilled") {
    if (!old.error && old.data !== undefined && sameSnapshotValue(old.data, result.value)) {
      return old;
    }
    return { data: result.value, updatedAt };
  }
  const base =
    lastSuccessAt !== undefined && old.updatedAt !== lastSuccessAt ? { ...old, updatedAt: lastSuccessAt } : old;
  const next = failed(base, result.reason);
  if (
    old.error &&
    next.error &&
    old.error.missing === next.error.missing &&
    old.error.message === next.error.message &&
    old.data === next.data &&
    old.updatedAt === next.updatedAt
  ) {
    return old;
  }
  return next;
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
  const lastSuccessRef = React.useRef<{
    task?: number;
    stats?: number;
    intercept?: number;
    questions?: number;
  }>({});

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
        if (task.status === "fulfilled") lastSuccessRef.current.task = now;
        if (stats.status === "fulfilled") lastSuccessRef.current.stats = now;
        if (intercept.status === "fulfilled") lastSuccessRef.current.intercept = now;
        if (hasQuestionsApi && questions.status === "fulfilled") lastSuccessRef.current.questions = now;
        setData((old) => {
          const nextTask = settle(old.task, task, now, lastSuccessRef.current.task);
          const nextStats = settle(old.stats, stats, now, lastSuccessRef.current.stats);
          const nextIntercept = settle(old.intercept, intercept, now, lastSuccessRef.current.intercept);
          const nextQuestions = hasQuestionsApi
            ? settle(old.questions, questions, now, lastSuccessRef.current.questions)
            : old.questions;
          if (
            nextTask === old.task &&
            nextStats === old.stats &&
            nextIntercept === old.intercept &&
            nextQuestions === old.questions
          ) {
            return old;
          }
          return {
            task: nextTask,
            stats: nextStats,
            intercept: nextIntercept,
            questions: nextQuestions,
          };
        });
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
        const nextList = result.questions ?? EMPTY_QUESTIONS;
        const now = Date.now();
        lastSuccessRef.current.questions = now;
        setData((old) => {
          if (
            !old.questions.error &&
            old.questions.data !== undefined &&
            sameSnapshotValue(old.questions.data, nextList)
          ) {
            return old;
          }
          return {
            ...old,
            questions: { data: nextList, updatedAt: now },
          };
        });
      })
      .catch(() => {
        // Keep the last known snapshot; the periodic poll retries automatically.
      });
  }, [id]);

  const base = data.task.data;
  const stats = data.stats.data;
  const active = data.stats.error ? undefined : stats?.active_task;
  const hasActive = Boolean(active);
  const inFlight = active?.in_flight;
  const goalsTotal = active?.goals_total;
  const goalsMet = active?.goals_met;
  const engineMode = active ? (stats?.engine_mode ?? active.engine_mode) : undefined;
  const paused = active?.paused;

  const task = React.useMemo<Task | undefined>(() => {
    if (!base) return undefined;
    if (!hasActive) return base;
    if (
      base.in_flight === inFlight &&
      base.goals_total === goalsTotal &&
      base.goals_met === goalsMet &&
      base.engine_mode === engineMode &&
      base.paused === paused
    ) {
      return base;
    }
    return {
      ...base,
      in_flight: inFlight,
      goals_total: goalsTotal,
      goals_met: goalsMet,
      engine_mode: engineMode,
      paused,
    };
  }, [base, hasActive, inFlight, goalsTotal, goalsMet, engineMode, paused]);

  const pending = React.useMemo(() => {
    const rows = data.intercept.data;
    if (!rows?.length) return EMPTY_PENDING;
    const filtered = rows.filter((row) => row.status === "pending");
    return filtered.length ? filtered : EMPTY_PENDING;
  }, [data.intercept.data]);

  const questions = React.useMemo(() => data.questions.data ?? EMPTY_QUESTIONS, [data.questions.data]);

  const contextValue = React.useMemo<LiveTask | null>(() => {
    if (!task) return null;
    return {
      task,
      stats,
      pending,
      questions,
      pollInterval,
      sseConnected,
      reportSseConnection,
      refreshQuestions,
      retry: retryCore,
    };
  }, [task, stats, pending, questions, pollInterval, sseConnected, reportSseConnection, refreshQuestions, retryCore]);

  if (!contextValue)
    return (
      <div className="p-4">
        <Link className="text-sm underline" href="/function/tasks">
          Back to tasks
        </Link>
        <ReadStatus label={`Task ${id}`} resource={{ ...data.task, retry: retryCore, loading: !data.task.error }} />
      </div>
    );
  return (
    <LiveContext.Provider value={contextValue}>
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
