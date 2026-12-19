// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";

import { api } from "@/lib/api";
import type { InterceptApprovalRow, Stats, Task } from "@/lib/types";

import { failed, ReadStatus, type Snapshot, usePoll } from "./resource";

type LiveData = {
  task: Snapshot<Task>;
  stats: Snapshot<Stats>;
  intercept: Snapshot<InterceptApprovalRow[]>;
};

type LiveTask = {
  task: Task;
  stats?: Stats;
  pending: InterceptApprovalRow[];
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

export function TaskLiveProvider({ id, children }: { id: string; children: React.ReactNode }) {
  const [data, setData] = React.useState<LiveData>({ task: {}, stats: {}, intercept: {} });
  const retry = usePoll(
    id,
    async (signal) => {
      const [task, stats, intercept] = await Promise.allSettled([api.task(id), api.stats(id), api.interceptTask(id)]);
      const now = Date.now();
      if (!signal.aborted)
        setData((old) => ({
          task: settle(old.task, task, now),
          stats: settle(old.stats, stats, now),
          intercept: settle(old.intercept, intercept, now),
        }));
      return task.status === "fulfilled" && stats.status === "fulfilled" && intercept.status === "fulfilled";
    },
    5000,
  );

  const base = data.task.data;
  const stats = data.stats.data;
  const active = data.stats.error ? undefined : stats?.active_task;
  const pending = React.useMemo(
    () => data.intercept.data?.filter((row) => row.status === "pending") ?? [],
    [data.intercept.data],
  );
  if (!base)
    return (
      <div className="p-4">
        <Link className="text-sm underline" href="/function/tasks">
          Back to tasks
        </Link>
        <ReadStatus label={`Task ${id}`} resource={{ ...data.task, retry, loading: !data.task.error }} />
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
    <LiveContext.Provider value={{ task, stats, pending, retry }}>
      <div className="flex h-[100dvh] min-h-0 w-full flex-col overflow-hidden bg-background">
        {(data.task.error || data.stats.error || data.intercept.error) && (
          <div className="shrink-0 border-b bg-amber-500/10 px-4 py-1 text-amber-950 dark:text-amber-200">
            <ReadStatus label={`Task ${id}`} resource={{ ...data.task, retry }} />
            <ReadStatus label="task statistics" resource={{ ...data.stats, retry }} />
            <ReadStatus label="interception requests" resource={{ ...data.intercept, retry }} />
          </div>
        )}
        <div className="flex min-h-0 flex-1 overflow-hidden">{children}</div>
      </div>
    </LiveContext.Provider>
  );
}
