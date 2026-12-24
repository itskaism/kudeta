// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

import {
  ArchiveIcon,
  BrainIcon,
  CheckIcon,
  CircleAlertIcon,
  HelpCircleIcon,
  MenuIcon,
  PanelRightIcon,
  PauseIcon,
  PlayIcon,
  ShieldAlertIcon,
} from "lucide-react";
import { toast } from "sonner";

import { EmergencyStopContextButton } from "@/app/(main)/_components/emergency-stop-control";
import {
  defaultSubTabForSection,
  type InspectorSection,
  legacyTabForInspector,
  resolveLegacyTaskTab,
  SessionInspector,
} from "@/app/(main)/_components/session-inspector";
import { SessionRail, SessionRailSheet, useMediaQuery } from "@/app/(main)/_components/session-rail";
import { LayoutControls } from "@/app/(main)/_components/sidebar/layout-controls";
import { SearchTrigger } from "@/app/(main)/_components/sidebar/search-dialog";
import { ThemeSwitcher } from "@/app/(main)/_components/sidebar/theme-switcher";
import { StatusBadge } from "@/components/status-badge";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger, useSidebar } from "@/components/ui/sidebar";
import { Spinner } from "@/components/ui/spinner";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { suggestScopeRulesFromText } from "@/lib/scope-suggest";
import type { LLMProfile, OperatorQuestion, RuntimeAgentRosterEntry, RuntimeRoster, Task } from "@/lib/types";
import { cn } from "@/lib/utils";

import { MAIN_ID, mainSessionId, PLANNER_ID, sessionIdForRuntimeAgent } from "./_tabs/sessions-model";
import { SessionsTab } from "./_tabs/sessions-tab";
import { useResource } from "./resource";
import { TaskLiveProvider, useLiveTask } from "./task-live";

const TERMINAL_STATUSES: Record<string, true> = { done: true, failed: true, timeout: true };

function taskProfileIDs(task: Task): string[] {
  if (task.llm_profile_ids && task.llm_profile_ids.length > 0) return task.llm_profile_ids.map(String);
  return task.llm_profile_id ? [String(task.llm_profile_id)] : [];
}

