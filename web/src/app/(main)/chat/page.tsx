// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import Link from "next/link";
import { useRouter } from "next/navigation";

import {
  ArrowUpIcon,
  Bot,
  ChevronDownIcon,
  KeyRoundIcon,
  ListPlusIcon,
  Loader2Icon,
  MessageSquareIcon,
  MoreHorizontalIcon,
  PaperclipIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  ShieldAlertIcon,
  SlidersHorizontalIcon,
  Square,
  Trash2Icon,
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { useCurrentUser } from "@/hooks/use-current-user";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { mergeActivities } from "@/lib/activity-merge";
import { api } from "@/lib/api";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { suggestScopeRulesFromText } from "@/lib/scope-suggest";
import {
  clearSessionDraft,
  getSessionDraft,
  getSessionDraftAttachments,
  setSessionDraft,
  setSessionDraftAttachments,
  setSessionDraftState,
} from "@/lib/session-drafts";
import { isBtwCommand } from "@/lib/side-questions";
import type { Activity, Agent, ChatAttachment, Conversation, LLMProfile, Task, UnifiedSessionItem } from "@/lib/types";
import { cn } from "@/lib/utils";

import { sessionKey } from "../_components/session-location";
import { type SessionMutationEvent, SessionRail, SessionRailSheet, useMediaQuery } from "../_components/session-rail";

const CreateTaskSheet = dynamic(
  () => import("@/app/(main)/function/tasks/_components/create-task-sheet").then((mod) => mod.CreateTaskSheet),
  { ssr: false },
);

type LLMState = "loading" | "ready" | "unconfigured" | "inactive" | "load_failed";

const DISMISSED_SCOPE_STORAGE_KEY = "kudeta_dismissed_scope_tasks";
const RECENT_SCOPE_WINDOW_MS = 60 * 60 * 1000;
const TERMINAL_TASK_STATUSES = new Set(["done", "failed", "timeout"]);
const TASK_LINK_RE = /\/function\/tasks\/detail\?[^)\s]*\bid=\d+/;

function maxSpawnedTaskSignalSeq(items: Activity[]): number {
  let maxSeq = 0;
  for (const entry of items) {
    const isSignal =
      (entry.tool === "spawn_task" && !entry.is_error) ||
      TASK_LINK_RE.test(entry.summary ?? "") ||
      TASK_LINK_RE.test(entry.detail ?? "");
    if (isSignal && entry.seq > maxSeq) maxSeq = entry.seq;
  }
  return maxSeq;
}

function readDismissedScopeTaskIds(): Set<string> {
  if (typeof window === "undefined") return new Set();
  try {
    const raw = window.sessionStorage.getItem(DISMISSED_SCOPE_STORAGE_KEY);
    if (!raw) return new Set();
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed)
      ? new Set(parsed.filter((item): item is string => typeof item === "string"))
      : new Set();
  } catch {
    return new Set();
  }
}

function writeDismissedScopeTaskIds(ids: Set<string>): void {
  if (typeof window === "undefined") return;
  try {
    window.sessionStorage.setItem(DISMISSED_SCOPE_STORAGE_KEY, JSON.stringify([...ids].slice(-100)));
  } catch {
    // Storage unavailable; keep in-memory state only.
  }
}

function fmtBytes(size: number): string {
  if (size >= 1 << 20) return `${(size / (1 << 20)).toFixed(1)} MB`;
  if (size >= 1 << 10) return `${(size / (1 << 10)).toFixed(1)} KB`;
  return `${size} B`;
}

