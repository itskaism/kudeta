// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import Link from "next/link";
import { useRouter } from "next/navigation";

import {
  AlertTriangleIcon,
  ArchiveIcon,
  ChevronRightIcon,
  ExternalLinkIcon,
  ListPlusIcon,
  Loader2Icon,
  MoreHorizontalIcon,
  PanelLeftIcon,
  PauseIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  PlayIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetClose, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet";
import { api } from "@/lib/api";
import { clearSessionDraft } from "@/lib/session-drafts";
import type { UnifiedSessionItem } from "@/lib/types";
import { cn } from "@/lib/utils";

import { sessionHref, sessionKey } from "./session-location";

const CreateTaskSheet = dynamic(
  () => import("@/app/(main)/function/tasks/_components/create-task-sheet").then((mod) => mod.CreateTaskSheet),
  { ssr: false },
);

export interface SessionMutationEvent {
  kind: "conversation" | "task";
  id: string;
  action: "renamed" | "pinned" | "deleted" | "paused" | "resumed" | "archived";
}

export interface SessionRailProps {
  activeKey?: string;
  onSelectConversation?: (id: string) => void;
  onNewSession?: () => void;
  className?: string;
  refreshNonce?: number;
  onNavigate?: () => void;
  onSessionsChange?: (sessions: UnifiedSessionItem[]) => void;
  onSessionMutated?: (event: SessionMutationEvent) => void;
}

type SessionKindFilter = "all" | "task" | "conversation";

const POLL_INTERVAL_MS = 10_000;
const TERMINAL_TASK_STATUSES = new Set(["done", "failed", "timeout"]);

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
  busy,
  onSelectConversation,
  onNavigate,
  onOpenTask,
  onRequestRename,
  onTogglePinConversation,
  onRequestDeleteConversation,
  onTogglePauseTask,
  onRequestArchiveTask,
}: {
  item: UnifiedSessionItem;
  active: boolean;
  busy: boolean;
  onSelectConversation?: (id: string) => void;
  onNavigate?: () => void;
  onOpenTask: (id: string) => void;
  onRequestRename: (item: UnifiedSessionItem) => void;
  onTogglePinConversation: (item: UnifiedSessionItem) => void;
  onRequestDeleteConversation: (item: UnifiedSessionItem) => void;
  onTogglePauseTask: (item: UnifiedSessionItem) => void;
  onRequestArchiveTask: (item: UnifiedSessionItem) => void;
}) {
  const kindLabel = item.kind === "task" ? "Task" : "Conversation";
  const title = item.title.trim() || (item.kind === "task" ? `Task #${item.id}` : `Conversation #${item.id}`);
  const relativeTime = formatRelativeTime(item.updated_at || item.created_at);
  const needsScope = item.kind === "task" && item.authorized_scope_configured === false;
  const hasAttention = item.pending_approvals > 0 || item.pending_questions > 0 || needsScope;
  const href = sessionHref(
    item.kind === "task" ? { kind: "task", id: item.id } : { kind: "conversation", id: item.id },
  );
  const isTerminalTask = item.kind === "task" && TERMINAL_TASK_STATUSES.has(item.status);
  const isPausedTask = item.kind === "task" && item.status === "paused";
  const canArchiveTask = isPausedTask || isTerminalTask;

  const primaryClasses = cn(
    "flex min-h-11 min-w-0 flex-1 flex-col gap-1 rounded-md px-2.5 py-2 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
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

  return (
    <div
      className={cn(
        "group flex w-full items-start gap-0.5 rounded-md transition-colors",
        active ? "bg-accent text-accent-foreground" : "text-foreground hover:bg-accent/50",
      )}
    >
      {item.kind === "conversation" && onSelectConversation ? (
        <button
          type="button"
          onClick={() => {
            onSelectConversation(item.id);
            onNavigate?.();
          }}
          aria-current={active ? "page" : undefined}
          data-session-key={item.key}
          className={primaryClasses}
        >
          {content}
        </button>
      ) : (
        <Link
          href={href}
          onClick={() => onNavigate?.()}
          aria-current={active ? "page" : undefined}
          data-session-key={item.key}
          className={primaryClasses}
        >
          {content}
        </Link>
      )}

      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={busy}
            aria-label={`Actions for ${item.kind} #${item.id}`}
            title={`Actions for ${title}`}
            className="mt-1 mr-1 size-9 shrink-0 text-muted-foreground opacity-75 hover:opacity-100 focus-visible:opacity-100 lg:size-7"
          >
            <MoreHorizontalIcon className="size-3.5" aria-hidden />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-40">
          {item.kind === "conversation" ? (
            <>
              <DropdownMenuGroup>
                <DropdownMenuItem onSelect={() => onRequestRename(item)}>
                  <PencilIcon aria-hidden />
                  Rename
                </DropdownMenuItem>
                <DropdownMenuItem onSelect={() => onTogglePinConversation(item)}>
                  {item.pinned ? <PinOffIcon aria-hidden /> : <PinIcon aria-hidden />}
                  {item.pinned ? "Unpin" : "Pin"}
                </DropdownMenuItem>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                <DropdownMenuItem variant="destructive" onSelect={() => onRequestDeleteConversation(item)}>
                  <Trash2Icon aria-hidden />
                  Delete
                </DropdownMenuItem>
              </DropdownMenuGroup>
            </>
          ) : (
            <>
              <DropdownMenuGroup>
                <DropdownMenuItem onSelect={() => onOpenTask(item.id)}>
                  <ExternalLinkIcon aria-hidden />
                  Open
                </DropdownMenuItem>
                <DropdownMenuItem disabled={isTerminalTask} onSelect={() => onTogglePauseTask(item)}>
                  {isPausedTask ? <PlayIcon aria-hidden /> : <PauseIcon aria-hidden />}
                  {isPausedTask ? "Resume" : "Pause"}
                </DropdownMenuItem>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                <DropdownMenuItem disabled={!canArchiveTask} onSelect={() => onRequestArchiveTask(item)}>
                  <ArchiveIcon aria-hidden />
                  Archive
                </DropdownMenuItem>
              </DropdownMenuGroup>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
});

export function SessionRail({
  activeKey,
  onSelectConversation,
  onNewSession,
  className,
  refreshNonce = 0,
  onNavigate,
  onSessionsChange,
  onSessionMutated,
}: SessionRailProps): React.ReactElement {
  const router = useRouter();
  const searchId = React.useId();
  const renameInputId = React.useId();
  const [sessions, setSessions] = React.useState<UnifiedSessionItem[]>([]);
  const [loaded, setLoaded] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const [degraded, setDegraded] = React.useState<string[]>([]);
  const [query, setQuery] = React.useState("");
  const [kindFilter, setKindFilter] = React.useState<SessionKindFilter>("all");
  const [createTaskOpen, setCreateTaskOpen] = React.useState(false);
  const [busyKey, setBusyKey] = React.useState<string | null>(null);
  const [renameTarget, setRenameTarget] = React.useState<UnifiedSessionItem | null>(null);
  const [renameValue, setRenameValue] = React.useState("");
  const [deleteTarget, setDeleteTarget] = React.useState<UnifiedSessionItem | null>(null);
  const [archiveTarget, setArchiveTarget] = React.useState<UnifiedSessionItem | null>(null);
  const fetchSeqRef = React.useRef(0);
  const onSessionsChangeRef = React.useRef(onSessionsChange);
  onSessionsChangeRef.current = onSessionsChange;

  const loadSessions = React.useCallback(async () => {
    const seq = ++fetchSeqRef.current;
    try {
      const response = await api.sessions();
      if (seq !== fetchSeqRef.current) return;
      const incoming = Array.isArray(response?.sessions) ? response.sessions : [];
      setSessions((previous) => {
        const next = reconcileSessions(previous, incoming);
        return next;
      });
      onSessionsChangeRef.current?.(incoming);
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

  const handleOpenTask = React.useCallback(
    (id: string) => {
      onNavigate?.();
      router.push(`/function/tasks/detail?id=${encodeURIComponent(id)}`);
    },
    [onNavigate, router],
  );

  const handleRequestRename = React.useCallback((item: UnifiedSessionItem) => {
    setRenameTarget(item);
    setRenameValue(item.title);
  }, []);

  const handleCommitRename = React.useCallback(
    async (event: React.FormEvent) => {
      event.preventDefault();
      if (!renameTarget) return;
      const trimmed = renameValue.trim();
      if (!trimmed) return;
      const target = renameTarget;
      setBusyKey(target.key);
      try {
        await api.renameConversation(Number(target.id), trimmed);
        setRenameTarget(null);
        await loadSessions();
        onSessionMutated?.({ kind: "conversation", id: target.id, action: "renamed" });
      } catch (err) {
        toast.error(`Rename failed: ${err instanceof Error ? err.message : "please retry"}`);
      } finally {
        setBusyKey(null);
      }
    },
    [loadSessions, onSessionMutated, renameTarget, renameValue],
  );

  const handleTogglePinConversation = React.useCallback(
    async (item: UnifiedSessionItem) => {
      setBusyKey(item.key);
      try {
        await api.pinConversation(Number(item.id), !item.pinned);
        await loadSessions();
        onSessionMutated?.({ kind: "conversation", id: item.id, action: "pinned" });
      } catch (err) {
        toast.error(
          `Failed to ${item.pinned ? "unpin" : "pin"}: ${err instanceof Error ? err.message : "please retry"}`,
        );
      } finally {
        setBusyKey(null);
      }
    },
    [loadSessions, onSessionMutated],
  );

  const handleConfirmDeleteConversation = React.useCallback(async () => {
    if (!deleteTarget) return;
    const target = deleteTarget;
    setBusyKey(target.key);
    try {
      await api.deleteConversation(Number(target.id));
      clearSessionDraft(`conv:${target.id}`);
      setDeleteTarget(null);
      await loadSessions();
      onSessionMutated?.({ kind: "conversation", id: target.id, action: "deleted" });
    } catch (err) {
      toast.error(`Delete failed: ${err instanceof Error ? err.message : "please retry"}`);
    } finally {
      setBusyKey(null);
    }
  }, [deleteTarget, loadSessions, onSessionMutated]);

  const handleTogglePauseTask = React.useCallback(
    async (item: UnifiedSessionItem) => {
      const action = item.status === "paused" ? "resume" : "pause";
      setBusyKey(item.key);
      try {
        await api.controlTask(item.id, action);
        toast.success(action === "pause" ? "Task paused" : "Task resumed");
        await loadSessions();
        onSessionMutated?.({
          kind: "task",
          id: item.id,
          action: action === "pause" ? "paused" : "resumed",
        });
      } catch (err) {
        toast.error(`Operation failed: ${err instanceof Error ? err.message : "please retry"}`);
      } finally {
        setBusyKey(null);
      }
    },
    [loadSessions, onSessionMutated],
  );

  const handleConfirmArchiveTask = React.useCallback(async () => {
    if (!archiveTarget) return;
    const target = archiveTarget;
    setBusyKey(target.key);
    try {
      await api.archiveTask(target.id);
      toast.success("Task queued for archiving");
      setArchiveTarget(null);
      await loadSessions();
      onSessionMutated?.({ kind: "task", id: target.id, action: "archived" });
      if (activeKey === target.key) {
        onNavigate?.();
        router.push("/function/tasks");
      }
    } catch (err) {
      toast.error(`Archive failed: ${err instanceof Error ? err.message : "please retry"}`);
    } finally {
      setBusyKey(null);
    }
  }, [activeKey, archiveTarget, loadSessions, onNavigate, onSessionMutated, router]);

  const normalizedQuery = query.trim().toLowerCase();
  const filteredSessions = React.useMemo(
    () =>
      sessions.filter((item) => {
        if (kindFilter !== "all" && item.kind !== kindFilter) return false;
        return matchesSearch(item, normalizedQuery);
      }),
    [sessions, kindFilter, normalizedQuery],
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
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="min-h-11 shrink-0 gap-1.5 lg:min-h-9"
            onClick={() => setCreateTaskOpen(true)}
          >
            <ListPlusIcon className="size-3.5" aria-hidden />
            New task
          </Button>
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

        <fieldset
          aria-label="Filter sessions by type"
          className="grid grid-cols-3 gap-1 rounded-md border-0 bg-muted p-0.5"
        >
          {(
            [
              { value: "all", label: "All" },
              { value: "task", label: "Tasks" },
              { value: "conversation", label: "Chats" },
            ] as const
          ).map((option) => {
            const pressed = kindFilter === option.value;
            return (
              <button
                key={option.value}
                type="button"
                aria-pressed={pressed}
                onClick={() => setKindFilter(option.value)}
                className={cn(
                  "min-h-11 rounded-[5px] px-2 py-1 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring lg:min-h-7",
                  pressed ? "bg-background text-foreground shadow-2xs" : "text-muted-foreground hover:text-foreground",
                )}
              >
                {option.label}
              </button>
            );
          })}
        </fieldset>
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
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  setQuery("");
                  setKindFilter("all");
                }}
              >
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
                            busy={busyKey === itemKey}
                            onSelectConversation={onSelectConversation}
                            onNavigate={onNavigate}
                            onOpenTask={handleOpenTask}
                            onRequestRename={handleRequestRename}
                            onTogglePinConversation={(entry) => void handleTogglePinConversation(entry)}
                            onRequestDeleteConversation={setDeleteTarget}
                            onTogglePauseTask={(entry) => void handleTogglePauseTask(entry)}
                            onRequestArchiveTask={setArchiveTarget}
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
                            busy={busyKey === itemKey}
                            onSelectConversation={onSelectConversation}
                            onNavigate={onNavigate}
                            onOpenTask={handleOpenTask}
                            onRequestRename={handleRequestRename}
                            onTogglePinConversation={(entry) => void handleTogglePinConversation(entry)}
                            onRequestDeleteConversation={setDeleteTarget}
                            onTogglePauseTask={(entry) => void handleTogglePauseTask(entry)}
                            onRequestArchiveTask={setArchiveTarget}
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
          <span>All tasks</span>
          <ChevronRightIcon className="size-3.5 shrink-0" aria-hidden />
        </Link>
      </div>

      {createTaskOpen && (
        <CreateTaskSheet
          open={createTaskOpen}
          onOpenChange={setCreateTaskOpen}
          onCreated={(id) => {
            void loadSessions();
            onNavigate?.();
            if (id) {
              router.push(`/function/tasks/detail?id=${encodeURIComponent(id)}`);
            } else {
              router.push("/function/tasks");
            }
          }}
        />
      )}

      <Dialog open={renameTarget !== null} onOpenChange={(nextOpen) => !nextOpen && setRenameTarget(null)}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>Rename conversation</DialogTitle>
            <DialogDescription>Update the display title shown in the session rail.</DialogDescription>
          </DialogHeader>
          <form onSubmit={(event) => void handleCommitRename(event)} className="grid gap-4">
            <div className="grid gap-2">
              <Label htmlFor={renameInputId}>Title</Label>
              <Input
                id={renameInputId}
                value={renameValue}
                onChange={(event) => setRenameValue(event.target.value)}
                autoFocus
              />
            </div>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setRenameTarget(null)}>
                Cancel
              </Button>
              <Button type="submit" disabled={!renameValue.trim() || busyKey !== null}>
                Save
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <AlertDialog open={deleteTarget !== null} onOpenChange={(nextOpen) => !nextOpen && setDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete conversation "{deleteTarget?.title || "Conversation"}"?</AlertDialogTitle>
            <AlertDialogDescription>This action cannot be undone.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => void handleConfirmDeleteConversation()}>Delete</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={archiveTarget !== null} onOpenChange={(nextOpen) => !nextOpen && setArchiveTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Archive task #{archiveTarget?.id}?</AlertDialogTitle>
            <AlertDialogDescription>
              The task graph, exclusive assets, traffic, and files will be moved into cold storage. You can restore it
              later from the Archived tab of the task list.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => void handleConfirmArchiveTask()}>Confirm archive</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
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
