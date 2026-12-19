// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";

import { ArrowDownIcon, ArrowUpIcon, ArrowUpRightIcon, ChevronRightIcon } from "lucide-react";
import { toast } from "sonner";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent } from "@/components/ui/card";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger } from "@/components/ui/select";
import { api } from "@/lib/api";
import { useStoredSortPreference } from "@/lib/sort-preference";
import { statusMeta } from "@/lib/status";
import type { Finding, FindingStatus } from "@/lib/types";
import { cn } from "@/lib/utils";

import { ReadStatus, useResource } from "../resource";

type FindingSortField = "time";

const FINDING_SORT_FIELDS: readonly FindingSortField[] = ["time"];
const FINDING_SORT_PREFERENCE_KEY = "kudeta_task_findings_sort";
const POLL_MS = 3000;

const FINDING_STATUSES: FindingStatus[] = [
  "pending",
  "in_progress",
  "confirmed",
  "resolved",
  "fixed",
  "false_positive",
  "ignored",
  "duplicate",
  "risk_accepted",
];

function findingLabel(finding: Finding): string {
  return finding.name?.trim() || finding.vulnclass.trim() || "Uncategorized";
}

function FindingRow({
  finding,
  contextTaskId,
  onStatus,
}: {
  finding: Finding;
  contextTaskId: string;
  onStatus: (finding: Finding, next: FindingStatus) => void;
}) {
  const [open, setOpen] = React.useState(false);
  const canEditStatus = Boolean(finding.finding_id) && !finding.inherited;

  return (
    <div className="border-b last:border-b-0">
      <div className="flex w-full flex-col gap-2 px-3 py-3 text-sm hover:bg-accent/40 @md:px-4">
        <button
          type="button"
          onClick={() => setOpen((value) => !value)}
          aria-expanded={open}
          className="flex min-w-0 w-full items-start gap-2.5 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-sm"
        >
          <ChevronRightIcon
            className={cn("mt-0.5 size-4 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")}
          />
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <div className="flex min-w-0 flex-wrap items-center gap-1.5">
              <StatusBadge domain="severity" value={finding.severity} dot />
              <span className="min-w-0 break-words font-medium [overflow-wrap:anywhere]">{findingLabel(finding)}</span>
              {finding.inherited && finding.source_task_id && (
                <Badge variant="outline" className="shrink-0">
                  Source #{finding.source_task_id} · read-only
                </Badge>
              )}
            </div>
            {finding.summary && (
              <span className="line-clamp-2 break-words text-xs text-muted-foreground [overflow-wrap:anywhere]">
                {finding.summary}
              </span>
            )}
          </div>
        </button>

        <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 pl-6">
          {canEditStatus ? (
            <Select value={finding.status} onValueChange={(value) => onStatus(finding, value as FindingStatus)}>
              <SelectTrigger
                size="sm"
                className="h-7 w-auto shrink-0 border-none px-1 shadow-none focus-visible:ring-0"
              >
                <StatusBadge domain="finding" value={finding.status} dot />
              </SelectTrigger>
              <SelectContent position="popper" align="start">
                <SelectGroup>
                  {FINDING_STATUSES.map((status) => (
                    <SelectItem key={status} value={status}>
                      {statusMeta("finding", status).label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          ) : (
            <StatusBadge domain="finding" value={finding.status} dot />
          )}
          <Badge variant="outline" className="shrink-0">
            Traffic evidence {finding.traffic_count ?? 0}
          </Badge>
          {finding.assets && finding.assets.length > 0 && (
            <div className="flex min-w-0 flex-wrap items-center gap-1">
              {finding.assets.slice(0, 2).map((asset) => (
                <code
                  key={asset.id}
                  className="max-w-[11rem] truncate rounded bg-muted px-1.5 py-0.5 font-mono text-xs"
                  title={`${asset.type} · ${asset.label}`}
                >
                  {asset.label}
                </code>
              ))}
              {finding.assets.length > 2 && (
                <span className="text-xs text-muted-foreground">+{finding.assets.length - 2}</span>
              )}
            </div>
          )}
          <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
            {new Date(finding.ts).toLocaleString("en-US")}
          </span>
          {finding.finding_id && (
            <Link
              href={
                finding.inherited
                  ? `/function/findings/detail?id=${finding.finding_id}&context_task=${contextTaskId}`
                  : `/function/findings/detail?id=${finding.finding_id}`
              }
              className="text-muted-foreground hover:text-primary ml-auto inline-flex shrink-0 items-center gap-0.5 text-xs font-medium"
              title="View vulnerability details"
            >
              Details
              <ArrowUpRightIcon className="size-3" />
            </Link>
          )}
        </div>
      </div>
      {open && (
        <div className="bg-muted/30 px-3 pt-2 pb-3 @md:px-4 @md:pl-10">
          <div className="mb-1 text-xs font-medium text-muted-foreground">Evidence / PoC</div>
          <pre className="overflow-auto rounded-md border bg-background p-3 font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere]">
            {finding.evidence}
          </pre>
        </div>
      )}
    </div>
  );
}

export function FindingsTab({ taskId }: { taskId: string }) {
  const result = useResource(taskId, () => api.findings(taskId), POLL_MS);
  const { data: findings = [], update: setFindings } = result;
  const [sortPreference, setSortPreference] = useStoredSortPreference(
    FINDING_SORT_PREFERENCE_KEY,
    FINDING_SORT_FIELDS,
    "time",
    "desc",
  );

  const onStatus = React.useCallback(
    async (finding: Finding, next: FindingStatus) => {
      if (finding.inherited || !finding.finding_id || next === finding.status) return;
      const previous = finding.status;
      setFindings((current) => current.map((row) => (row.id === finding.id ? { ...row, status: next } : row)));
      try {
        await api.setFindingStatus(finding.finding_id, next);
        toast.success(`Marked as "${statusMeta("finding", next).label}"`);
      } catch (reason) {
        setFindings((current) => current.map((row) => (row.id === finding.id ? { ...row, status: previous } : row)));
        toast.error("Update failed: " + (reason as Error).message);
      }
    },
    [setFindings],
  );
  const items = findings
    .filter((finding) => finding.task_id === taskId || finding.inherited)
    .sort((left, right) => {
      const compared = Date.parse(left.ts) - Date.parse(right.ts);
      if (compared !== 0) return sortPreference.direction === "asc" ? compared : -compared;
      return right.id.localeCompare(left.id, undefined, { numeric: true });
    });

  return (
    <Card className="overflow-hidden py-0">
      <CardContent className="px-0">
        <div className="flex items-center border-b px-4 py-2 text-xs text-muted-foreground">
          <span className="min-w-0 flex-1">Vulnerabilities</span>
          <button
            type="button"
            className="inline-flex items-center gap-1 outline-none focus-visible:underline"
            aria-label={`Discovery time currently ${
              sortPreference.direction === "asc" ? "ascending" : "descending"
            }, click to toggle sort direction`}
            onClick={() =>
              setSortPreference((current) => ({
                field: "time",
                direction: current.direction === "asc" ? "desc" : "asc",
              }))
            }
          >
            <span>Discovery time</span>
            {sortPreference.direction === "asc" ? (
              <ArrowUpIcon className="size-3.5" />
            ) : (
              <ArrowDownIcon className="size-3.5" />
            )}
          </button>
        </div>
        <ReadStatus resource={result} label="task findings" />
        {items.map((finding) => (
          <FindingRow key={finding.id} finding={finding} contextTaskId={taskId} onStatus={onStatus} />
        ))}
        {result.data && items.length === 0 && (
          <p className="px-4 py-8 text-center text-sm text-muted-foreground">
            No confirmed findings yet for this task or its directly linked tasks.
          </p>
        )}
      </CardContent>
    </Card>
  );
}
