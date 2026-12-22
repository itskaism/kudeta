// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ArrowUpIcon,
  ChevronDownIcon,
  CircleXIcon,
  ClockIcon,
  Loader2Icon,
  PaperclipIcon,
  PlusIcon,
  RotateCwIcon,
  SquareIcon,
  Trash2Icon,
  WifiOffIcon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { ApprovalExecutionFocus, useApprovalFocus, useApprovalHistory } from "@/components/approval-execution-focus";
import { MentionTextarea } from "@/components/mention-textarea";
import { SideQuestionButton, SideQuestionWorkspace } from "@/components/side-question-workspace";
import { TodoPopover } from "@/components/todo-popover";
import { Transcript } from "@/components/transcript";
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
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupButton } from "@/components/ui/input-group";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { useIsLg } from "@/hooks/use-lg";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { api, sseUrl } from "@/lib/api";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { MOCK } from "@/lib/mock/enabled";
import {
  clearSessionDraft,
  getSessionDraft,
  getSessionDraftAttachments,
  setSessionDraft,
  setSessionDraftAttachments,
  setSessionDraftState,
} from "@/lib/session-drafts";
import { isBtwCommand } from "@/lib/side-questions";
import type {
  Activity,
  ChatAttachment,
  IntentAsset,
  RuntimeAgentRosterEntry,
  RuntimeRoster,
  Session,
  TaskLLMResolution,
  TaskNode,
  TokenTotal,
} from "@/lib/types";
import { cn } from "@/lib/utils";

import { usePoll, useResource } from "../resource";
import { useLiveTask } from "../task-live";
import { AgentRuntimePanel } from "./agent-runtime-panel";
import { AgentSpawnDialog } from "./agent-spawn-dialog";
import { EffortBadge, SessionItem, WorkerAssetBadge } from "./session-parts";
import {
  agentStateLabel,
  agentStatus,
  applyActivityBatch,
  DEFAULT_RUNTIME_LIMITS,
  emptyState,
  firstDurableSeq,
  fmtBytes,
  fmtDuration,
  intentToSession,
  keyForSession,
  MAIN_ID,
  MAIN_SESSION,
  MAX_KEEP,
  mainSessionId,
  mainSessionKey,
  mainSessionTitle,
  mergeBySeq,
  PAGE,
  PLANNER_SESSION,
  resolutionLabel,
  roleMeta,
  type SessionState,
  type SessionStore,
  STREAM_WINDOW_MS,
  SYSTEM_SCAN_PAGE,
  SYSTEM_SESSION,
  sessionKeyOf,
  TokenMetrics,
} from "./sessions-model";

type DeleteMode = "soft" | "hard";

const workerLabel = (session: Session) =>
  session.runtime?.name ? `${session.runtime.name} (#${session.intent_id})` : `Worker #${session.intent_id}`;

const sessionMetaKey = (session: Session) => session.intent_id ?? session.id;

const SSE_FALLBACK_FLUSH_MS = 100;
const INTENTS_REFRESH_DEBOUNCE_MS = 500;
const INTENTS_SSE_FALLBACK_POLL_MS = 30_000;

function sameTaskNodeList(previous: TaskNode[], incoming: TaskNode[]): boolean {
  if (previous.length !== incoming.length) return false;
  for (let index = 0; index < previous.length; index++) {
    const left = previous[index];
    const right = incoming[index];
    if (
      left.id !== right.id ||
      left.state !== right.state ||
      left.payload !== right.payload ||
      left.priority !== right.priority ||
      left.ts !== right.ts ||
      left.delete_reason !== right.delete_reason ||
      left.inherited !== right.inherited
    ) {
      return false;
    }
  }
  return true;
}

// Controlled dialogs have no Radix trigger. A removed or hidden opener falls
// back to the visible session navigation control.
function restoreOpenerFocus(opener: HTMLButtonElement | null, event: Event) {
  const target = [opener, document.querySelector<HTMLButtonElement>('[aria-controls="session-list-panel"]')].find(
    (element) => element?.isConnected && element.getClientRects().length > 0,
  );
  if (!target) return;
  event.preventDefault();
  target.focus();
}

