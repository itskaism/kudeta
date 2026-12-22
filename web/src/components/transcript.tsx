"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

import dynamic from "next/dynamic";
import Image from "next/image";

import { useVirtualizer } from "@tanstack/react-virtual";
import {
  CheckIcon,
  ChevronDown,
  ChevronRight,
  CrosshairIcon,
  Flag,
  MessageSquare,
  PaperclipIcon,
  ShieldAlertIcon,
  Terminal,
  UserIcon,
  Wrench,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { ArtifactViewerSheet } from "@/components/artifact-viewer-sheet";
import { Markdown } from "@/components/markdown";
import { OperatorQuestions } from "@/components/operator-questions";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api } from "@/lib/api";
import type { Activity, InterceptPending, OperatorQuestion } from "@/lib/types";

const ApprovalDetail = dynamic(() => import("@/components/approval-records").then((mod) => mod.ApprovalDetail), {
  ssr: false,
  loading: () => <p className="p-3 text-muted-foreground">Loading approval details...</p>,
});

const workerColors = ["bg-sky-600", "bg-violet-600", "bg-teal-600", "bg-pink-600", "bg-orange-600"];

function workerColor(worker: string): string {
  if (worker === "planner") return "bg-amber-600";
  if (worker === "mainagent") return "bg-primary";
  const match = /#(\d+)/.exec(worker);
  const index = match ? (Number.parseInt(match[1], 10) - 1) % workerColors.length : 0;
  return workerColors[Math.max(0, index)];
}

function laneChip(worker: string): string {
  return `mt-0.5 shrink-0 rounded px-1 text-xs font-medium text-white ${workerColor(worker)}`;
}

const SCROLL_VIEWPORT = '[data-slot="scroll-area-viewport"]';

type SharedObserverEntry = {
  ctor: typeof IntersectionObserver;
  observer: IntersectionObserver;
  callbacks: Map<Element, () => void>;
};

// Share one IntersectionObserver per (scroll root, rootMargin) so long transcripts
// do not allocate hundreds of independent browser observers.
const rootObserverRegistry = new WeakMap<Element, Map<string, SharedObserverEntry>>();
const viewportObserverRegistry = new Map<string, SharedObserverEntry>();

function observerBucketFor(root: Element | null): Map<string, SharedObserverEntry> {
  if (!root) return viewportObserverRegistry;
  let bucket = rootObserverRegistry.get(root);
  if (!bucket) {
    bucket = new Map();
    rootObserverRegistry.set(root, bucket);
  }
  return bucket;
}

function observeOnceInView(element: Element, root: Element | null, rootMargin: string, onIntersect: () => void) {
  const bucket = observerBucketFor(root);
  let entry = bucket.get(rootMargin);
  if (!entry || entry.ctor !== IntersectionObserver) {
    const callbacks = new Map<Element, () => void>();
    const observer = new IntersectionObserver(
      (records) => {
        for (const record of records) {
          if (!record.isIntersecting) continue;
          const notify = callbacks.get(record.target);
          if (!notify) continue;
          callbacks.delete(record.target);
          observer.unobserve(record.target);
          notify();
        }
        if (callbacks.size === 0) {
          observer.disconnect();
          if (bucket.get(rootMargin)?.observer === observer) bucket.delete(rootMargin);
        }
      },
      { root, rootMargin },
    );
    entry = { ctor: IntersectionObserver, observer, callbacks };
    bucket.set(rootMargin, entry);
  }

  const { observer, callbacks } = entry;
  callbacks.set(element, onIntersect);
  observer.observe(element);

  return () => {
    if (!callbacks.delete(element)) return;
    observer.unobserve(element);
    if (callbacks.size === 0) {
      observer.disconnect();
      if (bucket.get(rootMargin)?.observer === observer) bucket.delete(rootMargin);
    }
  };
}

// Latches once the element first approaches the enclosing scroll viewport, so
// expensive details for off-screen rows wait until the reader gets near them.
function useInView(rootMargin = "400px"): [React.RefObject<HTMLDivElement | null>, boolean] {
  const ref = React.useRef<HTMLDivElement | null>(null);
  const [inView, setInView] = React.useState(false);

  React.useEffect(() => {
    if (inView) return;
    const element = ref.current;
    if (!element) return;
    if (typeof IntersectionObserver === "undefined") {
      setInView(true);
      return;
    }
    const root = element.closest(SCROLL_VIEWPORT) as HTMLElement | null;
    return observeOnceInView(element, root, rootMargin, () => setInView(true));
  }, [inView, rootMargin]);

  return [ref, inView];
}

type Group =
  | { type: "user"; key: number; step: Activity; intent?: boolean }
  | { type: "answer"; key: number; step: Activity }
  | { type: "round"; key: number; label: string }
  | { type: "tool"; key: number; worker: string; use?: Activity; result?: Activity; progress?: string }
  | { type: "msg"; key: number; worker: string; steps: Activity[] }
  | { type: "intercept"; key: number; step: Activity };

