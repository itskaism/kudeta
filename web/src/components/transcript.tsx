"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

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

import { ApprovalDetail } from "@/components/approval-records";
import { Markdown } from "@/components/markdown";
import { OperatorQuestions } from "@/components/operator-questions";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { api } from "@/lib/api";
import type { Activity, InterceptPending } from "@/lib/types";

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
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) setInView(true);
      },
      { root: element.closest(SCROLL_VIEWPORT) as HTMLElement | null, rootMargin },
    );
    observer.observe(element);
    return () => observer.disconnect();
  }, [inView, rootMargin]);

  return [ref, inView];
}

type Group =
  | { type: "user"; key: number; step: Activity; intent?: boolean }
  | { type: "answer"; key: number; step: Activity }
  | { type: "round"; key: number; label: string }
  | { type: "tool"; key: number; worker: string; use?: Activity; result?: Activity }
  | { type: "msg"; key: number; worker: string; steps: Activity[] }
  | { type: "intercept"; key: number; step: Activity };

// Pairs tool results with their use by id (parallel tools may interleave) and
// coalesces consecutive conversational steps from one worker into one message.
function groupSteps(steps: Activity[], chat: boolean): Group[] {
  const groups: Group[] = [];
  const toolsByID = new Map<string, Extract<Group, { type: "tool" }>>();

  for (const step of steps) {
    if (step.kind === "usage") continue;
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
      if (group && !group.result) group.result = step;
      else groups.push({ type: "tool", key: step.seq, worker: step.worker, result: step });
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

function InterceptCard({ step, getDetail }: { step: Activity; getDetail: (seq: number) => Promise<string> }) {
  const pendingId = React.useMemo(() => {
    const match = /\(#(\d+)\)/.exec(step.summary);
    return match ? Number.parseInt(match[1], 10) : null;
  }, [step.summary]);
  const toolName = React.useMemo(() => {
    const match = /tool\s+(\S+)\s+requests/.exec(step.summary);
    return match ? match[1] : step.summary;
  }, [step.summary]);

  const [detail, setDetail] = React.useState<Record<string, unknown> | null>(null);
  const [decided, setDecided] = React.useState<"allowed" | "denied" | "timeout" | null>(null);
  const [deciding, setDeciding] = React.useState(false);
  const [expanded, setExpanded] = React.useState(false);
  const [pending, setPending] = React.useState<InterceptPending | null>(null);
  const [statusError, setStatusError] = React.useState("");
  const [retry, setRetry] = React.useState(0);

  React.useEffect(() => {
    let live = true;
    getDetail(step.seq)
      .then((raw) => {
        if (!live || !raw) return;
        try {
          setDetail(JSON.parse(raw));
        } catch {
          // Detail is display-only; malformed JSON is ignored.
        }
      })
      .catch(() => undefined);
    return () => {
      live = false;
    };
  }, [step.seq, getDetail]);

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

  const inputPreview = detail?.input ? JSON.stringify(detail.input).slice(0, 200) : null;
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
  focused = false,
}: {
  group: Extract<Group, { type: "tool" }>;
  getDetail: (seq: number) => Promise<string>;
  showWorker?: boolean;
  focused?: boolean;
}) {
  const [open, setOpen] = React.useState(focused);
  const targetRef = React.useRef<HTMLElement>(null);
  const [detail, setDetail] = React.useState<string | null>(null);
  const loadedKey = React.useRef<string | null>(null);
  const { use, result } = group;
  const toolName = use?.tool || result?.tool || "Tool";
  const ToolIcon = toolName === "Bash" ? Terminal : Wrench;
  const running = !result;
  const ok = Boolean(result) && !result?.is_error;
  const tone = running
    ? "text-muted-foreground"
    : ok
      ? "text-emerald-800 dark:text-emerald-300"
      : "text-red-700 dark:text-red-300";
  const rawCommand =
    use && use.summary.startsWith(toolName) ? use.summary.slice(toolName.length).trimStart() : (use?.summary ?? "");
  const command = toolInputText(toolName, rawCommand);
  const statusText = running ? "Running…" : ok ? "✓" : "✕ Failed";

  // Keyed by the seqs being loaded: a result arriving after expansion refetches.
  const detailKey = `${use?.seq ?? ""}:${result?.seq ?? ""}`;
  React.useEffect(() => {
    if (!open || loadedKey.current === detailKey) return;
    let live = true;
    const segments: { label: string; seq: number }[] = [];
    if (use) segments.push({ label: "Command", seq: use.seq });
    if (result) segments.push({ label: `Output${result.is_error ? " ✕" : " ✓"}`, seq: result.seq });
    void Promise.all(
      segments.map((segment) =>
        getDetail(segment.seq)
          .then((value) => value || "(empty)")
          .catch(() => "(failed to load)"),
      ),
    ).then((parts) => {
      if (!live) return;
      setDetail(
        segments
          .map(
            (segment, index) =>
              `[${segment.label}]\n${segment.label === "Command" ? toolInputText(toolName, parts[index]) : parts[index]}`,
          )
          .join("\n\n"),
      );
      loadedKey.current = detailKey;
    });
    return () => {
      live = false;
    };
  }, [open, detailKey, use, result, getDetail, toolName]);

  const scrolledRef = React.useRef(false);
  React.useEffect(() => {
    scrolledRef.current = false;
    if (focused) setOpen(true);
  }, [focused]);

  React.useEffect(() => {
    if (!focused || !open || detail === null || scrolledRef.current) return;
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
  }, [focused, open, detail]);

  return (
    <section
      ref={targetRef}
      aria-label={focused ? `Focused tool call #${use?.seq}` : undefined}
      className={focused ? "rounded-lg border-2 border-primary bg-primary/5 p-3 text-xs" : "text-xs"}
    >
      <button
        type="button"
        onClick={() => setOpen((current) => !current)}
        className="flex w-full items-start gap-2 py-1 text-left hover:bg-muted/40"
      >
        <span className="mt-0.5 text-muted-foreground">
          {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
        </span>
        <ToolIcon className={`mt-0.5 size-3.5 shrink-0 ${running ? "text-sky-700 dark:text-sky-300" : tone}`} />
        {showWorker && <span className={laneChip(group.worker)}>{group.worker}</span>}
        <span className="shrink-0 font-medium text-sky-700 dark:text-sky-300">{toolName}</span>
        {command && <span className="min-w-0 flex-1 truncate font-mono text-muted-foreground">{command}</span>}
        <span className={`ml-auto shrink-0 font-medium ${tone}`}>{statusText}</span>
      </button>
      {open && (
        <pre className="mb-1 ml-7 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-xs leading-relaxed">
          {detail ?? "Loading…"}
        </pre>
      )}
    </section>
  );
}

function MessageBlock({
  group,
  getDetail,
  showWorker,
}: {
  group: Extract<Group, { type: "msg" }>;
  getDetail: (seq: number) => Promise<string>;
  showWorker?: boolean;
}) {
  const [open, setOpen] = React.useState(false);
  const [detail, setDetail] = React.useState<string | null>(null);
  const loadedKey = React.useRef<string | null>(null);
  const spoken = group.steps.filter((step) => step.kind !== "thinking");
  const hasThinking = group.steps.some((step) => step.kind === "thinking");
  const isError = group.steps.some((step) => step.is_error);
  const body = (spoken.length ? spoken : group.steps).map((step) => step.summary).join("  ") || "…";
  const Icon = isError ? Flag : MessageSquare;
  const tone = isError ? "text-red-700 dark:text-red-300" : "text-foreground";

  const detailKey = group.steps.map((step) => step.seq).join(",");
  React.useEffect(() => {
    if (!open || loadedKey.current === detailKey) return;
    let live = true;
    void Promise.all(
      group.steps.map((step) =>
        getDetail(step.seq)
          .then((value) => value || step.summary)
          .catch(() => step.summary),
      ),
    ).then((parts) => {
      if (!live) return;
      setDetail(group.steps.map((step, index) => `[${kindLabel(step.kind)}]\n${parts[index]}`).join("\n\n"));
      loadedKey.current = detailKey;
    });
    return () => {
      live = false;
    };
  }, [open, detailKey, group.steps, getDetail]);

  return (
    <div className="text-xs">
      <button
        type="button"
        onClick={() => setOpen((current) => !current)}
        className="flex w-full items-start gap-2 py-1 text-left hover:bg-muted/40"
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
          {detail ?? "Loading…"}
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
}: {
  step: Activity;
  intent?: boolean;
  getDetail: (seq: number) => Promise<string>;
}) {
  const Icon = intent ? CrosshairIcon : UserIcon;
  const [ref, inView] = useInView();
  const inline = step.detail && step.detail.length > 0 ? step.detail : null;
  const [full, setFull] = React.useState<string | null>(inline);

  React.useEffect(() => {
    if (inline || !inView) return;
    let live = true;
    getDetail(step.seq)
      .then((detail) => {
        if (live) setFull(detail || step.summary);
      })
      .catch(() => {
        if (live) setFull(step.summary);
      });
    return () => {
      live = false;
    };
  }, [inView, step.seq, getDetail, step.summary, inline]);

  const { text, attachments } = parseUserBody(full ?? step.summary);

  return (
    <div ref={ref} className="mt-3 mb-2 flex min-w-0 justify-end gap-2">
      <div className="flex min-w-0 max-w-[85%] flex-col items-end gap-1.5">
        {attachments.length > 0 && (
          <div className="flex min-w-0 max-w-full flex-wrap justify-end gap-1.5">
            {attachments.map((attachment) => (
              <div
                key={attachment.path}
                className="flex min-w-0 max-w-full items-center gap-1.5 rounded-md border bg-card px-2 py-1 text-xs shadow-sm"
                title={attachment.path}
              >
                <PaperclipIcon className="size-3 shrink-0 text-primary" />
                <span className="max-w-[180px] truncate font-medium">{attachment.name}</span>
                <span className="shrink-0 text-muted-foreground">{formatBytes(attachment.size)}</span>
              </div>
            ))}
          </div>
        )}
        {text && (
          <div className="min-w-0 max-w-full whitespace-pre-wrap rounded-lg rounded-tr-sm bg-primary px-3 py-1.5 text-sm text-primary-foreground [overflow-wrap:anywhere]">
            {text}
          </div>
        )}
        <ActivityTime ts={step.ts} />
      </div>
      <div className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/10">
        <Icon className="size-3.5 text-primary" />
      </div>
    </div>
  );
}

function AnswerBlock({ step, getDetail }: { step: Activity; getDetail: (seq: number) => Promise<string> }) {
  const [ref, inView] = useInView();
  const [full, setFull] = React.useState<string | null>(null);

  React.useEffect(() => {
    if (!inView) return;
    let live = true;
    getDetail(step.seq)
      .then((detail) => {
        if (live) setFull(detail || step.summary);
      })
      .catch(() => {
        if (live) setFull(step.summary);
      });
    return () => {
      live = false;
    };
  }, [inView, step.seq, getDetail, step.summary]);

  return (
    <div ref={ref} className="mt-1 mb-2 flex min-w-0 flex-col gap-1">
      <div
        className={`min-w-0 flex-1 break-words rounded-lg bg-muted px-3 py-2 ${
          step.is_error ? "text-red-700 text-sm dark:text-red-300" : ""
        }`}
      >
        {step.is_error ? (
          <span className="whitespace-pre-wrap">{full ?? step.summary}</span>
        ) : (
          <Markdown text={full ?? step.summary} />
        )}
      </div>
      <ActivityTime ts={step.ts} />
    </div>
  );
}

function ExecView({
  activity,
  taskId,
  chat,
  fetchDetail,
  focusedSeq,
}: {
  activity: Activity[];
  taskId?: string;
  chat?: boolean;
  fetchDetail?: (seq: number) => Promise<string>;
  focusedSeq?: number;
}) {
  const showWorker = new Set(activity.map((step) => step.worker)).size > 1;
  const getDetail = React.useCallback(
    (seq: number) =>
      fetchDetail ? fetchDetail(seq) : api.activityDetail(seq, taskId).then((result) => result.detail ?? ""),
    [fetchDetail, taskId],
  );

  return (
    <div className="flex flex-col">
      {groupSteps(activity, Boolean(chat)).map((group) => {
        if (group.type === "round") {
          return (
            <div
              key={`r${group.key}`}
              className="my-2 flex items-center gap-2 font-medium text-xs text-muted-foreground"
            >
              <span className="h-px flex-1 bg-border" />
              {group.label}
              <span className="h-px flex-1 bg-border" />
            </div>
          );
        }
        if (group.type === "user") {
          return <UserRow key={`u${group.key}`} step={group.step} intent={group.intent} getDetail={getDetail} />;
        }
        if (group.type === "answer") {
          return <AnswerBlock key={`a${group.key}`} step={group.step} getDetail={getDetail} />;
        }
        if (group.type === "tool") {
          return (
            <ToolBlock
              key={`t${group.key}`}
              group={group}
              getDetail={getDetail}
              showWorker={showWorker}
              focused={focusedSeq != null && group.use?.seq === focusedSeq}
            />
          );
        }
        if (group.type === "intercept") {
          return <InterceptCard key={`ic${group.key}`} step={group.step} getDetail={getDetail} />;
        }
        return <MessageBlock key={`m${group.key}`} group={group} getDetail={getDetail} showWorker={showWorker} />;
      })}
    </div>
  );
}

export function Transcript({
  activity,
  live,
  taskId,
  conversationId,
  chat,
  fetchDetail,
  focusedSeq,
}: {
  activity: Activity[];
  live?: boolean;
  taskId?: string;
  conversationId?: number;
  chat?: boolean;
  fetchDetail?: (seq: number) => Promise<string>;
  focusedSeq?: number;
}) {
  const transcriptRef = React.useRef<HTMLDivElement>(null);
  const [focusPadding, setFocusPadding] = React.useState(0);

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
      <ExecView activity={activity} taskId={taskId} chat={chat} fetchDetail={fetchDetail} focusedSeq={focusedSeq} />
      {(Boolean(taskId) || Boolean(conversationId)) && (
        <OperatorQuestions
          key={conversationId ? `conversation-${conversationId}` : `task-${taskId}`}
          owner={conversationId ? "conversations" : "tasks"}
          ownerId={String(conversationId ?? taskId)}
          activity={activity}
          live={live}
        />
      )}
      {live && (
        <div className="flex items-center gap-2 pt-1 pl-2 text-muted-foreground text-xs">
          <span className="flex gap-1">
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.3s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.15s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500" />
          </span>
          Live streaming…
        </div>
      )}
    </div>
  );
}