const ElapsedTimer = React.memo(function ElapsedTimer({
  startedAt,
  endedAt,
  active,
}: {
  startedAt: number;
  endedAt: number;
  active: boolean;
}) {
  const [now, setNow] = React.useState(() => Date.now());

  React.useEffect(() => {
    if (!active) return;
    let timer: number | undefined;
    const tick = () => {
      window.clearTimeout(timer);
      if (document.hidden) return;
      setNow(Date.now());
      timer = window.setTimeout(tick, 1500);
    };
    const handleVisibilityChange = () => {
      if (document.hidden) window.clearTimeout(timer);
      else tick();
    };
    document.addEventListener("visibilitychange", handleVisibilityChange);
    if (!document.hidden) tick();
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [active]);

  const duration = Math.max(0, (active ? now : endedAt) - startedAt);
  return (
    <span className="inline-flex items-center gap-1 tabular-nums" title="Run duration (first step to last step)">
      <ClockIcon className="size-3" />
      {fmtDuration(duration)}
    </span>
  );
});

export interface SessionsTabProps {
  taskId: string;
  taskPaused?: boolean;
  selectedSessionId?: string;
  onSelectedSessionChange?: (sessionId: string) => void;
  onCurrentMainSegChange?: (seg: number) => void;
  sharedRoster?: RuntimeRoster | null;
  sharedRosterLoading?: boolean;
  sharedRosterError?: string;
  onRefreshSharedRoster?: () => void;
  onOpenScopeRules?: () => void;
  onScopeUpdated?: () => void;
}

export function SessionsTab({
  taskId,
  taskPaused = false,
  selectedSessionId: controlledSessionId,
  onSelectedSessionChange,
  onCurrentMainSegChange,
  sharedRoster,
  sharedRosterLoading,
  sharedRosterError,
  onRefreshSharedRoster,
  onOpenScopeRules,
  onScopeUpdated,
}: SessionsTabProps) {
  const {
    pending: pendingIntercepts,
    questions: liveQuestions,
    refreshQuestions,
    pollInterval,
    sseConnected,
    reportSseConnection,
    retry: refreshLiveTask,
  } = useLiveTask();
  const slowPollInterval = sseConnected ? 30_000 : 15_000;
  const approvalFocus = useApprovalFocus({ taskId });
  const [internalSessionId, setInternalSessionId] = React.useState(MAIN_ID);
  const selectedSessionId = controlledSessionId ?? internalSessionId;
  const setActiveId = React.useCallback(
    (next: string) => {
      if (controlledSessionId === undefined) setInternalSessionId(next);
      onSelectedSessionChange?.(next);
    },
    [controlledSessionId, onSelectedSessionChange],
  );
  const setActiveIdRef = React.useRef(setActiveId);
  setActiveIdRef.current = setActiveId;
  const onCurrentMainSegChangeRef = React.useRef(onCurrentMainSegChange);
  onCurrentMainSegChangeRef.current = onCurrentMainSegChange;
  const previousControlledSessionRef = React.useRef(controlledSessionId);
  React.useEffect(() => {
    if (controlledSessionId === previousControlledSessionRef.current) return;
    previousControlledSessionRef.current = controlledSessionId;
    if (controlledSessionId !== undefined && approvalFocus.state) {
      approvalFocus.close();
    }
  }, [controlledSessionId, approvalFocus]);
  const focusSession = React.useMemo<Session | undefined>(() => {
    const source = approvalFocus.state?.source;
    if (!source) return undefined;
    if (source.session.startsWith("main:")) {
      const segment = Number(source.session.slice(5));
      return {
        ...MAIN_SESSION,
        id: mainSessionId(segment),
        seg: segment,
        title: mainSessionTitle(segment),
        live: false,
      };
    }
    if (source.session === "plan") return { ...PLANNER_SESSION, live: false };
    if (source.session.startsWith("intent:")) {
      const id = source.session.slice(7);
      return {
        id,
        role: "worker",
        intent_id: id,
        title: `Worker #${id}`,
        status: "done",
        live: false,
        last_activity: source.items[0]?.ts,
      };
    }
    return undefined;
  }, [approvalFocus.state?.source]);

  const [locatedSession, setLocatedSession] = React.useState<{ taskId: string; session: Session }>();
  React.useEffect(() => {
    if (focusSession) setLocatedSession({ taskId, session: focusSession });
  }, [taskId, focusSession]);
  const retainedSession = locatedSession?.taskId === taskId ? locatedSession.session : undefined;
  const activeId = focusSession?.id ?? selectedSessionId;

  const [mainSegs, setMainSegs] = React.useState<{ seq: number; created_at: string }[]>([{ seq: 0, created_at: "" }]);
  const [currentSeg, setCurrentSeg] = React.useState(0);
  const [creatingMain, setCreatingMain] = React.useState(false);
  const [confirmNewMain, setConfirmNewMain] = React.useState(false);
  const [listOpen, setListOpen] = React.useState(false);
  const [desktopListOpen, setDesktopListOpen] = React.useState(false);
  const isLg = useIsLg();
  const listVisible = isLg ? desktopListOpen : listOpen;
  const selectionOpenerRef = React.useRef<Element | null>(null);
  React.useLayoutEffect(() => {
    const opener = selectionOpenerRef.current;
    if (!opener) return;
    selectionOpenerRef.current = null;
    if (document.activeElement === document.body || document.activeElement === opener) {
      document.querySelector<HTMLButtonElement>('[aria-controls^="agent-mailbox-"]')?.focus({ preventScroll: true });
    }
  });
  const [store, setStore] = React.useState<SessionStore>({});
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const { data: intentAssets = [] } = useResource(taskId, () => api.taskIntentAssets(taskId), slowPollInterval);
  const [olderIntents, setOlderIntents] = React.useState<TaskNode[]>([]);
  const [firstIntentsHasMore, setFirstIntentsHasMore] = React.useState(false);
  const [olderIntentsHasMore, setOlderIntentsHasMore] = React.useState(false);
  const [hasLoadedOlderIntentsPage, setHasLoadedOlderIntentsPage] = React.useState(false);
  const [loadingOlderIntents, setLoadingOlderIntents] = React.useState(false);
  const draftScopeKey = `task:${taskId}:${activeId}`;
  const draftScopeKeyRef = React.useRef(draftScopeKey);
  draftScopeKeyRef.current = draftScopeKey;
  const previousDraftScopeRef = React.useRef(draftScopeKey);
  const [input, setInput] = React.useState(() => getSessionDraft(draftScopeKey));
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [mainChatRunning, setMainChatRunning] = React.useState<boolean | null>(null);
  const [controllingIntent, setControllingIntent] = React.useState<string | null>(null);
  const [cancelIntent, setCancelIntent] = React.useState<Session | null>(null);
  const [cancelReason, setCancelReason] = React.useState("");
  const [deleteMode, setDeleteMode] = React.useState<DeleteMode>("soft");
  const deleteOpenerRef = React.useRef<HTMLButtonElement | null>(null);
  const newMainOpenerRef = React.useRef<HTMLButtonElement | null>(null);
  const rosterManaged = sharedRoster !== undefined;
  const {
    data: polledRoster,
    loading: polledRosterLoading,
    error: polledRosterFailure,
    retry: retryPolledRoster,
  } = useResource(rosterManaged ? null : taskId, () => api.taskAgents(taskId), pollInterval);
  const roster = rosterManaged ? (sharedRoster ?? undefined) : polledRoster;
  const rosterLoading = rosterManaged ? Boolean(sharedRosterLoading) : polledRosterLoading;
  const rosterError = rosterManaged
    ? (sharedRosterError ?? "")
    : polledRosterFailure?.message || (polledRosterFailure ? "Failed to load agents" : "");
  const refreshRoster = React.useCallback(() => {
    if (rosterManaged) onRefreshSharedRoster?.();
    else retryPolledRoster();
  }, [onRefreshSharedRoster, retryPolledRoster, rosterManaged]);
  const [spawnOpen, setSpawnOpen] = React.useState(false);
  const [spawnParentID, setSpawnParentID] = React.useState(0);
  const [createdAgent, setCreatedAgent] = React.useState<RuntimeAgentRosterEntry | null>(null);
  const [attachments, setAttachments] = React.useState<ChatAttachment[]>(() =>
    getSessionDraftAttachments(draftScopeKey),
  );
  const [uploading, setUploading] = React.useState(false);
  const fileInputRef = React.useRef<HTMLInputElement>(null);

  const updateInput = React.useCallback(
    (next: string) => {
      setInput(next);
      setSessionDraft(draftScopeKey, next);
    },
    [draftScopeKey],
  );

  // Isolate drafts and pending attachments per task/agent/chapter.
  React.useEffect(() => {
    if (previousDraftScopeRef.current === draftScopeKey) return;
    previousDraftScopeRef.current = draftScopeKey;
    setInput(getSessionDraft(draftScopeKey));
    setAttachments(getSessionDraftAttachments(draftScopeKey));
  }, [draftScopeKey]);

  const [sseLive, setSseLive] = React.useState(false);
  const [bootNonce, setBootNonce] = React.useState(0);
  const bootedTaskRef = React.useRef<string | null>(null);
  const systemScanAbortRef = React.useRef<AbortController | null>(null);
  const activeIdRef = React.useRef(activeId);
  activeIdRef.current = activeId;

  React.useEffect(() => {
    reportSseConnection("activity", sseLive);
    return () => reportSseConnection("activity", false);
  }, [reportSseConnection, sseLive]);

  const { data: tokens } = useResource(taskId, () => api.tokenStats(taskId), slowPollInterval);
  const taskTokens = tokens?.total;
  const sessionTokens = React.useMemo(
    () => Object.fromEntries((tokens?.sessions ?? []).map((item) => [item.session, item])),
    [tokens],
  );
  const { data: llmResolutions, retry: refreshResolution } = useResource(
    taskId,
    () => api.taskLLMResolution(taskId),
    slowPollInterval,
  );

  const esRef = React.useRef<EventSource | null>(null);
  const flushSseRef = React.useRef<(() => void) | null>(null);
  const pendingBgUsageRef = React.useRef<Map<string, Activity>>(new Map());
  const activeKeyRef = React.useRef(mainSessionKey(0));
  const atBottomRef = React.useRef(true);
  const chatStatusRequestRef = React.useRef(0);
  const firstIntentsRef = React.useRef<TaskNode[]>([]);
  const knownIntentIdsRef = React.useRef<Set<string>>(new Set());
  const reqTokenRef = React.useRef<Record<string, number>>({});
  const loadingKeysRef = React.useRef<Set<string>>(new Set());

  const patchStore = React.useCallback((key: string, update: (state: SessionState) => SessionState) => {
    setStore((current) => ({ ...current, [key]: update(current[key] ?? emptyState()) }));
  }, []);

  const loadSession = React.useCallback(
    (key: string) => {
      if (key.startsWith("agent:")) {
        patchStore(key, (state) => ({ ...state, loaded: true, loading: false }));
        return;
      }
      if (MOCK) return;
      if (loadingKeysRef.current.has(key)) return;
      loadingKeysRef.current.add(key);
      const token = (reqTokenRef.current[key] ?? 0) + 1;
      reqTokenRef.current[key] = token;
      patchStore(key, (state) => ({ ...state, loading: true, error: undefined }));

      if (key === "system") {
        systemScanAbortRef.current?.abort();
        const controller = new AbortController();
        systemScanAbortRef.current = controller;
        void (async () => {
          let since = 0;
          let systemItems: Activity[] = [];
          for (;;) {
            if (controller.signal.aborted) return;
            const page = await api.activity(taskId, {
              since,
              limit: SYSTEM_SCAN_PAGE,
              signal: controller.signal,
            });
            if (controller.signal.aborted || reqTokenRef.current[key] !== token) return;
            systemItems = mergeBySeq(
              systemItems,
              page.items.filter(
                (item) => item.worker === "system" || item.kind === "llm_switch" || item.kind === "llm_failover",
              ),
            );
            if (page.items.length < SYSTEM_SCAN_PAGE || page.cursor <= since) break;
            since = page.cursor;
          }
          if (controller.signal.aborted || reqTokenRef.current[key] !== token) return;
          patchStore(key, (state) => {
            const items = mergeBySeq(systemItems, state.items);
            return {
              ...state,
              items,
              loaded: true,
              loading: false,
              hasMore: false,
              earliestSeq: firstDurableSeq(items),
              unread: 0,
              lastTs: items.length ? items[items.length - 1].ts : state.lastTs,
              error: undefined,
            };
          });
        })()
          .catch((error) => {
            if (controller.signal.aborted || reqTokenRef.current[key] !== token) return;
            patchStore(key, (state) => ({
              ...state,
              loading: false,
              error: (error as Error).message || "Failed to load",
            }));
          })
          .finally(() => {
            if (systemScanAbortRef.current === controller) systemScanAbortRef.current = null;
            loadingKeysRef.current.delete(key);
          });
        return;
      }

      api
        .activityHistory(taskId, key, 0, PAGE)
        .then((result) => {
          if (reqTokenRef.current[key] !== token) return;
          patchStore(key, (state) => {
            const items = mergeBySeq(result.items, state.items);
            return {
              ...state,
              items,
              loaded: true,
              loading: false,
              hasMore: result.hasMore,
              earliestSeq: firstDurableSeq(items),
              unread: 0,
              error: undefined,
            };
          });
        })
        .catch((error) => {
          if (reqTokenRef.current[key] !== token) return;
          patchStore(key, (state) => ({
            ...state,
            loading: false,
            error: (error as Error).message || "Failed to load",
          }));
        })
        .finally(() => loadingKeysRef.current.delete(key));
    },
    [taskId, patchStore],
  );

  const loadEarlier = React.useCallback(
    (key: string, getViewport: () => HTMLElement | null) => {
      const state = store[key];
      if (!state || state.loadingMore || !state.hasMore || !state.earliestSeq) return;
      const viewport = getViewport();
      const previousHeight = viewport?.scrollHeight ?? 0;
      const previousTop = viewport?.scrollTop ?? 0;
      patchStore(key, (current) => ({ ...current, loadingMore: true }));
      api
        .activityHistory(taskId, key, state.earliestSeq, PAGE)
        .then((result) => {
          patchStore(key, (current) => {
            const items = mergeBySeq(result.items, current.items);
            return {
              ...current,
              items,
              loadingMore: false,
              hasMore: result.hasMore,
              earliestSeq: firstDurableSeq(items) || current.earliestSeq,
            };
          });
          requestAnimationFrame(() => {
            const nextViewport = getViewport();
            if (nextViewport) nextViewport.scrollTop = previousTop + (nextViewport.scrollHeight - previousHeight);
          });
        })
        .catch(() => {
          patchStore(key, (current) => ({ ...current, loadingMore: false }));
        });
    },
    [taskId, store, patchStore],
  );

  async function pickFiles(files: FileList | null) {
    if (!files || files.length === 0 || uploading || sending) return;
    const targetScopeKey = draftScopeKeyRef.current;
    setUploading(true);
    try {
      const result = await api.chatUpload("task", taskId, Array.from(files));
      const merged = [...getSessionDraftAttachments(targetScopeKey), ...result.attachments];
      setSessionDraftAttachments(targetScopeKey, merged);
      if (draftScopeKeyRef.current === targetScopeKey) {
        setAttachments(getSessionDraftAttachments(targetScopeKey));
      }
    } catch (error) {
      toast.error(`Upload failed: ${(error as Error).message}`);
    } finally {
      setUploading(false);
      if (fileInputRef.current) fileInputRef.current.value = "";
    }
  }

  async function createMainSession() {
    if (creatingMain) return;
    setCreatingMain(true);
    try {
      const result = await api.newMainSession(taskId);
      const nextCurrent = result.current ?? result.seq;
      setMainSegs((current) => [
        { seq: result.seq, created_at: result.created_at },
        ...current.filter((segment) => segment.seq !== result.seq),
      ]);
      setCurrentSeg(nextCurrent);
      onCurrentMainSegChangeRef.current?.(nextCurrent);
      setStore((current) => ({ ...current, [mainSessionKey(result.seq)]: { ...emptyState(), loaded: true } }));
      setActiveId(mainSessionId(result.seq));
      setListOpen(false);
    } catch (error) {
      toast.error(`Failed to create session: ${(error as Error).message}`);
    } finally {
      setCreatingMain(false);
      setConfirmNewMain(false);
    }
  }

  const patchIntentState = React.useCallback((intentId: string, state?: string) => {
    const patch = (rows: TaskNode[]) =>
      state
        ? rows.map((row) => (row.id === intentId ? { ...row, state } : row))
        : rows.filter((row) => row.id !== intentId);
    setIntents(patch);
    setOlderIntents(patch);
  }, []);

  const controlWorker = React.useCallback(
    async (session: Session, action: "pause" | "resume" | "cancel", reason?: string, mode?: DeleteMode) => {
      if (!session.intent_id || session.inherited || controllingIntent) return;
      const label = workerLabel(session);
      if (action === "cancel" && !reason?.trim()) {
        toast.error("Please provide a deletion reason");
        return;
      }
      setControllingIntent(session.intent_id);
      try {
        const response = await api.controlIntent(taskId, session.intent_id, action, reason, mode);
        if (action === "pause") {
          patchIntentState(session.intent_id, "paused");
          toast.success(`${label} paused`);
        } else if (action === "resume") {
          patchIntentState(session.intent_id, "open");
          toast.success(`${label} resumed, waiting to be re-claimed`);
        } else if (mode === "hard") {
          patchIntentState(session.intent_id);
          const deleted = response.deleted;
          const extra = deleted
            ? ` (including ${deleted.intents} intents / ${deleted.facts} facts / ${deleted.findings} findings)`
            : "";
          toast.success(`${label} and its exclusive downstream were permanently deleted${extra}`);
          setCancelReason("");
        } else {
          patchIntentState(session.intent_id, "deleted");
          toast.success(`${label} deleted (reason recorded; the planner will re-plan accordingly)`);
          setCancelReason("");
        }
      } catch (error) {
        toast.error(`Worker operation failed: ${(error as Error).message}`);
      } finally {
        setControllingIntent(null);
        setCancelIntent(null);
      }
    },
    [controllingIntent, patchIntentState, taskId],
  );

  const chatStatusLoadedRef = React.useRef(false);
  usePoll(
    taskId,
    async (signal) => {
      const request = ++chatStatusRequestRef.current;
      try {
        const { running } = await api.chatStatus(taskId);
        if (!signal.aborted && chatStatusRequestRef.current === request) {
          chatStatusLoadedRef.current = true;
          setMainChatRunning(running);
        }
        return true;
      } catch {
        return false;
      }
    },
    pollInterval,
    chatStatusLoadedRef.current ? pollInterval : 0,
  );

  const retrySession = React.useCallback(
    (key: string) => {
      const closedState = typeof EventSource !== "undefined" ? EventSource.CLOSED : 2;
      const needsBootRevival = !MOCK && (!esRef.current || esRef.current.readyState === closedState);
      if (needsBootRevival) {
        patchStore(key, (state) => ({ ...state, loading: true, error: undefined }));
        setBootNonce((value) => value + 1);
        if (key !== mainSessionKey(currentSeg)) {
          loadSession(key);
        }
        return;
      }
      loadSession(key);
    },
    [currentSeg, loadSession, patchStore],
  );

  const intentsLoadedRef = React.useRef(false);
  const intentsPollInterval = sseConnected ? INTENTS_SSE_FALLBACK_POLL_MS : pollInterval;
  const refreshIntents = usePoll(
    taskId,
    async (signal) => {
      try {
        const result = await api.intentsPage(taskId, 0, 300);
        if (signal.aborted) return false;
        intentsLoadedRef.current = true;
        const freshIds = new Set(result.items.map((item) => item.id));
        const oldestFreshId = result.items.reduce((minimum, item) => Math.min(minimum, Number(item.id)), Infinity);
        const displaced = result.hasMore
          ? firstIntentsRef.current.filter((item) => !freshIds.has(item.id) && Number(item.id) < oldestFreshId)
          : [];
        if (displaced.length > 0) {
          setOlderIntents((previous) => {
            const byId = new Map(previous.map((item) => [item.id, item]));
            for (const item of displaced) byId.set(item.id, item);
            return [...byId.values()];
          });
        }
        for (const id of freshIds) knownIntentIdsRef.current.add(id);
        if (!sameTaskNodeList(firstIntentsRef.current, result.items)) {
          firstIntentsRef.current = result.items;
          setIntents(result.items);
        }
        setFirstIntentsHasMore((previous) => (previous === result.hasMore ? previous : result.hasMore));
        return true;
      } catch {
        return false;
      }
    },
    intentsPollInterval,
    intentsLoadedRef.current ? intentsPollInterval : 0,
  );

  const intentsRefreshTimerRef = React.useRef<number | undefined>(undefined);
  const scheduleIntentsRefresh = React.useCallback(() => {
    if (intentsRefreshTimerRef.current !== undefined) return;
    intentsRefreshTimerRef.current = window.setTimeout(() => {
      intentsRefreshTimerRef.current = undefined;
      refreshIntents();
    }, INTENTS_REFRESH_DEBOUNCE_MS);
  }, [refreshIntents]);

  const rosterSignature = React.useMemo(() => {
    if (!roster) return "";
    return roster.agents
      .map((agent) => `${agent.id}:${agent.intent_id ?? ""}:${agent.state}:${agent.updated_at}`)
      .join("|");
  }, [roster]);
  const prevRosterSignatureRef = React.useRef("");
  React.useEffect(() => {
    if (!rosterSignature) return;
    const previous = prevRosterSignatureRef.current;
    prevRosterSignatureRef.current = rosterSignature;
    if (previous && previous !== rosterSignature) {
      scheduleIntentsRefresh();
    }
  }, [rosterSignature, scheduleIntentsRefresh]);

  // Boot: reset per-task state on taskId change, resolve main segments, load the current page,
  // then tail ONE task SSE from the snapshot cursor. Incrementing bootNonce revives the full boot.
  // biome-ignore lint/correctness/useExhaustiveDependencies: bootNonce explicitly retriggers boot recovery.
  React.useEffect(() => {
    const isTaskChange = bootedTaskRef.current !== taskId;
    bootedTaskRef.current = taskId;
    esRef.current?.close();
    esRef.current = null;
    setSseLive(false);

    if (isTaskChange) {
      chatStatusLoadedRef.current = false;
      intentsLoadedRef.current = false;
      prevRosterSignatureRef.current = "";
      pendingBgUsageRef.current.clear();
      knownIntentIdsRef.current.clear();
      setStore({});
      setIntents([]);
      setOlderIntents([]);
      setFirstIntentsHasMore(false);
      setOlderIntentsHasMore(false);
      setHasLoadedOlderIntentsPage(false);
      setSpawnOpen(false);
      setCreatedAgent(null);
      firstIntentsRef.current = [];
      setMainChatRunning(null);
      setActiveIdRef.current(MAIN_ID);
      setMainSegs([{ seq: 0, created_at: "" }]);
      setCurrentSeg(0);
      onCurrentMainSegChangeRef.current?.(0);
      reqTokenRef.current = {};
      loadingKeysRef.current = new Set([mainSessionKey(0)]);
    } else {
      loadingKeysRef.current.add(mainSessionKey(0));
    }
    let alive = true;
    let pendingBatch: Activity[] = [];
    let frameId: number | undefined;
    let fallbackTimer: number | undefined;

    const cancelScheduledFlush = () => {
      if (frameId !== undefined) {
        window.cancelAnimationFrame(frameId);
        frameId = undefined;
      }
      if (fallbackTimer !== undefined) {
        window.clearTimeout(fallbackTimer);
        fallbackTimer = undefined;
      }
    };

    const flush = (storeOnly = false) => {
      cancelScheduledFlush();
      if (!alive || !pendingBatch.length) {
        pendingBatch = [];
        return;
      }
      const batch = pendingBatch;
      pendingBatch = [];

      let needResolution = false;
      let needQuestions = false;
      let needLiveTask = false;
      let needIntents = false;

      for (const activity of batch) {
        if (!storeOnly) {
          if (activity.kind === "llm_switch" || activity.kind === "llm_failover") {
            const transition = activity.metadata?.llm_transition;
            if (transition?.mode === "exhausted" || activity.is_error) {
              toast.error(activity.summary, { id: `task-${taskId}-llm-${activity.seq}` });
            } else if (transition?.mode === "automatic") {
              toast.success(activity.summary, { id: `task-${taskId}-llm-${activity.seq}` });
            } else {
              toast.info(activity.summary, { id: `task-${taskId}-llm-${activity.seq}` });
            }
            needResolution = true;
          }
          if (activity.tool === "ask_operator") {
            needQuestions = true;
          } else if (activity.kind === "intercept_request" || activity.kind === "result") {
            needLiveTask = true;
          }
          if (
            activity.kind === "round" ||
            activity.kind === "result" ||
            activity.kind === "intent" ||
            (activity.intent_id && !knownIntentIdsRef.current.has(activity.intent_id))
          ) {
            needIntents = true;
          }
        }

        const key = sessionKeyOf(activity);
        if (key !== activeKeyRef.current) {
          if (activity.kind === "usage") {
            pendingBgUsageRef.current.set(key, activity);
          } else if (activity.kind === "result") {
            pendingBgUsageRef.current.delete(key);
          }
        }
      }

      if (!storeOnly) {
        if (needResolution) refreshResolution();
        if (needQuestions) refreshQuestions();
        if (needLiveTask) refreshLiveTask();
        if (needIntents) scheduleIntentsRefresh();
      }

      setStore((current) => applyActivityBatch(current, batch, activeKeyRef.current, atBottomRef.current));
    };

    const scheduleFlush = () => {
      if (pendingBatch.length >= PAGE) {
        flush();
        return;
      }
      if (frameId !== undefined || fallbackTimer !== undefined) return;
      if (document.hidden || typeof window.requestAnimationFrame !== "function") {
        fallbackTimer = window.setTimeout(() => flush(), document.hidden ? SSE_FALLBACK_FLUSH_MS : 16);
        return;
      }
      frameId = window.requestAnimationFrame(() => flush());
      // Fallback timer guarantees delivery if the tab turns hidden before the animation frame fires.
      fallbackTimer = window.setTimeout(() => flush(), SSE_FALLBACK_FLUSH_MS);
    };

    const handleVisibilityChange = () => {
      if (!pendingBatch.length) return;
      if (!document.hidden) {
        flush();
      } else if (frameId !== undefined) {
        window.cancelAnimationFrame(frameId);
        frameId = undefined;
        if (fallbackTimer === undefined) {
          fallbackTimer = window.setTimeout(() => flush(), SSE_FALLBACK_FLUSH_MS);
        }
      }
    };

    flushSseRef.current = () => flush();
    document.addEventListener("visibilitychange", handleVisibilityChange);

    if (MOCK) {
      api
        .activity(taskId)
        .then((result) => {
          if (!alive) return;
          const buckets: SessionStore = {};
          for (const activity of result.items) {
            const key = sessionKeyOf(activity);
            if (!buckets[key]) buckets[key] = emptyState();
            buckets[key].items.push(activity);
          }
          for (const key of Object.keys(buckets)) {
            const state = buckets[key];
            state.items = mergeBySeq([], state.items);
            state.loaded = true;
            state.earliestSeq = firstDurableSeq(state.items);
            state.lastTs = state.items.length ? state.items[state.items.length - 1].ts : "";
          }
          buckets[mainSessionKey(0)] ??= { ...emptyState(), loaded: true };
          buckets.system ??= { ...emptyState(), loaded: true };
          setStore(buckets);
        })
        .catch(() =>
          setStore({
            [mainSessionKey(0)]: { ...emptyState(), loaded: true },
            system: { ...emptyState(), loaded: true },
          }),
        );
      return () => {
        alive = false;
        cancelScheduledFlush();
        pendingBatch = [];
        flushSseRef.current = null;
        document.removeEventListener("visibilitychange", handleVisibilityChange);
      };
    }

    const token = (reqTokenRef.current.mainboot ?? 0) + 1;
    reqTokenRef.current.mainboot = token;
    let bootKey = mainSessionKey(0);

    api
      .mainSessions(taskId)
      .then((sessions) => {
        if (!alive || reqTokenRef.current.mainboot !== token) throw new Error("superseded");
        const segments = sessions.sessions.length ? sessions.sessions : [{ seq: 0, created_at: "" }];
        setMainSegs(segments);
        setCurrentSeg(sessions.current);
        onCurrentMainSegChangeRef.current?.(sessions.current);
        bootKey = mainSessionKey(sessions.current);
        if (bootKey !== mainSessionKey(0)) loadingKeysRef.current.delete(mainSessionKey(0));
        loadingKeysRef.current.add(bootKey);
        if (isTaskChange || activeIdRef.current === MAIN_ID) {
          setActiveIdRef.current(mainSessionId(sessions.current));
        }
        patchStore(bootKey, (state) => ({ ...state, loading: true, error: undefined }));
        return api.activityHistory(taskId, bootKey, 0, PAGE);
      })
      .then((result) => {
        if (!alive || reqTokenRef.current.mainboot !== token) return;
        let streamCursor = result.snapshotCursor;
        patchStore(bootKey, (state) => {
          const items = mergeBySeq(result.items, state.items);
          return {
            ...state,
            items,
            loaded: true,
            loading: false,
            hasMore: result.hasMore,
            earliestSeq: firstDurableSeq(items),
            unread: 0,
            error: undefined,
          };
        });

        const source = new EventSource(
          sseUrl(`/api/exploration/activity/stream?task=${encodeURIComponent(taskId)}&since=${streamCursor}`),
        );
        esRef.current = source;
        source.onopen = () => setSseLive(true);
        source.onerror = () => {
          flush();
          setSseLive(false);
        };
        source.onmessage = (event) => {
          if (!alive) return;
          let activity: Activity;
          try {
            activity = JSON.parse(event.data) as Activity;
          } catch {
            return;
          }
          // Ephemeral progress frames arrive with seq === 0 (no DB row); never drop
          // them against streamCursor and never advance streamCursor on seq === 0.
          if (activity?.kind === "progress") {
            if (Number.isSafeInteger(activity.seq) && activity.seq > streamCursor) {
              if (event.lastEventId && event.lastEventId !== String(activity.seq)) return;
              streamCursor = activity.seq;
            }
            if (activity.tool_use_id) {
              pendingBatch.push(activity);
              scheduleFlush();
            }
            return;
          }
          // The task stream sends increasing IDs, even for sessions whose rows we don't retain.
          if (!Number.isSafeInteger(activity?.seq) || activity.seq <= streamCursor) return;
          if (event.lastEventId && event.lastEventId !== String(activity.seq)) return;
          streamCursor = activity.seq;
          pendingBatch.push(activity);
          scheduleFlush();
        };
      })
      .catch((error) => {
        if (!alive || reqTokenRef.current.mainboot !== token) return;
        if ((error as Error).message === "superseded") return;
        patchStore(bootKey, (state) => ({
          ...state,
          loading: false,
          error: (error as Error).message || "Failed to load",
        }));
      })
      .finally(() => loadingKeysRef.current.delete(bootKey));

    return () => {
      // Drain buffered items into state cleanly without triggering new fetches during teardown.
      flush(true);
      alive = false;
      cancelScheduledFlush();
      if (intentsRefreshTimerRef.current !== undefined) {
        window.clearTimeout(intentsRefreshTimerRef.current);
        intentsRefreshTimerRef.current = undefined;
      }
      pendingBatch = [];
      flushSseRef.current = null;
      document.removeEventListener("visibilitychange", handleVisibilityChange);
      systemScanAbortRef.current?.abort();
      systemScanAbortRef.current = null;
      esRef.current?.close();
      esRef.current = null;
    };
  }, [taskId, bootNonce, patchStore, refreshResolution, refreshQuestions, refreshLiveTask, scheduleIntentsRefresh]);

  React.useEffect(() => {
    if (createdAgent && roster?.agents.some((agent) => agent.id === createdAgent.id)) setCreatedAgent(null);
  }, [createdAgent, roster]);

  const loadOlderIntents = React.useCallback(() => {
    if (loadingOlderIntents) return;
    const all = [...intents, ...olderIntents];
    const minId = all.reduce((minimum, node) => Math.min(minimum, Number(node.id)), Infinity);
    if (!Number.isFinite(minId)) return;
    setLoadingOlderIntents(true);
    api
      .intentsPage(taskId, minId, 300)
      .then((result) => {
        setOlderIntents((previous) => {
          const seen = new Set([...intents, ...previous].map((node) => node.id));
          return [...previous, ...result.items.filter((node) => !seen.has(node.id))];
        });
        setOlderIntentsHasMore(result.hasMore);
        setHasLoadedOlderIntentsPage(true);
      })
      .catch(() => {
        // A later manual retry can fetch this page again.
      })
      .finally(() => setLoadingOlderIntents(false));
  }, [taskId, intents, olderIntents, loadingOlderIntents]);

  const allIntents = React.useMemo(() => {
    const byId = new Map<string, TaskNode>();
    for (const node of olderIntents) byId.set(node.id, node);
    for (const node of intents) byId.set(node.id, node);
    return [...byId.values()].sort((left, right) => Number(right.id) - Number(left.id));
  }, [intents, olderIntents]);

  const intentAssetsByID = React.useMemo(() => {
    const grouped = new Map<string, IntentAsset[]>();
    for (const asset of intentAssets) {
      const key = String(asset.intent_id);
      const current = grouped.get(key);
      if (current) current.push(asset);
      else grouped.set(key, [asset]);
    }
    return grouped;
  }, [intentAssets]);

  const agentByIntentID = React.useMemo(() => {
    const map = new Map<string, RuntimeAgentRosterEntry>();
    for (const agent of roster?.agents ?? []) {
      if (agent.agent_key === "planner" || !agent.intent_id) continue;
      map.set(String(agent.intent_id), agent);
    }
    return map;
  }, [roster]);

  const agentByID = React.useMemo(() => {
    const map = new Map<number, RuntimeAgentRosterEntry>();
    for (const agent of roster?.agents ?? []) map.set(agent.id, agent);
    return map;
  }, [roster]);

  const agentNameOf = React.useCallback((id: number) => agentByID.get(id)?.name, [agentByID]);

  const workerSessions = React.useMemo(() => {
    const withAgent = new Set<string>();
    const mapped: Session[] = allIntents.map((node) => {
      const session = intentToSession(node);
      const runtime =
        agentByIntentID.get(node.id) ??
        (createdAgent && String(createdAgent.intent_id) === node.id ? createdAgent : undefined);
      if (runtime) {
        withAgent.add(node.id);
        return {
          ...session,
          id: `agent-${runtime.id}`,
          title: runtime.name,
          status: agentStatus(runtime.state),
          live: runtime.state === "running",
          runtime,
        };
      }
      if (roster && !node.inherited) return { ...session, runtime_missing: true };
      return session;
    });
    for (const agent of roster?.agents ?? []) {
      if (agent.agent_key === "planner" || !agent.intent_id) continue;
      const intentID = String(agent.intent_id);
      if (withAgent.has(intentID)) continue;
      withAgent.add(intentID);
      mapped.push({
        id: `agent-${agent.id}`,
        role: "worker",
        title: agent.name,
        status: agentStatus(agent.state),
        live: agent.state === "running",
        last_activity: agent.updated_at,
        intent_id: intentID,
        runtime: agent,
      });
    }
    if (
      createdAgent &&
      !roster?.agents.some((agent) => agent.id === createdAgent.id) &&
      !(createdAgent.intent_id !== undefined && withAgent.has(String(createdAgent.intent_id)))
    ) {
      mapped.push({
        id: `agent-${createdAgent.id}`,
        role: "worker",
        title: createdAgent.name,
        status: agentStatus(createdAgent.state),
        live: createdAgent.state === "running",
        last_activity: createdAgent.updated_at,
        ...(createdAgent.intent_id !== undefined ? { intent_id: String(createdAgent.intent_id) } : {}),
        runtime: createdAgent,
      });
    }
    return mapped;
  }, [allIntents, agentByIntentID, roster, createdAgent]);
  const intentsHasMore = hasLoadedOlderIntentsPage ? olderIntentsHasMore : firstIntentsHasMore;

  const coordinator = roster?.agents.find((agent) => agent.agent_key === "planner");
  const plannerSession = React.useMemo<Session>(() => {
    const session = { ...PLANNER_SESSION, title: coordinator?.name || "Coordinator" };
    if (!coordinator) return session;
    return {
      ...session,
      status: agentStatus(coordinator.state),
      live: coordinator.state === "running",
      runtime: coordinator,
    };
  }, [coordinator]);

  const sessionMeta = React.useMemo(() => {
    const map = new Map<string, { title: string; json: unknown; deleted: boolean; deleteReason: string }>();
    for (const node of allIntents) {
      let title = `Intent ${node.id}`;
      let parsedPayload: unknown = node.payload;
      const deleted = node.state === "deleted";
      const deleteReason = node.delete_reason ?? "";
      if (node.payload) {
        try {
          const payload = JSON.parse(node.payload);
          parsedPayload = payload;
          if (payload?.summary) title = String(payload.summary);
        } catch {
          title = node.payload.trim() || title;
        }
      }
      map.set(node.id, { title, json: { ...node, payload: parsedPayload }, deleted, deleteReason });
    }
    return map;
  }, [allIntents]);

  const hasPendingForSession = React.useCallback(
    (session: Session): boolean => {
      if (session.inherited || !pendingIntercepts.length) return false;
      if (session.role === "mainagent") return pendingIntercepts.some((row) => row.agent_name === "mainagent");
      if (session.role === "planner") return pendingIntercepts.some((row) => row.agent_name === "planner");
      return pendingIntercepts.some((row) => {
        const match = (row.agent_name ?? "").match(/·\s*#(\d+)$/);
        return match ? match[1] === session.intent_id : false;
      });
    },
    [pendingIntercepts],
  );

  const recentLive = React.useCallback(
    (key: string) => {
      const ts = store[key]?.lastTs;
      if (!ts) return false;
      const parsed = Date.parse(ts);
      return parsed > 0 && Date.now() - parsed < STREAM_WINDOW_MS;
    },
    [store],
  );

  const currentMainKey = mainSessionKey(currentSeg);

  const liveMainSeg = React.useMemo<number | null>(() => {
    if (!(sending || mainChatRunning)) return null;
    let segment = currentSeg;
    let bestTs = -1;
    for (const main of mainSegs) {
      const raw = store[mainSessionKey(main.seq)]?.lastTs;
      const ts = raw ? Date.parse(raw) : -1;
      if (ts > bestTs) {
        bestTs = ts;
        segment = main.seq;
      }
    }
    const items = store[mainSessionKey(segment)]?.items ?? [];
    const last = items[items.length - 1];
    if (last && (last.kind === "result" || (last.kind === "text" && last.is_error))) return null;
    return segment;
  }, [sending, mainChatRunning, mainSegs, store, currentSeg]);

  const mainSessions = React.useMemo<Session[]>(
    () =>
      mainSegs.map((main) => ({
        id: mainSessionId(main.seq),
        role: "mainagent",
        title: mainSessionTitle(main.seq),
        status: "running",
        live: main.seq === liveMainSeg,
        last_activity: main.created_at,
        seg: main.seq,
      })),
    [mainSegs, liveMainSeg],
  );

  const sessions = React.useMemo(() => {
    const items = [...mainSessions, plannerSession, ...workerSessions, SYSTEM_SESSION];
    const located = focusSession ?? retainedSession;
    if (
      located &&
      !items.some(
        (session) => session.id === located.id || (located.intent_id ? session.intent_id === located.intent_id : false),
      )
    ) {
      items.push(located);
    }
    return items;
  }, [mainSessions, workerSessions, plannerSession, focusSession, retainedSession]);

  const grouped = {
    mainagent: sessions.filter((session) => session.role === "mainagent"),
    planner: sessions.filter((session) => session.role === "planner"),
    worker: sessions.filter((session) => session.role === "worker"),
    system: sessions.filter((session) => session.role === "system"),
  };

  const active =
    sessions.find((session) => session.id === activeId) ??
    sessions.find((session) => session.intent_id === activeId) ??
    mainSessions.find((session) => session.seg === currentSeg) ??
    mainSessions[0] ??
    MAIN_SESSION;
  const activeAgent = active.runtime;
  const activeRuntimeAvailable = active.role === "planner" || active.role === "worker";
  const side = useSideQuestions(
    active.role === "mainagent"
      ? `/api/tasks/${taskId}/chat`
      : active.role === "worker" && !active.inherited && active.intent_id
        ? `/api/tasks/${taskId}/intents/${active.intent_id}`
        : null,
  );
  const isMain = active.role === "mainagent";
  const isPlanner = active.role === "planner";
  const isSystem = active.role === "system";
  const activeKey = keyForSession(active);
  const activeState = store[activeKey];
  const activeItems = activeState?.items ?? [];
  const activeLast = activeItems[activeItems.length - 1];
  const activeSettled =
    Boolean(activeLast) && (activeLast.kind === "result" || (activeLast.kind === "text" && activeLast.is_error));
  const mainBusy = isMain && (sending || (!activeSettled && (mainChatRunning ?? recentLive(activeKey))));
  const activeDisplayTitle =
    (active.role === "worker" ? (active.runtime?.name ?? sessionMeta.get(sessionMetaKey(active))?.title) : "") ||
    active.title;
  const hiddenUnread = React.useMemo(
    () => Object.entries(store).reduce((sum, [key, state]) => (key === activeKey ? sum : sum + state.unread), 0),
    [store, activeKey],
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: cache updates must not reactivate the session.
  React.useEffect(() => {
    flushSseRef.current?.();
    activeKeyRef.current = activeKey;
    const state = store[activeKey];
    const stashedUsage = pendingBgUsageRef.current.get(activeKey);
    if (stashedUsage) pendingBgUsageRef.current.delete(activeKey);
    if (!state || (!state.loaded && !state.loading)) {
      loadSession(activeKey);
    } else if (state.unread || stashedUsage) {
      patchStore(activeKey, (current) => ({
        ...current,
        items: stashedUsage ? mergeBySeq(current.items, [stashedUsage]) : current.items,
        unread: 0,
      }));
    }
  }, [activeKey]);

  const focusKey = approvalFocus.state?.source?.session;
  const loadFocusPage = React.useCallback(
    (before: number) => api.activityHistory(taskId, focusKey ?? "main", before, PAGE),
    [taskId, focusKey],
  );
  const mergeFocusPage = React.useCallback(
    (page: { items: Activity[]; hasMore: boolean }) => {
      if (!focusKey) return;
      patchStore(focusKey, (state) => {
        const items = mergeBySeq(page.items, state.items);
        return { ...state, items, hasMore: page.hasMore, earliestSeq: firstDurableSeq(items) || state.earliestSeq };
      });
    },
    [focusKey, patchStore],
  );
  const focusHistory = useApprovalHistory(
    approvalFocus.state?.source,
    Boolean(focusKey) && Boolean(store[focusKey ?? ""]?.loaded),
    focusKey ? (store[focusKey]?.items ?? []) : [],
    loadFocusPage,
    mergeFocusPage,
  );

  React.useEffect(() => {
    if (approvalFocus.state) atBottomRef.current = false;
  }, [approvalFocus.state]);

  const activity = React.useMemo(() => {
    const items = activeState?.items ?? [];
    if (isMain || isPlanner || isSystem) return items;
    const intentTitle = sessionMeta.get(sessionMetaKey(active))?.title ?? active.title;
    const intentMessage: Activity = {
      seq: -1,
      worker: items[0]?.worker ?? active.id,
      ts: active.last_activity || "",
      kind: "intent",
      summary: active.runtime?.brief.trim() || intentTitle,
      source_task_id: active.source_task_id,
      inherited: active.inherited,
    };
    return [intentMessage, ...items];
  }, [isMain, isPlanner, isSystem, activeState, active, sessionMeta]);

  const latestTodoSeq = React.useMemo(() => {
    for (let index = activity.length - 1; index >= 0; index--) {
      const entry = activity[index];
      if (entry.kind === "tool_use" && entry.tool === "TodoWrite") return entry.seq;
    }
    return null;
  }, [activity]);

  const tokenForSession = React.useCallback(
    (key: string): TokenTotal => {
      const saved = sessionTokens[key];
      const total: TokenTotal = {
        input_tokens: saved?.input_tokens ?? 0,
        output_tokens: saved?.output_tokens ?? 0,
        cache_read_tokens: saved?.cache_read_tokens ?? 0,
        cache_write_tokens: saved?.cache_write_tokens ?? 0,
      };
      const items = store[key]?.items ?? [];
      for (let index = items.length - 1; index >= 0; index--) {
        const item = items[index];
        if (item.kind === "result") break;
        if (item.kind !== "usage") continue;
        total.input_tokens += item.input_tokens ?? 0;
        total.output_tokens += item.output_tokens ?? 0;
        total.cache_read_tokens += item.cache_read_tokens ?? 0;
        total.cache_write_tokens += item.cache_write_tokens ?? 0;
        break;
      }
      return total;
    },
    [sessionTokens, store],
  );

  const activeTokens = tokenForSession(activeKey);
  const tokenTotal = {
    i: activeTokens.input_tokens,
    o: activeTokens.output_tokens,
    cr: activeTokens.cache_read_tokens,
    any:
      activeTokens.input_tokens +
        activeTokens.output_tokens +
        activeTokens.cache_read_tokens +
        activeTokens.cache_write_tokens >
      0,
  };

  const runBounds = React.useMemo(() => {
    let min = Infinity;
    let max = 0;
    for (const entry of activity) {
      const ts = Date.parse(entry.ts);
      if (!Number.isFinite(ts)) continue;
      if (ts < min) min = ts;
      if (ts > max) max = ts;
    }
    if (!Number.isFinite(min) || max === 0) return null;
    return { min, max };
  }, [activity]);

  const contentRef = React.useRef<HTMLDivElement | null>(null);
  const viewport = React.useCallback(
    () => (contentRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null) ?? null,
    [],
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId rebinds the listener.
  React.useEffect(() => {
    const element = viewport();
    if (!element) return;
    const onScroll = () => {
      if (approvalFocus.state && !focusHistory.ready) return;
      atBottomRef.current = element.scrollTop + element.clientHeight >= element.scrollHeight - 60;
      if (element.scrollTop <= 80) loadEarlier(activeKeyRef.current, viewport);
    };
    element.addEventListener("scroll", onScroll, { passive: true });
    return () => element.removeEventListener("scroll", onScroll);
  }, [viewport, activeId, loadEarlier, approvalFocus.state, focusHistory.ready]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId scrolls a newly selected session.
  React.useLayoutEffect(() => {
    const element = viewport();
    if (element && !approvalFocus.state) {
      element.scrollTop = element.scrollHeight;
      atBottomRef.current = true;
    }
  }, [activeId, viewport, approvalFocus.state]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: activity growth drives live-edge scrolling.
  React.useLayoutEffect(() => {
    if (approvalFocus.state || !atBottomRef.current) return;
    const element = viewport();
    if (element) element.scrollTop = element.scrollHeight;
  }, [activity, viewport, approvalFocus.state]);
  // Lazy detail rendering can grow content without changing the activity array.
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId rebinds the observer.
  React.useEffect(() => {
    const element = contentRef.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (approvalFocus.state || !atBottomRef.current) return;
      const elementViewport = viewport();
      if (elementViewport) elementViewport.scrollTop = elementViewport.scrollHeight;
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, [activeId, viewport, approvalFocus.state]);

  function stop() {
    if (stopping) return;
    setStopping(true);
    void api.stopChat(taskId).finally(() => setStopping(false));
  }

  function send() {
    if (uploading) return;
    const text = input.trim();
    const currentAttachments = attachments;
    const targetScopeKey = draftScopeKey;
    if (side.handleCommand(text, () => updateInput(""))) return;
    if ((!text && currentAttachments.length === 0) || sending || mainBusy) return;
    clearSessionDraft(targetScopeKey);
    setInput("");
    setAttachments([]);
    setSending(true);
    chatStatusRequestRef.current++;
    api
      .chat(text, taskId, currentAttachments.length > 0 ? currentAttachments : undefined, active.seg ?? 0)
      .then(({ mode }) => {
        chatStatusRequestRef.current++;
        setMainChatRunning(mode === "llm");
      })
      .catch((error) => {
        if (text || currentAttachments.length > 0) {
          setSessionDraftState(targetScopeKey, text, currentAttachments);
        }
        if (draftScopeKeyRef.current === targetScopeKey) {
          setInput(text);
          setAttachments(currentAttachments);
        }
        toast.error(`Send failed: ${(error as Error).message || "please retry later"}`);
      })
      .finally(() => setSending(false));
  }

  const handleAgentCommand = React.useCallback((text: string) => side.handleCommand(text, () => undefined), [side]);

  const sendMode = useChatSendMode();
  const showLoader = !activeState || (activeState.loading && !activeState.loaded);
  const resolutionForSession = (session: Session): TaskLLMResolution | undefined => {
    if (!llmResolutions || session.inherited || session.role === "system") return undefined;
    if (session.role === "mainagent") return llmResolutions.mainagent;
    if (session.role === "planner") return llmResolutions.planner;
    return llmResolutions.worker;
  };
  const activeResolution = resolutionForSession(active);
  const activeAssets =
    active.role === "worker" && active.intent_id ? intentAssetsByID.get(active.intent_id) : undefined;

  return (
    <TooltipProvider delayDuration={300}>
      <div
        className={cn(
          "grid h-full min-h-0 flex-1 grid-cols-1 gap-3",
          listOpen ? "grid-rows-[minmax(0,40svh)_minmax(0,1fr)]" : "grid-rows-[auto_minmax(0,1fr)]",
          desktopListOpen
            ? "lg:grid-cols-[18rem_1fr] lg:grid-rows-[minmax(0,1fr)]"
            : "lg:grid-cols-1 lg:grid-rows-[auto_minmax(0,1fr)]",
        )}
      >
        <div
          className={cn(
            "bg-card flex min-h-0 flex-col overflow-hidden rounded-lg border",
            !desktopListOpen && "lg:self-start",
          )}
        >
          <div className={cn("px-3 py-2", listVisible && "border-b")}>
            <div className="flex items-center justify-between gap-2">
              <button
                type="button"
                onClick={() => (isLg ? setDesktopListOpen((open) => !open) : setListOpen((open) => !open))}
                aria-expanded={listVisible}
                aria-controls="session-list-panel"
                className="text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:bg-accent/60 focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:outline-none -my-1 flex min-h-8 min-w-0 flex-1 items-center gap-1.5 rounded px-1 text-left text-xs font-medium"
              >
                <ChevronDownIcon
                  className={cn("size-3.5 shrink-0 transition-transform", !listVisible && "-rotate-90")}
                />
                <span className="shrink-0">Switch agent view</span>
                {!listVisible && (
                  <>
                    <span className="text-foreground min-w-0 truncate" title={activeDisplayTitle}>
                      · {activeDisplayTitle}
                    </span>
                    {hiddenUnread > 0 && (
                      <span className="inline-flex min-w-4 shrink-0 items-center justify-center rounded-full bg-blue-500/15 px-1 text-xs font-medium tabular-nums text-blue-700 dark:text-blue-300">
                        {hiddenUnread > 99 ? "99+" : hiddenUnread}
                      </span>
                    )}
                  </>
                )}
              </button>
              {!MOCK && (
                <span
                  className={cn(
                    "inline-flex items-center gap-1 text-xs",
                    sseLive ? "text-emerald-700 dark:text-emerald-400" : "text-amber-700 dark:text-amber-400",
                  )}
                  title={
                    sseLive
                      ? "Live connection healthy"
                      : "Live connection lost, reconnecting automatically (history still visible)"
                  }
                >
                  {sseLive ? (
                    <>
                      <span className="size-1.5 rounded-full bg-emerald-500" />
                      Connected
                    </>
                  ) : (
                    <>
                      <WifiOffIcon className="size-3" />
                      Reconnecting
                    </>
                  )}
                </span>
              )}
            </div>
            {listVisible && taskTokens && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <div className="text-muted-foreground mt-2 flex min-w-0 flex-wrap items-center gap-1 text-xs">
                    <span>Task total</span>
                    <span>·</span>
                    <TokenMetrics
                      input={taskTokens.input_tokens}
                      cache={taskTokens.cache_read_tokens}
                      output={taskTokens.output_tokens}
                    />
                  </div>
                </TooltipTrigger>
                <TooltipContent>
                  Input {taskTokens.input_tokens.toLocaleString("en-US")} · Output{" "}
                  {taskTokens.output_tokens.toLocaleString("en-US")} · Cache read{" "}
                  {taskTokens.cache_read_tokens.toLocaleString("en-US")} · Cache write{" "}
                  {taskTokens.cache_write_tokens.toLocaleString("en-US")}
                </TooltipContent>
              </Tooltip>
            )}
          </div>
          <ScrollArea
            id="session-list-panel"
            type="auto"
            className={cn(
              "min-h-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!",
              !listOpen && "max-lg:hidden",
              !desktopListOpen && "lg:hidden",
            )}
          >
            <div className="flex w-full flex-col gap-3 p-2">
              {(["mainagent", "planner", "system", "worker"] as const).map((role) => {
                const items = grouped[role];
                if (!items.length && role !== "worker") return null;
                const Meta = roleMeta[role];
                return (
                  <div key={role} className="flex flex-col gap-0.5">
                    <div className="text-muted-foreground flex items-center gap-1.5 px-2 py-1 text-xs font-medium">
                      <Meta.icon className="size-3.5" />
                      {Meta.label}
                      {role === "mainagent" && (
                        <button
                          type="button"
                          onClick={(event) => {
                            newMainOpenerRef.current = event.currentTarget;
                            setConfirmNewMain(true);
                          }}
                          disabled={creatingMain}
                          title="New main agent session (clears context, task state preserved)"
                          aria-label="New main agent session"
                          className="text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:bg-accent/60 focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:outline-none -my-1 ml-auto flex min-h-8 items-center gap-1 rounded px-1.5 py-0.5 text-[11px] disabled:opacity-50"
                        >
                          {creatingMain ? (
                            <Loader2Icon className="size-3.5 animate-spin" />
                          ) : (
                            <PlusIcon className="size-3.5" />
                          )}
                          New
                        </button>
                      )}
                      {role === "worker" && (
                        <button
                          type="button"
                          onClick={() => {
                            setSpawnParentID(coordinator?.id ?? 0);
                            setSpawnOpen(true);
                          }}
                          disabled={rosterLoading || !roster}
                          title="Spawn a named durable worker agent"
                          aria-label="Spawn named worker agent"
                          className="text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:bg-accent/60 focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:outline-none -my-1 ml-auto flex min-h-8 items-center gap-1 rounded px-1.5 py-0.5 text-[11px] disabled:opacity-50"
                        >
                          <PlusIcon className="size-3.5" />
                          Spawn
                        </button>
                      )}
                    </div>
                    {role === "worker" && !items.length && (
                      <div className="text-muted-foreground px-2 py-1 text-xs">
                        {rosterLoading
                          ? "Loading agent registry…"
                          : roster
                            ? "No worker sessions yet. Spawn one to delegate."
                            : "Agent registry unavailable."}
                      </div>
                    )}
                    {role === "worker" && rosterError && (
                      <div
                        className="flex items-start gap-1.5 px-2 py-1 text-[11px] text-amber-700 dark:text-amber-400"
                        role="alert"
                      >
                        <span className="min-w-0 [overflow-wrap:anywhere]">Agent registry: {rosterError}</span>
                        <button
                          type="button"
                          onClick={() => void refreshRoster()}
                          className="shrink-0 underline underline-offset-2"
                        >
                          Retry
                        </button>
                      </div>
                    )}
                    {items.map((session) => {
                      const meta = session.role === "worker" ? sessionMeta.get(sessionMetaKey(session)) : undefined;
                      return (
                        <SessionItem
                          key={session.id}
                          session={session}
                          active={session.id === activeId}
                          displayTitle={session.runtime?.name ?? meta?.title ?? session.title}
                          parentName={session.runtime?.parent_id ? agentNameOf(session.runtime.parent_id) : undefined}
                          hasPending={hasPendingForSession(session)}
                          unread={store[keyForSession(session)]?.unread}
                          onClick={() => {
                            selectionOpenerRef.current = document.activeElement;
                            approvalFocus.close();
                            setActiveId(session.id);
                            setListOpen(false);
                          }}
                          controlling={controllingIntent === session.intent_id}
                          deleted={meta?.deleted}
                          onCancel={(event) => {
                            deleteOpenerRef.current = event.currentTarget;
                            setCancelIntent(session);
                          }}
                        />
                      );
                    })}
                    {role === "worker" && intentsHasMore && (
                      <button
                        type="button"
                        onClick={loadOlderIntents}
                        disabled={loadingOlderIntents}
                        className="text-muted-foreground hover:bg-accent/50 mt-0.5 flex items-center justify-center gap-1 rounded-md px-2 py-1 text-xs"
                      >
                        {loadingOlderIntents ? (
                          <Loader2Icon className="size-3.5 animate-spin" />
                        ) : (
                          <RotateCwIcon className="size-3.5" />
                        )}
                        Load earlier workers
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          </ScrollArea>
        </div>

        <SideQuestionWorkspace
          side={side}
          label={active.role === "worker" ? `Worker #${active.intent_id} · ${activeDisplayTitle}` : activeDisplayTitle}
        >
          <div className="bg-card flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-lg border">
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-2 sm:px-4 sm:py-2.5">
              {(() => {
                const isWorker = active.role === "worker";
                const meta = isWorker ? sessionMeta.get(sessionMetaKey(active)) : undefined;
                const title = activeAgent
                  ? `${activeAgent.name}${active.intent_id ? ` · #${active.intent_id}` : ""}`
                  : isWorker
                    ? "Worker execution session"
                    : active.title;
                const titleElement = <span className="min-w-0 truncate text-sm font-medium">{title}</span>;
                return meta?.json ? (
                  <Tooltip>
                    <TooltipTrigger asChild>{titleElement}</TooltipTrigger>
                    <TooltipContent side="bottom" align="start" className="max-h-80 max-w-sm overflow-auto p-0">
                      <pre className="p-2 text-[10px] leading-relaxed">{JSON.stringify(meta.json, null, 2)}</pre>
                    </TooltipContent>
                  </Tooltip>
                ) : (
                  titleElement
                );
              })()}
              {activeAgent && (
                <span
                  className="text-muted-foreground inline-flex min-w-0 flex-wrap items-center gap-1 text-[10px]"
                  title={`${activeAgent.brief} · generation ${activeAgent.generation} · depth ${activeAgent.depth}${activeAgent.parent_id ? ` · parent ${agentNameOf(activeAgent.parent_id) ?? `#${activeAgent.parent_id}`}` : ""}`}
                >
                  <span className="font-medium">{agentStateLabel[activeAgent.state]}</span>
                  <span className="font-mono tabular-nums">g{activeAgent.generation}</span>
                  <EffortBadge effort={activeAgent.reasoning_effort} />
                  <span className="font-mono tabular-nums">d{activeAgent.depth}</span>
                  {activeAgent.parent_id ? (
                    <span className="max-w-32 truncate">
                      under {agentNameOf(activeAgent.parent_id) ?? `#${activeAgent.parent_id}`}
                    </span>
                  ) : null}
                </span>
              )}
              {active.runtime_missing && (
                <Badge variant="outline" className="border-amber-500/40 text-amber-800 dark:text-amber-400">
                  No agent record
                </Badge>
              )}
              <SideQuestionButton side={side} />
              {activeResolution && (
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Badge
                      variant="outline"
                      className="max-w-28 shrink-0 font-normal"
                      aria-label={
                        activeResolution.available
                          ? `Current config: ${resolutionLabel(activeResolution)}`
                          : "Model unavailable"
                      }
                    >
                      <span className="truncate">
                        {activeResolution.available ? resolutionLabel(activeResolution) : "Model unavailable"}
                      </span>
                    </Badge>
                  </TooltipTrigger>
                  <TooltipContent side="bottom" className="max-w-xs [overflow-wrap:anywhere]">
                    {activeResolution.available
                      ? [resolutionLabel(activeResolution), activeResolution.model].filter(Boolean).join(" / ")
                      : activeResolution.reason || "No available LLM config"}
                  </TooltipContent>
                </Tooltip>
              )}
              {activeAssets && activeAssets.length > 0 && <WorkerAssetBadge assets={activeAssets} />}
              {active.inherited && active.source_task_id && (
                <Badge variant="outline">Source task #{active.source_task_id} · read-only history</Badge>
              )}
              {active.live && (
                <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 text-[10px] font-medium text-blue-700 dark:text-blue-300">
                  <span aria-hidden className="size-1.5 rounded-full bg-blue-600 dark:bg-blue-400" />
                  Live
                </span>
              )}
              {activeState?.hasMore && (
                <span className="text-muted-foreground text-[10px]" title="Scroll up to load earlier history">
                  ↑ Earlier history
                </span>
              )}
              <div className="text-muted-foreground ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-3 gap-y-1 text-xs max-sm:w-full max-sm:flex-wrap">
                {tokenTotal.any && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <span className="inline-flex min-w-0 items-center">
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          labels="short"
                          className="sm:hidden"
                        />
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          labels="long"
                          className="max-sm:hidden"
                        />
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>
                      Input {activeTokens.input_tokens.toLocaleString("en-US")} · Output{" "}
                      {activeTokens.output_tokens.toLocaleString("en-US")} · Cache read{" "}
                      {activeTokens.cache_read_tokens.toLocaleString("en-US")} · Cache write{" "}
                      {activeTokens.cache_write_tokens.toLocaleString("en-US")}
                    </TooltipContent>
                  </Tooltip>
                )}
                {runBounds && (
                  <ElapsedTimer
                    startedAt={runBounds.min}
                    endedAt={runBounds.max}
                    active={Boolean(active.live && !taskPaused)}
                  />
                )}
                {isMain && <span>Interactive</span>}
              </div>
            </div>

            {(() => {
              const meta = active.role === "worker" ? sessionMeta.get(sessionMetaKey(active)) : undefined;
              if (!meta?.deleted) return null;
              return (
                <div className="border-destructive/30 bg-destructive/5 flex items-start gap-2 border-b px-4 py-2.5 text-xs">
                  <Trash2Icon className="text-destructive mt-0.5 size-3.5 shrink-0" />
                  <div className="min-w-0">
                    <span className="text-destructive font-medium">This intent was deleted by the user</span>
                    <span className="text-muted-foreground">
                      {" "}
                      (execution stopped and the planner notified; the intent and its output are kept; view the history
                      below)
                    </span>
                    {meta.deleteReason && (
                      <p className="text-foreground mt-1 break-words">
                        <span className="text-muted-foreground">Deletion reason: </span>
                        {meta.deleteReason}
                      </p>
                    )}
                  </div>
                </div>
              );
            })()}

            <ApprovalExecutionFocus
              focus={{
                ...approvalFocus,
                close: () => {
                  setActiveId(activeId);
                  approvalFocus.close();
                },
              }}
              history={focusHistory}
            />

            <ScrollArea type="auto" className="min-h-0 min-w-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!">
              <div className="min-w-0 max-w-full p-4" ref={contentRef}>
                {activeState?.loadingMore && (
                  <div className="text-muted-foreground flex items-center justify-center gap-2 pb-2 text-xs">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    Loading earlier history…
                  </div>
                )}
                {showLoader ? (
                  <div className="text-muted-foreground flex items-center gap-2 pl-9 text-xs">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    Loading activity stream…
                  </div>
                ) : activeState?.error ? (
                  <div className="flex items-center gap-2 pl-9 text-xs text-red-500">
                    <CircleXIcon className="size-3.5" />
                    Failed to load: {activeState.error}
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 px-2 text-xs"
                      onClick={() => retrySession(activeKey)}
                    >
                      Retry
                    </Button>
                  </div>
                ) : activity.length ? (
                  <Transcript
                    activity={activity}
                    live={active.live}
                    taskId={taskId}
                    attachmentScope={{ scope: "task", id: taskId }}
                    chat={isMain}
                    focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
                    operatorQuestions={liveQuestions}
                    onRefreshOperatorQuestions={refreshQuestions}
                    onOpenScopeRules={onOpenScopeRules}
                    onScopeUpdated={onScopeUpdated}
                  />
                ) : (
                  <div className="text-muted-foreground pl-9 text-xs">
                    {isMain
                      ? "No conversation yet. Message the main agent below to steer exploration or step into the flow."
                      : "No activity records."}
                  </div>
                )}
              </div>
            </ScrollArea>

            {isMain ? (
              <div className="border-t p-3">
                {attachments.length > 0 && (
                  <div className="mb-2 flex flex-wrap gap-1.5">
                    {attachments.map((attachment) => (
                      <div
                        key={attachment.path}
                        className="bg-muted/50 flex items-center gap-1.5 rounded-md border px-2 py-1 text-xs"
                        title={attachment.path}
                      >
                        <PaperclipIcon className="text-primary size-3 shrink-0" />
                        <span className="max-w-[160px] truncate">{attachment.name}</span>
                        <span className="text-muted-foreground">{fmtBytes(attachment.size)}</span>
                        <button
                          type="button"
                          className="text-muted-foreground hover:text-foreground ml-0.5"
                          onClick={() => {
                            const remaining = attachments.filter((entry) => entry.path !== attachment.path);
                            setAttachments(remaining);
                            setSessionDraftAttachments(draftScopeKey, remaining);
                          }}
                          title="Remove"
                          aria-label={`Remove attachment ${attachment.name}`}
                        >
                          <XIcon className="size-3" />
                        </button>
                      </div>
                    ))}
                  </div>
                )}
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(event) => void pickFiles(event.target.files)}
                />
                <InputGroup className="min-h-9 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label="Message the main agent"
                    placeholder={
                      mainBusy
                        ? "The main agent is running; type /btw to ask a side question…"
                        : `Message the main agent, @ to reference records, ${sendMode === "ctrl-enter" ? "Ctrl/Cmd+Enter" : "Enter"} to send`
                    }
                    value={input}
                    disabled={sending}
                    onValueChange={updateInput}
                    onKeyDown={(event) => {
                      if (!shouldSubmitOnKey(event, sendMode)) return;
                      event.preventDefault();
                      send();
                    }}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <InputGroupButton
                      size="icon-xs"
                      variant="ghost"
                      onClick={() => fileInputRef.current?.click()}
                      disabled={mainBusy || uploading}
                      title="Upload file"
                      aria-label="Upload file"
                    >
                      {uploading ? <Loader2Icon className="animate-spin" /> : <PaperclipIcon />}
                    </InputGroupButton>
                    {mainBusy && isBtwCommand(input) && (
                      <InputGroupButton
                        size="icon-xs"
                        onClick={send}
                        disabled={uploading}
                        aria-label="Send side question"
                      >
                        <ArrowUpIcon />
                      </InputGroupButton>
                    )}
                    {mainBusy ? (
                      <InputGroupButton
                        className="ml-auto"
                        size="icon-xs"
                        variant="destructive"
                        onClick={stop}
                        disabled={stopping}
                        title="Stop current execution"
                        aria-label="Stop current execution"
                      >
                        {stopping ? <Loader2Icon className="animate-spin" /> : <SquareIcon />}
                      </InputGroupButton>
                    ) : (
                      <InputGroupButton
                        className="ml-auto"
                        size="icon-xs"
                        variant="default"
                        onClick={send}
                        disabled={(!input.trim() && attachments.length === 0) || sending || uploading}
                        title="Send message"
                        aria-label="Send message"
                      >
                        {sending ? <Loader2Icon className="animate-spin" /> : <ArrowUpIcon />}
                      </InputGroupButton>
                    )}
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : activeAgent && activeRuntimeAvailable ? (
              <AgentRuntimePanel
                taskId={taskId}
                agent={activeAgent}
                limits={roster?.limits ?? DEFAULT_RUNTIME_LIMITS}
                onAgentRefresh={() => void refreshRoster()}
                onPause={
                  active.role === "worker" && !active.inherited && active.intent_id
                    ? () => void controlWorker(active, "pause")
                    : undefined
                }
                pausing={controllingIntent === active.intent_id}
                onCommand={
                  active.role === "worker" && !active.inherited && active.intent_id ? handleAgentCommand : undefined
                }
              />
            ) : active.role === "worker" && !active.inherited ? (
              <div className="text-muted-foreground border-t px-4 py-2 text-[11px]">
                {active.runtime_missing
                  ? "This earlier intent has no runtime agent record. Transcript and controls stay available; durable messaging needs one of the named agents above."
                  : rosterLoading
                    ? "Loading the agent roster…"
                    : "No runtime agent is available for this session."}
              </div>
            ) : (
              <div className="flex items-center border-t px-4 py-2">
                <TodoPopover
                  seq={latestTodoSeq}
                  fetchDetail={(seq) => api.activityDetail(seq, taskId).then((result) => result.detail ?? "")}
                />
              </div>
            )}
          </div>
        </SideQuestionWorkspace>

        {roster && (
          <AgentSpawnDialog
            taskId={taskId}
            roster={roster}
            open={spawnOpen}
            onOpenChange={setSpawnOpen}
            defaultParentID={spawnParentID}
            onSpawned={(agent) => {
              setCreatedAgent({
                ...agent,
                message_summary: { queued: 0, delivered: 0, acknowledged: 0 },
                last_message_at: null,
              });
              setActiveId(`agent-${agent.id}`);
              void refreshRoster();
            }}
          />
        )}

        <AlertDialog
          open={cancelIntent !== null}
          onOpenChange={(open) => {
            if (!open) {
              setCancelIntent(null);
              setCancelReason("");
              setDeleteMode("soft");
            }
          }}
        >
          <AlertDialogContent onCloseAutoFocus={(event) => restoreOpenerFocus(deleteOpenerRef.current, event)}>
            <AlertDialogHeader>
              <AlertDialogTitle>Delete {cancelIntent ? workerLabel(cancelIntent) : "worker"}?</AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                {deleteMode === "hard" ? (
                  <>
                    <strong>Hard delete</strong> physically removes this intent and the downstream nodes{" "}
                    <strong>supported solely by it</strong> (cascading to the leaves to avoid orphaned data); shared
                    nodes, goals, and the task's root facts are kept. <strong>This action is irreversible.</strong> The
                    planner is notified of the deletion and re-plans accordingly.
                  </>
                ) : (
                  <>
                    <strong>Soft delete</strong> marks the intent as "deleted" and records the reason; the intent node,
                    execution records, registered facts, and findings <strong>are all kept</strong>. The planner
                    receives "intent deleted by user + reason" and re-plans accordingly.
                  </>
                )}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <div className="grid gap-3 py-1">
              <div className="grid grid-cols-2 gap-2">
                <button
                  type="button"
                  onClick={() => setDeleteMode("soft")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "soft" ? "border-primary bg-primary/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">Soft delete</div>
                  <div className="text-muted-foreground text-xs">Data kept, traceable</div>
                </button>
                <button
                  type="button"
                  onClick={() => setDeleteMode("hard")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "hard" ? "border-destructive bg-destructive/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">Hard delete</div>
                  <div className="text-muted-foreground text-xs">Cascade removal, irreversible</div>
                </button>
              </div>
              <div className="grid gap-2">
                <label htmlFor="cancel-reason" className="text-sm font-medium">
                  Deletion reason (required)
                </label>
                <Textarea
                  id="cancel-reason"
                  value={cancelReason}
                  onChange={(event) => setCancelReason(event.target.value)}
                  placeholder="Explain why this intent is being deleted, e.g. wrong direction / goal obsolete / duplicate of another intent…"
                  rows={3}
                  autoFocus
                />
              </div>
            </div>
            <AlertDialogFooter>
              <AlertDialogCancel>Back</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={!cancelIntent || controllingIntent !== null || !cancelReason.trim()}
                onClick={() => cancelIntent && void controlWorker(cancelIntent, "cancel", cancelReason, deleteMode)}
              >
                {controllingIntent ? <Loader2Icon className="animate-spin" /> : <Trash2Icon />}
                {deleteMode === "hard" ? "Delete permanently" : "Confirm delete"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog open={confirmNewMain} onOpenChange={(open) => !open && setConfirmNewMain(false)}>
          <AlertDialogContent onCloseAutoFocus={(event) => restoreOpenerFocus(newMainOpenerRef.current, event)}>
            <AlertDialogHeader>
              <AlertDialogTitle>Start a new session?</AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                The current session will be archived (you can switch back anytime) and the main agent continues with a
                clean context. The task's graph, assets, and goals are unaffected.
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={creatingMain}>Cancel</AlertDialogCancel>
              <AlertDialogAction disabled={creatingMain} onClick={() => void createMainSession()}>
                {creatingMain ? "Starting…" : "Start new session"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </TooltipProvider>
  );
}
