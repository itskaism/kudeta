// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CheckIcon, ChevronDownIcon, CopyIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  CVSS4_METRIC_DEFINITIONS,
  type Cvss4BaseMetrics,
  type Cvss4MetricKey,
  type Cvss4Severity,
  calculateCvss4Base,
  defaultCvss4MetricsForSeverity,
  extractCvss4Vector,
  parseCvss4Vector,
} from "@/lib/cvss4";
import { type Tone, toneClasses, toneDot } from "@/lib/status";
import type { Severity } from "@/lib/types";
import { cn, copyText } from "@/lib/utils";

const SEVERITY_TONE: Record<Cvss4Severity, Tone> = {
  Critical: "rose",
  High: "red",
  Medium: "amber",
  Low: "slate",
  None: "neutral",
};

const GROUPS: ReadonlyArray<{ id: "exploitability" | "vulnerable" | "subsequent"; title: string }> = [
  { id: "exploitability", title: "Exploitability" },
  { id: "vulnerable", title: "Vulnerable system impact" },
  { id: "subsequent", title: "Subsequent system impact" },
];

function mapCvssSeverityToFinding(severity: Cvss4Severity): Severity | null {
  switch (severity) {
    case "Critical":
      return "critical";
    case "High":
      return "high";
    case "Medium":
      return "medium";
    case "Low":
      return "low";
    default:
      return null;
  }
}

function detectInitialMetrics(
  currentSeverity: Severity,
  sourceTexts?: ReadonlyArray<string | null | undefined>,
): { metrics: Cvss4BaseMetrics; detected: boolean } {
  if (sourceTexts) {
    for (const text of sourceTexts) {
      const found = extractCvss4Vector(text);
      if (found) {
        const parsed = parseCvss4Vector(found);
        if (parsed) return { metrics: parsed, detected: true };
      }
    }
  }
  return { metrics: defaultCvss4MetricsForSeverity(currentSeverity), detected: false };
}

export interface Cvss4CalculatorProps {
  currentSeverity: Severity;
  sourceTexts?: ReadonlyArray<string | null | undefined>;
  readOnly?: boolean;
  onApplySeverity?: (severity: Severity) => void | Promise<void>;
  defaultOpen?: boolean;
}

