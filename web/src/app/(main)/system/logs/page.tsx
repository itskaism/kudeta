// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APP_CONFIG } from "@/config/app-config";
import { http, sseUrl } from "@/lib/api";
import { MOCK } from "@/lib/mock/enabled";
import type { LogLine } from "@/lib/types";
import { cn } from "@/lib/utils";

const MOCK_LOGS: LogLine[] = [
  {
    seq: 1,
    ts: "2026-07-26T03:55:00Z",
    level: "info",
    tag: "engine",
    text: `${APP_CONFIG.name} v${APP_CONFIG.version} backend listening on :8787 (workers=3)`,
  },
  {
    seq: 2,
    ts: "2026-07-26T03:55:01Z",
    level: "info",
    tag: "config",
    text: "LLM configured from DB: anthropic / claude-opus-4-8",
  },
  {
    seq: 3,
    ts: "2026-07-26T03:56:10Z",
    level: "info",
    tag: "planner",
    text: "task t-acme-web: planning round 3, generated intent i-4",
  },
  {
    seq: 4,
    ts: "2026-07-26T03:57:00Z",
    level: "warn",
    tag: "guard",
    text: "block bash: target out of bounds, out.evil.example is not in scope",
  },
  {
    seq: 5,
    ts: "2026-07-26T03:57:30Z",
    level: "info",
    tag: "work#1",
    text: "report_finding: Default Credentials (high) saved to database",
  },
  {
    seq: 6,
    ts: "2026-07-26T03:58:20Z",
    level: "error",
    tag: "work#3",
    text: "intercept: mysqldump matched a destructive rule, awaiting manual approval",
  },
];

const LEVEL_TONE: Record<LogLine["level"], string> = {
  info: "text-foreground/80",
  warn: "text-amber-800 dark:text-amber-400",
  error: "text-red-700 dark:text-red-400",
};

const LEVEL_DOT: Record<LogLine["level"], string> = {
  info: "bg-muted-foreground/40",
  warn: "bg-amber-500",
  error: "bg-red-500",
};

const LEVELS = ["all", "info", "warn", "error"] as const;

