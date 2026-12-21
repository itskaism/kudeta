// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { AlertTriangleIcon, CoinsIcon, SlidersHorizontalIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Progress } from "@/components/ui/progress";
import { api } from "@/lib/api";
import type { TaskBudgetUsage } from "@/lib/types";

import { usePoll } from "../resource";

const BUDGET_POLL_MS = 5000;

function formatUsd(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return "$0.00";
  const maximumFractionDigits = value < 0.01 ? 4 : 2;
  return new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits,
  }).format(value);
}

function formatCompactTokens(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return "0";
  if (value >= 1_000_000) {
    const millions = value / 1_000_000;
    return `${millions.toFixed(millions >= 10 ? 0 : 1)}M`;
  }
  if (value >= 1_000) {
    const thousands = value / 1_000;
    return `${thousands.toFixed(thousands >= 10 ? 0 : 1)}k`;
  }
  return String(Math.round(value));
}

function formatCacheHitRate(rate: number): string {
  if (!Number.isFinite(rate) || rate <= 0) return "0%";
  const clamped = Math.max(0, Math.min(1, rate));
  return `${Math.round(clamped * 100)}%`;
}

function usagePercent(used: number, limit: number): number {
  if (!Number.isFinite(limit) || limit <= 0 || !Number.isFinite(used) || used <= 0) return 0;
  return Math.min(100, Math.round((used / limit) * 100));
}

