// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter } from "next/navigation";

import {
  AlertTriangleIcon,
  ChevronRightIcon,
  ListPlusIcon,
  Loader2Icon,
  PanelLeftIcon,
  PinIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  XIcon,
} from "lucide-react";

import { CreateTaskSheet } from "@/app/(main)/function/tasks/_components/create-task-sheet";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetClose, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet";
import { api } from "@/lib/api";
import type { UnifiedSessionItem } from "@/lib/types";
import { cn } from "@/lib/utils";

import { sessionHref, sessionKey } from "./session-location";

export interface SessionRailProps {
  activeKey?: string;
  onSelectConversation?: (id: string) => void;
  onNewSession?: () => void;
  className?: string;
  refreshNonce?: number;
  onNavigate?: () => void;
}

const POLL_INTERVAL_MS = 5000;

export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = React.useState(false);

  React.useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const media = window.matchMedia(query);
    const update = () => setMatches(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, [query]);

  return matches;
}

const DEGRADED_LABELS: Record<string, string> = {
  approvals: "approvals",
  operator_questions: "questions",
  runtime_agents: "active agents",
  task_scopes: "scope status",
  task_metrics: "task metrics",
  conversations: "conversations",
  tasks: "tasks",
};

function formatDegradedSources(sources: string[]): string {
  const unique = [...new Set(sources.filter(Boolean))];
  const labels = unique.map((source) => DEGRADED_LABELS[source] ?? source.replaceAll("_", " "));
  if (labels.length <= 1) return labels[0] ?? "";
  if (labels.length === 2) return `${labels[0]} and ${labels[1]}`;
  return `${labels.slice(0, -1).join(", ")}, and ${labels[labels.length - 1]}`;
}

export function formatRelativeTime(iso: string, nowMs = Date.now()): string {
  if (!iso) return "";
  const ts = Date.parse(iso);
  if (!Number.isFinite(ts)) return "";
  const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
  if (diffSec < 60) return "Just now";
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHours = Math.floor(diffMin / 60);
  if (diffHours < 24) return `${diffHours}h ago`;
  const diffDays = Math.floor(diffHours / 24);
  if (diffDays < 7) return `${diffDays}d ago`;
  return new Date(ts).toLocaleDateString("en-US", { month: "short", day: "numeric" });
}

function sameSessionItem(a: UnifiedSessionItem, b: UnifiedSessionItem): boolean {
  return (
    a.key === b.key &&
    a.kind === b.kind &&
    a.id === b.id &&
    a.title === b.title &&
    a.status === b.status &&
    a.agent_key === b.agent_key &&
    a.pinned === b.pinned &&
    a.archived === b.archived &&
    a.running === b.running &&
    a.active_agents === b.active_agents &&
    a.pending_approvals === b.pending_approvals &&
    a.pending_questions === b.pending_questions &&
    a.findings_count === b.findings_count &&
    a.authorized_scope_configured === b.authorized_scope_configured &&
    a.updated_at === b.updated_at &&
    a.created_at === b.created_at
  );
}

function reconcileSessions(previous: UnifiedSessionItem[], incoming: UnifiedSessionItem[]): UnifiedSessionItem[] {
  if (!previous.length) return incoming.length ? incoming : previous;
  if (previous.length === incoming.length && incoming.every((item, index) => sameSessionItem(previous[index], item))) {
    return previous;
  }
  const byKey = new Map(previous.map((item) => [item.key, item]));
  return incoming.map((item) => {
    const existing = byKey.get(item.key);
    return existing && sameSessionItem(existing, item) ? existing : item;
  });
}

function matchesSearch(item: UnifiedSessionItem, normalizedQuery: string): boolean {
  if (!normalizedQuery) return true;
  return (
    item.title.toLowerCase().includes(normalizedQuery) ||
    item.id.toLowerCase().includes(normalizedQuery) ||
    item.key.toLowerCase().includes(normalizedQuery) ||
    item.kind.toLowerCase().includes(normalizedQuery) ||
    (item.agent_key?.toLowerCase().includes(normalizedQuery) ?? false)
  );
}