function fmtTokens(count: number): string {
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(count >= 10_000_000 ? 0 : 1)}M`;
  if (count >= 1000) return `${(count / 1000).toFixed(count >= 10000 ? 0 : 1)}k`;
  return String(count);
}

// One history page; the latest page opens first, older pages load on scroll-up.
const HISTORY_PAGE = 200;
const DRAFT_SCOPE_KEY = "draft:new";

function conversationIsPinned(conversation: Conversation): boolean {
  return conversation.pinned ?? Boolean(conversation.pinned_at);
}

function sameConversation(a: Conversation, b: Conversation) {
  return (
    a.id === b.id &&
    a.running === b.running &&
    a.agent_key === b.agent_key &&
    a.title === b.title &&
    a.llm_profile_id === b.llm_profile_id &&
    a.pinned === b.pinned &&
    a.pinned_at === b.pinned_at &&
    a.created_at === b.created_at &&
    a.updated_at === b.updated_at
  );
}

function reconcileConversations(previous: Conversation[], incoming: Conversation[]) {
  if (!previous.length) return incoming.length ? incoming : previous;
  if (previous.length === incoming.length && incoming.every((item, i) => sameConversation(previous[i], item))) {
    return previous;
  }
  const byId = new Map(previous.map((item) => [item.id, item]));
  return incoming.map((item) => {
    const existing = byId.get(item.id);
    return existing && sameConversation(existing, item) ? existing : item;
  });
}

function RunningBadge() {
  return (
    <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 text-xs font-medium text-blue-700 dark:text-blue-300">
      <span aria-hidden className="size-1.5 rounded-full bg-blue-700 dark:bg-blue-300" />
      Running
    </span>
  );
}

function parseRequestedConversationId(search: string): { id: number | null; invalid: boolean } {
  const params = new URLSearchParams(search);
  if (!params.has("c")) return { id: null, invalid: false };
  const raw = params.get("c")?.trim() ?? "";
  if (!raw || !/^\d+$/.test(raw)) return { id: null, invalid: true };
  const parsed = Number(raw);
  if (!Number.isSafeInteger(parsed) || parsed <= 0) return { id: null, invalid: true };
  return { id: parsed, invalid: false };
}

function Composer({
  value,
  onChange,
  onSend,
  disabled,
  placeholder,
  leftSlot,
  running,
  onStop,
  stopDisabled,
  attachments,
  onPickFiles,
  onRemoveAttachment,
  uploading = false,
  allowBtw,
  inputId,
}: {
  value: string;
  onChange: (value: string) => void;
  onSend: () => void;
  disabled: boolean;
  placeholder: string;
  leftSlot?: React.ReactNode;
  running?: boolean;
  onStop?: () => void;
  stopDisabled?: boolean;
  attachments?: ChatAttachment[];
  onPickFiles?: (files: File[]) => void;
  onRemoveAttachment?: (path: string) => void;
  uploading?: boolean;
  allowBtw?: boolean;
  inputId?: string;
}) {
  const fileInput = React.useRef<HTMLInputElement>(null);
  const generatedId = React.useId();
  const messageId = inputId ?? generatedId;
  const atts = attachments ?? [];
  const sendMode = useChatSendMode();

  function onKeyDown(event: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (!shouldSubmitOnKey(event, sendMode)) return;
    event.preventDefault();
    if (!uploading) onSend();
  }

  return (
    <div className="border-t p-3">
      {atts.length > 0 && (
        <div className="mb-2 flex flex-wrap gap-1.5">
          {atts.map((attachment) => (
            <div
              key={attachment.path}
              className="flex items-center gap-1.5 rounded-md border bg-muted/50 px-2 py-1 text-xs"
              title={attachment.path}
            >
              <PaperclipIcon className="size-3 shrink-0 text-primary" />
              <span className="max-w-[160px] truncate">{attachment.name}</span>
              <span className="text-muted-foreground">{fmtBytes(attachment.size)}</span>
              {onRemoveAttachment && (
                <button
                  type="button"
                  className="ml-0.5 text-muted-foreground hover:text-foreground"
                  onClick={() => onRemoveAttachment(attachment.path)}
                  title="Remove"
                  aria-label={`Remove attachment ${attachment.name}`}
                >
                  <XIcon className="size-3" />
                </button>
              )}
            </div>
          ))}
        </div>
      )}
      <div className="flex flex-wrap items-end gap-2">
        {leftSlot ? <div className="w-full sm:w-auto">{leftSlot}</div> : null}
        <div className="w-full min-w-0 sm:flex-1">
          <label htmlFor={messageId} className="mb-1.5 block text-xs font-medium">
            Message
          </label>
          <MentionTextarea
            id={messageId}
            className="max-h-40 min-h-11 w-full resize-none"
            rows={1}
            placeholder={
              running
                ? placeholder
                : `${placeholder}, ${sendMode === "ctrl-enter" ? "Ctrl/Cmd+Enter" : "Enter"} to send`
            }
            value={value}
            disabled={disabled && !(running && allowBtw)}
            onValueChange={onChange}
            onKeyDown={onKeyDown}
          />
        </div>
        {onPickFiles && (
          <>
            <input
              ref={fileInput}
              type="file"
              multiple
              className="hidden"
              onChange={(event) => {
                // FileList is live; snapshot before clearing so async uploads
                // still see the selection and the same file can be re-picked.
                const picked = Array.from(event.target.files ?? []);
                event.target.value = "";
                if (picked.length > 0) onPickFiles(picked);
              }}
            />
            <Button
              size="icon"
              variant="ghost"
              onClick={() => fileInput.current?.click()}
              disabled={disabled || uploading}
              title="Upload files"
              aria-label="Upload files"
            >
              {uploading ? <Loader2Icon className="size-4 animate-spin" /> : <PaperclipIcon className="size-4" />}
            </Button>
          </>
        )}
        <div className="ml-auto flex items-center gap-2 sm:ml-0">
          {running && allowBtw && isBtwCommand(value) && (
            <Button
              size="icon"
              disabled={uploading}
              onClick={onSend}
              aria-label="Send side question"
              title="Send side question"
            >
              <ArrowUpIcon />
            </Button>
          )}
          {running ? (
            <Button
              size="icon"
              variant="destructive"
              onClick={onStop}
              disabled={stopDisabled}
              title="Stop this run"
              aria-label="Stop this run"
            >
              <Square className="size-3.5 fill-current" />
            </Button>
          ) : (
            <Button
              size="icon"
              onClick={onSend}
              disabled={disabled || (!value.trim() && atts.length === 0) || uploading}
              title="Send message"
              aria-label="Send message"
            >
              <ArrowUpIcon />
            </Button>
          )}
        </div>
      </div>
    </div>
  );
}

function LLMProfileRow({
  profiles,
  selected,
  onChange,
  disabled,
  rightSlot,
}: {
  profiles: LLMProfile[];
  selected: number | null;
  onChange: (id: number | null) => void;
  disabled?: boolean;
  rightSlot?: React.ReactNode;
}) {
  const [open, setOpen] = React.useState(false);
  const activeDefault = profiles.find((profile) => profile.is_default);
  const current = selected == null ? null : profiles.find((profile) => Number(profile.id) === selected);
  const label = current ? current.name : `Default${activeDefault ? ` (${activeDefault.name})` : ""}`;

  return (
    <div className="flex min-w-0 shrink-0 items-center gap-1 px-1 pt-0.5 pb-1">
      <span className="truncate text-xs text-muted-foreground" title={label}>
        {label}
      </span>
      <Popover open={open} onOpenChange={disabled ? undefined : setOpen}>
        <PopoverTrigger asChild>
          <button
            type="button"
            disabled={disabled}
            className="flex shrink-0 items-center gap-0.5 text-primary text-xs hover:underline disabled:pointer-events-none disabled:opacity-40"
          >
            Change
            <ChevronDownIcon className="size-3" />
          </button>
        </PopoverTrigger>
        <PopoverContent align="start" className="w-64 p-1">
          <p className="text-muted-foreground px-2 py-1 text-xs font-medium">Select an LLM profile</p>
          <button
            type="button"
            onClick={() => {
              onChange(null);
              setOpen(false);
            }}
            className={cn(
              "flex w-full flex-col rounded px-2 py-1.5 text-left hover:bg-accent",
              selected == null && "bg-accent",
            )}
          >
            <span className="text-sm">Default{activeDefault ? ` (${activeDefault.name})` : ""}</span>
            {activeDefault && (
              <span className="text-muted-foreground text-xs">
                {activeDefault.format} · {activeDefault.model}
              </span>
            )}
          </button>
          {profiles.map((profile) => (
            <button
              key={profile.id}
              type="button"
              onClick={() => {
                onChange(Number(profile.id));
                setOpen(false);
              }}
              className={cn(
                "flex w-full flex-col rounded px-2 py-1.5 text-left hover:bg-accent",
                selected === Number(profile.id) && "bg-accent",
              )}
            >
              <span className="text-sm">{profile.name}</span>
              <span className="text-muted-foreground text-xs">
                {profile.format} · {profile.model}
              </span>
            </button>
          ))}
        </PopoverContent>
      </Popover>
      {rightSlot}
    </div>
  );
}

// A draft has no conversation yet; one is created on the first send or upload.
function DraftChat({
  agents,
  agentsLoaded,
  agentsError,
  allChatAgentsDisabled,
  onRetryAgents,
  profiles,
  llmState,
  onRetryProfiles,
  isAdmin,
  scopeApprovalBar,
  getDraftNavGen,
  onOpenNewTask,
  onStarted,
}: {
  agents: Agent[];
  agentsLoaded: boolean;
  agentsError: boolean;
  allChatAgentsDisabled: boolean;
  onRetryAgents: () => void;
  profiles: LLMProfile[];
  llmState: LLMState;
  onRetryProfiles: () => void;
  isAdmin: boolean;
  scopeApprovalBar?: React.ReactNode;
  getDraftNavGen: () => number;
  onOpenNewTask: () => void;
  onStarted: (
    conversation: Conversation,
    navGen: number,
    pending?: { input?: string; attachments?: ChatAttachment[] },
  ) => void;
}) {
  const [agentKey, setAgentKey] = React.useState(
    () => agents.find((entry) => entry.key === "auto")?.key ?? agents[0]?.key ?? "",
  );
  const agentPickerLabelId = React.useId();
  const composerInputId = React.useId();
  const [llmProfileId, setLlmProfileId] = React.useState<number | null>(null);
  const [input, setInput] = React.useState(() => getSessionDraft(DRAFT_SCOPE_KEY));
  const [sending, setSending] = React.useState(false);
  const [uploading, setUploading] = React.useState(false);
  const aliveRef = React.useRef(true);

  React.useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const handleInputChange = React.useCallback((nextValue: string) => {
    setInput(nextValue);
    setSessionDraft(DRAFT_SCOPE_KEY, nextValue);
  }, []);

  React.useEffect(() => {
    if (agents.length === 0) {
      if (agentKey) setAgentKey("");
      return;
    }
    if (!agentKey || !agents.some((entry) => entry.key === agentKey)) {
      const preferred = agents.find((entry) => entry.key === "auto") ?? agents[0];
      if (preferred) setAgentKey(preferred.key);
    }
  }, [agentKey, agents]);

  const agent = agents.find((entry) => entry.key === agentKey);

  const focusQuickQuestion = React.useCallback(() => {
    if (!input.trim()) {
      const starter = "Help me review ";
      setInput(starter);
      setSessionDraft(DRAFT_SCOPE_KEY, starter);
    }
    window.requestAnimationFrame(() => {
      const element = document.getElementById(composerInputId) as HTMLTextAreaElement | null;
      if (!element) return;
      element.focus();
      const end = element.value.length;
      element.setSelectionRange(end, end);
    });
  }, [composerInputId, input]);

  async function send() {
    const message = input.trim();
    if (!message || !agentKey || sending || uploading) return;
    const startGen = getDraftNavGen();
    setSending(true);
    try {
      const conversation = await api.createConversation(agentKey, "", llmProfileId);
      await api.sendConversationMessage(conversation.id, message);
      if (getDraftNavGen() === startGen) {
        clearSessionDraft(DRAFT_SCOPE_KEY);
        if (aliveRef.current) setInput("");
      }
      onStarted(conversation, startGen);
    } catch (error) {
      toast.error("Send failed: " + (error as Error).message);
      if (aliveRef.current) setSending(false);
    }
  }

  // Uploads need a conversation-owned directory, so picking a file creates the
  // conversation, uploads, then hands the draft text and attachments to ChatView.
  async function pickFiles(files: File[]) {
    if (files.length === 0 || !agentKey || uploading || sending) return;
    const startGen = getDraftNavGen();
    const draftText = input;
    setUploading(true);
    try {
      const conversation = await api.createConversation(agentKey, "", llmProfileId);
      const result = await api.chatUpload("session", `conv-${conversation.id}`, files);
      if (getDraftNavGen() === startGen) {
        clearSessionDraft(DRAFT_SCOPE_KEY);
        if (aliveRef.current) setInput("");
      }
      onStarted(conversation, startGen, { input: draftText, attachments: result.attachments });
    } catch (error) {
      toast.error("Upload failed: " + (error as Error).message);
      if (aliveRef.current) setUploading(false);
    }
  }

  const agentPicker = (
    <div className="space-y-1">
      <span id={agentPickerLabelId} className="text-xs font-medium text-muted-foreground">
        Agent
      </span>
      <Select value={agentKey} onValueChange={setAgentKey} disabled={agents.length === 0}>
        <SelectTrigger aria-labelledby={agentPickerLabelId} className="min-h-11 w-full sm:min-h-9 sm:w-40">
          <SelectValue
            placeholder={agentsLoaded ? (allChatAgentsDisabled ? "All agents disabled" : "No agents") : "Loading..."}
          />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {agents.map((entry) => (
              <SelectItem key={entry.key} value={entry.key}>
                <span className="flex items-center gap-2">
                  <Bot className="size-3.5" aria-hidden />
                  {entry.name}
                  {!entry.builtin && (
                    <Badge variant="outline" className="px-1 py-0 text-xs">
                      Custom
                    </Badge>
                  )}
                </span>
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </div>
  );

  const agentStatusLabel = agent
    ? `Agent: ${agent.name}`
    : !agentsLoaded
      ? "Loading agents..."
      : agentsError
        ? "Could not load agents"
        : allChatAgentsDisabled
          ? "All chat agents are disabled"
          : "No chat agents available";

  return (
    <>
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4 py-6 sm:justify-center sm:px-8">
        <div className="mx-auto flex w-full max-w-2xl flex-col gap-5">
          <div className="flex flex-col gap-1.5">
            <p className="text-xs font-medium text-muted-foreground">{agentStatusLabel}</p>
            <h2 className="text-2xl font-semibold tracking-tight text-foreground">Start a session</h2>
            <p className="text-sm leading-6 text-muted-foreground">
              {agent?.description ||
                "Send a message below for a quick conversation, or launch a multi-agent task for guided investigation."}
            </p>
          </div>

          {llmState === "unconfigured" && (
            <div
              role="status"
              className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/40 bg-amber-500/10 p-4"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                <KeyRoundIcon className="mt-0.5 size-4 shrink-0 text-amber-800 dark:text-amber-300" aria-hidden />
                <div className="min-w-0">
                  <p className="text-sm font-medium text-amber-950 dark:text-amber-100">
                    Connect an AI model to get started
                  </p>
                  <p className="mt-0.5 text-xs leading-5 text-amber-900 dark:text-amber-200">
                    {isAdmin
                      ? "Add an API key or sign in with an AI provider so agents can reply in this workspace."
                      : "Ask an administrator to configure an AI provider."}
                  </p>
                </div>
              </div>
              {isAdmin && (
                <Button asChild size="sm" className="min-h-11 shrink-0 sm:min-h-9">
                  <Link href="/system/llm">Set up AI provider</Link>
                </Button>
              )}
            </div>
          )}

          {llmState === "inactive" && (
            <div
              role="status"
              className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/40 bg-amber-500/10 p-4"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                <KeyRoundIcon className="mt-0.5 size-4 shrink-0 text-amber-800 dark:text-amber-300" aria-hidden />
                <div className="min-w-0">
                  <p className="text-sm font-medium text-amber-950 dark:text-amber-100">
                    No default AI provider is active
                  </p>
                  <p className="mt-0.5 text-xs leading-5 text-amber-900 dark:text-amber-200">
                    {isAdmin
                      ? "Saved model profiles exist, but none is set as the default. Pick a profile below or activate a default provider."
                      : "Ask an administrator to configure an AI provider, or choose a saved profile below."}
                  </p>
                </div>
              </div>
              {isAdmin && (
                <Button asChild size="sm" className="min-h-11 shrink-0 sm:min-h-9">
                  <Link href="/system/llm">Manage AI providers</Link>
                </Button>
              )}
            </div>
          )}

          {llmState === "load_failed" && (
            <div
              role="alert"
              className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm text-amber-950 dark:text-amber-200"
            >
              <span>Could not load AI provider profiles.</span>
              <Button type="button" variant="outline" size="sm" onClick={onRetryProfiles}>
                Retry
              </Button>
            </div>
          )}

          {agentsError && agents.length === 0 && (
            <div
              role="alert"
              className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm text-amber-950 dark:text-amber-200"
            >
              <span>Could not load available agents.</span>
              <Button type="button" variant="outline" size="sm" onClick={onRetryAgents}>
                Retry
              </Button>
            </div>
          )}

          {allChatAgentsDisabled && (
            <div
              role="status"
              className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-xs text-amber-950 dark:text-amber-200"
            >
              <span>
                {isAdmin
                  ? "All chat agents are currently disabled. Enable at least one agent to start a conversation."
                  : "All chat agents are currently disabled. Ask an administrator to enable an agent."}
              </span>
            </div>
          )}

          {agentsLoaded && !agentsError && !allChatAgentsDisabled && agents.length === 0 && (
            <div role="status" className="rounded-lg border bg-muted/30 px-4 py-3 text-xs text-muted-foreground">
              No chat agents are configured in this workspace yet.
            </div>
          )}

          <div className={cn("grid grid-cols-1 gap-3", isAdmin ? "sm:grid-cols-3" : "sm:grid-cols-2")}>
            <button
              type="button"
              onClick={focusQuickQuestion}
              disabled={!agentKey}
              className="flex min-h-11 flex-col items-start gap-1.5 rounded-lg border bg-background p-3.5 text-left transition-colors hover:bg-accent/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-50"
            >
              <span className="flex items-center gap-2 text-sm font-medium text-foreground">
                <MessageSquareIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                Quick question
              </span>
              <span className="text-xs leading-5 text-muted-foreground">
                Ask the selected agent directly with a starter prompt.
              </span>
            </button>

            <button
              type="button"
              onClick={onOpenNewTask}
              className="flex min-h-11 flex-col items-start gap-1.5 rounded-lg border bg-background p-3.5 text-left transition-colors hover:bg-accent/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <span className="flex items-center gap-2 text-sm font-medium text-foreground">
                <ListPlusIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                Launch a multi-agent task
              </span>
              <span className="text-xs leading-5 text-muted-foreground">
                Set a target and goal for a coordinated agent team.
              </span>
            </button>

            {isAdmin && (
              <Link
                href="/system/llm"
                className="flex min-h-11 flex-col items-start gap-1.5 rounded-lg border bg-background p-3.5 text-left transition-colors hover:bg-accent/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
              >
                <span className="flex items-center gap-2 text-sm font-medium text-foreground">
                  <SlidersHorizontalIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                  Configure AI providers
                </span>
                <span className="text-xs leading-5 text-muted-foreground">
                  Connect models, OAuth accounts, or update defaults.
                </span>
              </Link>
            )}
          </div>
        </div>
      </div>

      {scopeApprovalBar}

      <Composer
        inputId={composerInputId}
        value={input}
        onChange={handleInputChange}
        onSend={send}
        disabled={sending || uploading || !agentKey}
        placeholder="Type a message, @ to reference records"
        leftSlot={agentPicker}
        onPickFiles={pickFiles}
        uploading={uploading}
      />
      <LLMProfileRow
        profiles={profiles}
        selected={llmProfileId}
        onChange={setLlmProfileId}
        disabled={sending || uploading}
      />
    </>
  );
}

function ChatView({
  conv,
  agents,
  profiles,
  scopeApprovalBar,
  onConvUpdated,
  onTaskSpawned,
  onRename,
  onTogglePinned,
  onDelete,
}: {
  conv: Conversation;
  agents: Agent[];
  profiles: LLMProfile[];
  scopeApprovalBar?: React.ReactNode;
  onConvUpdated: () => void;
  onTaskSpawned?: () => void;
  onRename: (id: number, title: string) => Promise<void>;
  onTogglePinned: (conversation: Conversation) => Promise<void>;
  onDelete: (id: number) => Promise<void>;
}) {
  const draftKey = `conv:${conv.id}`;
  const approvalFocus = useApprovalFocus({ conversationId: conv.id });
  const [messages, setMessages] = React.useState<Activity[]>([]);
  const [running, setRunning] = React.useState(false);
  const runningRef = React.useRef(false);
  runningRef.current = running;
  const aliveRef = React.useRef(true);
  React.useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const [input, setInput] = React.useState(() => getSessionDraft(draftKey));
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [attachments, setAttachments] = React.useState<ChatAttachment[]>(() => getSessionDraftAttachments(draftKey));
  const [uploading, setUploading] = React.useState(false);
  const [renaming, setRenaming] = React.useState(false);
  const [renameText, setRenameText] = React.useState("");
  const [deleteOpen, setDeleteOpen] = React.useState(false);
  const renameInputRef = React.useRef<HTMLInputElement>(null);
  const cancelRenameRef = React.useRef(false);
  const pinned = conversationIsPinned(conv);

  const handleInputChange = React.useCallback(
    (nextValue: string) => {
      setInput(nextValue);
      setSessionDraft(draftKey, nextValue);
    },
    [draftKey],
  );

  React.useEffect(() => {
    if (!renaming) return;
    cancelRenameRef.current = false;
    renameInputRef.current?.focus();
    renameInputRef.current?.select();
  }, [renaming]);

  const startRename = React.useCallback(() => {
    setRenameText(conv.title || "");
    setRenaming(true);
  }, [conv.title]);

  const commitRename = React.useCallback(() => {
    const trimmed = renameText.trim();
    setRenaming(false);
    if (!trimmed || trimmed === conv.title) return;
    void onRename(conv.id, trimmed);
  }, [conv.id, conv.title, onRename, renameText]);
  const cursorRef = React.useRef(0);
  const earliestRef = React.useRef(0);
  const hasMoreRef = React.useRef(false);
  const loadingMoreRef = React.useRef(false);
  const lastTaskSignalSeqRef = React.useRef(0);

  const notifyIfTaskSpawned = React.useCallback(
    (items: Activity[], emit = true) => {
      const signalSeq = maxSpawnedTaskSignalSeq(items);
      if (signalSeq > lastTaskSignalSeqRef.current) {
        lastTaskSignalSeqRef.current = signalSeq;
        if (emit) onTaskSpawned?.();
      }
    },
    [onTaskSpawned],
  );
  const [history, setHistory] = React.useState<"loading" | "loaded" | "error">("loading");
  const historyLoaded = history === "loaded";
  const [earlierError, setEarlierError] = React.useState(false);
  const [tailError, setTailError] = React.useState(false);
  const retryTail = React.useRef<(() => void) | null>(null);
  const [hasMore, setHasMore] = React.useState(false);
  const agent = agents.find((entry) => entry.key === conv.agent_key);
  const currentProfileId = conv.llm_profile_id ?? null;
  const side = useSideQuestions(`/api/conversations/${conv.id}`);

  async function changeProfile(id: number | null) {
    try {
      await api.updateConversationProfile(conv.id, id);
      onConvUpdated();
    } catch (error) {
      toast.error("Failed to switch LLM: " + (error as Error).message);
    }
  }

  const fetchDetail = React.useCallback((seq: number) => api.conversationMsgDetail(conv.id, seq), [conv.id]);

  const latestTodoSeq = React.useMemo(() => {
    for (let index = messages.length - 1; index >= 0; index--) {
      const entry = messages[index];
      if (entry.kind === "tool_use" && entry.tool === "TodoWrite") return entry.seq;
    }
    return null;
  }, [messages]);

  // Open on the newest page: the last answer is at the very end. Older pages
  // stream in from the scroll handler.
  React.useEffect(() => {
    if (history !== "loading") return;
    let live = true;
    api
      .conversationHistory(conv.id, 0, HISTORY_PAGE)
      .then((page) => {
        if (!live) return;
        setMessages(page.items);
        cursorRef.current = page.cursor;
        earliestRef.current = page.items.length ? page.items[0].seq : 0;
        hasMoreRef.current = page.hasMore;
        setHasMore(page.hasMore);
        setRunning((current) => current || page.running);
        setHistory("loaded");
        notifyIfTaskSpawned(page.items);
      })
      .catch(() => {
        if (live) setHistory("error");
      });
    return () => {
      live = false;
    };
  }, [conv.id, history, notifyIfTaskSpawned]);

  React.useEffect(() => {
    if (conv.running) setRunning(true);
  }, [conv.running]);

  // Tail poll while running; pauses when the tab is hidden and resumes on return.
  React.useEffect(() => {
    if (!running || !historyLoaded) return;
    let live = true;
    let timer: number | undefined;
    let delay = 1000;
    const tick = async () => {
      window.clearTimeout(timer);
      retryTail.current = null;
      if (!live || document.hidden) return;
      try {
        const page = await api.conversationMessages(conv.id, cursorRef.current);
        if (!live) return;
        if (page.items.length) {
          setMessages((previous) => mergeActivities(previous, page.items));
          // When page.running is false, onConvUpdated below already refreshes sessions.
          notifyIfTaskSpawned(page.items, page.running);
        }
        cursorRef.current = Math.max(cursorRef.current, page.cursor);
        setTailError(false);
        delay = 1000;
        setRunning(page.running);
        if (!page.running) {
          onConvUpdated();
          return;
        }
      } catch {
        if (!live) return;
        setTailError(true);
        delay = Math.min(delay * 2, 30_000);
        retryTail.current = () => {
          window.clearTimeout(timer);
          void tick();
        };
      }
      if (live && !document.hidden) {
        timer = window.setTimeout(() => void tick(), delay);
      }
    };
    const handleVisibilityChange = () => {
      if (document.hidden) {
        window.clearTimeout(timer);
      } else {
        void tick();
      }
    };
    document.addEventListener("visibilitychange", handleVisibilityChange);
    if (!document.hidden) {
      void tick();
    }
    return () => {
      live = false;
      retryTail.current = null;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [running, historyLoaded, conv.id, onConvUpdated, notifyIfTaskSpawned]);

  // Revalidate message cursor when regaining tab visibility even if running is false,
  // so replies completed in another tab appear immediately.
  React.useEffect(() => {
    if (!historyLoaded) return;
    let live = true;
    const handleVisibilityRevalidate = () => {
      if (document.hidden || runningRef.current) return;
      void api
        .conversationMessages(conv.id, cursorRef.current)
        .then((page) => {
          if (!live) return;
          if (page.items.length > 0) {
            setMessages((previous) => mergeActivities(previous, page.items));
            notifyIfTaskSpawned(page.items, page.running);
          }
          cursorRef.current = Math.max(cursorRef.current, page.cursor);
          if (page.running) {
            setRunning(true);
          } else if (page.items.length > 0) {
            onConvUpdated();
          }
        })
        .catch(() => {
          // Keep current view; the user can retry or send normally.
        });
    };
    document.addEventListener("visibilitychange", handleVisibilityRevalidate);
    return () => {
      live = false;
      document.removeEventListener("visibilitychange", handleVisibilityRevalidate);
    };
  }, [historyLoaded, conv.id, onConvUpdated, notifyIfTaskSpawned]);

  const loadFocusPage = React.useCallback(
    (before: number) => api.conversationHistory(conv.id, before, HISTORY_PAGE),
    [conv.id],
  );
  const mergeFocusPage = React.useCallback((page: { items: Activity[]; hasMore: boolean }) => {
    setMessages((previous) => mergeActivities(page.items, previous));
    earliestRef.current = page.items[0]?.seq ?? earliestRef.current;
    hasMoreRef.current = page.hasMore;
    setHasMore(page.hasMore);
  }, []);
  const focusHistory = useApprovalHistory(
    approvalFocus.state?.source,
    historyLoaded,
    messages,
    loadFocusPage,
    mergeFocusPage,
  );

  const contentRef = React.useRef<HTMLDivElement | null>(null);
  const atBottomRef = React.useRef(true);
  const viewport = React.useCallback(
    () => (contentRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null) ?? null,
    [],
  );

  // Prepend an older page and restore the scroll delta so the view does not jump.
  const loadEarlier = React.useCallback(async () => {
    if (loadingMoreRef.current || !hasMoreRef.current) return;
    const scrollViewport = viewport();
    if (!scrollViewport) return;
    loadingMoreRef.current = true;
    const previousHeight = scrollViewport.scrollHeight;
    const previousTop = scrollViewport.scrollTop;
    try {
      const page = await api.conversationHistory(conv.id, earliestRef.current, HISTORY_PAGE);
      setEarlierError(false);
      if (page.items.length) {
        setMessages((previous) => mergeActivities(page.items, previous));
        earliestRef.current = page.items[0].seq;
      }
      hasMoreRef.current = page.hasMore;
      setHasMore(page.hasMore);
      requestAnimationFrame(() => {
        const nextViewport = viewport();
        if (nextViewport) nextViewport.scrollTop = previousTop + (nextViewport.scrollHeight - previousHeight);
      });
    } catch {
      setEarlierError(true);
    } finally {
      loadingMoreRef.current = false;
    }
  }, [conv.id, viewport]);

  React.useEffect(() => {
    const scrollViewport = viewport();
    if (!scrollViewport) return;
    const onScroll = () => {
      if (approvalFocus.state && !focusHistory.ready) return;
      atBottomRef.current = scrollViewport.scrollTop + scrollViewport.clientHeight >= scrollViewport.scrollHeight - 60;
      if (!earlierError && scrollViewport.scrollTop <= 80) void loadEarlier();
    };
    scrollViewport.addEventListener("scroll", onScroll, { passive: true });
    return () => scrollViewport.removeEventListener("scroll", onScroll);
  }, [viewport, loadEarlier, earlierError, approvalFocus.state, focusHistory.ready]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: a conversation switch resets the scroll.
  React.useLayoutEffect(() => {
    const scrollViewport = viewport();
    if (!scrollViewport) return;
    scrollViewport.scrollTop = scrollViewport.scrollHeight;
    atBottomRef.current = true;
  }, [conv.id, viewport]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: new rows retrigger bottom anchoring.
  React.useLayoutEffect(() => {
    if (approvalFocus.state || !atBottomRef.current) return;
    const scrollViewport = viewport();
    if (scrollViewport) scrollViewport.scrollTop = scrollViewport.scrollHeight;
  }, [messages, running, viewport, approvalFocus.state]);

  const tokenTotal = React.useMemo(() => {
    let input = 0;
    let output = 0;
    let cacheRead = 0;
    let lastInput = 0;
    let lastOutput = 0;
    let lastCacheRead = 0;
    let turns = 0;
    for (const entry of messages) {
      if (entry.kind === "result") {
        input += entry.input_tokens ?? 0;
        output += entry.output_tokens ?? 0;
        cacheRead += entry.cache_read_tokens ?? 0;
        lastInput = lastOutput = lastCacheRead = 0;
      } else if (entry.kind === "usage") {
        turns += 1;
        lastInput = entry.input_tokens ?? 0;
        lastOutput = entry.output_tokens ?? 0;
        lastCacheRead = entry.cache_read_tokens ?? 0;
      }
    }
    const totalInput = input + lastInput;
    const totalOutput = output + lastOutput;
    const totalCacheRead = cacheRead + lastCacheRead;
    return {
      input: totalInput,
      output: totalOutput,
      cacheRead: totalCacheRead,
      turns,
      any: totalInput + totalOutput + totalCacheRead > 0,
    };
  }, [messages]);

  async function pickFiles(files: File[]) {
    if (files.length === 0 || uploading || sending) return;
    setUploading(true);
    try {
      const result = await api.chatUpload("session", `conv-${conv.id}`, files);
      const merged = [...getSessionDraftAttachments(draftKey), ...result.attachments];
      setSessionDraftAttachments(draftKey, merged);
      if (aliveRef.current) {
        setAttachments(getSessionDraftAttachments(draftKey));
      }
    } catch (error) {
      toast.error("Upload failed: " + (error as Error).message);
    } finally {
      if (aliveRef.current) setUploading(false);
    }
  }

  async function send() {
    if (uploading) return;
    const message = input.trim();
    const atts = attachments;
    if (
      side.handleCommand(message, () => {
        setInput("");
        setSessionDraft(draftKey, "");
      })
    ) {
      return;
    }
    if (!historyLoaded || (!message && atts.length === 0) || sending || running) return;
    setSending(true);
    setInput("");
    setAttachments([]);
    clearSessionDraft(draftKey);
    try {
      await api.sendConversationMessage(conv.id, message, atts.length ? atts : undefined);
      // The live loop pulls the persisted turn, avoiding a fetch race.
      if (aliveRef.current) setRunning(true);
    } catch (error) {
      toast.error("Send failed: " + (error as Error).message);
      setSessionDraftState(draftKey, message, atts);
      if (aliveRef.current) {
        setInput(message);
        setAttachments(atts);
      }
    } finally {
      if (aliveRef.current) setSending(false);
    }
  }

  async function stop() {
    if (stopping) return;
    setStopping(true);
    try {
      await api.stopConversation(conv.id);
    } catch (error) {
      toast.error("Stop failed: " + (error as Error).message);
    } finally {
      setStopping(false);
    }
  }

  return (
    <SideQuestionWorkspace side={side} label={agent?.name ?? conv.agent_key} composerLayout="inline">
      <div className="flex min-w-0 flex-wrap items-center gap-2 border-b px-4 py-2.5">
        {renaming ? (
          <input
            ref={renameInputRef}
            aria-label="Conversation title"
            value={renameText}
            onChange={(event) => setRenameText(event.target.value)}
            onBlur={() => {
              if (!cancelRenameRef.current) commitRename();
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter") commitRename();
              if (event.key === "Escape") {
                event.preventDefault();
                cancelRenameRef.current = true;
                setRenaming(false);
              }
            }}
            className="border-input bg-background min-w-0 max-w-64 flex-1 rounded-md border px-2 py-1 text-sm"
          />
        ) : (
          <div className="flex min-w-0 items-center gap-1.5">
            {pinned && <PinIcon className="text-primary size-3.5 shrink-0" aria-label="Pinned" />}
            <h2 className="min-w-0 max-w-64 truncate text-sm font-semibold">{conv.title || "New conversation"}</h2>
          </div>
        )}
        <span className="text-muted-foreground inline-flex shrink-0 items-center gap-1 text-xs">
          <Bot className="size-3.5 shrink-0" aria-hidden />
          <span className="max-w-36 truncate">{agent?.name ?? conv.agent_key}</span>
        </span>
        {agent && !agent.builtin && (
          <Badge variant="outline" className="shrink-0 px-1.5 py-0 text-xs">
            Custom
          </Badge>
        )}
        {running && <RunningBadge />}
        <SideQuestionButton side={side} />
        <div className="text-muted-foreground ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-2 gap-y-1 text-xs max-sm:w-full max-sm:flex-wrap">
          {tokenTotal.turns > 0 && (
            <span title="Agent loop turns (model calls)" className="tabular-nums">
              {tokenTotal.turns} turns
            </span>
          )}
          {tokenTotal.any && (
            <span title="input / cache(read) / output tokens" className="min-w-0 truncate tabular-nums">
              input {fmtTokens(tokenTotal.input)} · cache {fmtTokens(tokenTotal.cacheRead)} · output{" "}
              {fmtTokens(tokenTotal.output)}
            </span>
          )}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                className="text-muted-foreground shrink-0"
                aria-label={`Manage conversation "${conv.title || "New conversation"}"`}
              >
                <MoreHorizontalIcon aria-hidden />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuGroup>
                <DropdownMenuItem onSelect={startRename}>
                  <PencilIcon />
                  Rename
                </DropdownMenuItem>
                <DropdownMenuItem onSelect={() => void onTogglePinned(conv)}>
                  {pinned ? <PinOffIcon /> : <PinIcon />}
                  {pinned ? "Unpin" : "Pin"}
                </DropdownMenuItem>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
                  <Trash2Icon />
                  Delete
                </DropdownMenuItem>
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>

      <AlertDialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete conversation "{conv.title || "New conversation"}"?</AlertDialogTitle>
            <AlertDialogDescription>This action cannot be undone.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => void onDelete(conv.id)}>Delete</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <ApprovalExecutionFocus focus={approvalFocus} history={focusHistory} />

      {tailError && (
        <div role="status" className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2 text-sm">
          Message updates unavailable. Retrying automatically.
          <Button variant="outline" size="sm" onClick={() => retryTail.current?.()}>
            Retry
          </Button>
        </div>
      )}

      <ScrollArea type="auto" className="min-h-0 min-w-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!">
        <div className="min-w-0 max-w-full px-4 py-3" ref={contentRef}>
          {history === "error" ? (
            <div role="alert" className="flex flex-wrap items-center justify-center gap-3 py-10 text-sm">
              Could not load conversation history.
              <Button variant="outline" size="sm" onClick={() => setHistory("loading")}>
                Retry
              </Button>
            </div>
          ) : !historyLoaded ? (
            <p role="status" className="py-10 text-center text-sm text-muted-foreground">
              Loading conversation history…
            </p>
          ) : messages.length === 0 && !running ? (
            <div className="text-muted-foreground py-10 text-center text-sm">
              Start a conversation with "{agent?.name ?? conv.agent_key}"
            </div>
          ) : (
            <>
              {earlierError ? (
                <div role="alert" className="flex flex-wrap items-center justify-center gap-2 pb-2 text-sm">
                  Could not load earlier messages.
                  <Button variant="outline" size="sm" onClick={() => void loadEarlier()}>
                    Retry
                  </Button>
                </div>
              ) : hasMore ? (
                <div className="text-muted-foreground pb-2 text-center text-xs">
                  Scroll up to load earlier messages…
                </div>
              ) : null}
              <Transcript
                activity={messages}
                live={running}
                conversationId={conv.id}
                attachmentScope={{ scope: "session", id: `conv-${conv.id}` }}
                chat
                fetchDetail={fetchDetail}
                focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
              />
            </>
          )}
        </div>
      </ScrollArea>

      {scopeApprovalBar}

      <Composer
        value={input}
        onChange={handleInputChange}
        onSend={send}
        disabled={!historyLoaded || running || sending}
        allowBtw
        placeholder={
          running ? "Agent is replying; type /btw to ask a side question…" : "Type a message, @ to reference records"
        }
        running={running}
        onStop={stop}
        stopDisabled={stopping}
        attachments={attachments}
        onPickFiles={pickFiles}
        onRemoveAttachment={(path) => {
          const remaining = attachments.filter((item) => item.path !== path);
          setAttachments(remaining);
          setSessionDraftAttachments(draftKey, remaining);
        }}
        uploading={uploading}
      />
      <LLMProfileRow
        profiles={profiles}
        selected={currentProfileId}
        onChange={changeProfile}
        disabled={running || sending}
        rightSlot={<TodoPopover seq={latestTodoSeq} fetchDetail={fetchDetail} />}
      />
    </SideQuestionWorkspace>
  );
}

function SessionUnavailablePanel({
  loadFailed,
  onRetry,
  onBack,
}: {
  loadFailed: boolean;
  onRetry: () => void;
  onBack: () => void;
}) {
  return (
    <div
      role={loadFailed ? "alert" : "status"}
      className="flex min-h-0 flex-1 flex-col items-start justify-center gap-3 px-6 py-10 sm:px-10"
    >
      <h2 className="text-xl font-semibold tracking-tight">Session unavailable</h2>
      <p className="max-w-md text-sm leading-6 text-muted-foreground">
        {loadFailed
          ? "Could not load this session right now. Check your connection and try again."
          : "This session could not be opened. It may have been removed or you may not have access to it."}
      </p>
      <div className="flex flex-wrap items-center gap-2 pt-1">
        <Button type="button" variant="outline" size="sm" onClick={onRetry}>
          Retry
        </Button>
        <Button type="button" size="sm" onClick={onBack}>
          Back to sessions
        </Button>
      </div>
    </div>
  );
}

export default function ChatPage() {
  const router = useRouter();
  const currentUser = useCurrentUser();
  const isAdmin = currentUser.role === "admin";
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [agentsLoaded, setAgentsLoaded] = React.useState(false);
  const [agentsError, setAgentsError] = React.useState(false);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [profilesStatus, setProfilesStatus] = React.useState<"loading" | "loaded" | "error">("loading");
  const [createTaskOpen, setCreateTaskOpen] = React.useState(false);
  const [convs, setConvs] = React.useState<Conversation[]>([]);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [invalidRequested, setInvalidRequested] = React.useState(false);
  const [locationReady, setLocationReady] = React.useState(false);
  const [convsLoaded, setConvsLoaded] = React.useState(false);
  const [convsLoadError, setConvsLoadError] = React.useState(false);
  const [railRefreshNonce, setRailRefreshNonce] = React.useState(0);
  const [railSessions, setRailSessions] = React.useState<UnifiedSessionItem[]>([]);
  const [dismissedScopeTaskIds, setDismissedScopeTaskIds] = React.useState<Set<string>>(() =>
    readDismissedScopeTaskIds(),
  );
  const [taskDetailsById, setTaskDetailsById] = React.useState<Record<string, Task | null>>({});
  const [authorizingTask, setAuthorizingTask] = React.useState<{ id: string; mode: "exact" | "wildcard" } | null>(null);
  const conversationListSeq = React.useRef(0);
  const draftNavGenRef = React.useRef(0);
  const mountedRef = React.useRef(true);
  const convsRef = React.useRef(convs);
  convsRef.current = convs;
  const convsLoadedRef = React.useRef(convsLoaded);
  convsLoadedRef.current = convsLoaded;
  const fetchedTaskIdsRef = React.useRef<Set<string>>(new Set());

  React.useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      draftNavGenRef.current++;
    };
  }, []);

  const bumpRail = React.useCallback(() => {
    setRailRefreshNonce((value) => value + 1);
  }, []);

  const syncConversationUrl = React.useCallback((id: number | null, mode: "push" | "replace" = "push") => {
    if (typeof window === "undefined") return;
    if (!window.location.pathname.startsWith("/chat")) return;
    const url = new URL(window.location.href);
    url.searchParams.delete("approval");
    if (id !== null) url.searchParams.set("c", String(id));
    else url.searchParams.delete("c");
    if (mode === "push") window.history.pushState(null, "", url);
    else window.history.replaceState(null, "", url);
  }, []);

  const isDesktopRail = useMediaQuery("(min-width: 1024px)");

  const reloadAgents = React.useCallback(() => {
    api
      .agents()
      .then((list) => {
        if (!mountedRef.current) return;
        setAgents(list);
        setAgentsLoaded(true);
        setAgentsError(false);
      })
      .catch(() => {
        if (!mountedRef.current) return;
        setAgentsLoaded(true);
        setAgentsError(true);
      });
  }, []);

  const reloadProfiles = React.useCallback(() => {
    setProfilesStatus("loading");
    api
      .llmProfiles()
      .then((list) => {
        if (!mountedRef.current) return;
        setProfiles(list);
        setProfilesStatus("loaded");
      })
      .catch(() => {
        if (!mountedRef.current) return;
        setProfilesStatus("error");
      });
  }, []);

  const reloadConvs = React.useCallback(async () => {
    const seq = ++conversationListSeq.current;
    try {
      const items = await api.conversations();
      if (seq === conversationListSeq.current && mountedRef.current) {
        setConvs((previous) => reconcileConversations(previous, items));
        setConvsLoaded(true);
        setConvsLoadError(false);
      }
    } catch {
      if (seq === conversationListSeq.current && mountedRef.current) setConvsLoadError(true);
    }
  }, []);

  const sessionsRequestSeq = React.useRef(0);
  const refreshSessionsOnce = React.useCallback(() => {
    const seq = ++sessionsRequestSeq.current;
    void api
      .sessions()
      .then((response) => {
        if (!mountedRef.current || seq !== sessionsRequestSeq.current) return;
        setRailSessions(Array.isArray(response?.sessions) ? response.sessions : []);
      })
      .catch(() => {
        // SessionRail owns error reporting for the unified list.
      });
  }, []);

  const selectConversation = React.useCallback(
    (id: number | null) => {
      draftNavGenRef.current++;
      setInvalidRequested(false);
      setSelectedId(id);
      syncConversationUrl(id, "push");
      if (id !== null && convsLoadedRef.current && !convsRef.current.some((item) => item.id === id)) {
        void reloadConvs();
      }
    },
    [reloadConvs, syncConversationUrl],
  );

  const handleSelectConversationId = React.useCallback(
    (rawId: string) => {
      const parsed = Number(rawId);
      if (!Number.isSafeInteger(parsed) || parsed <= 0) {
        draftNavGenRef.current++;
        setSelectedId(null);
        setInvalidRequested(true);
        return;
      }
      selectConversation(parsed);
    },
    [selectConversation],
  );

  const handleNewSession = React.useCallback(() => {
    selectConversation(null);
  }, [selectConversation]);

  const handleRailNavigate = React.useCallback(() => {
    draftNavGenRef.current++;
  }, []);

  const handleConvUpdated = React.useCallback(() => {
    void reloadConvs();
    bumpRail();
    if (!isDesktopRail) refreshSessionsOnce();
  }, [reloadConvs, bumpRail, isDesktopRail, refreshSessionsOnce]);

  const handleTaskSpawned = React.useCallback(() => {
    bumpRail();
    if (!isDesktopRail) refreshSessionsOnce();
  }, [bumpRail, isDesktopRail, refreshSessionsOnce]);

  const handleSessionMutated = React.useCallback(
    (event: SessionMutationEvent) => {
      if (event.kind !== "conversation") return;
      const numericId = Number(event.id);
      if (event.action === "deleted" && selectedId === numericId) {
        draftNavGenRef.current++;
        setSelectedId(null);
        syncConversationUrl(null, "replace");
      }
      void reloadConvs();
    },
    [reloadConvs, selectedId, syncConversationUrl],
  );

  React.useEffect(() => {
    reloadAgents();
    reloadProfiles();
  }, [reloadAgents, reloadProfiles]);

  // On narrow viewports where desktop SessionRail is unmounted, fetch sessions once
  // so inline scope approval cards for newly created tasks still appear.
  React.useEffect(() => {
    if (!isDesktopRail) refreshSessionsOnce();
  }, [isDesktopRail, refreshSessionsOnce]);

  // SessionRail already polls /api/sessions for live list updates; refresh the
  // conversation snapshot on mount, tab visibility return, and explicit mutations.
  React.useEffect(() => {
    void reloadConvs();
    const handleVisibilityChange = () => {
      if (!document.hidden) {
        void reloadConvs();
        if (!isDesktopRail) refreshSessionsOnce();
      }
    };
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      conversationListSeq.current++;
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [reloadConvs, isDesktopRail, refreshSessionsOnce]);

  React.useEffect(() => {
    const syncFromLocation = () => {
      draftNavGenRef.current++;
      const { id, invalid } = parseRequestedConversationId(window.location.search);
      setSelectedId(id);
      setInvalidRequested(invalid);
      setLocationReady(true);
    };
    syncFromLocation();
    window.addEventListener("popstate", syncFromLocation);
    return () => window.removeEventListener("popstate", syncFromLocation);
  }, []);

  const selected = React.useMemo(
    () => convs.find((conversation) => conversation.id === selectedId) ?? null,
    [convs, selectedId],
  );

  // Only enabled custom agents and enabled conversational built-ins belong in chat.
  const allChatAgents = React.useMemo(
    () => agents.filter((agent) => !agent.builtin || agent.role === "assistant"),
    [agents],
  );
  const chatAgents = React.useMemo(() => allChatAgents.filter((agent) => agent.enabled !== false), [allChatAgents]);
  const allChatAgentsDisabled = agentsLoaded && !agentsError && allChatAgents.length > 0 && chatAgents.length === 0;

  const llmState: LLMState = React.useMemo(() => {
    if (profilesStatus === "loading") return "loading";
    if (profilesStatus === "error") return "load_failed";
    if (profiles.length === 0) return "unconfigured";
    if (!profiles.some((profile) => profile.is_default)) return "inactive";
    return "ready";
  }, [profiles, profilesStatus]);

  // Detect the most recently created task needing authorized scope so operators can
  // approve and start it inline without leaving chat.
  const pendingScopeTask = React.useMemo(() => {
    const cutoffMs = Date.now() - RECENT_SCOPE_WINDOW_MS;
    const candidates = railSessions.filter((item) => {
      if (item.kind !== "task" || item.archived || item.authorized_scope_configured !== false) return false;
      if (TERMINAL_TASK_STATUSES.has(item.status)) return false;
      if (dismissedScopeTaskIds.has(item.id)) return false;
      const createdMs = Date.parse(item.created_at);
      return Number.isFinite(createdMs) ? createdMs >= cutoffMs : true;
    });
    if (candidates.length === 0) return null;
    candidates.sort((left, right) => Date.parse(right.created_at) - Date.parse(left.created_at));
    return candidates[0];
  }, [railSessions, dismissedScopeTaskIds]);

  React.useEffect(() => {
    if (!pendingScopeTask) return;
    const taskId = pendingScopeTask.id;
    if (fetchedTaskIdsRef.current.has(taskId)) return;
    fetchedTaskIdsRef.current.add(taskId);
    void api
      .task(taskId)
      .then((detail) => {
        if (!mountedRef.current) return;
        setTaskDetailsById((current) => ({ ...current, [taskId]: detail }));
      })
      .catch(() => {
        fetchedTaskIdsRef.current.delete(taskId);
        if (!mountedRef.current) return;
        setTaskDetailsById((current) => ({ ...current, [taskId]: null }));
      });
  }, [pendingScopeTask]);

  const dismissScopeTask = React.useCallback((taskId: string) => {
    setDismissedScopeTaskIds((current) => {
      if (current.has(taskId)) return current;
      const next = new Set(current);
      next.add(taskId);
      writeDismissedScopeTaskIds(next);
      return next;
    });
  }, []);

  const pendingScopeSuggestion = React.useMemo(() => {
    if (!pendingScopeTask) return null;
    const detail = taskDetailsById[pendingScopeTask.id];
    const sourceText = detail
      ? `${detail.name ?? ""} ${detail.description ?? ""} ${detail.goal ?? ""}`
      : pendingScopeTask.title;
    return suggestScopeRulesFromText(sourceText);
  }, [pendingScopeTask, taskDetailsById]);

  const authorizeAndOpenPendingTask = React.useCallback(
    async (mode: "exact" | "wildcard") => {
      if (!pendingScopeTask || !pendingScopeSuggestion || authorizingTask) return;
      const source = mode === "wildcard" ? pendingScopeSuggestion.wildcardSource : pendingScopeSuggestion.source;
      const label = mode === "wildcard" ? pendingScopeSuggestion.wildcardLabel : pendingScopeSuggestion.primaryLabel;
      if (!source) return;
      const taskId = pendingScopeTask.id;
      setAuthorizingTask({ id: taskId, mode });
      try {
        const current = await api.taskAuthorizedScope(taskId);
        const saved = await api.putTaskAuthorizedScope(taskId, source, current.digest, true);
        dismissScopeTask(taskId);
        setRailSessions((items) =>
          items.map((item) =>
            item.kind === "task" && item.id === taskId ? { ...item, authorized_scope_configured: true } : item,
          ),
        );
        bumpRail();
        toast.success(saved.resumed ? `Authorized ${label} and started task` : `Authorized ${label}`);
        draftNavGenRef.current++;
        router.push(`/function/tasks/detail?id=${encodeURIComponent(taskId)}`);
      } catch (error) {
        toast.error(
          `Could not authorize scope: ${error instanceof Error && error.message ? error.message : "please retry"}`,
        );
      } finally {
        if (mountedRef.current) setAuthorizingTask(null);
      }
    },
    [authorizingTask, bumpRail, dismissScopeTask, pendingScopeSuggestion, pendingScopeTask, router],
  );

  const scopeApprovalBar = pendingScopeTask ? (
    <div
      role="status"
      aria-label="Pending task scope approval"
      className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-950 dark:text-amber-200"
    >
      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
        <ShieldAlertIcon className="size-4 shrink-0 text-amber-700 dark:text-amber-400" aria-hidden />
        <span className="min-w-0 truncate">
          <strong className="font-medium">{pendingScopeTask.title}</strong> needs authorized scope
        </span>
        {pendingScopeSuggestion && pendingScopeSuggestion.rules.length > 0 && (
          <code className="rounded bg-background/80 px-1.5 py-0.5 font-mono text-xs text-foreground">
            {pendingScopeSuggestion.rules[0]}
            {pendingScopeSuggestion.rules.length > 1 ? ` (+${pendingScopeSuggestion.rules.length - 1})` : ""}
          </code>
        )}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
        {pendingScopeSuggestion && pendingScopeSuggestion.rules.length > 0 && (
          <Button
            type="button"
            size="sm"
            className="min-h-11 shrink-0 px-2.5 text-xs sm:min-h-7"
            disabled={authorizingTask?.id === pendingScopeTask.id}
            onClick={() => void authorizeAndOpenPendingTask("exact")}
          >
            {authorizingTask?.id === pendingScopeTask.id && authorizingTask.mode === "exact" && (
              <Spinner data-icon="inline-start" />
            )}
            Authorize &amp; open task
          </Button>
        )}
        {pendingScopeSuggestion && pendingScopeSuggestion.wildcardSource && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="min-h-11 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent sm:min-h-7"
            title={`Authorize ${pendingScopeSuggestion.wildcardRules.join(", ")} and open task`}
            disabled={authorizingTask?.id === pendingScopeTask.id}
            onClick={() => void authorizeAndOpenPendingTask("wildcard")}
          >
            {authorizingTask?.id === pendingScopeTask.id && authorizingTask.mode === "wildcard" && (
              <Spinner data-icon="inline-start" />
            )}
            + subdomains
          </Button>
        )}
        <Button
          asChild
          type="button"
          size="sm"
          variant="outline"
          className="min-h-11 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent sm:min-h-7"
        >
          <Link
            href={`/function/tasks/detail?id=${encodeURIComponent(pendingScopeTask.id)}&tab=overview`}
            onClick={handleRailNavigate}
          >
            Edit rules
          </Link>
        </Button>
        <Button
          type="button"
          size="icon-sm"
          variant="ghost"
          className="size-11 shrink-0 sm:size-7"
          aria-label={`Dismiss scope approval for ${pendingScopeTask.title}`}
          onClick={() => dismissScopeTask(pendingScopeTask.id)}
        >
          <XIcon className="size-3.5" aria-hidden />
        </Button>
      </div>
    </div>
  ) : null;

  const removeConversation = React.useCallback(
    async (id: number) => {
      try {
        await api.deleteConversation(id);
        clearSessionDraft(`conv:${id}`);
        setSelectedId((current) => {
          if (current === id) {
            draftNavGenRef.current++;
            syncConversationUrl(null, "replace");
            return null;
          }
          return current;
        });
        void reloadConvs();
        bumpRail();
      } catch (error) {
        toast.error("Delete failed: " + (error as Error).message);
      }
    },
    [reloadConvs, bumpRail, syncConversationUrl],
  );

  const togglePinned = React.useCallback(
    async (conversation: Conversation) => {
      const pinned = conversationIsPinned(conversation);
      try {
        await api.pinConversation(conversation.id, !pinned);
        void reloadConvs();
        bumpRail();
      } catch (error) {
        toast.error(`Failed to ${pinned ? "unpin" : "pin"}: ${(error as Error).message}`);
      }
    },
    [reloadConvs, bumpRail],
  );

  const commitRename = React.useCallback(
    async (id: number, value: string) => {
      const title = value.trim();
      if (!title) return;
      try {
        await api.renameConversation(id, title);
        void reloadConvs();
        bumpRail();
      } catch (error) {
        toast.error("Rename failed: " + (error as Error).message);
      }
    },
    [reloadConvs, bumpRail],
  );

  const activeKey = selectedId !== null ? sessionKey({ kind: "conversation", id: String(selectedId) }) : undefined;

  const handleRetryUnavailable = React.useCallback(() => {
    if (!convsLoaded) setConvsLoadError(false);
    void reloadConvs();
    bumpRail();
  }, [convsLoaded, reloadConvs, bumpRail]);

  const handleBackToSessions = React.useCallback(() => {
    draftNavGenRef.current++;
    setInvalidRequested(false);
    setSelectedId(null);
    syncConversationUrl(null, "replace");
  }, [syncConversationUrl]);

  const getDraftNavGen = React.useCallback(() => draftNavGenRef.current, []);

  let stage: React.ReactNode;
  if (!locationReady) {
    stage = (
      <div role="status" className="flex min-h-0 flex-1 items-center justify-center p-6 text-sm text-muted-foreground">
        Loading session...
      </div>
    );
  } else if (selected) {
    stage = (
      <ChatView
        key={selected.id}
        conv={selected}
        agents={agents}
        profiles={profiles}
        scopeApprovalBar={scopeApprovalBar}
        onConvUpdated={handleConvUpdated}
        onTaskSpawned={handleTaskSpawned}
        onRename={commitRename}
        onTogglePinned={togglePinned}
        onDelete={removeConversation}
      />
    );
  } else if (invalidRequested) {
    stage = (
      <SessionUnavailablePanel loadFailed={false} onRetry={handleRetryUnavailable} onBack={handleBackToSessions} />
    );
  } else if (selectedId !== null) {
    if (!convsLoaded && !convsLoadError) {
      stage = (
        <div
          role="status"
          className="flex min-h-0 flex-1 items-center justify-center p-6 text-sm text-muted-foreground"
        >
          Loading session...
        </div>
      );
    } else {
      stage = (
        <SessionUnavailablePanel
          loadFailed={convsLoadError}
          onRetry={handleRetryUnavailable}
          onBack={handleBackToSessions}
        />
      );
    }
  } else {
    stage = (
      <DraftChat
        agents={chatAgents}
        agentsLoaded={agentsLoaded}
        agentsError={agentsError}
        allChatAgentsDisabled={allChatAgentsDisabled}
        onRetryAgents={reloadAgents}
        profiles={profiles}
        llmState={llmState}
        onRetryProfiles={reloadProfiles}
        isAdmin={isAdmin}
        scopeApprovalBar={scopeApprovalBar}
        getDraftNavGen={getDraftNavGen}
        onOpenNewTask={() => setCreateTaskOpen(true)}
        onStarted={(conversation, startGen, pending) => {
          if (pending) {
            setSessionDraftState(`conv:${conversation.id}`, pending.input ?? "", pending.attachments ?? []);
          }
          if (!mountedRef.current) return;
          // Insert immediately so this render resolves ChatView; one reload reconciles
          // server-generated title and ordering without duplicate selection fetches.
          setConvs((previous) => {
            if (previous.some((item) => item.id === conversation.id)) return previous;
            const firstUnpinned = previous.findIndex((item) => !conversationIsPinned(item));
            const insertAt = firstUnpinned < 0 ? previous.length : firstUnpinned;
            return [...previous.slice(0, insertAt), conversation, ...previous.slice(insertAt)];
          });
          void reloadConvs();
          bumpRail();
          if (!isDesktopRail) refreshSessionsOnce();
          if (draftNavGenRef.current !== startGen) return;
          if (typeof window !== "undefined" && !window.location.pathname.startsWith("/chat")) return;
          setInvalidRequested(false);
          setSelectedId(conversation.id);
          syncConversationUrl(conversation.id, "push");
        }}
      />
    );
  }

  return (
    <div
      data-content-padding="false"
      className="flex h-[calc(100dvh-3rem)] min-h-0 w-full min-w-0 flex-col overflow-hidden bg-background"
    >
      <div className="flex shrink-0 items-center justify-between gap-2 border-b bg-background px-3 py-2 lg:hidden">
        <h1 className="min-w-0 truncate text-sm font-semibold tracking-tight">{selected?.title || "Sessions"}</h1>
        <SessionRailSheet
          activeKey={activeKey}
          onSelectConversation={handleSelectConversationId}
          onNewSession={handleNewSession}
          onNavigate={handleRailNavigate}
          onSessionsChange={setRailSessions}
          onSessionMutated={handleSessionMutated}
          refreshNonce={railRefreshNonce}
          triggerLabel="Sessions"
        />
      </div>

      <div className="flex min-h-0 min-w-0 flex-1 overflow-hidden">
        {isDesktopRail && (
          <aside aria-label="Sessions" className="flex w-64 shrink-0 flex-col border-r bg-background">
            <SessionRail
              activeKey={activeKey}
              onSelectConversation={handleSelectConversationId}
              onNewSession={handleNewSession}
              onNavigate={handleRailNavigate}
              onSessionsChange={setRailSessions}
              onSessionMutated={handleSessionMutated}
              refreshNonce={railRefreshNonce}
              className="h-full w-full"
            />
          </aside>
        )}

        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden overflow-y-auto bg-background">
          {stage}
        </div>
      </div>

      {createTaskOpen && (
        <CreateTaskSheet
          open={createTaskOpen}
          onOpenChange={setCreateTaskOpen}
          onCreated={(id) => {
            bumpRail();
            draftNavGenRef.current++;
            if (id) {
              router.push(`/function/tasks/detail?id=${encodeURIComponent(id)}`);
            } else {
              router.push("/function/tasks");
            }
          }}
        />
      )}
    </div>
  );
}
