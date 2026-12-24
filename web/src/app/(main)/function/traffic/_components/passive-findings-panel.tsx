// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { EyeIcon, RefreshCwIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import { type Tone, toneClasses, toneDot } from "@/lib/status";
import type { TrafficPassiveFinding } from "@/lib/types";
import { cn } from "@/lib/utils";

import { ReadStatus, useResource } from "../../tasks/detail/resource";

type PassiveSeverityFilter = "all" | "high" | "medium" | "low" | "info";

const SEVERITY_OPTIONS: ReadonlyArray<{ value: PassiveSeverityFilter; label: string }> = [
  { value: "all", label: "All" },
  { value: "high", label: "High" },
  { value: "medium", label: "Medium" },
  { value: "low", label: "Low" },
  { value: "info", label: "Info" },
];

const PASSIVE_SEVERITY_META: Record<string, { label: string; tone: Tone }> = {
  critical: { label: "Critical", tone: "rose" },
  high: { label: "High", tone: "red" },
  medium: { label: "Medium", tone: "amber" },
  low: { label: "Low", tone: "slate" },
  info: { label: "Info", tone: "blue" },
};

function passiveSeverityMeta(severity: string): { label: string; tone: Tone } {
  const key = severity.toLowerCase();
  return PASSIVE_SEVERITY_META[key] ?? { label: severity || "Unknown", tone: "neutral" };
}

export interface PassiveFindingsPanelProps {
  host: string;
  hostQuery: string;
  onHostChange: (next: string) => void;
  onInspectExchange: (finding: TrafficPassiveFinding, trigger: HTMLButtonElement) => void;
}

export function PassiveFindingsPanel({ host, hostQuery, onHostChange, onInspectExchange }: PassiveFindingsPanelProps) {
  const [minSeverity, setMinSeverity] = React.useState<PassiveSeverityFilter>("all");

  const scan = useResource(JSON.stringify(["traffic-passive", hostQuery, minSeverity]), () =>
    api.trafficPassiveScan({
      host: hostQuery || undefined,
      minSeverity: minSeverity === "all" ? undefined : minSeverity,
      limit: 200,
    }),
  );

  const findings = scan.data?.findings ?? [];

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <div className="w-52">
          <Input
            aria-label="Filter passive findings by host"
            placeholder="host..."
            value={host}
            onChange={(event) => onHostChange(event.target.value)}
            className="h-8"
          />
        </div>

        <fieldset
          aria-label="Minimum severity"
          className="inline-flex flex-wrap items-center gap-1 rounded-md border bg-muted/30 p-0.5"
        >
          {SEVERITY_OPTIONS.map((option) => {
            const active = minSeverity === option.value;
            return (
              <button
                key={option.value}
                type="button"
                aria-pressed={active}
                onClick={() => setMinSeverity(option.value)}
                className={cn(
                  "min-h-11 cursor-pointer rounded px-2.5 py-1 font-medium text-xs outline-none transition-colors focus-visible:ring-2 focus-visible:ring-ring sm:min-h-9",
                  active
                    ? "bg-primary text-primary-foreground"
                    : "text-foreground hover:bg-accent hover:text-accent-foreground",
                )}
              >
                {option.label}
              </button>
            );
          })}
        </fieldset>

        <div className="ml-auto flex items-center gap-3">
          {scan.data ? (
            <span className="text-muted-foreground text-xs">
              <span className="tabular-nums">{findings.length}</span> findings
            </span>
          ) : null}
          <Button type="button" variant="outline" size="sm" className="min-h-11 sm:min-h-9" onClick={scan.retry}>
            <RefreshCwIcon aria-hidden="true" className={cn("size-3.5", scan.loading && "animate-spin")} />
            Refresh
          </Button>
        </div>
      </div>

      <ReadStatus resource={scan} label="passive findings" />

      {scan.data && !scan.data.enabled ? (
        <Card className="px-4 py-8 text-center text-muted-foreground text-sm">
          Traffic recording is disabled. Enable the recording proxy in Settings to run zero-packet passive analysis.
        </Card>
      ) : null}

      {!scan.data || scan.data.enabled ? (
        <div className="flex h-[calc(100vh-17rem)] min-h-0 flex-col">
          <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
            <section aria-label="Passive findings" className="min-h-0 flex-1 overflow-auto">
              <table data-slot="table" className="w-full caption-bottom text-sm" aria-label="Passive findings">
                <TableHeader className="sticky top-0 z-10 bg-card">
                  <TableRow>
                    <TableHead className="w-24">Severity</TableHead>
                    <TableHead className="min-w-52">Finding</TableHead>
                    <TableHead className="min-w-48">Host and path</TableHead>
                    <TableHead className="w-20 text-right">Count</TableHead>
                    <TableHead className="min-w-52">Evidence</TableHead>
                    <TableHead className="w-28 text-right">Sample</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {findings.map((finding) => {
                    const meta = passiveSeverityMeta(finding.severity);
                    const rowKey = `${finding.rule_id}:${finding.host}:${finding.path_template}:${finding.exchange_id}`;
                    return (
                      <TableRow key={rowKey}>
                        <TableCell>
                          <span
                            className={cn(
                              "inline-flex items-center gap-1.5 whitespace-nowrap rounded-md border px-2 py-0.5 font-medium text-xs",
                              toneClasses[meta.tone],
                            )}
                          >
                            <span className={cn("size-1.5 rounded-full", toneDot[meta.tone])} aria-hidden="true" />
                            {meta.label}
                          </span>
                        </TableCell>
                        <TableCell className="max-w-xs whitespace-normal break-words">
                          <div className="font-medium text-foreground">{finding.title}</div>
                          <code className="font-mono text-muted-foreground text-xs">{finding.rule_id}</code>
                        </TableCell>
                        <TableCell className="max-w-[200px] font-mono text-xs">
                          <div className="truncate font-medium" title={finding.host}>
                            {finding.host}
                          </div>
                          <div className="truncate text-muted-foreground" title={finding.path_template}>
                            {finding.path_template}
                          </div>
                        </TableCell>
                        <TableCell className="text-right font-mono text-xs tabular-nums">{finding.count}</TableCell>
                        <TableCell className="max-w-[260px]">
                          {finding.evidence ? (
                            <code
                              className="block truncate rounded bg-muted px-2 py-1 font-mono text-foreground text-xs"
                              title={finding.evidence}
                            >
                              {finding.evidence}
                            </code>
                          ) : (
                            <span className="text-muted-foreground text-xs">-</span>
                          )}
                        </TableCell>
                        <TableCell className="text-right">
                          <Button
                            type="button"
                            variant="outline"
                            size="xs"
                            className="min-h-11 sm:min-h-9"
                            aria-label={`Inspect exchange #${finding.exchange_id}`}
                            onClick={(event) => onInspectExchange(finding, event.currentTarget)}
                          >
                            <EyeIcon aria-hidden="true" className="size-3.5" />
                            Inspect
                          </Button>
                        </TableCell>
                      </TableRow>
                    );
                  })}
                  {scan.data && findings.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={6} className="py-12 text-center text-muted-foreground text-sm">
                        No passive findings match the current filters.
                      </TableCell>
                    </TableRow>
                  ) : null}
                </TableBody>
              </table>
            </section>
          </Card>
        </div>
      ) : null}
    </div>
  );
}