const SessionRow = React.memo(function SessionRow({
  item,
  active,
  onSelectConversation,
  onNavigate,
}: {
  item: UnifiedSessionItem;
  active: boolean;
  onSelectConversation?: (id: string) => void;
  onNavigate?: () => void;
}) {
  const kindLabel = item.kind === "task" ? "Task" : "Conversation";
  const title = item.title.trim() || (item.kind === "task" ? `Task #${item.id}` : `Conversation #${item.id}`);
  const relativeTime = formatRelativeTime(item.updated_at || item.created_at);
  const needsScope = item.kind === "task" && item.authorized_scope_configured === false;
  const hasAttention = item.pending_approvals > 0 || item.pending_questions > 0 || needsScope;
  const href = sessionHref(
    item.kind === "task" ? { kind: "task", id: item.id } : { kind: "conversation", id: item.id },
  );

  const rowClasses = cn(
    "group flex min-h-11 w-full flex-col gap-1 rounded-md px-2.5 py-2 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
    active ? "bg-accent text-accent-foreground" : "text-foreground hover:bg-accent/50",
  );

  const content = (
    <>
      <div className="flex min-w-0 items-baseline justify-between gap-2">
        <span className="flex min-w-0 items-center gap-1.5">
          {item.pinned && <PinIcon className="size-3 shrink-0 text-primary" aria-label="Pinned" />}
          <span className="truncate text-sm font-medium">{title}</span>
        </span>
        {relativeTime && (
          <time
            dateTime={item.updated_at || item.created_at}
            className="shrink-0 text-xs tabular-nums text-muted-foreground"
          >
            {relativeTime}
          </time>
        )}
      </div>

      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
        <span>{kindLabel}</span>
        {item.running && (
          <span className="inline-flex items-center gap-1 font-medium text-blue-700 dark:text-blue-300">
            <span aria-hidden className="size-1.5 rounded-full bg-blue-700 dark:bg-blue-300" />
            Running
          </span>
        )}
        {item.active_agents > 0 && (
          <span className="tabular-nums">
            {item.active_agents} {item.active_agents === 1 ? "agent" : "agents"}
          </span>
        )}
      </div>

      {hasAttention && (
        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
          {item.pending_approvals > 0 && (
            <span className="inline-flex items-center rounded bg-amber-500/15 px-1.5 py-0.5 text-xs font-medium tabular-nums text-amber-800 dark:text-amber-200">
              {item.pending_approvals} {item.pending_approvals === 1 ? "review" : "reviews"}
            </span>
          )}
          {item.pending_questions > 0 && (
            <span className="inline-flex items-center rounded bg-amber-500/15 px-1.5 py-0.5 text-xs font-medium tabular-nums text-amber-800 dark:text-amber-200">
              {item.pending_questions} {item.pending_questions === 1 ? "question" : "questions"}
            </span>
          )}
          {needsScope && (
            <span className="inline-flex items-center rounded bg-amber-500/15 px-1.5 py-0.5 text-xs font-medium text-amber-800 dark:text-amber-200">
              Scope needed
            </span>
          )}
        </div>
      )}
    </>
  );

  if (item.kind === "conversation" && onSelectConversation) {
    return (
      <button
        type="button"
        onClick={() => {
          onSelectConversation(item.id);
          onNavigate?.();
        }}
        aria-current={active ? "page" : undefined}
        data-session-key={item.key}
        className={rowClasses}
      >
        {content}
      </button>
    );
  }

  return (
    <Link
      href={href}
      onClick={() => onNavigate?.()}
      aria-current={active ? "page" : undefined}
      data-session-key={item.key}
      className={rowClasses}
    >
      {content}
    </Link>
  );
});

