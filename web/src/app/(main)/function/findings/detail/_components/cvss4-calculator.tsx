// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CheckIcon, ChevronDownIcon, CopyIcon, SaveIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  CVSS4_METRIC_DEFINITIONS,
  type Cvss4BaseMetrics,
  type Cvss4MetricKey,
  type Cvss4Severity,
  calculateCvss4Base,
  defaultCvss4MetricsForSeverity,
  extractCvss4Vector,
  formatCvss4Vector,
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

type MetricsSource = "persisted" | "detected" | "estimated";

interface ResolvedMetrics {
  metrics: Cvss4BaseMetrics;
  source: MetricsSource;
  key: string;
}

function resolveInitialMetrics(
  currentSeverity: Severity,
  cvssVector: string | undefined,
  detectedVector: string,
): ResolvedMetrics {
  const persisted = cvssVector?.trim();
  if (persisted) {
    const parsed = parseCvss4Vector(persisted);
    if (parsed) {
      const canonical = formatCvss4Vector(parsed);
      return { metrics: parsed, source: "persisted", key: `persisted:${canonical}` };
    }
  }
  if (detectedVector) {
    const parsed = parseCvss4Vector(detectedVector);
    if (parsed) {
      return { metrics: parsed, source: "detected", key: `detected:${detectedVector}` };
    }
  }
  return {
    metrics: defaultCvss4MetricsForSeverity(currentSeverity),
    source: "estimated",
    key: `estimated:${currentSeverity}`,
  };
}

function normalizeCweInput(raw: string): { value: string; error: string } {
  const trimmed = raw.trim();
  if (!trimmed) return { value: "", error: "" };
  const match = /^(?:cwe-)?(\d+)$/i.exec(trimmed);
  if (!match) {
    return { value: trimmed, error: "Enter a CWE ID like CWE-89, or leave blank." };
  }
  return { value: `CWE-${match[1]}`, error: "" };
}

export interface FindingScoringUpdate {
  cvss_vector: string;
  cvss_score: number;
  cwe_id: string;
  severity?: Severity;
}

export interface Cvss4CalculatorProps {
  currentSeverity: Severity;
  cvssVector?: string;
  cvssScore?: number;
  cweId?: string;
  sourceTexts?: ReadonlyArray<string | null | undefined>;
  readOnly?: boolean;
  onApplySeverity?: (severity: Severity) => void | Promise<void>;
  onSaveScoring?: (scoring: FindingScoringUpdate) => void | Promise<void>;
  defaultOpen?: boolean;
}