// Pairs tool results with their use by id (parallel tools may interleave) and
// coalesces consecutive conversational steps from one worker into one message.
function groupSteps(steps: Activity[], chat: boolean): Group[] {
  const groups: Group[] = [];
  const toolsByID = new Map<string, Extract<Group, { type: "tool" }>>();

  for (const step of steps) {
    if (step.kind === "usage") continue;
    if (step.kind === "progress") {
      if (step.tool_use_id) {
        const group = toolsByID.get(step.tool_use_id);
        if (group && !group.result) {
          const text = step.detail ? step.detail : step.summary;
          if (text) group.progress = text;
        }
      }
      continue;
    }
    if (step.kind === "round") {
      groups.push({ type: "round", key: step.seq, label: step.summary || "New round" });
      continue;
    }
    if (step.kind === "intercept_request") {
      groups.push({ type: "intercept", key: step.seq, step });
      continue;
    }
    if (step.kind === "user" || step.kind === "intent") {
      groups.push({ type: "user", key: step.seq, step, intent: step.kind === "intent" });
      continue;
    }
    // In chat the assistant's text is a final answer, never a collapsed note.
    if (step.kind === "result" || (chat && step.kind === "text")) {
      groups.push({ type: "answer", key: step.seq, step });
      continue;
    }
    if (step.kind === "tool_use") {
      const group: Extract<Group, { type: "tool" }> = { type: "tool", key: step.seq, worker: step.worker, use: step };
      if (step.tool_use_id) toolsByID.set(step.tool_use_id, group);
      groups.push(group);
      continue;
    }
    if (step.kind === "tool_result") {
      const group = step.tool_use_id ? toolsByID.get(step.tool_use_id) : undefined;
      if (group && !group.result) {
        group.result = step;
        group.progress = undefined;
      } else {
        groups.push({ type: "tool", key: step.seq, worker: step.worker, result: step });
      }
      continue;
    }
    const last = groups.at(-1);
    if (last?.type === "msg" && last.worker === step.worker) last.steps.push(step);
    else groups.push({ type: "msg", key: step.seq, worker: step.worker, steps: [step] });
  }
  return groups;
}

function kindLabel(kind: string): string {
  if (kind === "thinking") return "Thinking";
  if (kind === "result") return "Summary";
  return "Note";
}

function ActivityTime({ ts }: { ts: string }) {
  const date = new Date(ts);
  if (!ts || Number.isNaN(date.getTime())) return null;
  return (
    <time
      dateTime={date.toISOString()}
      title={date.toLocaleString("en-US")}
      className="text-xs text-muted-foreground tabular-nums"
      suppressHydrationWarning
    >
      {date.toLocaleString("en-US", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      })}
    </time>
  );
}