export function SessionRail({
  activeKey,
  onSelectConversation,
  onNewSession,
  className,
  refreshNonce = 0,
  onNavigate,
}: SessionRailProps): React.ReactElement {
  const router = useRouter();
  const searchId = React.useId();
  const [sessions, setSessions] = React.useState<UnifiedSessionItem[]>([]);
  const [loaded, setLoaded] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const [degraded, setDegraded] = React.useState<string[]>([]);
  const [query, setQuery] = React.useState("");
  const fetchSeqRef = React.useRef(0);

  const loadSessions = React.useCallback(async () => {
    const seq = ++fetchSeqRef.current;
    try {
      const response = await api.sessions();
      if (seq !== fetchSeqRef.current) return;
      const incoming = Array.isArray(response?.sessions) ? response.sessions : [];
      setSessions((previous) => reconcileSessions(previous, incoming));
      setDegraded(Array.isArray(response?.degraded) ? response.degraded : []);
      setLoaded(true);
      setError(null);
    } catch (err) {
      if (seq !== fetchSeqRef.current) return;
      setError(err instanceof Error && err.message ? err.message : "Failed to load sessions.");
    }
  }, []);

  React.useEffect(() => {
    let disposed = false;
    let timer: number | undefined;

    const schedule = () => {
      window.clearTimeout(timer);
      if (disposed || document.hidden) return;
      timer = window.setTimeout(() => void poll(), POLL_INTERVAL_MS);
    };

    async function poll() {
      window.clearTimeout(timer);
      if (disposed || document.hidden) return;
      await loadSessions();
      schedule();
    }

    const handleVisibilityChange = () => {
      if (document.hidden) {
        window.clearTimeout(timer);
      } else {
        void poll();
      }
    };

    document.addEventListener("visibilitychange", handleVisibilityChange);
    if (!document.hidden) {
      void poll();
    }
    return () => {
      disposed = true;
      fetchSeqRef.current++;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [loadSessions]);

  React.useEffect(() => {
    if (refreshNonce > 0) {
      void loadSessions();
    }
  }, [refreshNonce, loadSessions]);

  const normalizedQuery = query.trim().toLowerCase();
  const filteredSessions = React.useMemo(
    () => sessions.filter((item) => matchesSearch(item, normalizedQuery)),
    [sessions, normalizedQuery],
  );
  const pinnedSessions = React.useMemo(() => filteredSessions.filter((item) => item.pinned), [filteredSessions]);
  const recentSessions = React.useMemo(() => filteredSessions.filter((item) => !item.pinned), [filteredSessions]);

  return (
    <nav
      aria-label="Sessions"
      className={cn("flex h-full min-h-0 w-64 shrink-0 flex-col overflow-hidden bg-muted/20", className)}
    >
      <div className="flex flex-col gap-2.5 border-b p-3">
        <div className="flex items-center gap-2">
          {onNewSession ? (
            <Button
              type="button"
              size="sm"
              className="min-h-11 flex-1 justify-center gap-1.5 lg:min-h-9"
              onClick={() => {
                onNewSession();
                onNavigate?.();
              }}
            >
              <PlusIcon className="size-4" aria-hidden />
              New session
            </Button>
          ) : (
            <Button asChild size="sm" className="min-h-11 flex-1 justify-center gap-1.5 lg:min-h-9">
              <Link href="/chat" onClick={() => onNavigate?.()}>
                <PlusIcon className="size-4" aria-hidden />
                New session
              </Link>
            </Button>
          )}
          <CreateTaskSheet
            onCreated={(id) => {
              void loadSessions();
              onNavigate?.();
              if (id) {
                router.push(`/function/tasks/detail?id=${encodeURIComponent(id)}`);
              } else {
                router.push("/function/tasks");
              }
            }}
            trigger={
              <Button type="button" variant="outline" size="sm" className="min-h-11 shrink-0 gap-1.5 lg:min-h-9">
                <ListPlusIcon className="size-3.5" aria-hidden />
                New task
              </Button>
            }
          />
        </div>

        <p className="text-xs leading-4 text-muted-foreground">
          Conversations are quick chats. Tasks run a multi-agent team.
        </p>

        <div className="space-y-1">
          <label htmlFor={searchId} className="block text-xs font-medium text-muted-foreground">
            Search sessions
          </label>
          <div className="relative">
            <SearchIcon
              aria-hidden
              className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              id={searchId}
              type="search"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Filter by title, ID, or kind"
              className="h-9 bg-background pl-8 text-sm"
            />
          </div>
        </div>
      </div>

      {loaded && error && (
        <div
          role="status"
          className="flex items-center justify-between gap-2 border-b bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200"
        >
          <span className="min-w-0">Session list may be out of date.</span>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 shrink-0 px-2 text-xs"
            onClick={() => void loadSessions()}
          >
            Retry
          </Button>
        </div>
      )}

      {loaded && !error && degraded.length > 0 && (
        <div
          role="status"
          className="flex items-start justify-between gap-2 border-b bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200"
        >
          <span className="flex min-w-0 items-start gap-1.5">
            <AlertTriangleIcon className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>Partial data: {formatDegradedSources(degraded)} unavailable.</span>
          </span>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            className="size-6 shrink-0"
            aria-label="Retry loading sessions"
            onClick={() => void loadSessions()}
          >
            <RefreshCwIcon className="size-3" aria-hidden />
          </Button>
        </div>
      )}

      <ScrollArea type="auto" className="min-h-0 min-w-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!">
        <div className="flex min-w-0 flex-col gap-3 p-2">
          {!loaded && error ? (
            <div role="alert" className="flex flex-col items-start gap-2 rounded-md border bg-background p-3 text-xs">
              <p className="font-medium text-foreground">Could not load sessions.</p>
              <p className="text-muted-foreground">Check your connection and try again.</p>
              <Button type="button" variant="outline" size="sm" onClick={() => void loadSessions()}>
                Retry
              </Button>
            </div>
          ) : !loaded ? (
            <div
              role="status"
              className="flex items-center justify-center gap-2 px-2 py-6 text-xs text-muted-foreground"
            >
              <Loader2Icon className="size-3.5 animate-spin" aria-hidden />
              <span>Loading sessions...</span>
            </div>
          ) : sessions.length === 0 ? (
            <div className="flex flex-col gap-1.5 rounded-md border bg-background px-3 py-4 text-xs">
              <p className="font-medium text-foreground">No sessions yet.</p>
              <p className="leading-5 text-muted-foreground">
                Start a conversation for a direct question, or create a task to launch an autonomous agent team.
              </p>
            </div>
          ) : filteredSessions.length === 0 ? (
            <div className="flex flex-col items-center gap-2 px-2 py-6 text-center text-xs text-muted-foreground">
              <p>No matching sessions.</p>
              <Button type="button" variant="outline" size="sm" onClick={() => setQuery("")}>
                Reset
              </Button>
            </div>
          ) : (
            <>
              {pinnedSessions.length > 0 && (
                <section aria-label="Pinned sessions" className="flex flex-col gap-0.5">
                  <div className="flex items-center justify-between px-2 pb-1">
                    <h2 className="text-xs font-medium text-muted-foreground">Pinned</h2>
                    <span className="font-mono text-xs tabular-nums text-muted-foreground">
                      {pinnedSessions.length}
                    </span>
                  </div>
                  <ul className="flex flex-col gap-0.5">
                    {pinnedSessions.map((item) => {
                      const itemKey =
                        item.key ||
                        sessionKey(
                          item.kind === "task" ? { kind: "task", id: item.id } : { kind: "conversation", id: item.id },
                        );
                      return (
                        <li key={itemKey}>
                          <SessionRow
                            item={item}
                            active={activeKey === itemKey}
                            onSelectConversation={onSelectConversation}
                            onNavigate={onNavigate}
                          />
                        </li>
                      );
                    })}
                  </ul>
                </section>
              )}

              {recentSessions.length > 0 && (
                <section aria-label="Recent sessions" className="flex flex-col gap-0.5">
                  <div className="flex items-center justify-between px-2 pb-1">
                    <h2 className="text-xs font-medium text-muted-foreground">Recent</h2>
                    <span className="font-mono text-xs tabular-nums text-muted-foreground">
                      {recentSessions.length}
                    </span>
                  </div>
                  <ul className="flex flex-col gap-0.5">
                    {recentSessions.map((item) => {
                      const itemKey =
                        item.key ||
                        sessionKey(
                          item.kind === "task" ? { kind: "task", id: item.id } : { kind: "conversation", id: item.id },
                        );
                      return (
                        <li key={itemKey}>
                          <SessionRow
                            item={item}
                            active={activeKey === itemKey}
                            onSelectConversation={onSelectConversation}
                            onNavigate={onNavigate}
                          />
                        </li>
                      );
                    })}
                  </ul>
                </section>
              )}
            </>
          )}
        </div>
      </ScrollArea>

      <div className="border-t p-2">
        <Link
          href="/function/tasks"
          onClick={() => onNavigate?.()}
          className="flex min-h-10 items-center justify-between rounded-md px-2.5 py-1.5 text-xs font-medium text-muted-foreground transition-colors hover:bg-accent hover:text-accent-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <span>All records</span>
          <ChevronRightIcon className="size-3.5 shrink-0" aria-hidden />
        </Link>
      </div>
    </nav>
  );
}

export function SessionRailSheet({
  triggerLabel = "Sessions",
  className,
  ...railProps
}: SessionRailProps & { triggerLabel?: string }): React.ReactElement {
  const [open, setOpen] = React.useState(false);

  React.useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const desktop = window.matchMedia("(min-width: 1024px)");
    const handleChange = () => {
      if (desktop.matches) setOpen(false);
    };
    desktop.addEventListener("change", handleChange);
    return () => desktop.removeEventListener("change", handleChange);
  }, []);

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button type="button" variant="outline" size="sm" className={cn("min-h-11 gap-2 lg:min-h-9", className)}>
          <PanelLeftIcon className="size-4" aria-hidden />
          {triggerLabel}
        </Button>
      </SheetTrigger>
      <SheetContent
        side="left"
        showCloseButton={false}
        aria-describedby={undefined}
        className="w-[min(20rem,calc(100vw-2rem))]! gap-0 p-0"
      >
        <SheetTitle className="sr-only">{triggerLabel}</SheetTitle>
        <div className="flex items-center justify-between border-b px-3 py-2.5">
          <span className="text-sm font-semibold tracking-tight">{triggerLabel}</span>
          <SheetClose asChild>
            <Button type="button" variant="ghost" size="icon-sm" aria-label="Close sessions">
              <XIcon className="size-4" aria-hidden />
            </Button>
          </SheetClose>
        </div>
        <SessionRail
          {...railProps}
          className="min-h-0 w-full flex-1"
          onNavigate={() => {
            railProps.onNavigate?.();
            setOpen(false);
          }}
        />
      </SheetContent>
    </Sheet>
  );
}