export function TaskBudgetCard({
  taskId,
  active = true,
  liveUsage,
  liveStreaming = false,
}: {
  taskId: string;
  active?: boolean;
  liveUsage?: TaskBudgetUsage | null;
  liveStreaming?: boolean;
}) {
  const [usage, setUsage] = React.useState<TaskBudgetUsage | null>(() => liveUsage ?? null);
  const [loading, setLoading] = React.useState(!liveUsage);
  const [error, setError] = React.useState<string | null>(null);
  const [editing, setEditing] = React.useState(false);
  const [maxCostInput, setMaxCostInput] = React.useState("0");
  const [maxTokensInput, setMaxTokensInput] = React.useState("0");
  const [formError, setFormError] = React.useState<string | null>(null);
  const [saving, setSaving] = React.useState(false);

  const requestSeqRef = React.useRef(0);
  const hasLoadedRef = React.useRef(Boolean(liveUsage));
  const costInputId = React.useId();
  const tokensInputId = React.useId();

  React.useEffect(() => {
    if (!liveUsage) return;
    hasLoadedRef.current = true;
    setUsage(liveUsage);
    setLoading(false);
    setError(null);
  }, [liveUsage]);

  const fetchBudget = React.useCallback(
    async (signal?: AbortSignal): Promise<boolean> => {
      const seq = ++requestSeqRef.current;
      if (!hasLoadedRef.current) setLoading(true);
      try {
        const next = await api.taskBudget(taskId);
        if (signal?.aborted || seq !== requestSeqRef.current) return false;
        hasLoadedRef.current = true;
        setUsage(next);
        setError(null);
        return true;
      } catch (reason) {
        if (signal?.aborted || seq !== requestSeqRef.current) return false;
        const detail = reason instanceof Error && reason.message ? reason.message : "Could not load task budget.";
        setError(detail);
        return false;
      } finally {
        if (!signal?.aborted && seq === requestSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [taskId],
  );

  // Reset local editor state when switching tasks.
  // biome-ignore lint/correctness/useExhaustiveDependencies: reset only on taskId change.
  React.useEffect(() => {
    requestSeqRef.current += 1;
    hasLoadedRef.current = Boolean(liveUsage);
    setUsage(liveUsage ?? null);
    setLoading(!liveUsage);
    setError(null);
    setEditing(false);
    setFormError(null);
  }, [taskId]);

  // Poll while the task is active unless a live SSE stream is actively pushing budget updates.
  const pollKey = liveStreaming ? null : taskId;
  const pollInterval = active ? BUDGET_POLL_MS : 0;
  const retryPoll = usePoll(pollKey, fetchBudget, pollInterval);

  const loadBudget = React.useCallback(() => {
    if (pollKey) {
      retryPoll();
      return;
    }
    void fetchBudget();
  }, [fetchBudget, pollKey, retryPoll]);

  function openEditor() {
    if (!usage) return;
    setMaxCostInput(String(usage.max_cost_usd));
    setMaxTokensInput(String(usage.max_total_tokens));
    setFormError(null);
    setEditing(true);
  }

  function closeEditor() {
    setEditing(false);
    setFormError(null);
  }

  async function handleSave(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving) return;

    const rawCost = maxCostInput.trim();
    const rawTokens = maxTokensInput.trim();
    const parsedCost = rawCost === "" ? Number.NaN : Number(rawCost);
    const parsedTokens = rawTokens === "" ? Number.NaN : Number(rawTokens);

    if (!Number.isFinite(parsedCost) || parsedCost < 0) {
      setFormError("Max spend (USD) must be 0 or a positive number.");
      return;
    }
    if (!Number.isFinite(parsedTokens) || parsedTokens < 0 || !Number.isInteger(parsedTokens)) {
      setFormError("Max total tokens must be 0 or a whole positive number.");
      return;
    }

    setSaving(true);
    setFormError(null);
    try {
      const updated = await api.updateTaskBudget(taskId, {
        max_cost_usd: parsedCost,
        max_total_tokens: parsedTokens,
      });
      setUsage(updated);
      setEditing(false);
      toast.success("Task budget limits updated");
    } catch (reason) {
      const message = reason instanceof Error && reason.message ? reason.message : "Could not save task budget limits.";
      setFormError(message);
      toast.error(message);
    } finally {
      setSaving(false);
    }
  }

  // Under inclusive-input accounting, cache_read and cache_write are subsets of
  // input_tokens, so non-cached input is the remainder clamped at zero.
  const cachedReadTokens = usage ? Math.max(usage.cache_read_tokens, 0) : 0;
  const cacheWriteTokens = usage ? Math.max(usage.cache_write_tokens, 0) : 0;
  const nonCachedInputTokens = usage
    ? Math.max(usage.input_tokens - usage.cache_read_tokens - usage.cache_write_tokens, 0)
    : 0;
  const outputTokens = usage ? Math.max(usage.output_tokens, 0) : 0;
  let totalTokens = 0;
  if (usage) {
    totalTokens =
      usage.total_tokens > 0
        ? usage.total_tokens
        : Math.max(usage.input_tokens, cachedReadTokens + cacheWriteTokens) + outputTokens;
  }

  return (
    <Card>
      <CardHeader>
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <CardTitle className="flex items-center gap-2 text-base">
            <CoinsIcon className="size-4 shrink-0 text-primary" />
            Task budget & cache
          </CardTitle>
          {usage?.exceeded && (
            <Badge
              variant="outline"
              className="border-red-500/40 bg-red-500/10 text-red-700 dark:border-red-400/40 dark:bg-red-950/50 dark:text-red-300"
            >
              <AlertTriangleIcon className="size-3 shrink-0" />
              Budget limit reached, session paused
            </Badge>
          )}
        </div>
        <CardDescription>
          Estimated spend, total token volume, and prompt cache reuse for this task
          {usage?.profile_name ? ` (${usage.profile_name})` : ""}.
        </CardDescription>
        {usage && (
          <CardAction>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-11 sm:min-h-9"
              aria-expanded={editing}
              onClick={() => (editing ? closeEditor() : openEditor())}
            >
              <SlidersHorizontalIcon className="size-3.5" />
              {editing ? "Close limits" : "Edit limits"}
            </Button>
          </CardAction>
        )}
      </CardHeader>

      <CardContent className="flex flex-col gap-4">
        {loading && !usage && (
          <p role="status" className="text-muted-foreground text-sm">
            Loading task budget...
          </p>
        )}

        {!loading && error && !usage && (
          <div role="alert" className="flex flex-wrap items-center gap-3 text-sm">
            <span className="min-w-0 break-words text-destructive">Could not load task budget: {error}</span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-11 sm:min-h-9"
              onClick={() => void loadBudget()}
            >
              Retry
            </Button>
          </div>
        )}

        {usage && (
          <>
            {error && (
              <div role="alert" className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2 text-xs">
                <span className="min-w-0 break-words text-destructive">Could not refresh budget: {error}</span>
                <Button type="button" variant="outline" size="sm" onClick={() => void loadBudget()}>
                  Retry
                </Button>
              </div>
            )}

            <div className="grid grid-cols-1 gap-3 @xl:grid-cols-3">
              <div className="flex min-w-0 flex-col gap-1.5 rounded-md border bg-background p-3">
                <span className="font-medium text-muted-foreground text-xs">Estimated spend</span>
                <span className="font-semibold text-2xl tabular-nums">{formatUsd(usage.spend_usd)}</span>
                {usage.max_cost_usd > 0 ? (
                  <div className="flex flex-col gap-1">
                    <span
                      className={`text-xs tabular-nums ${
                        usage.cost_exceeded ? "font-medium text-red-700 dark:text-red-300" : "text-muted-foreground"
                      }`}
                    >
                      Limit: {formatUsd(usage.max_cost_usd)} ({usagePercent(usage.spend_usd, usage.max_cost_usd)}%)
                    </span>
                    <Progress
                      value={usagePercent(usage.spend_usd, usage.max_cost_usd)}
                      aria-label="Estimated spend limit usage"
                      className={usage.cost_exceeded ? "[&_[data-slot=progress-indicator]]:bg-destructive" : undefined}
                    />
                  </div>
                ) : (
                  <span className="text-muted-foreground text-xs">No spend limit configured</span>
                )}
              </div>

              <div className="flex min-w-0 flex-col gap-1.5 rounded-md border bg-background p-3">
                <span className="font-medium text-muted-foreground text-xs">Tokens used</span>
                <span className="font-semibold text-2xl tabular-nums">{formatCompactTokens(totalTokens)}</span>
                <span className="text-muted-foreground text-xs tabular-nums">
                  Non-cached {formatCompactTokens(nonCachedInputTokens)} / Cached{" "}
                  {formatCompactTokens(cachedReadTokens)} / Out {formatCompactTokens(outputTokens)}
                </span>
                {usage.max_total_tokens > 0 ? (
                  <div className="flex flex-col gap-1">
                    <span
                      className={`text-xs tabular-nums ${
                        usage.tokens_exceeded ? "font-medium text-red-700 dark:text-red-300" : "text-muted-foreground"
                      }`}
                    >
                      Limit: {formatCompactTokens(usage.max_total_tokens)} (
                      {usagePercent(totalTokens, usage.max_total_tokens)}%)
                    </span>
                    <Progress
                      value={usagePercent(totalTokens, usage.max_total_tokens)}
                      aria-label="Token limit usage"
                      className={
                        usage.tokens_exceeded ? "[&_[data-slot=progress-indicator]]:bg-destructive" : undefined
                      }
                    />
                  </div>
                ) : (
                  <span className="text-muted-foreground text-xs">No token limit configured</span>
                )}
              </div>

              <div className="flex min-w-0 flex-col gap-1.5 rounded-md border bg-background p-3">
                <span className="font-medium text-muted-foreground text-xs">Prompt cache hit rate</span>
                <span className="font-semibold text-2xl tabular-nums">{formatCacheHitRate(usage.cache_hit_rate)}</span>
                {usage.input_tokens > 0 ? (
                  <div className="flex flex-col gap-0.5 text-muted-foreground text-xs tabular-nums">
                    <span>
                      Cached read {formatCompactTokens(cachedReadTokens)} / Non-cached in{" "}
                      {formatCompactTokens(nonCachedInputTokens)}
                    </span>
                    {cacheWriteTokens > 0 && <span>Cache write {formatCompactTokens(cacheWriteTokens)}</span>}
                  </div>
                ) : (
                  <span className="text-muted-foreground text-xs">No prompt input tokens recorded yet</span>
                )}
              </div>
            </div>

            {editing && (
              <form
                onSubmit={(event) => void handleSave(event)}
                noValidate
                className="flex flex-col gap-3 rounded-md border bg-muted/30 p-3"
              >
                <div className="grid grid-cols-1 gap-3 @md:grid-cols-2">
                  <div className="flex flex-col gap-1.5">
                    <label htmlFor={costInputId} className="font-medium text-xs">
                      Max spend (USD)
                    </label>
                    <Input
                      id={costInputId}
                      type="number"
                      inputMode="decimal"
                      min="0"
                      step="0.01"
                      value={maxCostInput}
                      onChange={(event) => setMaxCostInput(event.target.value)}
                      disabled={saving}
                      className="tabular-nums"
                    />
                    <span className="text-muted-foreground text-xs">Enter 0 for no spend limit.</span>
                  </div>

                  <div className="flex flex-col gap-1.5">
                    <label htmlFor={tokensInputId} className="font-medium text-xs">
                      Max total tokens
                    </label>
                    <Input
                      id={tokensInputId}
                      type="number"
                      inputMode="numeric"
                      min="0"
                      step="1000"
                      value={maxTokensInput}
                      onChange={(event) => setMaxTokensInput(event.target.value)}
                      disabled={saving}
                      className="tabular-nums"
                    />
                    <span className="text-muted-foreground text-xs">Enter 0 for no token limit.</span>
                  </div>
                </div>

                {formError && (
                  <p role="alert" className="break-words text-destructive text-xs">
                    {formError}
                  </p>
                )}

                <div className="flex flex-wrap items-center gap-2">
                  <Button type="submit" size="sm" className="min-h-11 sm:min-h-9" disabled={saving}>
                    {saving ? "Saving limits..." : "Save limits"}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="min-h-11 sm:min-h-9"
                    disabled={saving}
                    onClick={closeEditor}
                  >
                    Cancel
                  </Button>
                </div>
              </form>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}