export function Cvss4Calculator({
  currentSeverity,
  cvssVector,
  cvssScore,
  cweId,
  sourceTexts,
  readOnly = false,
  onApplySeverity,
  onSaveScoring,
  defaultOpen = false,
}: Cvss4CalculatorProps) {
  let detectedVector = "";
  if (sourceTexts) {
    for (const text of sourceTexts) {
      const found = extractCvss4Vector(text);
      if (found) {
        detectedVector = found;
        break;
      }
    }
  }

  const resolved = React.useMemo(
    () => resolveInitialMetrics(currentSeverity, cvssVector, detectedVector),
    [currentSeverity, cvssVector, detectedVector],
  );
  const persistedCwe = (cweId ?? "").trim();

  const [open, setOpen] = React.useState(defaultOpen);
  const [metrics, setMetrics] = React.useState<Cvss4BaseMetrics>(resolved.metrics);
  const [cweInput, setCweInput] = React.useState(persistedCwe);
  const [cweError, setCweError] = React.useState("");
  const [copied, setCopied] = React.useState(false);
  const [applying, setApplying] = React.useState(false);
  const [saving, setSaving] = React.useState(false);

  const lastSyncedSourceKeyRef = React.useRef(resolved.key);
  const metricsDirtyRef = React.useRef(false);
  const lastSyncedCweRef = React.useRef(persistedCwe);
  const cweInputId = React.useId();

  React.useEffect(() => {
    if (resolved.key === lastSyncedSourceKeyRef.current) return;
    if (metricsDirtyRef.current && resolved.source !== "persisted") return;
    lastSyncedSourceKeyRef.current = resolved.key;
    metricsDirtyRef.current = false;
    setMetrics(resolved.metrics);
  }, [resolved]);

  React.useEffect(() => {
    if (persistedCwe === lastSyncedCweRef.current) return;
    lastSyncedCweRef.current = persistedCwe;
    setCweInput(persistedCwe);
    setCweError("");
  }, [persistedCwe]);

  React.useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  const result = React.useMemo(() => calculateCvss4Base(metrics), [metrics]);
  const mappedSeverity = mapCvssSeverityToFinding(result.severity);
  const canApplySeverity =
    !readOnly && Boolean(onApplySeverity) && mappedSeverity !== null && mappedSeverity !== currentSeverity;
  const canSaveScoring = !readOnly && Boolean(onSaveScoring);
  const tone = SEVERITY_TONE[result.severity];

  const isPersistedInSync =
    resolved.source === "persisted" &&
    result.vector === formatCvss4Vector(resolved.metrics) &&
    (cvssScore == null || Math.abs(cvssScore - result.score) < 0.05) &&
    cweInput.trim().toUpperCase() === persistedCwe.toUpperCase();

  let sourceLabel = "Estimated from finding severity";
  if (isPersistedInSync) sourceLabel = "Saved on finding";
  else if (resolved.source === "persisted") sourceLabel = "Unsaved changes";
  else if (resolved.source === "detected") sourceLabel = "Initialized from finding vector";

  function updateMetric<K extends Cvss4MetricKey>(key: K, value: Cvss4BaseMetrics[K]) {
    setMetrics((previous) => {
      if (previous[key] === value) return previous;
      metricsDirtyRef.current = true;
      return { ...previous, [key]: value };
    });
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

  async function handleSave() {
    if (!onSaveScoring || saving) return;
    const normalizedCwe = normalizeCweInput(cweInput);
    if (normalizedCwe.error) {
      setCweError(normalizedCwe.error);
      return;
    }
    setCweError("");
    setSaving(true);
    try {
      await onSaveScoring({
        cvss_vector: result.vector,
        cvss_score: result.score,
        cwe_id: normalizedCwe.value,
      });
      metricsDirtyRef.current = false;
      setCweInput(normalizedCwe.value);
    } catch {
      // Caller reports errors via toast; preserve unsaved edits for retry.
    } finally {
      setSaving(false);
    }
  }

  return (
    <Card className="min-w-0 gap-0 overflow-hidden py-0">
      <Collapsible open={open} onOpenChange={setOpen}>
        <CardHeader className="min-w-0 px-4 py-3">
          <CollapsibleTrigger asChild>
            <button
              type="button"
              className="flex min-h-11 w-full min-w-0 cursor-pointer flex-col justify-center gap-2 rounded-md text-left outline-none focus-visible:ring-2 focus-visible:ring-ring sm:min-h-9"
              aria-expanded={open}
            >
              <div className="flex min-w-0 items-center justify-between gap-2">
                <CardTitle className="truncate font-semibold text-sm">CVSS 4.0 Base Score</CardTitle>
                <div className="flex shrink-0 items-center gap-2">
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
                className="block w-full min-w-0 truncate rounded bg-muted px-2 py-1 font-mono text-muted-foreground text-xs"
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
              <span>{sourceLabel}</span>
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
                                    "min-h-11 flex-1 cursor-pointer rounded px-2 py-1 text-center font-medium text-xs outline-none transition-colors focus-visible:ring-2 focus-visible:ring-ring sm:min-h-9",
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

              {canSaveScoring ? (
                <div className="flex flex-col gap-1.5 pt-1">
                  <Label htmlFor={cweInputId} className="text-muted-foreground text-xs">
                    CWE ID
                  </Label>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      id={cweInputId}
                      placeholder="CWE-89"
                      value={cweInput}
                      disabled={saving}
                      aria-invalid={Boolean(cweError)}
                      onChange={(event) => {
                        setCweInput(event.target.value);
                        if (cweError) setCweError("");
                      }}
                      className="min-h-11 min-w-28 flex-1 font-mono text-xs sm:min-h-9"
                    />
                    <Button
                      type="button"
                      size="sm"
                      className="min-h-11 sm:min-h-9"
                      disabled={saving}
                      onClick={() => void handleSave()}
                    >
                      <SaveIcon aria-hidden="true" className="size-3.5" />
                      {saving ? "Saving..." : "Save score"}
                    </Button>
                  </div>
                  {cweError ? (
                    <p role="alert" className="text-destructive text-xs">
                      {cweError}
                    </p>
                  ) : null}
                </div>
              ) : null}

              {!canSaveScoring && persistedCwe ? (
                <div className="flex items-center justify-between gap-2 text-xs">
                  <span className="text-muted-foreground">CWE ID</span>
                  <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{persistedCwe}</code>
                </div>
              ) : null}

              <div className="flex flex-wrap items-center gap-2 pt-1">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="min-h-11 flex-1 sm:min-h-9"
                  onClick={() => void handleCopy()}
                >
                  {copied ? <CheckIcon aria-hidden="true" /> : <CopyIcon aria-hidden="true" />}
                  {copied ? "Copied" : "Copy vector"}
                </Button>
                {canApplySeverity ? (
                  <Button
                    type="button"
                    size="sm"
                    className="min-h-11 flex-1 sm:min-h-9"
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
