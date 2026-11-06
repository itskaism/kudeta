// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APP_CONFIG } from "@/config/app-config";
import { sseUrl } from "@/lib/api";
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
  warn: "text-amber-600 dark:text-amber-400",
  error: "text-red-600 dark:text-red-400",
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

export default function LogsPage() {
  const [lines, setLines] = React.useState<LogLine[]>([]);
  const [query, setQuery] = React.useState("");
  const [level, setLevel] = React.useState<(typeof LEVELS)[number]>("all");
  const [paused, setPaused] = React.useState(false);
  const [loadingHistory, setLoadingHistory] = React.useState(false);
  const [hasMore, setHasMore] = React.useState(false);
  const bottom = React.useRef<HTMLDivElement>(null);
  const stick = React.useRef(true);
  const pausedRef = React.useRef(false);
  pausedRef.current = paused;

  // Oldest db id on screen is the backwards paging cursor.
  const minDbId = React.useMemo(() => {
    let oldest = 0;
    for (const line of lines) {
      if (line.db_id && (oldest === 0 || line.db_id < oldest)) oldest = line.db_id;
    }
    return oldest;
  }, [lines]);

  // Live tail. The replay on connect includes the last 100 persisted rows.
  React.useEffect(() => {
    if (MOCK) {
      setLines(MOCK_LOGS);
      return;
    }
    const source = new EventSource(sseUrl("/api/logs/stream?since=0"));
    source.onmessage = (event) => {
      if (pausedRef.current) return;
      try {
        const line = JSON.parse(event.data) as LogLine;
        setLines((current) =>
          current.some((entry) => entry.seq === line.seq) ? current : [...current, line].slice(-3000),
        );
      } catch {
        // Malformed frame.
      }
    };
    return () => source.close();
  }, []);

  React.useEffect(() => {
    if (minDbId > 1) setHasMore(true);
  }, [minDbId]);

  async function loadOlderHistory() {
    if (loadingHistory) return;
    setLoadingHistory(true);
    try {
      const response = await fetch(`/api/logs/history${minDbId > 0 ? `?before=${minDbId}&limit=200` : "?limit=200"}`);
      if (!response.ok) return;
      const payload = (await response.json()) as { items: LogLine[]; has_more: boolean };
      if (payload.items?.length) {
        setLines((current) => {
          const lowestSeq = current.reduce((minimum, line) => Math.min(minimum, line.seq ?? 0), 0);
          const older = payload.items.map((line, index) => ({
            ...line,
            seq: lowestSeq - payload.items.length + index,
          }));
          const seen = new Set<number>();
          const merged = [...older, ...current].filter((line) => {
            if (!line.db_id) return true;
            if (seen.has(line.db_id)) return false;
            seen.add(line.db_id);
            return true;
          });
          return merged.slice(-5000);
        });
      }
      setHasMore(payload.has_more ?? false);
    } finally {
      setLoadingHistory(false);
    }
  }

  const filtered = React.useMemo(() => {
    const needle = query.trim().toLowerCase();
    return lines.filter(
      (line) =>
        (level === "all" || line.level === level) &&
        (!needle || line.text.toLowerCase().includes(needle) || line.tag.toLowerCase().includes(needle)),
    );
  }, [lines, query, level]);

  React.useEffect(() => {
    if (filtered.length > 0 && stick.current && !paused) bottom.current?.scrollIntoView();
  }, [filtered, paused]);

  const counts = React.useMemo(() => {
    let warn = 0;
    let error = 0;
    for (const line of lines) {
      if (line.level === "warn") warn += 1;
      else if (line.level === "error") error += 1;
    }
    return { warn, error, total: lines.length };
  }, [lines]);

  return (
    <div className="flex flex-1 flex-col gap-3">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">System logs</h1>
        <p className="text-muted-foreground text-sm">
          Live backend log stream (planner / worker / database / traffic …)
        </p>
      </div>
      <div className="flex flex-1 flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <Input
            placeholder="Filter (text / tag)…"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            className="h-8 max-w-xs"
          />
          <div className="flex gap-1">
            {LEVELS.map((entry) => (
              <Button
                key={entry}
                size="sm"
                variant={level === entry ? "default" : "outline"}
                className="h-8"
                onClick={() => setLevel(entry)}
              >
                {entry === "all" ? "All" : entry}
              </Button>
            ))}
          </div>
          <Button
            size="sm"
            variant={paused ? "default" : "outline"}
            className="h-8"
            onClick={() => setPaused((current) => !current)}
          >
            {paused ? "Paused" : "Pause"}
          </Button>
          <Button size="sm" variant="outline" className="h-8" onClick={() => setLines([])}>
            Clear
          </Button>
          <span className="text-muted-foreground ml-auto text-xs">
            {counts.total} lines · <span className="text-amber-600 dark:text-amber-400">{counts.warn} warnings</span> ·{" "}
            <span className="text-red-600 dark:text-red-400">{counts.error} errors</span>
          </span>
        </div>

        <div
          onScroll={(event) => {
            const element = event.currentTarget;
            stick.current = element.scrollHeight - element.scrollTop - element.clientHeight < 40;
          }}
          className="bg-card h-[calc(100vh-14rem)] overflow-auto rounded-lg border p-2 font-mono text-xs leading-relaxed"
        >
          {hasMore && (
            <div className="flex justify-center py-2">
              <Button
                size="sm"
                variant="outline"
                className="h-7 text-xs"
                disabled={loadingHistory}
                onClick={loadOlderHistory}
              >
                {loadingHistory ? "Loading…" : "Load older logs"}
              </Button>
            </div>
          )}
          {filtered.length === 0 ? (
            <p className="text-muted-foreground py-10 text-center">No logs yet.</p>
          ) : (
            filtered.map((line) => {
              const body =
                line.tag && line.text.startsWith(`[${line.tag}]`)
                  ? line.text.slice(line.tag.length + 2).trimStart()
                  : line.text;
              return (
                <div key={line.seq} className="hover:bg-muted/40 flex items-start gap-2 px-1 py-0.5">
                  <span className={cn("mt-1.5 size-1.5 shrink-0 rounded-full", LEVEL_DOT[line.level])} />
                  <span className="text-muted-foreground shrink-0 tabular-nums">{formatTime(line.ts)}</span>
                  {line.tag && (
                    <span className="bg-muted text-foreground/70 shrink-0 rounded px-1 text-[10px]">{line.tag}</span>
                  )}
                  <span className={cn("min-w-0 break-words whitespace-pre-wrap", LEVEL_TONE[line.level])}>{body}</span>
                </div>
              );
            })
          )}
          <div ref={bottom} />
        </div>
      </div>
    </div>
  );
}
