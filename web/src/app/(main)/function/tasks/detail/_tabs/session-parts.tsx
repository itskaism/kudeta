// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import type * as React from "react";

import { Loader2Icon, ShieldAlertIcon, Trash2Icon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { taskAssetSourceLabel, taskAssetTypeLabel } from "@/lib/task-assets";
import type { IntentAsset, RuntimeReasoningEffort, Session } from "@/lib/types";
import { cn } from "@/lib/utils";

import { agentStateLabel, statusIcon, truncateWorkerAssetLabel } from "./sessions-model";

const stateTone: Record<string, string> = {
  running: "text-blue-700 dark:text-blue-300",
  queued: "text-muted-foreground",
  idle: "text-emerald-700 dark:text-emerald-400",
  paused: "text-amber-700 dark:text-amber-400",
  blocked: "text-red-700 dark:text-red-400",
  stopped: "text-muted-foreground",
};

export function EffortBadge({ effort }: { effort?: RuntimeReasoningEffort | "" }) {
  if (!effort) return null;
  return <span className="rounded border bg-card px-1 font-mono text-xs text-foreground">effort:{effort}</span>;
}

export function SessionItem({
  session,
  active,
  displayTitle,
  hasPending,
  unread,
  onClick,
  onCancel,
  controlling,
  deleted,
  parentName,
}: {
  session: Session;
  active: boolean;
  displayTitle: string;
  hasPending?: boolean;
  unread?: number;
  onClick: () => void;
  onCancel?: (event: React.MouseEvent<HTMLButtonElement>) => void;
  controlling?: boolean;
  deleted?: boolean;
  parentName?: string;
}) {
  const icon = deleted ? (
    <Trash2Icon className="text-destructive size-3.5" />
  ) : session.role === "worker" ? (
    statusIcon(session.status)
  ) : session.live ? (
    <Loader2Icon className="size-3.5 animate-spin text-blue-500" />
  ) : null;

  const cancellable =
    session.role === "worker" &&
    !session.inherited &&
    !deleted &&
    (session.status === "running" ||
      session.status === "paused" ||
      session.status === "pending" ||
      session.status === "queued");

  return (
    <div
      className={cn(
        "group/session flex w-full items-center rounded-md transition-colors",
        active ? "bg-accent text-accent-foreground" : "hover:bg-accent/50",
      )}
    >
      <button
        type="button"
        onClick={onClick}
        aria-current={active ? "true" : undefined}
        className="flex min-w-0 flex-1 items-center gap-1 px-2 py-1.5 text-left text-sm"
      >
        {icon ?? <span className="size-3.5 shrink-0" />}
        {session.intent_id && (
          <span className="bg-muted text-muted-foreground shrink-0 rounded px-1 py-0.5 font-mono text-[10px] tabular-nums">
            #{session.intent_id}
          </span>
        )}
        {session.inherited && session.source_task_id && (
          <Badge variant="outline" className="shrink-0">
            Source #{session.source_task_id}
          </Badge>
        )}
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className={cn("min-w-0 truncate text-sm font-medium", deleted && "text-muted-foreground line-through")}>
            {displayTitle}
          </span>
          {(Boolean(session.runtime) || session.runtime_missing) && (
            <span className="text-muted-foreground flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[10px] leading-tight">
              {session.runtime_missing ? (
                <span className="text-amber-700 dark:text-amber-400">No agent record</span>
              ) : session.runtime ? (
                <>
                  <span className={cn("font-medium", stateTone[session.runtime.state])}>
                    {agentStateLabel[session.runtime.state]}
                  </span>
                  <span className="font-mono tabular-nums">g{session.runtime.generation}</span>
                  <EffortBadge effort={session.runtime.reasoning_effort} />
                  <span className="font-mono tabular-nums">d{session.runtime.depth}</span>
                  {parentName && <span className="min-w-0 truncate">under {parentName}</span>}
                  {(session.runtime.message_summary.queued > 0 || session.runtime.message_summary.delivered > 0) && (
                    <span
                      className="inline-flex items-center gap-0.5 font-medium text-blue-700 dark:text-blue-300"
                      title={`${session.runtime.message_summary.queued} waiting for delivery, ${session.runtime.message_summary.delivered} delivered but not acknowledged`}
                    >
                      <span className="size-1 rounded-full bg-current" />
                      {session.runtime.message_summary.queued + session.runtime.message_summary.delivered} pending
                    </span>
                  )}
                  {session.runtime.message_summary.acknowledged > 0 && (
                    <span
                      title={`${session.runtime.message_summary.acknowledged} acknowledged after durable consumption`}
                    >
                      {session.runtime.message_summary.acknowledged} acked
                    </span>
                  )}
                </>
              ) : null}
            </span>
          )}
        </span>
        {deleted && (
          <Badge variant="outline" className="border-destructive/40 text-destructive shrink-0">
            Deleted
          </Badge>
        )}
        {hasPending && <ShieldAlertIcon className="size-3.5 shrink-0 text-amber-500" />}
        {!active && unread ? (
          <span className="inline-flex min-w-4 items-center justify-center rounded-full bg-blue-500/15 px-1 text-[10px] font-medium tabular-nums text-blue-700 dark:text-blue-300">
            {unread > 99 ? "99+" : unread}
          </span>
        ) : null}
        {session.live && (
          <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 text-[10px] font-medium text-blue-700 dark:text-blue-300">
            <span className="size-1 animate-pulse rounded-full bg-blue-500" />
            Live
          </span>
        )}
      </button>
      {cancellable && (
        <div className="flex shrink-0 items-center gap-0.5 pr-1 opacity-100 sm:opacity-0 sm:transition-opacity sm:group-focus-within/session:opacity-100 sm:group-hover/session:opacity-100">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            onClick={onCancel}
            disabled={controlling}
            title="Delete this intent (reason required; soft or hard delete)"
            aria-label="Delete this intent (reason required; soft or hard delete)"
            className="text-destructive hover:text-destructive"
          >
            <Trash2Icon />
          </Button>
        </div>
      )}
    </div>
  );
}

export function WorkerAssetBadge({ assets }: { assets: IntentAsset[] }) {
  const displayAssets = assets.filter(
    (asset) => asset.type === "root_domain" || asset.type === "subdomain" || asset.type === "ip",
  );
  if (displayAssets.length === 0) return null;

  const first = displayAssets[0];
  const firstRawLabel = first.label.trim() || `#${first.asset_id}`;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Badge variant="outline" className="max-w-60 shrink-0 font-normal" title={firstRawLabel}>
          <span className="truncate">Current assets: {truncateWorkerAssetLabel(firstRawLabel)}</span>
          {displayAssets.length > 1 && <span className="shrink-0 tabular-nums">+{displayAssets.length - 1}</span>}
        </Badge>
      </TooltipTrigger>
      <TooltipContent side="right" align="start" className="max-w-sm">
        <div className="flex flex-col gap-2">
          {displayAssets.map((asset) => (
            <div key={`${asset.intent_id}-${asset.asset_id}`} className="min-w-0">
              <div className="font-mono text-xs break-all">{asset.label.trim() || `#${asset.asset_id}`}</div>
              <div className="text-muted-foreground mt-0.5 text-xs">
                {taskAssetTypeLabel(asset.type)} · {taskAssetSourceLabel(asset.source)}
                {asset.inherited ? ` · from source task #${asset.source_task_id}` : ""}
              </div>
              <div className="mt-0.5 text-xs [overflow-wrap:anywhere]">{asset.source_summary}</div>
            </div>
          ))}
        </div>
      </TooltipContent>
    </Tooltip>
  );
}