export function Cvss4Calculator({
  currentSeverity,
  sourceTexts,
  readOnly = false,
  onApplySeverity,
  defaultOpen = false,
}: Cvss4CalculatorProps) {
  const initial = React.useMemo(
    () => detectInitialMetrics(currentSeverity, sourceTexts),
    [currentSeverity, sourceTexts],
  );
  const [open, setOpen] = React.useState(defaultOpen);
  const [metrics, setMetrics] = React.useState<Cvss4BaseMetrics>(initial.metrics);
  const [copied, setCopied] = React.useState(false);
  const [applying, setApplying] = React.useState(false);

  React.useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  const result = React.useMemo(() => calculateCvss4Base(metrics), [metrics]);
  const mappedSeverity = mapCvssSeverityToFinding(result.severity);
  const canApplySeverity =
    !readOnly && Boolean(onApplySeverity) && mappedSeverity !== null && mappedSeverity !== currentSeverity;
  const tone = SEVERITY_TONE[result.severity];

  function updateMetric<K extends Cvss4MetricKey>(key: K, value: Cvss4BaseMetrics[K]) {
    setMetrics((previous) => (previous[key] === value ? previous : { ...previous, [key]: value }));
  }

  async function handleCopy() {
    if (await copyText(result.vector)) {
      setCopied(true);
      toast.success("CVSS 4.0 vector copied");
      return;
    }
    toast.error("Copy failed; select the vector manually");
  }

  async function handleApply() {
    if (!onApplySeverity || !mappedSeverity || applying) return;
    setApplying(true);
    try {
      await onApplySeverity(mappedSeverity);
    } finally {
      setApplying(false);
    }
  }

  return (
    <Card className="gap-0 py-0">
      <Collapsible open={open} onOpenChange={setOpen}>
        <CardHeader className="px-4 py-3">
          <CollapsibleTrigger asChild>
            <button
              type="button"
              className="flex w-full cursor-pointer flex-col gap-2 rounded-md text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
              aria-expanded={open}
            >
              <div className="flex items-center justify-between gap-2">
                <CardTitle className="font-semibold text-sm">CVSS 4.0 Base Score</CardTitle>
                <div className="flex items-center gap-2">
                  <span className="font-mono font-semibold text-sm tabular-nums">{result.score.toFixed(1)}</span>
                  <span
                    className={cn(
                      "inline-flex items-center gap-1.5 whitespace-nowrap rounded-md border px-2 py-0.5 font-medium text-xs",
                      toneClasses[tone],
                    )}
                  >
                    <span className={cn("size-1.5 rounded-full", toneDot[tone])} aria-hidden="true" />
                    {result.severity}
                  </span>
                  <ChevronDownIcon
                    aria-hidden="true"
                    className={cn(
                      "size-4 shrink-0 text-muted-foreground transition-transform duration-150",
                      open && "rotate-180",
                    )}
                  />
                </div>
              </div>
              <code
                className="block truncate rounded bg-muted px-2 py-1 font-mono text-muted-foreground text-xs"
                title={result.vector}
              >
                {result.vector}
              </code>
            </button>
          </CollapsibleTrigger>
        </CardHeader>

        <CollapsibleContent>
          <CardContent className="flex flex-col gap-4 border-t px-4 py-4">
            <div className="flex items-center justify-between gap-2 text-muted-foreground text-xs">
              <span>{initial.detected ? "Initialized from finding vector" : "Estimated from finding severity"}</span>
              <span className="font-mono tabular-nums">EQ {result.macroVector}</span>
            </div>

            {GROUPS.map((group) => {
              const items = CVSS4_METRIC_DEFINITIONS.filter((definition) => definition.group === group.id);
              return (
                <section key={group.id} aria-label={group.title} className="flex flex-col gap-2.5">
                  <h3 className="font-semibold text-foreground text-xs">{group.title}</h3>
                  <div className="flex flex-col gap-2">
                    {items.map((metric) => {
                      const currentValue = metrics[metric.key];
                      return (
                        <div key={metric.key} className="flex flex-col gap-1">
                          <div className="flex items-center justify-between gap-2 text-xs">
                            <span className="text-muted-foreground">{metric.label}</span>
                            <code className="font-mono text-[11px] text-muted-foreground">{metric.key}</code>
                          </div>
                          <fieldset
                            aria-label={`${metric.label} (${metric.key})`}
                            className="inline-flex flex-wrap gap-1 rounded-md border bg-muted/30 p-0.5"
                          >
                            {metric.options.map((option) => {
                              const active = currentValue === option.value;
                              return (
                                <button
                                  key={option.value}
                                  type="button"
                                  aria-pressed={active}
                                  title={`${metric.key}:${option.value} - ${option.description}`}
                                  onClick={() =>
                                    updateMetric(metric.key, option.value as Cvss4BaseMetrics[typeof metric.key])
                                  }
                                  className={cn(
                                    "flex-1 cursor-pointer rounded px-2 py-1 text-center font-medium text-xs outline-none transition-colors focus-visible:ring-2 focus-visible:ring-ring",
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
                        </div>
                      );
                    })}
                  </div>
                </section>
              );
            })}

            <div className="flex flex-col gap-2 border-t pt-3">
              <div className="flex items-center justify-between gap-2">
                <span className="text-muted-foreground text-xs">Base score</span>
                <div className="flex items-center gap-2">
                  <span className="font-mono font-semibold text-base tabular-nums">{result.score.toFixed(1)}</span>
                  <span
                    className={cn(
                      "inline-flex items-center gap-1.5 whitespace-nowrap rounded-md border px-2 py-0.5 font-medium text-xs",
                      toneClasses[tone],
                    )}
                  >
                    <span className={cn("size-1.5 rounded-full", toneDot[tone])} aria-hidden="true" />
                    {result.severity}
                  </span>
                </div>
              </div>
              <code className="block select-all break-all rounded-md border bg-muted/50 px-2.5 py-1.5 font-mono text-xs">
                {result.vector}
              </code>
              <div className="flex flex-wrap items-center gap-2 pt-1">
                <Button type="button" variant="outline" size="sm" className="flex-1" onClick={() => void handleCopy()}>
                  {copied ? <CheckIcon aria-hidden="true" /> : <CopyIcon aria-hidden="true" />}
                  {copied ? "Copied" : "Copy vector"}
                </Button>
                {canApplySeverity ? (
                  <Button
                    type="button"
                    size="sm"
                    className="flex-1"
                    disabled={applying}
                    onClick={() => void handleApply()}
                  >
                    {applying ? "Applying..." : "Apply severity"}
                  </Button>
                ) : null}
              </div>
            </div>
          </CardContent>
        </CollapsibleContent>
      </Collapsible>
    </Card>
  );
}