function formatTime(ts: string) {
  const date = new Date(ts);
  if (Number.isNaN(date.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

const RETENTION = 5000;
const PAGE = 200;
type Level = (typeof LEVELS)[number];
type Filter = { level: Level; query: string };

type Block = {
  rows: LogLine[];
  firstId?: number;
  warnings: number;
  errors: number;
};

function block(rows: LogLine[]): Block {
  let warnings = 0;
  let errors = 0;
  let firstId: number | undefined;
  for (const row of rows) {
    if (row.level === "warn") warnings++;
    if (row.level === "error") errors++;
    if (row.db_id && (!firstId || row.db_id < firstId)) firstId = row.db_id;
  }
  return { rows, warnings, errors, firstId };
}

function blocks(rows: LogLine[]) {
  const result: Block[] = [];
  for (let i = 0; i < rows.length; i += PAGE) result.push(block(rows.slice(i, i + PAGE)));
  return result;
}

// History grows toward the oldest record. The live tail grows the other way.
function retain(parts: Block[], older: boolean) {
  let excess = parts.reduce((sum, part) => sum + part.rows.length, 0) - RETENTION;
  while (excess > 0) {
    const index = older ? parts.length - 1 : 0;
    const rows = parts[index].rows;
    if (rows.length <= excess) parts.splice(index, 1);
    else parts[index] = block(older ? rows.slice(0, -excess) : rows.slice(excess));
    excess -= rows.length;
  }
  return parts;
}

function append(current: Block[], batch: LogLine[]) {
  if (batch.length >= RETENTION) return blocks(batch.slice(-RETENTION));
  const last = current.at(-1);
  if (last && last.rows.length < PAGE) {
    return retain([...current.slice(0, -1), ...blocks([...last.rows, ...batch])], false);
  }
  return retain([...current, ...blocks(batch)], false);
}

type LogState = {
  tail: Block[];
  frozen: Block[] | null;
  waiting: number;
  endOfHistory?: number;
};
type LogAction =
  | { type: "pause" | "resume" | "clear" }
  | { type: "receive"; rows: LogLine[] }
  | { type: "older"; rows: LogLine[]; before: number; hasMore: boolean };

const initial: LogState = { tail: [], frozen: null, waiting: 0 };

function update(state: LogState, action: LogAction): LogState {
  switch (action.type) {
    case "clear":
      return initial;
    case "pause":
      return state.frozen ? state : { ...state, frozen: state.tail };
    case "resume":
      return { ...state, frozen: null, waiting: 0 };
    case "receive":
      return {
        ...state,
        tail: append(state.tail, action.rows),
        waiting: state.frozen ? state.waiting + action.rows.length : 0,
      };
    case "older": {
      const ids = new Set<number>();
      const older = blocks(
        action.rows.filter(({ db_id: id }) => {
          if (!id || id >= action.before || ids.has(id)) return false;
          ids.add(id);
          return true;
        }),
      );
      return {
        ...state,
        frozen: retain([...older, ...(state.frozen ?? state.tail)], true),
        tail: retain([...older, ...state.tail], false),
        endOfHistory: action.hasMore && older.length ? undefined : (older[0]?.firstId ?? action.before),
      };
    }
  }
}

function matches({ query, level }: Filter) {
  const needle = query.toLowerCase().trim();
  const cache = new WeakMap<Block, LogLine[]>();
  return (part: Block) => {
    if (level === "all" && !needle) return part.rows;
    let rows = cache.get(part);
    if (!rows) {
      rows = part.rows.filter(
        (line) =>
          (level === "all" || line.level === level) &&
          (!needle || line.text.toLowerCase().includes(needle) || line.tag.toLowerCase().includes(needle)),
      );
      cache.set(part, rows);
    }
    return rows;
  };
}

const LogRow = React.memo(function LogRow({ line }: { line: LogLine }) {
  const body =
    line.tag && line.text.startsWith(`[${line.tag}]`) ? line.text.slice(line.tag.length + 2).trimStart() : line.text;
  return (
    <div className="hover:bg-muted/40 flex flex-wrap items-start sm:flex-nowrap gap-2 px-1 py-0.5">
      <span className={cn("mt-1.5 size-1.5 shrink-0 rounded-full", LEVEL_DOT[line.level])} />
      <span className="text-muted-foreground shrink-0 tabular-nums">{formatTime(line.ts)}</span>
      {line.tag && (
        <span className="bg-muted text-foreground/70 shrink-0 rounded px-1 max-w-full break-all text-xs">
          {line.tag}
        </span>
      )}
      <span className={cn("min-w-0 basis-full break-all sm:basis-auto whitespace-pre-wrap", LEVEL_TONE[line.level])}>
        {body}
      </span>
    </div>
  );
});

export default function LogsPage() {
  const [state, dispatch] = React.useReducer(update, initial);
  const [query, setQuery] = React.useState("");
  const [level, setLevel] = React.useState<Level>("all");
  const [connection, setConnection] = React.useState<"connecting" | "connected" | "reconnecting" | "offline">(
    "connecting",
  );
  const [history, setHistory] = React.useState<"idle" | "loading" | "failed">("idle");
  const [offset, setOffset] = React.useState<number | null>(null);
  const viewport = React.useRef<HTMLDivElement>(null);
  const historyRequest = React.useRef<AbortController | null>(null);
  const flushRef = React.useRef<(() => void) | null>(null);
  const reconnect = React.useRef<(() => void) | null>(null);
  const paused = state.frozen !== null;
  const visible = state.frozen ?? state.tail;

  React.useEffect(() => {
    if (MOCK) {
      dispatch({ type: "clear" });
      dispatch({ type: "receive", rows: MOCK_LOGS });
      setConnection("connected");
      return;
    }
    const seen = new Map<number, number | undefined>();
    const ids = new Set<number>();
    let batch: LogLine[] = [];
    let frame: number | undefined;
    let source: EventSource;
    function flush() {
      if (frame !== undefined) cancelAnimationFrame(frame);
      frame = undefined;
      if (!batch.length) return;
      dispatch({ type: "receive", rows: batch });
      batch = [];
    }
    function receive(event: MessageEvent) {
      let line: LogLine;
      try {
        line = JSON.parse(event.data) as LogLine;
      } catch {
        return;
      }
      if (!line?.seq || typeof line.text !== "string" || typeof line.tag !== "string") return;
      if (seen.has(line.seq) || (line.db_id && ids.has(line.db_id))) return;
      seen.set(line.seq, line.db_id);
      if (line.db_id) ids.add(line.db_id);
      if (seen.size > RETENTION) {
        const oldest = seen.keys().next().value;
        if (oldest !== undefined) {
          const id = seen.get(oldest);
          if (id) ids.delete(id);
          seen.delete(oldest);
        }
      }
      batch.push(line);
      if (batch.length >= PAGE) flush();
      else if (frame === undefined) frame = requestAnimationFrame(flush);
    }
    function connect() {
      source?.close();
      setConnection("connecting");
      source = new EventSource(sseUrl("/api/logs/stream?since=0"));
      source.onopen = () => setConnection("connected");
      source.onerror = () => setConnection(source.readyState === EventSource.CLOSED ? "offline" : "reconnecting");
      source.onmessage = receive;
    }
    reconnect.current = connect;
    flushRef.current = flush;
    connect();
    return () => {
      source.close();
      historyRequest.current?.abort();
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, []);

  const filter = React.useMemo(() => matches({ query, level }), [query, level]);
  const view = React.useMemo(() => {
    let total = 0,
      warn = 0,
      error = 0,
      count = 0;
    let before: number | undefined;
    const results = visible.map((part) => {
      before ??= part.firstId;
      total += part.rows.length;
      warn += part.warnings;
      error += part.errors;
      const rows = filter(part);
      count += rows.length;
      return rows;
    });
    const start = offset === null ? Math.max(0, count - PAGE) : Math.min(offset, Math.max(0, count - 1));
    const rows: LogLine[] = [];
    let skip = start;
    for (const group of results) {
      if (skip >= group.length) {
        skip -= group.length;
        continue;
      }
      for (let index = skip; index < group.length && rows.length < PAGE; index++) rows.push(group[index]);
      if (rows.length === PAGE) break;
      skip = 0;
    }
    return { total, warn, error, count, start, rows, before };
  }, [visible, filter, offset]);

  React.useLayoutEffect(() => {
    const el = viewport.current;
    if (!el || !view.rows.length) return;
    if (!paused) el.scrollTop = el.scrollHeight;
    else if (offset !== null) el.scrollTop = 0;
  }, [view.rows, paused, offset]);

  function pause() {
    flushRef.current?.();
    dispatch({ type: "pause" });
  }

  function reset(type: "clear" | "resume") {
    historyRequest.current?.abort();
    setHistory("idle");
    setOffset(null);
    flushRef.current?.();
    dispatch({ type });
  }

  async function loadOlderHistory() {
    const before = view.before;
    if (!before || history === "loading") return;
    pause();
    const controller = new AbortController();
    historyRequest.current = controller;
    setHistory("loading");
    try {
      const payload = await http<{ items: LogLine[]; has_more: boolean }>(
        `/logs/history?before=${before}&limit=${PAGE}`,
        { signal: controller.signal },
      );
      if (controller.signal.aborted) return;
      dispatch({ type: "older", rows: payload.items, before, hasMore: payload.has_more });
      setOffset(0);
      setHistory("idle");
    } catch {
      if (!controller.signal.aborted) setHistory("failed");
    }
  }

  function page(start: number) {
    pause();
    setOffset(start);
  }

  return (
    <div className="flex min-w-0 flex-1 flex-col gap-3">
      <h1 className="text-2xl font-semibold tracking-tight">System logs</h1>
      <div className="flex flex-wrap items-center gap-2">
        <label htmlFor="log-filter" className="text-sm">
          Text or tag
        </label>
        <Input
          id="log-filter"
          value={query}
          onChange={(event) => {
            setQuery(event.target.value);
            setOffset(null);
          }}
          className="max-w-xs"
        />
        <fieldset className="flex flex-wrap items-center gap-1">
          <legend className="float-left mr-1 text-sm">Level</legend>
          {LEVELS.map((entry) => (
            <Button
              key={entry}
              size="sm"
              variant={level === entry ? "default" : "outline"}
              aria-pressed={level === entry}
              onClick={() => {
                setLevel(entry);
                setOffset(null);
              }}
            >
              {entry === "all" ? "All" : entry}
            </Button>
          ))}
        </fieldset>
        <Button
          size="sm"
          variant={paused ? "default" : "outline"}
          aria-pressed={paused}
          onClick={() => (paused ? reset("resume") : pause())}
        >
          {paused ? "Resume" : "Pause"}
        </Button>
        <Button size="sm" variant="outline" onClick={() => reset("clear")}>
          Clear
        </Button>
        {paused && (
          <span className="text-sm">
            {state.waiting} new {state.waiting === 1 ? "line" : "lines"}
            {state.waiting > RETENTION ? " · Only the latest 5,000 are retained" : ""}
          </span>
        )}
      </div>
      {connection !== "connected" && (
        <div role="status" className="flex flex-wrap items-center gap-2 text-sm">
          {connection === "connecting"
            ? "Connecting to logs…"
            : connection === "offline"
              ? "Log stream disconnected."
              : "Log stream interrupted. Reconnecting…"}
          {connection !== "connecting" && (
            <Button variant="outline" size="sm" onClick={() => reconnect.current?.()}>
              Retry
            </Button>
          )}
        </div>
      )}
      <div className="flex flex-wrap items-center gap-2 text-xs">
        {view.before &&
          view.before > 1 &&
          view.before !== state.endOfHistory &&
          (history === "failed" ? (
            <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
              Could not load older logs.{" "}
              <Button type="button" variant="outline" size="sm" onClick={loadOlderHistory}>
                Retry
              </Button>
            </div>
          ) : (
            <Button size="sm" variant="outline" disabled={history === "loading"} onClick={loadOlderHistory}>
              {history === "loading" ? "Loading…" : "Load older logs"}
            </Button>
          ))}
        {view.start > 0 && (
          <Button size="sm" variant="outline" onClick={() => page(Math.max(0, view.start - PAGE))}>
            Previous
          </Button>
        )}
        {view.count > PAGE && (
          <span>
            {view.start + 1}–{view.start + view.rows.length} of {view.count}
          </span>
        )}
        {view.start + PAGE < view.count && (
          <Button size="sm" variant="outline" onClick={() => page(view.start + PAGE)}>
            Next
          </Button>
        )}
        {(connection === "connected" || view.total > 0) && (
          <span className="text-muted-foreground ml-auto tabular-nums">
            {view.total} lines · {view.warn} warnings · {view.error} errors
          </span>
        )}
      </div>
      <div
        ref={viewport}
        onScroll={(event) => {
          const el = event.currentTarget;
          if (!paused && el.scrollHeight - el.scrollTop - el.clientHeight >= 40) pause();
        }}
        className="bg-card h-[calc(100dvh-16rem)] min-h-48 overflow-auto rounded-lg border p-2 font-mono text-xs leading-relaxed"
      >
        {view.rows.map((line) => (
          <LogRow key={line.db_id ? `db:${line.db_id}` : line.seq} line={line} />
        ))}
        {!view.rows.length && (connection === "connected" || view.total > 0) && (
          <p className="py-10 text-center">{view.total ? "No matching logs." : "No logs yet."}</p>
        )}
      </div>
    </div>
  );
}
