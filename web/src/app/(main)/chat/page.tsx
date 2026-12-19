// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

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
  SlidersHorizontalIcon,
  Square,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { CreateTaskSheet } from "@/app/(main)/function/tasks/_components/create-task-sheet";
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
import { useSideQuestions } from "@/hooks/use-side-questions";
import { mergeActivities } from "@/lib/activity-merge";
import { api } from "@/lib/api";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { clearSessionDraft, getSessionDraft, setSessionDraft } from "@/lib/session-drafts";
import { isBtwCommand } from "@/lib/side-questions";
import type { Activity, Agent, ChatAttachment, Conversation, LLMProfile } from "@/lib/types";
import { cn } from "@/lib/utils";

import { sessionKey } from "../_components/session-location";
import { SessionRail, SessionRailSheet, useMediaQuery } from "../_components/session-rail";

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
  onRetryAgents,
  profiles,
  profilesLoaded,
  onOpenNewTask,
  onStarted,
}: {
  agents: Agent[];
  agentsLoaded: boolean;
  agentsError: boolean;
  onRetryAgents: () => void;
  profiles: LLMProfile[];
  profilesLoaded: boolean;
  onOpenNewTask: () => void;
  onStarted: (conversation: Conversation, pending?: { input?: string; attachments?: ChatAttachment[] }) => void;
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

  const handleInputChange = React.useCallback((nextValue: string) => {
    setInput(nextValue);
    setSessionDraft(DRAFT_SCOPE_KEY, nextValue);
  }, []);

  React.useEffect(() => {
    if (agents.length === 0) return;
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
    setSending(true);
    try {
      const conversation = await api.createConversation(agentKey, "", llmProfileId);
      await api.sendConversationMessage(conversation.id, message);
      clearSessionDraft(DRAFT_SCOPE_KEY);
      setInput("");
      onStarted(conversation);
    } catch (error) {
      toast.error("Send failed: " + (error as Error).message);
      setSending(false);
    }
  }

  // Uploads need a conversation-owned directory, so picking a file creates the
  // conversation, uploads, then hands the draft text and attachments to ChatView.
  async function pickFiles(files: File[]) {
    if (files.length === 0 || !agentKey || uploading || sending) return;
    setUploading(true);
    try {
      const conversation = await api.createConversation(agentKey, "", llmProfileId);
      const result = await api.chatUpload("session", `conv-${conversation.id}`, files);
      const draftText = input;
      clearSessionDraft(DRAFT_SCOPE_KEY);
      setInput("");
      onStarted(conversation, { input: draftText, attachments: result.attachments });
    } catch (error) {
      toast.error("Upload failed: " + (error as Error).message);
      setUploading(false);
    }
  }

  const agentPicker = (
    <div className="space-y-1">
      <span id={agentPickerLabelId} className="text-xs font-medium text-muted-foreground">
        Agent
      </span>
      <Select value={agentKey} onValueChange={setAgentKey} disabled={agents.length === 0}>
        <SelectTrigger aria-labelledby={agentPickerLabelId} className="min-h-11 w-full sm:min-h-9 sm:w-40">
          <SelectValue placeholder={agentsLoaded ? "No agents" : "Loading..."} />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {agents.map((entry) => (
              <SelectItem key={entry.key} value={entry.key}>
                <span className="flex items-center gap-2">
                  <Bot className="size-3.5" />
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

  return (
    <>
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4 py-6 sm:justify-center sm:px-8">
        <div className="mx-auto flex w-full max-w-2xl flex-col gap-5">
          <div className="flex flex-col gap-1.5">
            <p className="text-xs font-medium text-muted-foreground">
              {agent ? `Agent: ${agent.name}` : agentsLoaded ? "No chat agents available" : "Loading agents..."}
            </p>
            <h2 className="text-2xl font-semibold tracking-tight text-foreground">Start a session</h2>
            <p className="text-sm leading-6 text-muted-foreground">
              {agent?.description ||
                "Send a message below for a quick conversation, or launch a multi-agent task for guided investigation."}
            </p>
          </div>

          {profilesLoaded && profiles.length === 0 && (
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
                    Add an API key or sign in with an AI provider so agents can reply in this workspace.
                  </p>
                </div>
              </div>
              <Button asChild size="sm" className="min-h-11 shrink-0 sm:min-h-9">
                <Link href="/system/llm">Set up AI provider</Link>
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

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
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
          </div>
        </div>
      </div>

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
  initial,
  onConsumeDraft,
  onConvUpdated,
  onRename,
  onTogglePinned,
  onDelete,
}: {
  conv: Conversation;
  agents: Agent[];
  profiles: LLMProfile[];
  initial?: { input?: string; attachments?: ChatAttachment[] };
  onConsumeDraft: (id: number, remaining?: ChatAttachment[], input?: string) => void;
  onConvUpdated: () => void;
  onRename: (id: number, title: string) => Promise<void>;
  onTogglePinned: (conversation: Conversation) => Promise<void>;
  onDelete: (id: number) => Promise<void>;
}) {
  const draftKey = `conv:${conv.id}`;
  const approvalFocus = useApprovalFocus({ conversationId: conv.id });
  const [messages, setMessages] = React.useState<Activity[]>([]);
  const [running, setRunning] = React.useState(false);
  const [input, setInput] = React.useState(() => {
    if (initial?.input !== undefined && initial.input !== "") {
      setSessionDraft(draftKey, initial.input);
      return initial.input;
    }
    return getSessionDraft(draftKey);
  });
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [attachments, setAttachments] = React.useState<ChatAttachment[]>(initial?.attachments ?? []);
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
      })
      .catch(() => {
        if (live) setHistory("error");
      });
    return () => {
      live = false;
    };
  }, [conv.id, history]);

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
        if (page.items.length) setMessages((previous) => mergeActivities(previous, page.items));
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
  }, [running, historyLoaded, conv.id, onConvUpdated]);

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
      setAttachments((previous) => [...previous, ...result.attachments]);
    } catch (error) {
      toast.error("Upload failed: " + (error as Error).message);
    } finally {
      setUploading(false);
    }
  }

  async function send() {
    if (uploading) return;
    const message = input.trim();
    const atts = attachments;
    if (
      side.handleCommand(message, () => {
        setInput("");
        clearSessionDraft(draftKey);
      })
    ) {
      return;
    }
    if (!historyLoaded || (!message && atts.length === 0) || sending || running) return;
    setSending(true);
    if (initial) onConsumeDraft(conv.id);
    setInput("");
    clearSessionDraft(draftKey);
    setAttachments([]);
    try {
      await api.sendConversationMessage(conv.id, message, atts.length ? atts : undefined);
      // The live loop pulls the persisted turn, avoiding a fetch race.
      setRunning(true);
    } catch (error) {
      toast.error("Send failed: " + (error as Error).message);
      setInput(message);
      setSessionDraft(draftKey, message);
      setAttachments(atts);
    } finally {
      setSending(false);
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
          if (initial) onConsumeDraft(conv.id, remaining, input);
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
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [agentsLoaded, setAgentsLoaded] = React.useState(false);
  const [agentsError, setAgentsError] = React.useState(false);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [profilesLoaded, setProfilesLoaded] = React.useState(false);
  const [createTaskOpen, setCreateTaskOpen] = React.useState(false);
  const [convs, setConvs] = React.useState<Conversation[]>([]);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [invalidRequested, setInvalidRequested] = React.useState(false);
  const [locationReady, setLocationReady] = React.useState(false);
  const [convsLoaded, setConvsLoaded] = React.useState(false);
  const [convsLoadError, setConvsLoadError] = React.useState(false);
  const [railRefreshNonce, setRailRefreshNonce] = React.useState(0);
  const [pendingByConv, setPendingByConv] = React.useState<
    Record<number, { input?: string; attachments?: ChatAttachment[] }>
  >({});
  const conversationListSeq = React.useRef(0);

  const bumpRail = React.useCallback(() => {
    setRailRefreshNonce((value) => value + 1);
  }, []);

  const consumeDraft = React.useCallback((id: number, remaining?: ChatAttachment[], input?: string) => {
    setPendingByConv((previous) => {
      if (!previous[id]) return previous;
      const next = { ...previous };
      if (remaining?.length) next[id] = { attachments: remaining, input };
      else delete next[id];
      return next;
    });
  }, []);

  const syncConversationUrl = React.useCallback((id: number | null, mode: "push" | "replace" = "push") => {
    if (typeof window === "undefined") return;
    const url = new URL(window.location.href);
    url.searchParams.delete("approval");
    if (id !== null) url.searchParams.set("c", String(id));
    else url.searchParams.delete("c");
    if (mode === "push") window.history.pushState(null, "", url);
    else window.history.replaceState(null, "", url);
  }, []);

  const isDesktopRail = useMediaQuery("(min-width: 1024px)");

  const selectConversation = React.useCallback(
    (id: number | null) => {
      setInvalidRequested(false);
      setSelectedId(id);
      syncConversationUrl(id, "push");
    },
    [syncConversationUrl],
  );

  const handleSelectConversationId = React.useCallback(
    (rawId: string) => {
      const parsed = Number(rawId);
      if (!Number.isSafeInteger(parsed) || parsed <= 0) {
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

  const reloadAgents = React.useCallback(() => {
    api
      .agents()
      .then((list) => {
        setAgents(list);
        setAgentsLoaded(true);
        setAgentsError(false);
      })
      .catch(() => {
        setAgentsLoaded(true);
        setAgentsError(true);
      });
  }, []);

  const reloadConvs = React.useCallback(async () => {
    const seq = ++conversationListSeq.current;
    try {
      const items = await api.conversations();
      if (seq === conversationListSeq.current) {
        setConvs((previous) => reconcileConversations(previous, items));
        setConvsLoaded(true);
        setConvsLoadError(false);
      }
    } catch {
      if (seq === conversationListSeq.current) setConvsLoadError(true);
    }
  }, []);

  const handleConvUpdated = React.useCallback(() => {
    void reloadConvs();
    bumpRail();
  }, [reloadConvs, bumpRail]);

  React.useEffect(() => {
    reloadAgents();
    api
      .llmProfiles()
      .then((list) => {
        setProfiles(list);
        setProfilesLoaded(true);
      })
      .catch(() => {
        /* conversations still work without profile labels */
      });
  }, [reloadAgents]);

  // SessionRail already polls /api/sessions for live list updates; refresh the
  // conversation snapshot on mount, tab visibility return, and selection/mutations.
  React.useEffect(() => {
    void reloadConvs();
    const handleVisibilityChange = () => {
      if (!document.hidden) void reloadConvs();
    };
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      conversationListSeq.current++;
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [reloadConvs]);

  React.useEffect(() => {
    if (selectedId !== null) void reloadConvs();
  }, [selectedId, reloadConvs]);

  React.useEffect(() => {
    const syncFromLocation = () => {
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

  // Only custom agents and conversational built-ins belong in chat; the
  // orchestration built-ins are task-specific.
  const chatAgents = React.useMemo(
    () => agents.filter((agent) => !agent.builtin || agent.role === "assistant"),
    [agents],
  );

  const removeConversation = React.useCallback(
    async (id: number) => {
      try {
        await api.deleteConversation(id);
        clearSessionDraft(`conv:${id}`);
        setSelectedId((current) => {
          if (current === id) {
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
    setInvalidRequested(false);
    setSelectedId(null);
    syncConversationUrl(null, "replace");
  }, [syncConversationUrl]);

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
        initial={pendingByConv[selected.id]}
        onConsumeDraft={consumeDraft}
        onConvUpdated={handleConvUpdated}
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
        onRetryAgents={reloadAgents}
        profiles={profiles}
        profilesLoaded={profilesLoaded}
        onOpenNewTask={() => setCreateTaskOpen(true)}
        onStarted={(conversation, pending) => {
          // Insert immediately so this render resolves ChatView; the reload
          // afterwards reconciles the server title and ordering.
          if (pending) setPendingByConv((previous) => ({ ...previous, [conversation.id]: pending }));
          setConvs((previous) => {
            if (previous.some((item) => item.id === conversation.id)) return previous;
            const firstUnpinned = previous.findIndex((item) => !conversationIsPinned(item));
            const insertAt = firstUnpinned < 0 ? previous.length : firstUnpinned;
            return [...previous.slice(0, insertAt), conversation, ...previous.slice(insertAt)];
          });
          setInvalidRequested(false);
          setSelectedId(conversation.id);
          syncConversationUrl(conversation.id, "push");
          void reloadConvs();
          bumpRail();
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
              refreshNonce={railRefreshNonce}
              className="h-full w-full"
            />
          </aside>
        )}

        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden overflow-y-auto bg-background">
          {stage}
        </div>
      </div>

      <CreateTaskSheet
        open={createTaskOpen}
        onOpenChange={setCreateTaskOpen}
        onCreated={(id) => {
          bumpRail();
          if (id) {
            router.push(`/function/tasks/detail?id=${encodeURIComponent(id)}`);
          } else {
            router.push("/function/tasks");
          }
        }}
      />
    </div>
  );
}