// Bash input arrives as JSON; surface the command, tolerating the backend's
// truncated summaries by extracting the field by hand when parsing fails.
function toolInputText(tool: string, raw: string): string {
  if (tool !== "Bash") return raw;
  try {
    const input = JSON.parse(raw);
    if (input && typeof input.command === "string") return input.command;
  } catch {
    // Fall through to the tolerant extraction below.
  }
  const match = raw.match(/"command"\s*:\s*"((?:\\.|[^"\\])*)/);
  if (!match) return raw;
  try {
    return JSON.parse(`"${match[1]}"`);
  } catch {
    return match[1].replace(/\\(["\\/nrt])/g, (_whole, char: string) =>
      char === "n" ? "\n" : char === "r" ? "\r" : char === "t" ? "\t" : char,
    );
  }
}

type GetDetail = (seq: number) => Promise<string>;

function useDetail(getDetail: GetDetail, seq: number, enabled = true) {
  const [value, setValue] = React.useState<string>();
  const [failed, setFailed] = React.useState(false);

  React.useEffect(() => {
    if (!enabled || failed || value !== undefined) return;
    let live = true;
    getDetail(seq).then(
      (text) => {
        if (live) setValue(text);
      },
      () => {
        if (live) setFailed(true);
      },
    );
    return () => {
      live = false;
    };
  }, [enabled, failed, getDetail, seq, value]);

  const error = failed && (
    <span role="alert" className="inline-flex flex-wrap items-center gap-2 font-sans text-foreground text-xs">
      Could not load details.
      <Button type="button" variant="outline" size="sm" onClick={() => setFailed(false)}>
        Retry
      </Button>
    </span>
  );
  return { value, error };
}

const ARTIFACT_FOOTER =
  /(?:^|\n)…\[truncated: shaped preview of (\d{1,16}) bytes \/ (\d{1,16}) lines; full output saved to (\.kudeta-artifacts\/[a-zA-Z0-9_-]{1,128}\.log)(?: \(sha256:([a-fA-F0-9]{16})(?:\.\.\.)?(, artifact capped at 50 MiB)?\))? — inspect slices via Read\(offset\/limit\) or Grep\](?:\r?\n\[END UNTRUSTED EXTERNAL CONTENT\])?\s*$/;

type InspectedArtifact = {
  name: string;
  bytes?: number;
  sha256?: string;
};

type AttachmentScope = {
  scope: "task" | "session";
  id: string;
};

function ArtifactSummary({ text, onInspect }: { text: string; onInspect?: (artifact: InspectedArtifact) => void }) {
  const match = React.useMemo(() => ARTIFACT_FOOTER.exec(text), [text]);
  if (!match) return null;
  const [, bytes, lines, path, digest, capped] = match;
  const artifactName = path.replace(/^\.kudeta-artifacts\//, "");
  const parsedBytes = Number.parseInt(bytes, 10);
  return (
    <span className="my-2 flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded border bg-card p-2 font-sans text-xs text-foreground whitespace-normal break-normal">
      <span className="font-medium">Spilled artifact</span>
      <code className="min-w-0 font-mono select-text [overflow-wrap:anywhere]">{path}</code>
      <span className="tabular-nums">
        {bytes} bytes / {lines} lines
      </span>
      {digest && <code className="font-mono select-text [overflow-wrap:anywhere]">sha256:{digest}</code>}
      {capped && <span>Artifact capped at 50 MiB</span>}
      {onInspect && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="ml-auto min-h-11 px-2.5 text-xs sm:h-7 sm:min-h-7"
          aria-label={`Inspect output for ${artifactName}`}
          onClick={() =>
            onInspect({
              name: artifactName,
              bytes: Number.isFinite(parsedBytes) ? parsedBytes : undefined,
              sha256: digest || undefined,
            })
          }
        >
          Inspect output
        </Button>
      )}
    </span>
  );
}

function DetailPart({
  step,
  getDetail,
  tool,
  onInspectArtifact,
}: {
  step: Activity;
  getDetail: GetDetail;
  tool?: string;
  onInspectArtifact?: (artifact: InspectedArtifact) => void;
}) {
  const inline = step.kind === "tool_result" ? step.detail : undefined;
  const { value: loaded, error } = useDetail(getDetail, step.seq, inline === undefined);
  const value = inline ?? loaded;
  const command = step.kind === "tool_use";
  const label = command ? "Command" : step.kind === "tool_result" ? "Output" : kindLabel(step.kind);
  const text = value || (tool ? "(empty)" : step.summary);
  return (
    <span className="block not-first:mt-3">
      {`[${label}]\n`}
      {step.kind === "tool_result" && value && <ArtifactSummary text={value} onInspect={onInspectArtifact} />}
      {error || (value === undefined ? "Loading…" : command && tool ? toolInputText(tool, text) : text)}
    </span>
  );
}

function InterceptCard({ step, getDetail }: { step: Activity; getDetail: GetDetail }) {
  const pendingId = React.useMemo(() => {
    const match = /\(#(\d+)\)/.exec(step.summary);
    return match ? Number.parseInt(match[1], 10) : null;
  }, [step.summary]);
  const toolName = React.useMemo(() => {
    const match = /tool\s+(\S+)\s+requests/.exec(step.summary);
    return match ? match[1] : step.summary;
  }, [step.summary]);

  const { value: rawDetail, error: detailError } = useDetail(getDetail, step.seq);
  const [decided, setDecided] = React.useState<"allowed" | "denied" | "timeout" | null>(null);
  const [deciding, setDeciding] = React.useState(false);
  const [expanded, setExpanded] = React.useState(false);
  const [pending, setPending] = React.useState<InterceptPending | null>(null);
  const [statusError, setStatusError] = React.useState("");
  const [retry, setRetry] = React.useState(0);

  const inputPreview = React.useMemo(() => {
    if (!rawDetail) return null;
    try {
      const detail = JSON.parse(rawDetail);
      return detail?.input ? JSON.stringify(detail.input).slice(0, 200) : null;
    } catch {
      return null;
    }
  }, [rawDetail]);

  // Load the live status so a refresh shows an already-decided request.
  // biome-ignore lint/correctness/useExhaustiveDependencies: retry reloads the same approval.
  React.useEffect(() => {
    if (!pendingId) return;
    let live = true;
    api.interceptGetOne(pendingId).then(
      (row) => {
        if (!live) return;
        setPending(row);
        setStatusError("");
        if (row.status !== "pending") setDecided(row.status as "allowed" | "denied" | "timeout");
      },
      (error) => {
        if (live) setStatusError((error as Error).message || "Failed to load approval details");
      },
    );
    return () => {
      live = false;
    };
  }, [pendingId, retry]);

  async function decide(decision: "allowed" | "denied") {
    if (step.inherited || !pendingId || deciding) return;
    setDeciding(true);
    try {
      await api.interceptDecide(pendingId, decision);
      setDecided(decision);
      toast.success(decision === "allowed" ? "Execution allowed" : "Execution denied");
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setDeciding(false);
    }
  }

  const row = pending
    ? { ...pending, status: decided || pending.status, conv_title: "", conv_agent_key: "", rule_name: "" }
    : null;

  return (
    <div className="my-2 rounded-lg border border-amber-400/50 bg-amber-50/40 p-3 text-xs dark:bg-amber-950/15">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 items-start gap-2">
          <ShieldAlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0 text-amber-500" />
          <div className="min-w-0 space-y-0.5">
            <div className="flex items-center gap-1.5 font-medium">
              <span className="text-amber-700 dark:text-amber-400">Approval request</span>
              <code className="rounded bg-amber-100 px-1 font-mono text-amber-800 dark:bg-amber-900/50 dark:text-amber-300">
                {toolName}
              </code>
              {pendingId && <span className="text-muted-foreground">#{pendingId}</span>}
            </div>
            {inputPreview && <p className="truncate font-mono text-muted-foreground">{inputPreview}</p>}
            {detailError}
          </div>
        </div>

        {step.inherited ? (
          <Badge variant="outline">History · Read-only</Badge>
        ) : decided ? (
          <span
            className={`shrink-0 rounded px-2 py-0.5 text-xs font-medium ${
              decided === "allowed"
                ? "bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-400"
                : decided === "timeout"
                  ? "bg-zinc-100 text-zinc-600 dark:bg-zinc-800 dark:text-zinc-400"
                  : "bg-red-100 text-red-700 dark:bg-red-900/40 dark:text-red-400"
            }`}
          >
            {decided === "allowed" ? "Allowed" : decided === "timeout" ? "Timed out" : "Denied"}
          </span>
        ) : (
          <div className="flex shrink-0 gap-1.5">
            <Button
              size="sm"
              className="h-6 px-2 text-xs"
              disabled={deciding || !pendingId}
              onClick={() => void decide("allowed")}
            >
              <CheckIcon className="h-3 w-3" />
              Allow
            </Button>
            <Button
              size="sm"
              variant="destructive"
              className="h-6 px-2 text-xs"
              disabled={deciding || !pendingId}
              onClick={() => void decide("denied")}
            >
              <XIcon className="h-3 w-3" />
              Deny
            </Button>
          </div>
        )}
      </div>
      {pendingId ? (
        <Collapsible open={expanded} onOpenChange={setExpanded} className="mt-2 min-w-0">
          <CollapsibleTrigger asChild>
            <Button
              variant="ghost"
              size="sm"
              aria-label={expanded ? "Collapse approval details" : "Expand approval details"}
            >
              {expanded ? <ChevronDown data-icon="inline-start" /> : <ChevronRight data-icon="inline-start" />}
              {expanded ? "Collapse approval details" : "Expand approval details"}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent>
            {expanded && row ? (
              <ApprovalDetail
                row={row}
                busy={deciding}
                decide={(_id, decision) => decide(decision)}
                revision={retry}
                readOnly={Boolean(step.inherited)}
                defaultExpanded
                onResolved={setDecided}
              />
            ) : statusError ? (
              <div className="flex flex-wrap items-center gap-2 p-3" role="alert">
                <span>{statusError}</span>
                <Button variant="outline" size="sm" onClick={() => setRetry((value) => value + 1)}>
                  Retry details
                </Button>
              </div>
            ) : (
              <p className="p-3 text-muted-foreground">Loading approval details…</p>
            )}
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </div>
  );
}

function ToolBlock({
  group,
  getDetail,
  showWorker,
  running,
  focused = false,
  open,
  onToggle,
  onInspectArtifact,
}: {
  group: Extract<Group, { type: "tool" }>;
  getDetail: GetDetail;
  running: boolean;
  showWorker?: boolean;
  focused?: boolean;
  open: boolean;
  onToggle: () => void;
  onInspectArtifact?: (artifact: InspectedArtifact) => void;
}) {
  const targetRef = React.useRef<HTMLElement>(null);
  const liveOutputRef = React.useRef<HTMLPreElement>(null);
  const { use, result } = group;
  const toolName = use?.tool || result?.tool || "Tool";
  const ToolIcon = toolName === "Bash" ? Terminal : Wrench;
  const tone = result?.is_error ? "text-red-700 dark:text-red-300" : "text-muted-foreground";
  const rawCommand =
    use && use.summary.startsWith(toolName) ? use.summary.slice(toolName.length).trimStart() : (use?.summary ?? "");
  const command = toolInputText(toolName, rawCommand);
  const statusText = result
    ? result.is_error
      ? "Failed"
      : "Result received"
    : running
      ? "Running…"
      : "No result recorded";

  const scrolledRef = React.useRef(false);
  React.useEffect(() => {
    if (!focused) {
      scrolledRef.current = false;
      return;
    }
    if (!open || scrolledRef.current) return;
    const element = targetRef.current;
    const viewport = element?.closest(SCROLL_VIEWPORT);
    if (!element || !viewport) return;
    scrolledRef.current = true;
    const center = () => {
      const rect = element.getBoundingClientRect();
      const bounds = viewport.getBoundingClientRect();
      viewport.scrollTop += rect.top + rect.height / 2 - bounds.top - bounds.height / 2;
    };
    // Wait for lazy bubble layout, but stop anchoring on interaction or 2 s.
    const observer = new ResizeObserver(center);
    observer.observe(element.parentElement ?? element);
    observer.observe(viewport);
    const stop = () => observer.disconnect();
    viewport.addEventListener("wheel", stop, { passive: true, once: true });
    viewport.addEventListener("touchstart", stop, { passive: true, once: true });
    viewport.addEventListener("pointerdown", stop, { once: true });
    const frame = requestAnimationFrame(center);
    const timer = setTimeout(stop, 2000);
    return () => {
      cancelAnimationFrame(frame);
      clearTimeout(timer);
      stop();
      viewport.removeEventListener("wheel", stop);
      viewport.removeEventListener("touchstart", stop);
      viewport.removeEventListener("pointerdown", stop);
    };
  }, [focused, open]);

  React.useEffect(() => {
    const element = liveOutputRef.current;
    if (!element || result || !group.progress) return;
    element.scrollTop = element.scrollHeight;
  }, [group.progress, result]);

  return (
    <section
      ref={targetRef}
      aria-label={focused ? `Focused tool call #${use?.seq}` : undefined}
      className={focused ? "rounded-lg border-2 border-primary bg-primary/5 p-3 text-xs" : "text-xs"}
    >
      <button
        type="button"
        aria-label={`${showWorker ? `${group.worker} ` : ""}${toolName} ${command} ${statusText}`}
        aria-expanded={open}
        onClick={onToggle}
        className="flex w-full items-start gap-2 rounded-sm py-1 text-left hover:bg-muted/40 focus-visible:outline-2 focus-visible:outline-ring"
      >
        <span className="mt-0.5 text-muted-foreground">
          {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
        </span>
        <ToolIcon className={`mt-0.5 size-3.5 shrink-0 ${running ? "text-sky-700 dark:text-sky-300" : tone}`} />
        {showWorker && <span className={laneChip(group.worker)}>{group.worker}</span>}
        <span className="shrink-0 font-medium text-sky-700 dark:text-sky-300">{toolName}</span>
        {command && <span className="min-w-0 flex-1 truncate font-mono text-muted-foreground">{command}</span>}
        <span className={`ml-auto max-w-[45%] shrink-0 text-right font-medium ${tone}`}>{statusText}</span>
      </button>
      {open && (
        <pre className="mb-1 ml-7 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-xs leading-relaxed">
          {use && <DetailPart key={use.seq} step={use} getDetail={getDetail} tool={toolName} />}
          {result && (
            <DetailPart
              key={result.seq}
              step={result}
              getDetail={getDetail}
              tool={toolName}
              onInspectArtifact={onInspectArtifact}
            />
          )}
        </pre>
      )}
      {!result && group.progress && (
        <section
          aria-label={`Live output for ${toolName}`}
          className="mt-1 mb-1.5 ml-7 overflow-hidden rounded-md border bg-muted/40"
        >
          <div className="flex items-center gap-1.5 border-b bg-muted/60 px-2 py-1 text-xs font-medium text-muted-foreground">
            <span aria-hidden="true" className="size-1.5 rounded-full bg-sky-600 dark:bg-sky-400" />
            Live output
          </div>
          <pre
            ref={liveOutputRef}
            className="max-h-48 overflow-auto whitespace-pre-wrap break-all p-2 font-mono text-xs leading-relaxed text-foreground"
          >
            {group.progress}
          </pre>
        </section>
      )}
    </section>
  );
}

function MessageBlock({
  group,
  getDetail,
  showWorker,
  open,
  onToggle,
}: {
  group: Extract<Group, { type: "msg" }>;
  getDetail: GetDetail;
  showWorker?: boolean;
  open: boolean;
  onToggle: () => void;
}) {
  const spoken = group.steps.filter((step) => step.kind !== "thinking");
  const hasThinking = group.steps.some((step) => step.kind === "thinking");
  const isError = group.steps.some((step) => step.is_error);
  const body = (spoken.length ? spoken : group.steps).map((step) => step.summary).join("  ") || "…";
  const Icon = isError ? Flag : MessageSquare;
  const tone = isError ? "text-red-700 dark:text-red-300" : "text-foreground";

  return (
    <div className="text-xs">
      <button
        type="button"
        aria-expanded={open}
        onClick={onToggle}
        className="flex w-full items-start gap-2 rounded-sm py-1 text-left hover:bg-muted/40 focus-visible:outline-2 focus-visible:outline-ring"
      >
        <span className="mt-0.5 text-muted-foreground">
          {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
        </span>
        <Icon className={`mt-0.5 size-3.5 shrink-0 ${tone}`} />
        {showWorker && <span className={laneChip(group.worker)}>{group.worker}</span>}
        <span className={`min-w-0 flex-1 truncate ${tone}`}>
          {body}
          {hasThinking && <span className="ml-1 text-xs text-muted-foreground">· includes thinking</span>}
        </span>
      </button>
      {open && (
        <pre className="mb-1 ml-7 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-xs leading-relaxed">
          {group.steps.map((step) => (
            <DetailPart key={step.seq} step={step} getDetail={getDetail} />
          ))}
        </pre>
      )}
    </div>
  );
}

function formatBytes(bytes: number): string {
  if (bytes >= 1 << 20) return `${(bytes / (1 << 20)).toFixed(1)} MB`;
  if (bytes >= 1 << 10) return `${(bytes / (1 << 10)).toFixed(1)} KB`;
  return `${bytes} B`;
}

type MessageAttachment = { name: string; path: string; size: number };

const RASTER_UPLOAD_PATH = /^uploads\/(?!.*\.\.)[^\\\0]+\.(?:png|jpe?g|webp|gif)$/i;

function AttachmentPill({ attachment }: { attachment: MessageAttachment }) {
  return (
    <div
      className="flex min-w-0 max-w-full items-center gap-1.5 rounded-md border bg-card px-2 py-1 text-xs"
      title={attachment.path}
    >
      <PaperclipIcon className="size-3 shrink-0 text-primary" />
      <span className="max-w-[180px] truncate font-medium">{attachment.name}</span>
      <span className="shrink-0 tabular-nums text-muted-foreground">{formatBytes(attachment.size)}</span>
    </div>
  );
}

function AttachmentThumb({
  attachment,
  scope,
  enabled,
}: {
  attachment: MessageAttachment;
  scope: AttachmentScope;
  enabled: boolean;
}) {
  const [url, setUrl] = React.useState("");
  const [failed, setFailed] = React.useState(false);
  const [open, setOpen] = React.useState(false);

  React.useEffect(() => {
    if (!enabled) return;
    const controller = new AbortController();
    let objectUrl = "";
    setFailed(false);
    setUrl("");

    async function load() {
      try {
        const blob = await api.fetchChatAttachment(scope.scope, scope.id, attachment.path, controller.signal);
        if (controller.signal.aborted) return;
        if (blob.type && (!blob.type.startsWith("image/") || blob.type === "image/svg+xml")) {
          setFailed(true);
          return;
        }
        objectUrl = URL.createObjectURL(blob);
        setUrl(objectUrl);
      } catch {
        if (!controller.signal.aborted) setFailed(true);
      }
    }

    void load();
    return () => {
      controller.abort();
      if (objectUrl) URL.revokeObjectURL(objectUrl);
    };
  }, [attachment.path, enabled, scope.id, scope.scope]);

  if (failed) {
    return <AttachmentPill attachment={attachment} />;
  }

  return (
    <>
      <button
        type="button"
        disabled={!url}
        aria-label={`Open full preview of ${attachment.name}`}
        onClick={() => setOpen(true)}
        className="flex w-36 max-w-full flex-col overflow-hidden rounded-md border bg-card text-left text-xs transition-colors hover:bg-muted/40 focus-visible:outline-2 focus-visible:outline-ring disabled:cursor-default"
      >
        <div className="flex h-20 w-full items-center justify-center bg-muted/40">
          {url ? (
            <Image
              src={url}
              alt={`Uploaded image attachment ${attachment.name}`}
              width={144}
              height={80}
              unoptimized
              className="h-20 w-full object-cover"
            />
          ) : (
            <span role="status" className="text-muted-foreground text-xs">
              Loading...
            </span>
          )}
        </div>
        <span className="flex min-w-0 items-center justify-between gap-1.5 border-t px-2 py-1">
          <span className="min-w-0 truncate font-medium">{attachment.name}</span>
          <span className="shrink-0 tabular-nums text-muted-foreground">{formatBytes(attachment.size)}</span>
        </span>
      </button>

      {url && (
        <Dialog open={open} onOpenChange={setOpen}>
          <DialogContent className="sm:max-w-3xl">
            <DialogHeader>
              <DialogTitle className="break-words pr-8">{attachment.name}</DialogTitle>
              <DialogDescription className="font-mono text-xs [overflow-wrap:anywhere]">
                {attachment.path} ({formatBytes(attachment.size)})
              </DialogDescription>
            </DialogHeader>
            <div className="flex items-center justify-center overflow-hidden rounded-md border bg-muted/30 p-2">
              <Image
                src={url}
                alt={`Full preview of ${attachment.name}`}
                width={1280}
                height={960}
                unoptimized
                className="max-h-[70dvh] w-full object-contain"
              />
            </div>
          </DialogContent>
        </Dialog>
      )}
    </>
  );
}

// Uploaded user turns serialize as JSON; plain text may still start with "{".
function parseUserBody(body: string): { text: string; attachments: MessageAttachment[] } {
  if (body.startsWith("{")) {
    try {
      const parsed = JSON.parse(body);
      if (parsed && Array.isArray(parsed.attachments)) {
        return { text: typeof parsed.text === "string" ? parsed.text : "", attachments: parsed.attachments };
      }
    } catch {
      // Plain text that merely starts with "{".
    }
  }
  return { text: body, attachments: [] };
}

function UserRow({
  step,
  intent,
  getDetail,
  attachmentScope,
}: {
  step: Activity;
  intent?: boolean;
  getDetail: GetDetail;
  attachmentScope?: AttachmentScope;
}) {
  const Icon = intent ? CrosshairIcon : UserIcon;
  const [ref, inView] = useInView();
  const { value, error } = useDetail(getDetail, step.seq, inView && !step.detail);
  const { text, attachments } = parseUserBody(step.detail?.length ? step.detail : value || step.summary);

  return (
    <div ref={ref} className="mt-3 mb-2 flex min-w-0 justify-end gap-2">
      <div className="flex min-w-0 max-w-[85%] flex-col items-end gap-1.5">
        {attachments.length > 0 && (
          <div className="flex min-w-0 max-w-full flex-wrap justify-end gap-1.5">
            {attachments.map((attachment) =>
              attachmentScope && RASTER_UPLOAD_PATH.test(attachment.path) ? (
                <AttachmentThumb
                  key={attachment.path}
                  attachment={attachment}
                  scope={attachmentScope}
                  enabled={inView}
                />
              ) : (
                <AttachmentPill key={attachment.path} attachment={attachment} />
              ),
            )}
          </div>
        )}
        {text && (
          <div className="min-w-0 max-w-full whitespace-pre-wrap rounded-lg rounded-tr-sm bg-primary px-3 py-1.5 text-sm text-primary-foreground [overflow-wrap:anywhere]">
            {text}
          </div>
        )}
        {error}
        <ActivityTime ts={step.ts} />
      </div>
      <div className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/10">
        <Icon className="size-3.5 text-primary" />
      </div>
    </div>
  );
}

function AnswerBlock({ step, getDetail }: { step: Activity; getDetail: GetDetail }) {
  const [ref, inView] = useInView();
  const { value, error } = useDetail(getDetail, step.seq, inView);
  const full = value || step.summary;

  return (
    <div ref={ref} className="mt-1 mb-2 flex min-w-0 flex-col gap-1">
      <div
        className={`min-w-0 flex-1 break-words rounded-lg bg-muted px-3 py-2 ${
          step.is_error ? "text-red-700 text-sm dark:text-red-300" : ""
        }`}
      >
        {step.is_error ? <span className="whitespace-pre-wrap">{full}</span> : <Markdown text={full} />}
      </div>
      {error}
      <ActivityTime ts={step.ts} />
    </div>
  );
}

const MAX_DETAIL_CACHE_ENTRIES = 200;
const TRANSCRIPT_VIRTUALIZE_THRESHOLD = 60;
const TRANSCRIPT_VIRTUAL_OVERSCAN = 8;

function estimateGroupSize(group: Group | undefined): number {
  if (!group) return 48;
  switch (group.type) {
    case "round":
      return 32;
    case "tool":
      return group.progress && !group.result ? 140 : 36;
    case "msg":
      return 36;
    case "user":
      return 72;
    case "answer":
      return 96;
    case "intercept":
      return 112;
  }
}

function groupItemKey(group: Group): string {
  return `${group.type}-${group.key}`;
}

function TranscriptGroupItem({
  group,
  getDetail,
  showWorker,
  live,
  boundary,
  focusedSeq,
  openBlocks,
  onToggleBlock,
  attachmentScope,
  onInspectArtifact,
}: {
  group: Group;
  getDetail: GetDetail;
  showWorker: boolean;
  live?: boolean;
  boundary?: Activity;
  focusedSeq?: number;
  openBlocks: ReadonlyMap<string, boolean>;
  onToggleBlock: (key: string, defaultOpen?: boolean) => void;
  attachmentScope?: AttachmentScope;
  onInspectArtifact?: (artifact: InspectedArtifact) => void;
}) {
  if (group.type === "round") {
    return (
      <div className="my-2 flex items-center gap-2 font-medium text-xs text-muted-foreground">
        <span className="h-px flex-1 bg-border" />
        {group.label}
        <span className="h-px flex-1 bg-border" />
      </div>
    );
  }
  if (group.type === "user") {
    return <UserRow step={group.step} intent={group.intent} getDetail={getDetail} attachmentScope={attachmentScope} />;
  }
  if (group.type === "answer") {
    return <AnswerBlock step={group.step} getDetail={getDetail} />;
  }
  if (group.type === "tool") {
    const key = groupItemKey(group);
    const focused = focusedSeq != null && group.use?.seq === focusedSeq;
    return (
      <ToolBlock
        group={group}
        getDetail={getDetail}
        showWorker={showWorker}
        running={Boolean(live && !group.result && !group.use?.inherited && (!boundary || group.key > boundary.seq))}
        focused={focused}
        open={openBlocks.get(key) ?? focused}
        onToggle={() => onToggleBlock(key, focused)}
        onInspectArtifact={onInspectArtifact}
      />
    );
  }
  if (group.type === "intercept") {
    return <InterceptCard step={group.step} getDetail={getDetail} />;
  }
  const key = groupItemKey(group);
  return (
    <MessageBlock
      group={group}
      getDetail={getDetail}
      showWorker={showWorker}
      open={openBlocks.get(key) ?? false}
      onToggle={() => onToggleBlock(key, false)}
    />
  );
}

// Opt out of React Compiler memoization here because useVirtualizer returns a
// stable mutable instance whose getters produce fresh slices on scroll/resize.
function VirtualizedTranscriptGroups({
  groups,
  scrollElement,
  viewportHeight,
  scrollMargin,
  getDetail,
  showWorker,
  live,
  boundary,
  focusedSeq,
  openBlocks,
  onToggleBlock,
  attachmentScope,
  onInspectArtifact,
}: {
  groups: Group[];
  scrollElement: HTMLElement;
  viewportHeight: number;
  scrollMargin: number;
  getDetail: GetDetail;
  showWorker: boolean;
  live?: boolean;
  boundary?: Activity;
  focusedSeq?: number;
  openBlocks: ReadonlyMap<string, boolean>;
  onToggleBlock: (key: string, defaultOpen?: boolean) => void;
  attachmentScope?: AttachmentScope;
  onInspectArtifact?: (artifact: InspectedArtifact) => void;
}) {
  "use no memo";

  const virtualizer = useVirtualizer<HTMLElement, HTMLDivElement>({
    count: groups.length,
    getScrollElement: () => scrollElement,
    estimateSize: (index) => estimateGroupSize(groups[index]),
    getItemKey: (index) => {
      const group = groups[index];
      return group ? groupItemKey(group) : index;
    },
    measureElement: (element, entry, instance) => {
      const boxHeight = entry?.borderBoxSize?.[0]?.blockSize;
      if (boxHeight && boxHeight > 0) return Math.round(boxHeight);
      const rectHeight = element.getBoundingClientRect().height;
      if (rectHeight > 0) return Math.round(rectHeight);
      if (element.offsetHeight > 0) return element.offsetHeight;
      const index = instance.indexFromElement(element);
      const cached = instance.measurementsCache[index]?.size;
      return cached && cached > 0 ? cached : instance.options.estimateSize(index);
    },
    overscan: TRANSCRIPT_VIRTUAL_OVERSCAN,
    scrollMargin,
    initialRect: { width: scrollElement.clientWidth, height: viewportHeight },
    initialOffset: () => scrollElement.scrollTop,
    useFlushSync: false,
  });

  const focusedIndex = React.useMemo(() => {
    if (focusedSeq == null) return -1;
    return groups.findIndex((group) => group.type === "tool" && group.use?.seq === focusedSeq);
  }, [focusedSeq, groups]);

  const scrolledFocusRef = React.useRef<number | null>(null);
  React.useEffect(() => {
    if (focusedSeq == null || focusedIndex < 0) {
      scrolledFocusRef.current = null;
      return;
    }
    if (scrolledFocusRef.current === focusedSeq) return;
    scrolledFocusRef.current = focusedSeq;
    virtualizer.scrollToIndex(focusedIndex, { align: "center" });
  }, [focusedIndex, focusedSeq, virtualizer]);

  const virtualItems = virtualizer.getVirtualItems();

  return (
    <div data-virtualized="true" className="relative w-full" style={{ height: `${virtualizer.getTotalSize()}px` }}>
      {virtualItems.map((virtualRow) => {
        const group = groups[virtualRow.index];
        if (!group) return null;
        return (
          <div
            key={virtualRow.key}
            data-index={virtualRow.index}
            ref={virtualizer.measureElement}
            className="flex flex-col"
            style={{
              position: "absolute",
              top: 0,
              left: 0,
              width: "100%",
              transform: `translateY(${virtualRow.start - virtualizer.options.scrollMargin}px)`,
            }}
          >
            <TranscriptGroupItem
              group={group}
              getDetail={getDetail}
              showWorker={showWorker}
              live={live}
              boundary={boundary}
              focusedSeq={focusedSeq}
              openBlocks={openBlocks}
              onToggleBlock={onToggleBlock}
              attachmentScope={attachmentScope}
              onInspectArtifact={onInspectArtifact}
            />
          </div>
        );
      })}
    </div>
  );
}

function ExecView({
  activity,
  taskId,
  chat,
  live,
  fetchDetail,
  focusedSeq,
  scrollMargin = 0,
  attachmentScope,
  onInspectArtifact,
}: {
  activity: Activity[];
  taskId?: string;
  chat?: boolean;
  live?: boolean;
  fetchDetail?: GetDetail;
  focusedSeq?: number;
  scrollMargin?: number;
  attachmentScope?: AttachmentScope;
  onInspectArtifact?: (artifact: InspectedArtifact) => void;
}) {
  const listRef = React.useRef<HTMLDivElement | null>(null);
  const [scrollContainer, setScrollContainer] = React.useState<{ element: HTMLElement | null; height: number }>({
    element: null,
    height: 0,
  });

  React.useLayoutEffect(() => {
    const viewport = (listRef.current?.closest(SCROLL_VIEWPORT) as HTMLElement | null) ?? null;
    if (!viewport) {
      setScrollContainer((prev) => (prev.element === null && prev.height === 0 ? prev : { element: null, height: 0 }));
      return;
    }
    const update = () => {
      const nextHeight = viewport.clientHeight;
      setScrollContainer((prev) =>
        prev.element === viewport && prev.height === nextHeight ? prev : { element: viewport, height: nextHeight },
      );
    };
    update();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(update);
    observer.observe(viewport);
    return () => observer.disconnect();
  }, []);

  const groups = React.useMemo(() => groupSteps(activity, Boolean(chat)), [activity, chat]);
  const showWorker = activity.some((step) => step.worker !== activity[0].worker);
  const boundary = live
    ? activity.findLast(
        (step) =>
          step.kind === "round" ||
          step.kind === "result" ||
          (step.kind === "text" && step.is_error) ||
          (chat && step.kind === "user"),
      )
    : undefined;
  const [cache] = React.useState(() => new Map<number, Promise<string>>());
  const getDetail = React.useCallback(
    (seq: number) => {
      const existing = cache.get(seq);
      if (existing) {
        cache.delete(seq);
        cache.set(seq, existing);
        return existing;
      }
      const request = fetchDetail
        ? fetchDetail(seq)
        : api.activityDetail(seq, taskId).then((result) => result.detail ?? "");
      cache.set(seq, request);
      while (cache.size > MAX_DETAIL_CACHE_ENTRIES) {
        const oldest = cache.keys().next().value;
        if (oldest === undefined) break;
        cache.delete(oldest);
      }
      void request.catch(() => {
        if (cache.get(seq) === request) cache.delete(seq);
      });
      return request;
    },
    [cache, fetchDetail, taskId],
  );

  const [openBlocks, setOpenBlocks] = React.useState<ReadonlyMap<string, boolean>>(() => new Map());
  const lastFocusedSeqRef = React.useRef<number | undefined>(undefined);
  React.useEffect(() => {
    if (focusedSeq == null) {
      lastFocusedSeqRef.current = undefined;
      return;
    }
    if (lastFocusedSeqRef.current === focusedSeq) return;
    const match = groups.find((group) => group.type === "tool" && group.use?.seq === focusedSeq);
    if (!match) return;
    lastFocusedSeqRef.current = focusedSeq;
    const key = groupItemKey(match);
    setOpenBlocks((prev) => {
      if (prev.get(key) === true) return prev;
      const next = new Map(prev);
      next.set(key, true);
      return next;
    });
  }, [focusedSeq, groups]);

  const onToggleBlock = React.useCallback((key: string, defaultOpen = false) => {
    setOpenBlocks((prev) => {
      const current = prev.get(key) ?? defaultOpen;
      const next = new Map(prev);
      next.set(key, !current);
      return next;
    });
  }, []);

  const shouldVirtualize =
    groups.length >= TRANSCRIPT_VIRTUALIZE_THRESHOLD && scrollContainer.element !== null && scrollContainer.height > 0;

  return (
    <div ref={listRef} className="flex flex-col">
      {shouldVirtualize && scrollContainer.element ? (
        <VirtualizedTranscriptGroups
          groups={groups}
          scrollElement={scrollContainer.element}
          viewportHeight={scrollContainer.height}
          scrollMargin={scrollMargin}
          getDetail={getDetail}
          showWorker={showWorker}
          live={live}
          boundary={boundary}
          focusedSeq={focusedSeq}
          openBlocks={openBlocks}
          onToggleBlock={onToggleBlock}
          attachmentScope={attachmentScope}
          onInspectArtifact={onInspectArtifact}
        />
      ) : (
        groups.map((group) => (
          <TranscriptGroupItem
            key={groupItemKey(group)}
            group={group}
            getDetail={getDetail}
            showWorker={showWorker}
            live={live}
            boundary={boundary}
            focusedSeq={focusedSeq}
            openBlocks={openBlocks}
            onToggleBlock={onToggleBlock}
            attachmentScope={attachmentScope}
            onInspectArtifact={onInspectArtifact}
          />
        ))
      )}
    </div>
  );
}

export const Transcript = React.memo(function Transcript({
  activity,
  live,
  taskId,
  conversationId,
  chat,
  fetchDetail,
  focusedSeq,
  attachmentScope,
  operatorQuestions,
  onRefreshOperatorQuestions,
  onOpenScopeRules,
  onScopeUpdated,
}: {
  activity: Activity[];
  live?: boolean;
  taskId?: string;
  conversationId?: number;
  chat?: boolean;
  fetchDetail?: (seq: number) => Promise<string>;
  focusedSeq?: number;
  attachmentScope?: AttachmentScope;
  operatorQuestions?: OperatorQuestion[];
  onRefreshOperatorQuestions?: () => void;
  onOpenScopeRules?: () => void;
  onScopeUpdated?: () => void;
}) {
  const transcriptRef = React.useRef<HTMLDivElement>(null);
  const [focusPadding, setFocusPadding] = React.useState(0);
  const [inspectedArtifact, setInspectedArtifact] = React.useState<InspectedArtifact | null>(null);

  React.useLayoutEffect(() => {
    if (focusedSeq == null) {
      setFocusPadding(0);
      return;
    }
    const viewport = transcriptRef.current?.closest(SCROLL_VIEWPORT);
    if (!viewport) return;
    const measure = () => setFocusPadding(viewport.clientHeight / 2);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(viewport);
    return () => observer.disconnect();
  }, [focusedSeq]);

  return (
    <div
      ref={transcriptRef}
      className="flex flex-col gap-1"
      style={focusPadding ? { paddingBlock: focusPadding } : undefined}
    >
      <ExecView
        key={conversationId == null ? `activity-task-${taskId}` : `activity-conversation-${conversationId}`}
        activity={activity}
        taskId={taskId}
        chat={chat}
        live={live}
        fetchDetail={fetchDetail}
        focusedSeq={focusedSeq}
        scrollMargin={focusPadding}
        attachmentScope={attachmentScope}
        onInspectArtifact={taskId ? setInspectedArtifact : undefined}
      />
      {taskId && (
        <ArtifactViewerSheet
          open={inspectedArtifact !== null}
          onOpenChange={(open) => {
            if (!open) setInspectedArtifact(null);
          }}
          taskId={taskId}
          artifactName={inspectedArtifact?.name ?? ""}
          initialBytes={inspectedArtifact?.bytes}
          initialSha256={inspectedArtifact?.sha256}
        />
      )}
      {(Boolean(taskId) || Boolean(conversationId)) && (
        <OperatorQuestions
          key={conversationId ? `conversation-${conversationId}` : `task-${taskId}`}
          owner={conversationId ? "conversations" : "tasks"}
          ownerId={String(conversationId ?? taskId)}
          activity={activity}
          live={live}
          providedQuestions={operatorQuestions}
          onRefreshProvided={onRefreshOperatorQuestions}
          onOpenScopeRules={onOpenScopeRules}
          onScopeUpdated={onScopeUpdated}
        />
      )}
      {live && (
        <div className="flex items-center gap-2 pt-1 pl-2 text-muted-foreground text-xs">
          <span className="flex gap-1">
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.3s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.15s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500" />
          </span>
          Live streaming...
        </div>
      )}
    </div>
  );
});
