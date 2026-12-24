// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import { ArrowLeftIcon, ArrowUpRightIcon, ShieldAlertIcon } from "lucide-react";
import { toast } from "sonner";

import { CopyButton } from "@/components/copy-button";
import { FindingRetestPanel } from "@/components/finding-retest-panel";
import { FindingTrafficPanel } from "@/components/finding-traffic-panel";
import { Markdown } from "@/components/markdown";
import { StatusBadge } from "@/components/status-badge";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { statusMeta } from "@/lib/status";
import type { FindingStatus, Severity } from "@/lib/types";

import { ReadStatus, useResource } from "../../tasks/detail/resource";
import { Cvss4Calculator, type FindingScoringUpdate } from "./_components/cvss4-calculator";
import { FindingLineageView } from "./lineage";

const SEVERITIES: Severity[] = ["critical", "high", "medium", "low"];
const STATUSES: FindingStatus[] = [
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

function FieldRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-start justify-between gap-3 py-2.5">
      <span className="shrink-0 pt-0.5 text-xs text-muted-foreground">{label}</span>
      <div className="flex min-w-0 flex-col items-end gap-1 text-right text-sm">{children}</div>
    </div>
  );
}

function FindingDetailInner() {
  const searchParams = useSearchParams();
  const id = searchParams.get("id") ?? "";
  const contextTask = searchParams.get("context_task") ?? "";
  const result = useResource(id ? JSON.stringify([id, contextTask]) : null, () =>
    api.getFinding(id, contextTask || undefined),
  );
  const { data: finding, update: setFinding, retry: load } = result;
  const [tab, setTab] = React.useState("overview");

  const changeSeverity = React.useCallback(
    async (next: Severity) => {
      if (!finding || finding.inherited || next === finding.severity) return;
      const previous = finding.severity;
      setFinding({ ...finding, severity: next });
      try {
        setFinding(await api.setFindingSeverity(id, next));
        toast.success(`Severity changed to "${statusMeta("severity", next).label}"`);
      } catch (cause) {
        setFinding((current) => (current ? { ...current, severity: previous } : current));
        toast.error("Update failed: " + (cause as Error).message);
      }
    },
    [finding, id, setFinding],
  );

  const changeStatus = React.useCallback(
    async (next: FindingStatus) => {
      if (!finding || finding.inherited || next === finding.status) return;
      const previous = finding.status;
      setFinding({ ...finding, status: next });
      try {
        setFinding(await api.setFindingStatus(id, next));
        toast.success(`Status changed to "${statusMeta("finding", next).label}"`);
      } catch (cause) {
        setFinding((current) => (current ? { ...current, status: previous } : current));
        toast.error("Update failed: " + (cause as Error).message);
      }
    },
    [finding, id, setFinding],
  );

  const saveScoring = React.useCallback(
    async (scoring: FindingScoringUpdate) => {
      if (!finding || finding.inherited) return;
      try {
        const updated = await api.updateFinding(id, scoring);
        setFinding(updated);
        toast.success("CVSS score and CWE saved");
      } catch (cause) {
        toast.error(`Save failed: ${(cause as Error).message}`);
        throw cause;
      }
    },
    [finding, id, setFinding],
  );

  if (!finding) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        {id ? <ReadStatus resource={result} label={`Finding ${id}`} /> : <p>Missing finding ID.</p>}
        {!result.loading ? (
          <Button asChild variant="outline">
            <Link href="/function/findings">
              <ArrowLeftIcon /> Back to findings
            </Link>
          </Button>
        ) : null}
      </div>
    );
  }

  const title = finding.name || finding.vulnclass || "Uncategorized";

  return (
    <Tabs value={tab} onValueChange={setTab} className="flex flex-1 flex-col gap-0">
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b bg-background px-4 py-2.5 lg:px-6">
        <div className="flex flex-wrap items-center gap-2">
          <Button asChild variant="ghost" size="icon" className="size-7">
            <Link aria-label="Back to findings" href="/function/findings">
              <ArrowLeftIcon />
            </Link>
          </Button>
          <ShieldAlertIcon className="size-4 text-muted-foreground" />
          <h1 className="max-w-md truncate text-sm font-semibold" title={title}>
            {title}
          </h1>
          <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground">#{finding.id}</code>
          <Separator orientation="vertical" className="mx-1 h-4" />
          <StatusBadge domain="severity" value={finding.severity} dot />
          <StatusBadge domain="finding" value={finding.status} dot />
          {finding.inherited && finding.source_task_id ? (
            <Badge variant="outline">Source task #{finding.source_task_id} · read-only</Badge>
          ) : null}
        </div>
        <TabsList>
          <TabsTrigger value="overview">Overview</TabsTrigger>
          <TabsTrigger value="lineage">Exploration graph</TabsTrigger>
        </TabsList>
      </header>

      <div className="flex-1 p-4 lg:p-6">
        <ReadStatus resource={result} label={`Finding ${id}`} />
        <TabsContent value="overview" className="mt-0">
          <div className="grid gap-4 lg:grid-cols-3">
            <div className="flex min-w-0 flex-col gap-4 lg:col-span-2">
              <Card>
                <CardHeader>
                  <CardTitle className="text-sm">Digest</CardTitle>
                </CardHeader>
                <CardContent>
                  <p className="text-sm leading-relaxed whitespace-pre-wrap">{finding.summary || "(no digest)"}</p>
                </CardContent>
              </Card>
              <FindingRetestPanel key={id} findingId={id} readOnly={finding.inherited} onCompleted={load} />
              <Card>
                <CardHeader>
                  <CardTitle className="text-sm">Evidence / PoC</CardTitle>
                </CardHeader>
                <CardContent>
                  {finding.evidence ? (
                    <pre className="max-h-[46vh] overflow-auto rounded-md bg-muted px-3 py-2 font-mono text-xs whitespace-pre-wrap">
                      {finding.evidence}
                    </pre>
                  ) : (
                    <p className="text-sm text-muted-foreground">(no evidence)</p>
                  )}
                </CardContent>
              </Card>
              <FindingTrafficPanel
                key={id}
                findingId={id}
                contextTask={contextTask || undefined}
                readOnly={finding.inherited}
                onChanged={load}
              />
              <Card>
                <CardHeader className="flex-row items-center justify-between">
                  <CardTitle className="text-sm">Detailed report</CardTitle>
                  {finding.report ? <CopyButton text={finding.report} successMessage="Detailed report copied" /> : null}
                </CardHeader>
                <CardContent>
                  {finding.report_stale ? (
                    <Alert>
                      <AlertDescription>
                        Traffic evidence has changed; the detailed report is pending an update.
                      </AlertDescription>
                    </Alert>
                  ) : null}
                  {finding.report ? (
                    <Markdown text={finding.report} />
                  ) : (
                    <p className="text-sm text-muted-foreground">No detailed report yet.</p>
                  )}
                </CardContent>
              </Card>
            </div>

            <div className="flex h-fit min-w-0 flex-col gap-4 lg:sticky lg:top-24">
              <Card>
                <CardHeader>
                  <CardTitle className="text-sm">Status</CardTitle>
                </CardHeader>
                <CardContent className="divide-y">
                  <FieldRow label="Vulnerability ID">
                    <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground">
                      #{finding.id}
                    </code>
                  </FieldRow>

                  <FieldRow label="Severity">
                    {finding.inherited ? (
                      <StatusBadge domain="severity" value={finding.severity} dot />
                    ) : (
                      <Select value={finding.severity} onValueChange={(value) => changeSeverity(value as Severity)}>
                        <SelectTrigger
                          size="sm"
                          className="h-7 w-auto border-none px-1 shadow-none focus-visible:ring-0"
                        >
                          <StatusBadge domain="severity" value={finding.severity} dot />
                        </SelectTrigger>
                        <SelectContent position="popper" align="end">
                          <SelectGroup>
                            {SEVERITIES.map((value) => (
                              <SelectItem key={value} value={value}>
                                {statusMeta("severity", value).label}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </SelectContent>
                      </Select>
                    )}
                  </FieldRow>

                  <FieldRow label="Triage status">
                    {finding.inherited ? (
                      <StatusBadge domain="finding" value={finding.status} dot />
                    ) : (
                      <Select value={finding.status} onValueChange={(value) => changeStatus(value as FindingStatus)}>
                        <SelectTrigger
                          size="sm"
                          className="h-7 w-auto border-none px-1 shadow-none focus-visible:ring-0"
                        >
                          <StatusBadge domain="finding" value={finding.status} dot />
                        </SelectTrigger>
                        <SelectContent position="popper" align="end">
                          <SelectGroup>
                            {STATUSES.map((value) => (
                              <SelectItem key={value} value={value}>
                                {statusMeta("finding", value).label}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </SelectContent>
                      </Select>
                    )}
                  </FieldRow>

                  <FieldRow label="Vulnerability type">
                    {finding.vulnclass ? (
                      <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{finding.vulnclass}</code>
                    ) : (
                      <span className="text-muted-foreground">-</span>
                    )}
                  </FieldRow>

                  {finding.cvss_score != null || finding.cwe_id?.trim() ? (
                    <FieldRow label="Scoring">
                      <div className="flex flex-wrap justify-end gap-1.5">
                        {finding.cvss_score != null ? (
                          <Badge
                            variant="outline"
                            className="font-mono text-xs tabular-nums"
                            title={finding.cvss_vector || undefined}
                          >
                            CVSS {finding.cvss_score.toFixed(1)}
                          </Badge>
                        ) : null}
                        {finding.cwe_id?.trim() ? (
                          <Badge variant="outline" className="font-mono text-xs">
                            {finding.cwe_id.trim()}
                          </Badge>
                        ) : null}
                      </div>
                    </FieldRow>
                  ) : null}

                  <FieldRow label="Assets">
                    {finding.assets && finding.assets.length > 0 ? (
                      <div className="flex flex-wrap justify-end gap-1">
                        {finding.assets.map((asset) => (
                          <code
                            key={asset.id}
                            className="max-w-[16rem] truncate rounded bg-muted px-1.5 py-0.5 font-mono text-xs"
                            title={`${asset.type} · ${asset.label}`}
                          >
                            {asset.label}
                          </code>
                        ))}
                      </div>
                    ) : (
                      <span className="text-muted-foreground">-</span>
                    )}
                  </FieldRow>

                  <FieldRow label="Task">
                    {finding.task_id ? (
                      <Link
                        href={`/function/tasks/detail?id=${finding.task_id}`}
                        className="inline-flex max-w-[16rem] items-center gap-1 text-primary hover:underline"
                        title={finding.task_description}
                      >
                        <span className="truncate">{finding.task_description || `#${finding.task_id}`}</span>
                        <ArrowUpRightIcon className="size-3 shrink-0" />
                      </Link>
                    ) : (
                      <span className="text-muted-foreground">(task deleted)</span>
                    )}
                  </FieldRow>

                  <FieldRow label="Found at">
                    <span className="tabular-nums">{new Date(finding.ts).toLocaleString("en-US")}</span>
                  </FieldRow>
                </CardContent>
              </Card>

              <Cvss4Calculator
                key={finding.id}
                currentSeverity={finding.severity}
                cvssVector={finding.cvss_vector}
                cvssScore={finding.cvss_score}
                cweId={finding.cwe_id}
                sourceTexts={[finding.report, finding.evidence, finding.summary]}
                readOnly={Boolean(finding.inherited)}
                onApplySeverity={changeSeverity}
                onSaveScoring={saveScoring}
              />
            </div>
          </div>
        </TabsContent>

        <TabsContent value="lineage" className="mt-0">
          <FindingLineageView findingId={finding.id} taskId={finding.task_id ? String(finding.task_id) : undefined} />
        </TabsContent>
      </div>
    </Tabs>
  );
}

// Static export needs useSearchParams under a Suspense boundary.
export default function FindingDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <FindingDetailInner />
    </React.Suspense>
  );
}
