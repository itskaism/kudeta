// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";

import {
  ArrowUpRightIcon,
  ChevronRightIcon,
  FileTextIcon,
  FlaskConicalIcon,
  RotateCcwIcon,
  ShieldAlertIcon,
  Trash2Icon,
} from "lucide-react";

import { CopyButton } from "@/components/copy-button";
import { Markdown } from "@/components/markdown";
import { StatusBadge } from "@/components/status-badge";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { statusMeta } from "@/lib/status";
import type { ActiveFindingRetest, Finding, FindingStatus, Severity } from "@/lib/types";
import { cn } from "@/lib/utils";

export const SEVERITIES: Severity[] = ["critical", "high", "medium", "low"];

export const FINDING_STATUSES: FindingStatus[] = [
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

export const UNASSIGNED_TASK = "__unassigned__";

export interface FindingEdit {
  name: string;
  vulnclass: string;
  severity: Severity;
}

export type FindingReport = { status: "loading" | "done" | "error"; text: string };

// Node ids repeat across tasks. The persisted finding id wins; otherwise the
// task namespaces the node so one group's edit cannot hit another's row.
export function findingRowKey(finding: Finding): string {
  if (finding.finding_id) return `finding:${finding.finding_id}`;
  return `node:${finding.task_id ?? UNASSIGNED_TASK}:${finding.id}`;
}

export function isSameFinding(left: Finding, right: Finding): boolean {
  return findingRowKey(left) === findingRowKey(right);
}

export function fmtTime(ts: string) {
  return new Date(ts).toLocaleString("en-US", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

const COLUMN_COUNT = 9;

interface FindingsTableProps {
  items: Finding[];
  selectedIds: Set<string>;
  onToggleSelected: (id: string, checked: boolean) => void;
  onToggleSelectedPage: (ids: string[], checked: boolean) => void;
  expandedKey: string | null;
  onToggleRow: (finding: Finding) => void;
  reports: Record<string, FindingReport>;
  edit: FindingEdit | null;
  onEditChange: React.Dispatch<React.SetStateAction<FindingEdit | null>>;
  saving: boolean;
  onSave: (finding: Finding) => void;
  onStatusChange: (finding: Finding, next: FindingStatus) => void;
  onRetest: (finding: Finding) => void;
  activeRetests: Record<string, ActiveFindingRetest>;
  onDeepen: (finding: Finding) => void;
  onDelete: (finding: Finding) => void;
  selectAllLabel?: string;
}

// The single table body behind every findings view. Only the surrounding card
// and pagination differ; row interaction is shared verbatim.
export function FindingsTable({
  items,
  selectedIds,
  onToggleSelected,
  onToggleSelectedPage,
  expandedKey,
  onToggleRow,
  reports,
  edit,
  onEditChange,
  saving,
  onSave,
  onStatusChange,
  onRetest,
  activeRetests,
  onDeepen,
  onDelete,
  selectAllLabel = "Select all on this page",
}: FindingsTableProps) {
  const selectableIds = items.map((finding) => finding.finding_id).filter((id): id is string => Boolean(id));
  const selectedOnPage = selectableIds.filter((id) => selectedIds.has(id)).length;
  let headerChecked: boolean | "indeterminate" = false;
  if (selectableIds.length > 0 && selectedOnPage === selectableIds.length) headerChecked = true;
  else if (selectedOnPage > 0) headerChecked = "indeterminate";

  return (
    <Table className="min-w-[60rem] table-fixed">
      <TableHeader>
        <TableRow>
          <TableHead className="w-8">
            <Checkbox
              checked={headerChecked}
              onCheckedChange={(checked) => onToggleSelectedPage(selectableIds, checked === true)}
              aria-label={selectAllLabel}
            />
          </TableHead>
          <TableHead className="w-8" />
          <TableHead className="w-20">Severity</TableHead>
          <TableHead>Vulnerability</TableHead>
          <TableHead className="w-44">Asset</TableHead>
          <TableHead className="w-28">Status</TableHead>
          <TableHead className="w-32">Task</TableHead>
          <TableHead className="w-24">Time</TableHead>
          <TableHead className="w-48">Actions</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((finding) => {
          const rowKey = findingRowKey(finding);
          const open = expandedKey === rowKey;
          const retest = finding.finding_id ? activeRetests[finding.finding_id] : undefined;
          return (
            <React.Fragment key={rowKey}>
              <TableRow
                className="cursor-pointer"
                role="button"
                tabIndex={0}
                aria-expanded={open}
                onClick={() => onToggleRow(finding)}
                onKeyDown={(event) => {
                  if (event.target !== event.currentTarget || (event.key !== "Enter" && event.key !== " ")) return;
                  event.preventDefault();
                  onToggleRow(finding);
                }}
              >
                <TableCell onClick={(event) => event.stopPropagation()}>
                  {finding.finding_id ? (
                    <Checkbox
                      checked={selectedIds.has(finding.finding_id)}
                      onCheckedChange={(checked) => onToggleSelected(finding.finding_id as string, checked === true)}
                      aria-label="Select this vulnerability"
                    />
                  ) : null}
                </TableCell>
                <TableCell>
                  <ChevronRightIcon
                    className={cn("size-4 text-muted-foreground transition-transform", open && "rotate-90")}
                  />
                </TableCell>
                <TableCell>
                  <StatusBadge domain="severity" value={finding.severity} dot />
                </TableCell>
                <TableCell className="max-w-md">
                  <div className="flex min-w-0 flex-col gap-0.5">
                    {finding.finding_id ? (
                      <Link
                        href={`/function/findings/detail?id=${finding.finding_id}`}
                        onClick={(event) => event.stopPropagation()}
                        className="truncate font-medium hover:text-primary hover:underline"
                        title="View finding details"
                      >
                        {finding.name || finding.vulnclass || "Uncategorized"}
                      </Link>
                    ) : (
                      <span className="truncate font-medium">
                        {finding.name || finding.vulnclass || "Uncategorized"}
                      </span>
                    )}
                    <span className="truncate text-xs text-muted-foreground">{finding.summary}</span>
                    <Badge variant="outline">Traffic evidence: {finding.traffic_count ?? 0}</Badge>
                  </div>
                </TableCell>
                <TableCell>
                  {finding.assets && finding.assets.length > 0 ? (
                    <div className="flex flex-wrap gap-1">
                      {finding.assets.slice(0, 3).map((asset) => (
                        <code
                          key={asset.id}
                          className="max-w-full truncate rounded bg-muted px-1.5 py-0.5 font-mono text-xs"
                          title={`${asset.type} · ${asset.label}`}
                        >
                          {asset.label}
                        </code>
                      ))}
                      {finding.assets.length > 3 ? (
                        <span className="text-xs text-muted-foreground">+{finding.assets.length - 3}</span>
                      ) : null}
                    </div>
                  ) : (
                    <span className="text-muted-foreground">-</span>
                  )}
                </TableCell>
                <TableCell onClick={(event) => event.stopPropagation()}>
                  {finding.finding_id ? (
                    <Select
                      value={finding.status}
                      onValueChange={(value) => onStatusChange(finding, value as FindingStatus)}
                    >
                      <SelectTrigger size="sm" className="h-7 w-full border-none px-1 shadow-none focus-visible:ring-0">
                        <StatusBadge domain="finding" value={finding.status} dot />
                      </SelectTrigger>
                      <SelectContent position="popper" align="end">
                        {FINDING_STATUSES.map((status) => (
                          <SelectItem key={status} value={status}>
                            {statusMeta("finding", status).label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  ) : (
                    <StatusBadge domain="finding" value={finding.status} dot />
                  )}
                </TableCell>
                <TableCell>
                  {finding.task_id ? (
                    <Link
                      href={`/function/tasks/detail?id=${finding.task_id}`}
                      onClick={(event) => event.stopPropagation()}
                      className="inline-flex max-w-full items-center gap-1 text-primary hover:underline"
                      title={finding.task_description}
                    >
                      <span className="truncate">{finding.task_description}</span>
                      <ArrowUpRightIcon className="size-3 shrink-0" />
                    </Link>
                  ) : (
                    <span className="text-muted-foreground">-</span>
                  )}
                </TableCell>
                <TableCell className="text-xs text-muted-foreground tabular-nums">{fmtTime(finding.ts)}</TableCell>
                <TableCell onClick={(event) => event.stopPropagation()}>
                  <div className="flex items-center gap-1">
                    {retest ? (
                      <Button asChild size="sm" variant="ghost">
                        <Link href={`/chat?c=${retest.conversation_id}`} title="View the retest in progress">
                          <Spinner data-icon="inline-start" />
                          Retesting
                        </Link>
                      </Button>
                    ) : null}
                    {!retest && finding.finding_id && !finding.inherited ? (
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() => onRetest(finding)}
                        title="Retest this vulnerability in a separate conversation"
                      >
                        <RotateCcwIcon data-icon="inline-start" />
                        Retest
                      </Button>
                    ) : null}
                    {finding.finding_id && finding.task_id ? (
                      <Button size="sm" variant="ghost" onClick={() => onDeepen(finding)}>
                        <FlaskConicalIcon data-icon="inline-start" />
                        Deepen
                      </Button>
                    ) : null}
                    {finding.finding_id ? (
                      <AlertDialog>
                        <AlertDialogTrigger asChild>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="size-7 text-muted-foreground hover:text-destructive"
                            aria-label="Delete vulnerability"
                          >
                            <Trash2Icon className="size-4" />
                          </Button>
                        </AlertDialogTrigger>
                        <AlertDialogContent>
                          <AlertDialogHeader>
                            <AlertDialogTitle>Delete this vulnerability?</AlertDialogTitle>
                            <AlertDialogDescription className="break-words">
                              "
                              <span className="break-all">
                                {finding.name || finding.vulnclass || finding.summary || `#${finding.finding_id}`}
                              </span>
                              " will be permanently deleted and removed from the findings list, the task findings tab,
                              and the exploration graph. This action cannot be undone.
                            </AlertDialogDescription>
                          </AlertDialogHeader>
                          <AlertDialogFooter>
                            <AlertDialogCancel>Cancel</AlertDialogCancel>
                            <AlertDialogAction onClick={() => onDelete(finding)}>Delete</AlertDialogAction>
                          </AlertDialogFooter>
                        </AlertDialogContent>
                      </AlertDialog>
                    ) : null}
                  </div>
                </TableCell>
              </TableRow>
              {open ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={COLUMN_COUNT} className="bg-muted/30 whitespace-normal">
                    <div className="flex flex-col gap-2 px-2 py-1">
                      {finding.finding_id && edit ? (
                        <div className="flex flex-wrap items-end gap-3 rounded-md border bg-background px-3 py-2.5">
                          <div className="flex min-w-[12rem] flex-1 flex-col gap-1">
                            <Label className="text-xs text-muted-foreground">Vulnerability</Label>
                            <Input
                              value={edit.name}
                              onChange={(event) =>
                                onEditChange((state) => (state ? { ...state, name: event.target.value } : state))
                              }
                              placeholder="Readable title; falls back to category when empty"
                            />
                          </div>
                          <div className="flex min-w-[10rem] flex-col gap-1">
                            <Label className="text-xs text-muted-foreground">Category</Label>
                            <Input
                              value={edit.vulnclass}
                              onChange={(event) =>
                                onEditChange((state) => (state ? { ...state, vulnclass: event.target.value } : state))
                              }
                              placeholder="e.g. SQL Injection"
                            />
                          </div>
                          <div className="flex flex-col gap-1">
                            <Label className="text-xs text-muted-foreground">Severity</Label>
                            <Select
                              value={edit.severity}
                              onValueChange={(value) =>
                                onEditChange((state) => (state ? { ...state, severity: value as Severity } : state))
                              }
                            >
                              <SelectTrigger size="sm" className="w-28">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                {SEVERITIES.map((severity) => (
                                  <SelectItem key={severity} value={severity}>
                                    {statusMeta("severity", severity).label}
                                  </SelectItem>
                                ))}
                              </SelectContent>
                            </Select>
                          </div>
                          <Button size="sm" disabled={saving} onClick={() => onSave(finding)}>
                            {saving ? "Saving…" : "Save"}
                          </Button>
                        </div>
                      ) : null}
                      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                        <ShieldAlertIcon className="size-3.5" />
                        Evidence
                        {finding.vulnclass ? (
                          <span>
                            · Type:
                            <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{finding.vulnclass}</code>
                          </span>
                        ) : null}
                        {finding.param_id ? (
                          <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{finding.param_id}</code>
                        ) : null}
                        {finding.assets && finding.assets.length > 0 ? (
                          <span className="flex flex-wrap items-center gap-1">
                            · Assets:
                            {finding.assets.map((asset) => (
                              <code
                                key={asset.id}
                                className="rounded bg-muted px-1.5 py-0.5 font-mono"
                                title={asset.type}
                              >
                                {asset.label}
                              </code>
                            ))}
                          </span>
                        ) : null}
                      </div>
                      <pre className="overflow-x-auto rounded-md bg-muted px-3 py-2 font-mono text-xs whitespace-pre-wrap">
                        {finding.evidence}
                      </pre>
                      {finding.finding_id ? (
                        <div className="flex flex-col gap-1.5">
                          <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                            <span className="flex items-center gap-2">
                              <FileTextIcon className="size-3.5" />
                              Detailed report
                            </span>
                            {reports[rowKey]?.status === "done" && reports[rowKey]?.text.trim() ? (
                              <CopyButton
                                text={reports[rowKey]?.text}
                                successMessage="Detailed report copied"
                                variant="ghost"
                                className="h-6 px-2 text-xs"
                              />
                            ) : null}
                          </div>
                          {(() => {
                            const report = reports[rowKey];
                            if (!report || report.status === "loading") {
                              return <p className="text-xs text-muted-foreground">Loading…</p>;
                            }
                            if (report.status === "error") {
                              return <p className="text-xs text-muted-foreground">Failed to load the report.</p>;
                            }
                            if (!report.text.trim()) {
                              return <p className="text-xs text-muted-foreground">No detailed report yet.</p>;
                            }
                            return (
                              <div className="min-w-0 break-words rounded-md border bg-background px-3 py-2 [&_pre]:whitespace-pre-wrap">
                                <Markdown text={report.text} />
                              </div>
                            );
                          })()}
                        </div>
                      ) : null}
                    </div>
                  </TableCell>
                </TableRow>
              ) : null}
            </React.Fragment>
          );
        })}
        {items.length === 0 ? (
          <TableRow>
            <TableCell colSpan={COLUMN_COUNT} className="py-12 text-center text-sm text-muted-foreground">
              No matching findings.
            </TableCell>
          </TableRow>
        ) : null}
      </TableBody>
    </Table>
  );
}