function TaskLLMControl({ task, profiles, onUpdated }: { task: Task; profiles: LLMProfile[]; onUpdated: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [profileIDs, setProfileIDs] = React.useState<string[]>(() => taskProfileIDs(task));
  const [activeProfileID, setActiveProfileID] = React.useState(
    task.active_llm_profile_id ? String(task.active_llm_profile_id) : (taskProfileIDs(task)[0] ?? ""),
  );
  const [saving, setSaving] = React.useState(false);
  const popoverContentRef = React.useRef<HTMLDivElement>(null);

  const chain = taskProfileIDs(task);
  const exhausted = task.llm_failover_state === "chain_exhausted";
  // Terminal tasks still take edits: the main-agent conversation keeps using this chain.
  const terminal = Boolean(TERMINAL_STATUSES[task.status]);

  // A null active profile on an exhausted chain is a persisted end cursor.
  let activeID = chain[0] ?? "";
  if (exhausted) activeID = "";
  if (task.active_llm_profile_id) activeID = String(task.active_llm_profile_id);
  const activeProfile = profiles.find((profile) => profile.id === activeID);
  const currentLabel = exhausted
    ? "Model failover exhausted"
    : (activeProfile?.name ?? (activeID ? `Model #${activeID}` : "Default AI model"));
  const activeIndex = chain.indexOf(activeID);
  const backupCount = activeIndex >= 0 ? Math.max(0, chain.length - activeIndex - 1) : 0;
  const currentTitle = [currentLabel, activeProfile?.model, backupCount > 0 ? `${backupCount} backups` : ""]
    .filter(Boolean)
    .join(" · ");

  let editorDescription = "Changes to the model order take effect on the next AI call.";
  if (terminal) editorDescription = "This task has ended. Changes only apply to new follow-up messages.";
  let saveLabel = exhausted ? "Save and reset" : "Save";
  if (saving) saveLabel = "Saving";

  const syncDraft = React.useCallback(() => {
    const next = taskProfileIDs(task);
    setProfileIDs(next);
    setActiveProfileID(task.active_llm_profile_id ? String(task.active_llm_profile_id) : (next[0] ?? ""));
  }, [task]);

  const save = async () => {
    setSaving(true);
    try {
      const result = await api.updateTaskLLMProfiles(
        task.id,
        profileIDs.map(Number),
        activeProfileID ? Number(activeProfileID) : undefined,
      );
      if (result.switch_event) {
        toast.info(result.switch_event.summary, { id: `task-${task.id}-llm-${result.switch_event.seq}` });
      } else {
        toast.success(
          result.reopened_intents > 0
            ? `LLM configs updated and ${result.reopened_intents} quota-blocked intents reopened`
            : "LLM configs updated",
        );
      }
      setOpen(false);
      onUpdated();
    } catch (error) {
      toast.error("Update failed: " + (error as Error).message);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) syncDraft();
      }}
    >
      <PopoverTrigger asChild>
        <Button
          size="sm"
          variant={exhausted ? "destructive" : "outline"}
          aria-label="View or switch the AI model for this task"
          title={currentTitle}
        >
          <BrainIcon data-icon="inline-start" />
          <span className="hidden max-w-36 truncate xl:inline">{currentLabel}</span>
          {backupCount > 0 && <span className="hidden text-muted-foreground 2xl:inline">+{backupCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        ref={popoverContentRef}
        align="start"
        className="max-h-[var(--radix-popover-content-available-height)] w-[min(28rem,calc(100vw-2rem))] gap-4 overflow-y-auto p-4"
      >
        <PopoverHeader>
          <PopoverTitle>AI model failover order</PopoverTitle>
          <PopoverDescription>{editorDescription}</PopoverDescription>
        </PopoverHeader>
        {exhausted && (
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>Model failover quota exhausted</AlertTitle>
            <AlertDescription>
              {task.llm_failover_reason ??
                "All selected models ran out of quota. Saving the order resets the failure state."}
            </AlertDescription>
          </Alert>
        )}
        <TaskLLMProfileChain
          profiles={profiles}
          value={profileIDs}
          onValueChange={(next) => {
            setProfileIDs(next);
            setActiveProfileID((current) => (next.includes(current) ? current : (next[0] ?? "")));
          }}
          activeProfileId={activeProfileID}
          onActiveProfileChange={setActiveProfileID}
          inputId="task-llm-profiles"
          disabled={saving}
          portalContainer={popoverContentRef}
        />
        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => setOpen(false)}>
            Close
          </Button>
          <Button type="button" size="sm" onClick={() => void save()} disabled={saving}>
            {saving && <Spinner data-icon="inline-start" />}
            {saveLabel}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}

function TaskDetailInner() {
  const id = useSearchParams().get("id");
  if (!id) return <p className="p-4 text-sm text-muted-foreground">Select a task to view its details.</p>;
  return (
    <TaskLiveProvider key={id} id={id}>
      <TaskView id={id} />
    </TaskLiveProvider>
  );
}

function TaskView({ id }: { id: string }) {
  const router = useRouter();
  const searchParams = useSearchParams();
  const { toggleSidebar } = useSidebar();
  const isDesktopRail = useMediaQuery("(min-width: 1024px)");
  const rawTab = searchParams.get("tab");
  const initialTarget = React.useMemo(() => resolveLegacyTaskTab(rawTab), [rawTab]);

  const [inspectorOpen, setInspectorOpen] = React.useState(initialTarget.open);
  const [inspectorSection, setInspectorSection] = React.useState<InspectorSection>(initialTarget.section);
  const [inspectorSubTab, setInspectorSubTab] = React.useState<string | undefined>(initialTarget.subTab);
  const [selectedSessionId, setSelectedSessionId] = React.useState(MAIN_ID);
  const [currentMainSeg, setCurrentMainSeg] = React.useState(0);
  const [liveRoster, setLiveRoster] = React.useState<RuntimeRoster | null>(null);
  const [inspectorSseConnected, setInspectorSseConnected] = React.useState(false);
  const [authorizingScopeMode, setAuthorizingScopeMode] = React.useState<"exact" | "wildcard" | null>(null);
  const authorizingScope = authorizingScopeMode !== null;

  // Sync deep-link ?tab= changes (including all 11 legacy task tabs).
  React.useEffect(() => {
    const resolved = resolveLegacyTaskTab(rawTab);
    setInspectorOpen(resolved.open);
    setInspectorSection(resolved.section);
    setInspectorSubTab(resolved.subTab);
  }, [rawTab]);

  const syncTabParam = React.useCallback((open: boolean, section: InspectorSection, subTab?: string) => {
    if (typeof window === "undefined") return;
    const url = new URL(window.location.href);
    if (!open) {
      url.searchParams.delete("tab");
    } else {
      url.searchParams.set("tab", legacyTabForInspector(open, section, subTab));
    }
    window.history.replaceState(null, "", url);
  }, []);

  const { task, pending, questions, pollInterval, reportSseConnection, refreshQuestions, retry: load } = useLiveTask();

  React.useEffect(() => {
    reportSseConnection("inspector", inspectorSseConnected);
    return () => reportSseConnection("inspector", false);
  }, [inspectorSseConnected, reportSseConnection]);

  const {
    data: authScope,
    retry: reloadAuthScope,
    update: updateAuthScope,
  } = useResource(id, () => api.taskAuthorizedScope(id));
  const missingAuthorizedScope = authScope !== undefined && (authScope.open || !(authScope.source ?? "").trim());
  const scopeSuggestion = React.useMemo(
    () => (missingAuthorizedScope ? suggestScopeRulesFromText(`${task.description ?? ""} ${task.goal ?? ""}`) : null),
    [missingAuthorizedScope, task.description, task.goal],
  );

  // Share one taskAgents roster across SessionsTab and SessionInspector; pause
  // REST polling automatically while Inspector's SSE stream is connected.
  const rosterResource = useResource(!inspectorSseConnected ? id : null, () => api.taskAgents(id), pollInterval);
  React.useEffect(() => {
    if (rosterResource.data) setLiveRoster(rosterResource.data);
  }, [rosterResource.data]);
  const sharedRoster = liveRoster ?? rosterResource.data ?? null;
  const sharedRosterError = rosterResource.error?.message || (rosterResource.error ? "Failed to load agents" : "");

  const pendingQuestions = React.useMemo(
    () => questions.filter((question) => question.state === "pending"),
    [questions],
  );

  const interceptPendingCount = pending.length;
  const findingsCount =
    (task.findings?.critical ?? 0) +
    (task.findings?.high ?? 0) +
    (task.findings?.medium ?? 0) +
    (task.findings?.low ?? 0);
  const attentionCount = interceptPendingCount + findingsCount;

  const paused = task.paused ?? task.status === "paused";
  const [controlling, setControlling] = React.useState(false);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [archiving, setArchiving] = React.useState(false);

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
  }, []);

  const handleInspectorOpenChange = React.useCallback(
    (nextOpen: boolean) => {
      setInspectorOpen(nextOpen);
      syncTabParam(nextOpen, inspectorSection, inspectorSubTab);
      if (!nextOpen) reloadAuthScope();
    },
    [inspectorSection, inspectorSubTab, reloadAuthScope, syncTabParam],
  );

  const handleNavigateInspector = React.useCallback(
    (nextSection: InspectorSection, nextSub?: string) => {
      const resolvedSub = nextSub ?? defaultSubTabForSection(nextSection);
      setInspectorOpen(true);
      setInspectorSection(nextSection);
      setInspectorSubTab(resolvedSub);
      syncTabParam(true, nextSection, resolvedSub);
    },
    [syncTabParam],
  );

  const openScopeSettings = React.useCallback(() => {
    handleNavigateInspector("context", "summary");
  }, [handleNavigateInspector]);

  const openInterceptReviews = React.useCallback(() => {
    handleNavigateInspector("evidence", "reviews");
  }, [handleNavigateInspector]);

  const handleAuthorizeSuggestedScope = React.useCallback(
    async (mode: "exact" | "wildcard") => {
      if (!scopeSuggestion || authorizingScopeMode) return;
      const source = mode === "wildcard" ? scopeSuggestion.wildcardSource : scopeSuggestion.source;
      const label = mode === "wildcard" ? scopeSuggestion.wildcardLabel : scopeSuggestion.primaryLabel;
      if (!source) return;
      setAuthorizingScopeMode(mode);
      try {
        const digest = authScope?.digest ?? (await api.taskAuthorizedScope(id)).digest;
        const saved = await api.putTaskAuthorizedScope(id, source, digest, true);
        updateAuthScope({ ...saved, open: false });
        toast.success(saved.resumed ? `Authorized ${label} and started task` : `Authorized ${label}`);
        load();
        reloadAuthScope();
        rosterResource.retry();
      } catch (error) {
        toast.error(
          `Could not save authorized scope: ${error instanceof Error && error.message ? error.message : "please retry"}`,
        );
        reloadAuthScope();
      } finally {
        setAuthorizingScopeMode(null);
      }
    },
    [authScope, authorizingScopeMode, id, load, reloadAuthScope, rosterResource, scopeSuggestion, updateAuthScope],
  );

  const handleSelectAgentTranscript = React.useCallback(
    (agent: RuntimeAgentRosterEntry) => {
      setSelectedSessionId(sessionIdForRuntimeAgent(agent, currentMainSeg));
    },
    [currentMainSeg],
  );

  const jumpToQuestion = React.useCallback(
    (question: OperatorQuestion) => {
      if (question.intent_id) {
        const matched = sharedRoster?.agents.find((agent) => agent.intent_id === question.intent_id);
        setSelectedSessionId(matched ? sessionIdForRuntimeAgent(matched, currentMainSeg) : String(question.intent_id));
        return;
      }
      if (question.agent_key === "planner") {
        setSelectedSessionId(PLANNER_ID);
        return;
      }
      setSelectedSessionId(mainSessionId(currentMainSeg));
    },
    [currentMainSeg, sharedRoster],
  );

  const toggleInspector = React.useCallback(() => {
    if (inspectorOpen) {
      handleInspectorOpenChange(false);
      return;
    }
    setInspectorOpen(true);
    syncTabParam(true, inspectorSection, inspectorSubTab);
  }, [handleInspectorOpenChange, inspectorOpen, inspectorSection, inspectorSubTab, syncTabParam]);

  const handleTaskUpdated = React.useCallback(() => {
    load();
    reloadAuthScope();
    refreshQuestions();
  }, [load, refreshQuestions, reloadAuthScope]);

  const handleScopeUpdated = React.useCallback(() => {
    reloadAuthScope();
    load();
    rosterResource.retry();
  }, [load, reloadAuthScope, rosterResource]);

  async function togglePause() {
    if (TERMINAL_STATUSES[task.status] || controlling) return;
    setControlling(true);
    const next = !paused;
    try {
      await api.controlTask(id, next ? "pause" : "resume");
      load();
      toast.success(next ? "Exploration paused" : "Exploration resumed");
    } catch (error) {
      toast.error("Operation failed: " + (error as Error).message);
    } finally {
      setControlling(false);
    }
  }

  async function archiveTask() {
    if (archiving) return;
    setArchiving(true);
    try {
      await api.archiveTask(task.id);
      toast.success("Task queued for archiving");
      router.push("/function/tasks");
    } catch (error) {
      toast.error(`Archive failed: ${(error as Error).message}`);
      setArchiving(false);
    }
  }

  const completed = task.status === "done";
  const terminal = Boolean(TERMINAL_STATUSES[task.status]);
  const archiveLifecycleEligible = terminal || paused || task.status === "paused";
  const canArchive = archiveLifecycleEligible && !task.archive_blocked_by_task_id;
  let archiveDisabledReason = task.queued ? "Queued tasks must be paused first" : "Running tasks must be paused first";
  if (archiveLifecycleEligible && task.archive_blocked_by_task_id) {
    archiveDisabledReason = `The task is directly inherited by unarchived task #${task.archive_blocked_by_task_id}; archive the dependent task first`;
  }

  const engineMode = paused ? "paused" : (task.engine_mode ?? "idle");
  let controlVariant: "default" | "secondary" | "outline" = "outline";
  let controlIcon = <PauseIcon data-icon="inline-start" />;
  let controlLabel = "Pause";
  if (terminal) {
    controlVariant = "secondary";
    controlIcon = <CheckIcon data-icon="inline-start" />;
    controlLabel = completed ? "Completed" : "Ended";
  } else if (paused) {
    controlVariant = "default";
    controlIcon = <PlayIcon data-icon="inline-start" />;
    controlLabel = "Resume";
  }

  const archiveTrigger = (
    <Button
      size="icon-sm"
      variant="ghost"
      disabled={!canArchive || archiving}
      aria-label={canArchive ? "Archive task" : archiveDisabledReason}
    >
      {archiving ? <Spinner /> : <ArchiveIcon />}
    </Button>
  );

  const inspectBreakdown = [
    interceptPendingCount > 0 ? `${interceptPendingCount} pending reviews` : "",
    findingsCount > 0 ? `${findingsCount} findings` : "",
  ]
    .filter(Boolean)
    .join(", ");
  const inspectTitle = inspectBreakdown
    ? `Inspect team agents, messages, budget, and evidence (${inspectBreakdown})`
    : "Inspect team agents, messages, budget, and evidence";

  const firstPendingQuestion = pendingQuestions[0];
  const firstPendingQuestionActor = firstPendingQuestion
    ? firstPendingQuestion.intent_id
      ? (sharedRoster?.agents.find((agent) => agent.intent_id === firstPendingQuestion.intent_id)?.name ??
        `Worker #${firstPendingQuestion.intent_id}`)
      : firstPendingQuestion.agent_key === "planner"
        ? "Coordinator"
        : "MainAgent"
    : "";
  const firstPendingIntercept = pending[0];

  return (
    <div className="flex h-full min-h-0 w-full flex-1 overflow-hidden bg-background">
      {/* Unified Session Rail (desktop only; unmounted below 1024px so hidden rails never poll) */}
      {isDesktopRail && (
        <aside aria-label="Sessions" className="flex w-64 shrink-0 flex-col border-r bg-background">
          <SessionRail
            activeKey={`task:${id}`}
            onSessionMutated={(event) => {
              if (event.kind === "task" && event.id === id) handleTaskUpdated();
            }}
            className="h-full"
          />
        </aside>
      )}

      {/* Primary Conversation Stage */}
      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        <header className="flex min-h-12 shrink-0 flex-wrap items-center gap-2 border-b bg-background px-3 py-1.5 lg:px-4">
          <SidebarTrigger className="-ml-1 hidden lg:inline-flex" />
          <div className="lg:hidden">
            <SessionRailSheet
              activeKey={`task:${id}`}
              onSessionMutated={(event) => {
                if (event.kind === "task" && event.id === id) handleTaskUpdated();
              }}
              triggerLabel="Sessions"
            />
          </div>
          <SearchTrigger compact />
          <h1 className="min-w-0 flex-1 truncate text-sm font-semibold" title={task.name || task.description}>
            {task.name || task.description}
          </h1>
          <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground sm:inline">
            {task.id}
          </code>
          <div className="flex shrink-0 items-center gap-1 lg:hidden">
            <ThemeSwitcher />
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label="Open navigation menu"
              title="Navigation menu"
              onClick={toggleSidebar}
            >
              <MenuIcon className="size-4" />
            </Button>
          </div>
          <Separator orientation="vertical" className="mx-0.5 hidden h-4 sm:block" />
          <div className="ml-auto flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1.5 max-sm:w-full">
            <TaskLLMControl task={task} profiles={profiles} onUpdated={load} />
            <StatusBadge domain={terminal ? "task" : "engine"} value={terminal ? task.status : engineMode} dot />
            {canArchive ? (
              <AlertDialog>
                <AlertDialogTrigger asChild>{archiveTrigger}</AlertDialogTrigger>
                <AlertDialogContent>
                  <AlertDialogHeader>
                    <AlertDialogTitle>Archive task #{task.id}?</AlertDialogTitle>
                    <AlertDialogDescription>
                      The task graph, related records, exclusive assets and traffic, working files, and LLM history will
                      be compressed into cold storage. Once archiving completes, restore it from the "Archived" tab of
                      the task list.
                    </AlertDialogDescription>
                  </AlertDialogHeader>
                  <AlertDialogFooter>
                    <AlertDialogCancel>Cancel</AlertDialogCancel>
                    <AlertDialogAction onClick={() => void archiveTask()}>Confirm archive</AlertDialogAction>
                  </AlertDialogFooter>
                </AlertDialogContent>
              </AlertDialog>
            ) : (
              <Tooltip>
                <TooltipTrigger asChild>
                  <span className="inline-flex">{archiveTrigger}</span>
                </TooltipTrigger>
                <TooltipContent>{archiveDisabledReason}</TooltipContent>
              </Tooltip>
            )}
            <Button
              size="sm"
              variant={controlVariant}
              onClick={() => void togglePause()}
              disabled={terminal || controlling}
            >
              {controlIcon}
              {controlLabel}
            </Button>
            <Button
              type="button"
              size="sm"
              variant={inspectorOpen ? "secondary" : "outline"}
              aria-expanded={inspectorOpen}
              aria-controls="task-session-inspector"
              aria-label={inspectTitle}
              title={inspectTitle}
              onClick={toggleInspector}
            >
              <PanelRightIcon data-icon="inline-start" />
              Inspect
              {attentionCount > 0 && (
                <span
                  className={cn(
                    "ml-1 inline-flex h-4 min-w-4 items-center justify-center rounded px-1 font-mono text-xs font-semibold tabular-nums",
                    interceptPendingCount > 0
                      ? "bg-amber-500/15 text-amber-800 dark:text-amber-300"
                      : "bg-muted text-foreground",
                  )}
                >
                  {attentionCount > 99 ? "99+" : attentionCount}
                </span>
              )}
            </Button>
            <Separator orientation="vertical" className="mx-0.5 hidden h-4 lg:block" />
            <div className="hidden items-center gap-1 lg:flex">
              <EmergencyStopContextButton />
              <LayoutControls />
              <ThemeSwitcher />
            </div>
          </div>
        </header>

        {missingAuthorizedScope && (
          <div
            role="status"
            className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-950 lg:px-4 dark:text-amber-200"
          >
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <ShieldAlertIcon className="size-4 shrink-0 text-amber-700 dark:text-amber-400" aria-hidden />
              <span className="min-w-0">
                Authorized scope is empty. Network execution is blocked until an allow rule is saved.
              </span>
              {scopeSuggestion && scopeSuggestion.rules.length > 0 && (
                <code className="rounded bg-background/80 px-1.5 py-0.5 font-mono text-xs text-foreground">
                  {scopeSuggestion.rules[0]}
                  {scopeSuggestion.rules.length > 1 ? ` (+${scopeSuggestion.rules.length - 1})` : ""}
                </code>
              )}
            </div>
            <div className="flex shrink-0 flex-wrap items-center gap-2">
              {scopeSuggestion && scopeSuggestion.rules.length > 0 && (
                <Button
                  type="button"
                  size="sm"
                  className="min-h-11 shrink-0 px-2.5 text-xs sm:min-h-7"
                  disabled={authorizingScope}
                  onClick={() => void handleAuthorizeSuggestedScope("exact")}
                >
                  {authorizingScopeMode === "exact" && <Spinner data-icon="inline-start" />}
                  Authorize {scopeSuggestion.primaryLabel} &amp; start
                </Button>
              )}
              {scopeSuggestion && scopeSuggestion.wildcardSource && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="min-h-11 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent sm:min-h-7"
                  title={`Authorize ${scopeSuggestion.wildcardRules.join(", ")}`}
                  disabled={authorizingScope}
                  onClick={() => void handleAuthorizeSuggestedScope("wildcard")}
                >
                  {authorizingScopeMode === "wildcard" && <Spinner data-icon="inline-start" />}
                  Authorize + subdomains &amp; start
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="min-h-11 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent sm:min-h-7"
                disabled={authorizingScope}
                onClick={openScopeSettings}
              >
                Edit rules
              </Button>
            </div>
          </div>
        )}

        {firstPendingQuestion && (
          <div
            role="status"
            className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-950 lg:px-4 dark:text-amber-200"
          >
            <div className="flex min-w-0 flex-1 items-center gap-2">
              <HelpCircleIcon className="size-4 shrink-0 text-amber-700 dark:text-amber-400" />
              <span className="min-w-0 truncate">
                <strong className="font-medium">
                  {pendingQuestions.length === 1
                    ? `Question from ${firstPendingQuestionActor}`
                    : `${pendingQuestions.length} questions waiting (${firstPendingQuestionActor})`}
                  :
                </strong>{" "}
                {firstPendingQuestion.request.question}
              </span>
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent"
              onClick={() => jumpToQuestion(firstPendingQuestion)}
            >
              Answer now
            </Button>
          </div>
        )}

        {interceptPendingCount > 0 && (
          <div
            role="status"
            className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-950 lg:px-4 dark:text-amber-200"
          >
            <div className="flex min-w-0 flex-1 items-center gap-2">
              <ShieldAlertIcon className="size-4 shrink-0 text-amber-700 dark:text-amber-400" />
              <span className="min-w-0 truncate">
                {interceptPendingCount === 1
                  ? `1 tool approval waiting for review${firstPendingIntercept?.tool_name ? ` (${firstPendingIntercept.tool_name})` : ""}.`
                  : `${interceptPendingCount} tool approvals waiting for review.`}
              </span>
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent"
              onClick={openInterceptReviews}
            >
              Review now
            </Button>
          </div>
        )}

        <div className="flex min-h-0 flex-1 flex-col overflow-hidden p-3 lg:p-4">
          <SessionsTab
            taskId={id}
            taskPaused={paused}
            selectedSessionId={selectedSessionId}
            onSelectedSessionChange={setSelectedSessionId}
            onCurrentMainSegChange={setCurrentMainSeg}
            sharedRoster={sharedRoster}
            sharedRosterLoading={!sharedRoster && rosterResource.loading}
            sharedRosterError={sharedRosterError}
            onRefreshSharedRoster={rosterResource.retry}
            onOpenScopeRules={openScopeSettings}
            onScopeUpdated={handleScopeUpdated}
          />
        </div>
      </div>

      {/* Collapsible OMP Inspector (closed by default unless opened or ?tab= deep link) */}
      <SessionInspector
        taskId={id}
        task={task}
        open={inspectorOpen}
        onOpenChange={handleInspectorOpenChange}
        section={inspectorSection}
        subTab={inspectorSubTab}
        onNavigateInspector={handleNavigateInspector}
        onTaskUpdated={handleTaskUpdated}
        activeSessionId={selectedSessionId}
        currentMainSeg={currentMainSeg}
        onSelectAgentTranscript={handleSelectAgentTranscript}
        sharedRoster={sharedRoster}
        sharedRosterLoading={!sharedRoster && rosterResource.loading}
        sharedRosterError={sharedRosterError}
        onRefreshSharedRoster={rosterResource.retry}
        onRosterChange={setLiveRoster}
        onSseConnectionChange={setInspectorSseConnected}
      />
    </div>
  );
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function TaskDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <TaskDetailInner />
    </React.Suspense>
  );
}
