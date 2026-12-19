// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ArrowUpIcon,
  Bot,
  ChevronDownIcon,
  ChevronRightIcon,
  ListChecksIcon,
  Loader2Icon,
  MoreHorizontalIcon,
  PaperclipIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  PlusIcon,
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
import { Checkbox } from "@/components/ui/checkbox";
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
import { Sheet, SheetClose, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet";
import { Spinner } from "@/components/ui/spinner";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { mergeActivities } from "@/lib/activity-merge";
import { api } from "@/lib/api";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { getLocalStorageValue, setLocalStorageValue } from "@/lib/local-storage.client";
import { isBtwCommand } from "@/lib/side-questions";
import type { Activity, Agent, ChatAttachment, Conversation, LLMProfile } from "@/lib/types";
import { cn } from "@/lib/utils";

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
const CONVERSATION_LIST_PAGE = 100;
const COLLAPSED_AGENTS_KEY = "kudeta.chat.collapsed-agents";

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

interface AgentGroup {
  key: string;
  name: string;
  conversations: Conversation[];
  runningCount: number;
}

// Preserve incoming order; the server sorts by updated_at DESC, so the first
// appearance is already the most recently active group.
function groupByAgent(conversations: Conversation[], agentByKey: Map<string, Agent>): AgentGroup[] {
  const groups = new Map<string, AgentGroup>();
  for (const conversation of conversations) {
    let group = groups.get(conversation.agent_key);
    if (!group) {
      group = {
        key: conversation.agent_key,
        name: agentByKey.get(conversation.agent_key)?.name || conversation.agent_key,
        conversations: [],
        runningCount: 0,
      };
      groups.set(conversation.agent_key, group);
    }
    group.conversations.push(conversation);
    if (conversation.running) group.runningCount++;
  }
  return [...groups.values()];
}

function LiveBadge() {
  return (
    <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 text-xs font-medium text-blue-700 dark:text-blue-300">
      <span aria-hidden className="size-1 rounded-full bg-blue-700 dark:bg-blue-300" />
      Live
    </span>
  );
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
}) {
  const fileInput = React.useRef<HTMLInputElement>(null);
  const messageId = React.useId();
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
  profiles,
  onStarted,
}: {
  agents: Agent[];
  profiles: LLMProfile[];
  onStarted: (conversation: Conversation, pending?: { input?: string; attachments?: ChatAttachment[] }) => void;
}) {
  const [agentKey, setAgentKey] = React.useState("");
  const agentPickerLabelId = React.useId();
  const [llmProfileId, setLlmProfileId] = React.useState<number | null>(null);
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [uploading, setUploading] = React.useState(false);

  React.useEffect(() => {
    if (!agentKey && agents.some((agent) => agent.key === "auto")) setAgentKey("auto");
  }, [agentKey, agents]);

  const agent = agents.find((entry) => entry.key === agentKey);

  async function send() {
    const message = input.trim();
    if (!message || !agentKey || sending || uploading) return;
    setSending(true);
    try {
      const conversation = await api.createConversation(agentKey, "", llmProfileId);
      await api.sendConversationMessage(conversation.id, message);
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
      onStarted(conversation, { input, attachments: result.attachments });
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
      <Select value={agentKey} onValueChange={setAgentKey}>
        <SelectTrigger aria-labelledby={agentPickerLabelId} className="w-full sm:w-40">
          <SelectValue placeholder="Select an agent…" />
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
      <div className="flex min-h-0 flex-1 flex-col items-start gap-3 overflow-y-auto px-6 py-6 sm:justify-center sm:px-10">
        <p className="text-xs font-medium text-muted-foreground">{agent?.name ?? "Choose an agent"}</p>
        <h2 className="text-xl font-semibold tracking-tight">New conversation</h2>
        <p className="max-w-lg text-sm leading-6 text-muted-foreground">
          {agent?.description || "Choose an agent below, then send a message to begin."}
        </p>
      </div>

      <Composer
        value={input}
        onChange={setInput}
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
}: {
  conv: Conversation;
  agents: Agent[];
  profiles: LLMProfile[];
  initial?: { input?: string; attachments?: ChatAttachment[] };
  onConsumeDraft: (id: number, remaining?: ChatAttachment[], input?: string) => void;
  onConvUpdated: () => void;
}) {
  const approvalFocus = useApprovalFocus({ conversationId: conv.id });
  const [messages, setMessages] = React.useState<Activity[]>([]);
  const [running, setRunning] = React.useState(false);
  const [input, setInput] = React.useState(initial?.input ?? "");
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [attachments, setAttachments] = React.useState<ChatAttachment[]>(initial?.attachments ?? []);
  const [uploading, setUploading] = React.useState(false);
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

  // Tail poll while running; chained timeouts prevent overlapping requests.
  React.useEffect(() => {
    if (!running || !historyLoaded) return;
    let live = true;
    let timer: number;
    let delay = 1000;
    const tick = async () => {
      retryTail.current = null;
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
          clearTimeout(timer);
          void tick();
        };
      }
      timer = window.setTimeout(() => void tick(), delay);
    };
    void tick();
    return () => {
      live = false;
      retryTail.current = null;
      clearTimeout(timer);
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
    if (side.handleCommand(message, () => setInput(""))) return;
    if (!historyLoaded || (!message && atts.length === 0) || sending || running) return;
    setSending(true);
    if (initial) onConsumeDraft(conv.id);
    setInput("");
    setAttachments([]);
    try {
      await api.sendConversationMessage(conv.id, message, atts.length ? atts : undefined);
      // The live loop pulls the persisted turn, avoiding a fetch race.
      setRunning(true);
    } catch (error) {
      toast.error("Send failed: " + (error as Error).message);
      setInput(message);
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
        <Bot className="text-muted-foreground size-4 shrink-0" />
        <span className="min-w-0 max-w-48 truncate text-sm font-medium">{agent?.name ?? conv.agent_key}</span>
        <span className="text-muted-foreground hidden shrink-0 font-mono text-xs sm:inline">{conv.agent_key}</span>
        {agent && !agent.builtin && (
          <Badge variant="outline" className="shrink-0 px-1.5 py-0 text-xs">
            Custom
          </Badge>
        )}
        {agent?.description && (
          <span className="text-muted-foreground min-w-0 truncate text-xs">{agent.description}</span>
        )}
        {running && <LiveBadge />}
        <SideQuestionButton side={side} />
        <div className="text-muted-foreground ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-3 gap-y-1 text-xs max-sm:w-full max-sm:flex-wrap">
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
        </div>
      </div>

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
        onChange={setInput}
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

const ConversationItem = React.memo(function ConversationItem({
  conv,
  agent,
  showAgent = true,
  active,
  renaming,
  renameText,
  onSelect,
  onStartRename,
  onRenameText,
  onCommitRename,
  onCancelRename,
  onTogglePinned,
  onDelete,
  selectionMode,
  selectedForDelete,
  onSelectedForDeleteChange,
}: {
  conv: Conversation;
  agent?: Agent;
  showAgent?: boolean;
  active: boolean;
  renaming: boolean;
  renameText: string;
  onSelect: (id: number) => void;
  onStartRename: (conversation: Conversation) => void;
  onRenameText: (value: string) => void;
  onCommitRename: (id: number, title: string) => void;
  onCancelRename: () => void;
  onTogglePinned: (conversation: Conversation) => void;
  onDelete: (id: number) => void;
  selectionMode: boolean;
  selectedForDelete: boolean;
  onSelectedForDeleteChange: (id: number, checked: boolean) => void;
}) {
  const [deleteOpen, setDeleteOpen] = React.useState(false);
  const renameInput = React.useRef<HTMLInputElement>(null);
  const cancelRenameRef = React.useRef(false);
  const pinned = conversationIsPinned(conv);

  React.useEffect(() => {
    if (!renaming) return;
    cancelRenameRef.current = false;
    renameInput.current?.focus();
    renameInput.current?.select();
  }, [renaming]);

  return (
    <div
      className={cn(
        "group flex min-w-0 items-center gap-1 rounded-md pr-1 transition-colors",
        active ? "bg-accent text-accent-foreground" : "hover:bg-accent/50",
      )}
    >
      {selectionMode && (
        <Checkbox
          checked={selectedForDelete}
          onCheckedChange={(checked) => onSelectedForDeleteChange(conv.id, checked === true)}
          aria-label={`Select conversation "${conv.title || "New conversation"}"`}
          className="ml-1 shrink-0"
        />
      )}
      {renaming ? (
        <input
          ref={renameInput}
          aria-label="Conversation title"
          value={renameText}
          onChange={(event) => onRenameText(event.target.value)}
          onBlur={() => {
            if (!cancelRenameRef.current) onCommitRename(conv.id, renameText);
          }}
          onKeyDown={(event) => {
            if (event.key === "Enter") onCommitRename(conv.id, renameText);
            if (event.key === "Escape") {
              event.preventDefault();
              cancelRenameRef.current = true;
              onCancelRename();
            }
          }}
          className="border-input bg-background min-w-0 flex-1 rounded-md border px-2 py-1 text-sm"
        />
      ) : (
        <button
          type="button"
          onClick={() => onSelect(conv.id)}
          onDoubleClick={() => onStartRename(conv)}
          title="Double-click to rename"
          className="min-w-0 flex-1 rounded-md px-2 py-1.5 text-left"
        >
          <div className="flex min-w-0 items-center gap-1.5">
            {pinned && <PinIcon className="text-primary size-3 shrink-0" aria-label="Pinned" />}
            <div className="truncate text-sm">{conv.title || "New conversation"}</div>
            {conv.running ? (
              <Badge variant="secondary" className="shrink-0 gap-1" title="Agent is running">
                <Spinner className="size-3" aria-hidden="true" />
                Running
              </Badge>
            ) : null}
          </div>
          <div className="text-muted-foreground flex min-w-0 items-center gap-1 text-xs">
            {showAgent && (
              <>
                <Bot className="size-3 shrink-0" />
                <span className="min-w-0 truncate">{agent?.name ?? conv.agent_key}</span>
                <span className="shrink-0">·</span>
              </>
            )}
            <span className="shrink-0">
              {new Date(conv.created_at).toLocaleDateString("en-US", {
                month: "numeric",
                day: "numeric",
                hour: "2-digit",
                minute: "2-digit",
              })}
            </span>
            <span className="shrink-0">#{conv.id}</span>
          </div>
        </button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon-sm"
            className="text-muted-foreground shrink-0"
            aria-label={`Manage conversation "${conv.title || "New conversation"}"`}
          >
            <MoreHorizontalIcon />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuItem onSelect={() => onStartRename(conv)}>
              <PencilIcon />
              Rename
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onTogglePinned(conv)}>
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
      <AlertDialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete conversation "{conv.title || "New conversation"}"?</AlertDialogTitle>
            <AlertDialogDescription>This action cannot be undone.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => onDelete(conv.id)}>Delete</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
});

function AgentGroupHeader({
  group,
  collapsed,
  hasActive,
  onToggle,
}: {
  group: AgentGroup;
  collapsed: boolean;
  hasActive: boolean;
  onToggle: (key: string) => void;
}) {
  return (
    <button
      type="button"
      onClick={() => onToggle(group.key)}
      aria-expanded={!collapsed}
      title={collapsed ? `Expand "${group.name}"` : `Collapse "${group.name}"`}
      className={cn(
        "sticky top-0 z-10 flex min-w-0 items-center gap-1.5 rounded-md bg-card px-1.5 py-1 text-left font-medium text-xs transition-colors hover:bg-accent/50",
        collapsed && hasActive ? "text-foreground" : "text-muted-foreground",
      )}
    >
      <ChevronRightIcon className={cn("size-3 shrink-0 transition-transform", !collapsed && "rotate-90")} />
      <Bot className="size-3 shrink-0" />
      <span className="min-w-0 flex-1 truncate">{group.name}</span>
      {collapsed && hasActive && (
        <span className="size-1.5 shrink-0 rounded-full bg-primary" title="The current conversation is in this group" />
      )}
      {group.runningCount > 0 && (
        <Spinner className="size-3 shrink-0" aria-label={`${group.runningCount} conversations running`} />
      )}
      <span className="shrink-0 tabular-nums">{group.conversations.length}</span>
    </button>
  );
}

export default function ChatPage() {
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [convs, setConvs] = React.useState<Conversation[]>([]);
  const [agentFilter, setAgentFilter] = React.useState<string | null>(null);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [conversationsOpen, setConversationsOpen] = React.useState(false);
  const [sourceRequested, setSourceRequested] = React.useState(false);
  const [convsLoaded, setConvsLoaded] = React.useState(false);
  const [convsLoadError, setConvsLoadError] = React.useState(false);
  const [renamingId, setRenamingId] = React.useState<number | null>(null);
  const [renameText, setRenameText] = React.useState("");
  const [selectedConversationIds, setSelectedConversationIds] = React.useState<Set<number>>(() => new Set());
  const [selectionMode, setSelectionMode] = React.useState(false);
  const [bulkDeleteOpen, setBulkDeleteOpen] = React.useState(false);
  const [bulkDeleting, setBulkDeleting] = React.useState(false);
  const [visibleConversationCount, setVisibleConversationCount] = React.useState(CONVERSATION_LIST_PAGE);
  const [collapsedAgents, setCollapsedAgents] = React.useState<Set<string>>(() => new Set());
  const [pendingByConv, setPendingByConv] = React.useState<
    Record<number, { input?: string; attachments?: ChatAttachment[] }>
  >({});
  const conversationListSeq = React.useRef(0);

  const consumeDraft = React.useCallback((id: number, remaining?: ChatAttachment[], input?: string) => {
    setPendingByConv((previous) => {
      if (!previous[id]) return previous;
      const next = { ...previous };
      if (remaining?.length) next[id] = { attachments: remaining, input };
      else delete next[id];
      return next;
    });
  }, []);

  React.useEffect(() => {
    const desktop = window.matchMedia("(min-width: 1024px)");
    const closeOnDesktop = () => {
      if (desktop.matches) setConversationsOpen(false);
    };
    desktop.addEventListener("change", closeOnDesktop);
    return () => desktop.removeEventListener("change", closeOnDesktop);
  }, []);

  const selectConversation = React.useCallback(
    (id: number | null) => {
      if (id !== selectedId) {
        const url = new URL(window.location.href);
        url.searchParams.delete("approval");
        setSourceRequested(false);
        window.history.replaceState(null, "", url);
      }
      setSelectedId(id);
      setConversationsOpen(false);
    },
    [selectedId],
  );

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

  React.useEffect(() => {
    api
      .agents()
      .then(setAgents)
      .catch(() => {
        /* metadata is optional for existing conversations */
      });
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => {
        /* conversations still work without profile labels */
      });
  }, []);

  React.useEffect(() => {
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      await reloadConvs();
      if (!disposed) timer = setTimeout(() => void poll(), 2000);
    }
    void poll();
    return () => {
      disposed = true;
      conversationListSeq.current++;
      clearTimeout(timer);
    };
  }, [reloadConvs]);

  React.useEffect(() => {
    setSelectedConversationIds((current) => {
      if (current.size === 0) return current;
      const live = new Set(convs.map((conversation) => conversation.id));
      const next = new Set([...current].filter((id) => live.has(id)));
      return next.size === current.size ? current : next;
    });
  }, [convs]);

  React.useEffect(() => {
    const raw = getLocalStorageValue(COLLAPSED_AGENTS_KEY);
    if (!raw) return;
    try {
      const keys = JSON.parse(raw);
      if (Array.isArray(keys)) {
        setCollapsedAgents(new Set(keys.filter((key): key is string => typeof key === "string")));
      }
    } catch {
      /* corrupted entry → everything expanded */
    }
  }, []);

  const toggleAgentCollapsed = React.useCallback((key: string) => {
    setCollapsedAgents((current) => {
      const next = new Set(current);
      if (!next.delete(key)) next.add(key);
      setLocalStorageValue(COLLAPSED_AGENTS_KEY, JSON.stringify([...next]));
      return next;
    });
  }, []);

  React.useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    setSourceRequested(params.has("approval"));
    const rawId = params.get("c");
    const id = rawId ? Number(rawId) : Number.NaN;
    if (Number.isFinite(id)) setSelectedId(id);
  }, []);

  React.useEffect(() => {
    const url = new URL(window.location.href);
    if (selectedId != null) url.searchParams.set("c", String(selectedId));
    else url.searchParams.delete("c");
    window.history.replaceState(null, "", url);
  }, [selectedId]);

  const selected = React.useMemo(
    () => convs.find((conversation) => conversation.id === selectedId) ?? null,
    [convs, selectedId],
  );
  const agentByKey = React.useMemo(() => new Map(agents.map((agent) => [agent.key, agent])), [agents]);
  const filteredConversations = React.useMemo(
    () => (agentFilter === null ? convs : convs.filter((conversation) => conversation.agent_key === agentFilter)),
    [convs, agentFilter],
  );
  const visibleConversations = React.useMemo(
    () => filteredConversations.slice(0, visibleConversationCount),
    [filteredConversations, visibleConversationCount],
  );
  const pinnedConversations = React.useMemo(
    () => visibleConversations.filter(conversationIsPinned),
    [visibleConversations],
  );
  const agentGroups = React.useMemo(
    () =>
      groupByAgent(
        visibleConversations.filter((conversation) => !conversationIsPinned(conversation)),
        agentByKey,
      ),
    [visibleConversations, agentByKey],
  );
  // Only custom agents and conversational built-ins belong in chat; the
  // orchestration built-ins are task-specific.
  const chatAgents = React.useMemo(
    () => agents.filter((agent) => !agent.builtin || agent.role === "assistant"),
    [agents],
  );
  const agentFilterOptions = React.useMemo(() => {
    const counts = new Map<string, number>();
    for (const conversation of convs) counts.set(conversation.agent_key, (counts.get(conversation.agent_key) ?? 0) + 1);
    // Keep historical sources whose agent was disabled or deleted.
    const keys = new Set([...chatAgents.map((agent) => agent.key), ...counts.keys()]);
    if (agentFilter !== null) keys.add(agentFilter);
    return [...keys]
      .map((key) => ({ key, name: agentByKey.get(key)?.name || key, count: counts.get(key) ?? 0 }))
      .sort((left, right) => left.name.localeCompare(right.name, "en-US"));
  }, [convs, chatAgents, agentByKey, agentFilter]);
  const conversationCountLabel =
    agentFilter === null ? `${convs.length} total` : `${filteredConversations.length} / ${convs.length}`;

  function changeAgentFilter(key: string | null) {
    setAgentFilter(key);
    setVisibleConversationCount(CONVERSATION_LIST_PAGE);
    setSelectedConversationIds(new Set());
    setBulkDeleteOpen(false);
    setRenamingId(null);
  }

  const selectedConversationCount = selectedConversationIds.size;
  const allConversationsSelected =
    filteredConversations.length > 0 && selectedConversationCount === filteredConversations.length;
  const someConversationsSelected = selectedConversationCount > 0 && !allConversationsSelected;
  let conversationHeaderChecked: boolean | "indeterminate" = false;
  if (allConversationsSelected) conversationHeaderChecked = true;
  else if (someConversationsSelected) conversationHeaderChecked = "indeterminate";

  const toggleConversationSelected = React.useCallback((id: number, checked: boolean) => {
    setSelectedConversationIds((current) => {
      const next = new Set(current);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  function toggleAllConversations(checked: boolean) {
    setSelectedConversationIds(
      checked ? new Set(filteredConversations.map((conversation) => conversation.id)) : new Set(),
    );
  }

  function exitSelectionMode() {
    setSelectionMode(false);
    setSelectedConversationIds(new Set());
  }

  const removeConversation = React.useCallback(
    async (id: number) => {
      try {
        await api.deleteConversation(id);
        setSelectedId((current) => (current === id ? null : current));
        setSelectedConversationIds((current) => {
          if (!current.has(id)) return current;
          const next = new Set(current);
          next.delete(id);
          return next;
        });
        void reloadConvs();
      } catch (error) {
        toast.error("Delete failed: " + (error as Error).message);
      }
    },
    [reloadConvs],
  );

  async function deleteSelectedConversations() {
    const ids = [...selectedConversationIds];
    if (ids.length === 0 || bulkDeleting) return;
    setBulkDeleting(true);
    const deleted = new Set<number>();
    const failed: { id: number; error: string }[] = [];
    try {
      // The batch endpoint caps at 100 ids.
      for (let offset = 0; offset < ids.length; offset += 100) {
        const result = await api.deleteConversations(ids.slice(offset, offset + 100));
        for (const item of result.items) {
          if (item.ok) deleted.add(item.id);
          else failed.push({ id: item.id, error: item.error ?? "conversation not found" });
        }
      }
      if (deleted.has(selectedId ?? -1)) selectConversation(null);
      setSelectedConversationIds((current) => {
        const next = new Set(current);
        for (const id of deleted) next.delete(id);
        return next;
      });
      if (deleted.size > 0) toast.success(`Deleted ${deleted.size} conversations`);
      if (failed.length > 0) {
        const details = failed
          .slice(0, 3)
          .map((item) => `#${item.id} (${item.error})`)
          .join("; ");
        toast.error(`Failed to delete ${failed.length} conversations: ${details}${failed.length > 3 ? " etc." : ""}`);
      }
      setBulkDeleteOpen(false);
      // Keep selection mode after partial failure so the rest can be retried.
      if (failed.length === 0) setSelectionMode(false);
      void reloadConvs();
    } catch (error) {
      toast.error(`Bulk delete failed: ${(error as Error).message}`);
      void reloadConvs();
    } finally {
      setBulkDeleting(false);
    }
  }

  const togglePinned = React.useCallback(
    async (conversation: Conversation) => {
      const pinned = conversationIsPinned(conversation);
      try {
        await api.pinConversation(conversation.id, !pinned);
        void reloadConvs();
      } catch (error) {
        toast.error(`Failed to ${pinned ? "unpin" : "pin"}: ${(error as Error).message}`);
      }
    },
    [reloadConvs],
  );

  const startRename = React.useCallback((conversation: Conversation) => {
    setRenamingId(conversation.id);
    setRenameText(conversation.title || "");
  }, []);

  const commitRename = React.useCallback(
    async (id: number, value: string) => {
      const title = value.trim();
      setRenamingId(null);
      if (!title) return;
      try {
        await api.renameConversation(id, title);
        void reloadConvs();
      } catch (error) {
        toast.error("Rename failed: " + (error as Error).message);
      }
    },
    [reloadConvs],
  );

  const cancelRename = React.useCallback(() => setRenamingId(null), []);

  const navigationPanel = (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-muted/30">
      <div className="flex flex-col gap-2 border-b p-3">
        <div className="flex items-center justify-between gap-2">
          <h1 className="text-base font-semibold tracking-tight">Conversations</h1>
          <Button size="sm" variant="outline" aria-label="New conversation" onClick={() => selectConversation(null)}>
            <PlusIcon aria-hidden /> New
          </Button>
          <SheetClose asChild>
            <Button variant="ghost" size="icon-sm" className="lg:hidden" aria-label="Close conversations">
              <XIcon aria-hidden />
            </Button>
          </SheetClose>
        </div>
        <Select
          value={agentFilter === null ? "all" : `agent:${agentFilter}`}
          onValueChange={(value) => changeAgentFilter(value === "all" ? null : value.slice(6))}
          disabled={bulkDeleting}
        >
          <span className="text-xs font-medium text-muted-foreground">Agent</span>
          <SelectTrigger size="sm" className="w-full min-w-0" aria-label="Filter conversations by agent">
            <Bot />
            <SelectValue placeholder="All agents" />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value="all">All agents</SelectItem>
              {agentFilterOptions.map((agent) => (
                <SelectItem key={agent.key} value={`agent:${agent.key}`}>
                  {agent.name} ({agent.count})
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
        {convs.length > 0 &&
          (selectionMode ? (
            <div className="flex items-center gap-2 px-1">
              <Checkbox
                checked={conversationHeaderChecked}
                onCheckedChange={(checked) => toggleAllConversations(checked === true)}
                aria-label="Select all conversations matching the current filter"
                disabled={filteredConversations.length === 0 || bulkDeleting}
              />
              <span className="text-muted-foreground min-w-0 flex-1 text-xs tabular-nums">
                {selectedConversationCount > 0 ? `${selectedConversationCount} selected` : conversationCountLabel}
              </span>
              {selectedConversationCount > 0 && (
                <Button size="sm" variant="destructive" disabled={bulkDeleting} onClick={() => setBulkDeleteOpen(true)}>
                  <Trash2Icon data-icon="inline-start" />
                  Delete
                </Button>
              )}
              <Button size="sm" variant="ghost" onClick={exitSelectionMode}>
                Done
              </Button>
            </div>
          ) : (
            <div className="flex items-center gap-2 px-1">
              <span className="text-muted-foreground min-w-0 flex-1 text-xs tabular-nums">
                {conversationCountLabel}
              </span>
              <Button
                size="sm"
                variant="ghost"
                className="text-muted-foreground"
                onClick={() => setSelectionMode(true)}
                disabled={filteredConversations.length === 0}
              >
                <ListChecksIcon data-icon="inline-start" />
                Select
              </Button>
            </div>
          ))}
      </div>
      {convsLoadError && (
        <p role="status" className="border-b px-3 py-3 text-xs">
          Conversation updates unavailable. Retrying automatically.
        </p>
      )}
      <ScrollArea
        key={agentFilter === null ? "all" : `agent:${agentFilter}`}
        type="auto"
        className="min-h-0 min-w-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!"
      >
        <div className="flex min-w-0 flex-col gap-0.5 p-2">
          {filteredConversations.length === 0 && (
            <p className="text-muted-foreground px-2 py-6 text-center text-xs">
              {!convsLoaded
                ? convsLoadError
                  ? "Conversation list unavailable."
                  : "Loading conversations…"
                : agentFilter === null
                  ? "No conversations yet"
                  : "No conversations for this agent"}
            </p>
          )}
          {pinnedConversations.map((conversation) => (
            <ConversationItem
              key={conversation.id}
              conv={conversation}
              agent={agentByKey.get(conversation.agent_key)}
              active={selectedId === conversation.id}
              renaming={renamingId === conversation.id}
              renameText={renamingId === conversation.id ? renameText : ""}
              onSelect={selectConversation}
              onStartRename={startRename}
              onRenameText={setRenameText}
              onCommitRename={commitRename}
              onCancelRename={cancelRename}
              onTogglePinned={togglePinned}
              onDelete={removeConversation}
              selectionMode={selectionMode}
              selectedForDelete={selectedConversationIds.has(conversation.id)}
              onSelectedForDeleteChange={toggleConversationSelected}
            />
          ))}
          {agentGroups.map((group) => {
            const collapsed = collapsedAgents.has(group.key);
            return (
              <React.Fragment key={group.key}>
                <AgentGroupHeader
                  group={group}
                  collapsed={collapsed}
                  hasActive={group.conversations.some((conversation) => conversation.id === selectedId)}
                  onToggle={toggleAgentCollapsed}
                />
                {!collapsed &&
                  group.conversations.map((conversation) => (
                    <ConversationItem
                      key={conversation.id}
                      conv={conversation}
                      agent={agentByKey.get(conversation.agent_key)}
                      showAgent={false}
                      active={selectedId === conversation.id}
                      renaming={renamingId === conversation.id}
                      renameText={renamingId === conversation.id ? renameText : ""}
                      onSelect={selectConversation}
                      onStartRename={startRename}
                      onRenameText={setRenameText}
                      onCommitRename={commitRename}
                      onCancelRename={cancelRename}
                      onTogglePinned={togglePinned}
                      onDelete={removeConversation}
                      selectionMode={selectionMode}
                      selectedForDelete={selectedConversationIds.has(conversation.id)}
                      onSelectedForDeleteChange={toggleConversationSelected}
                    />
                  ))}
              </React.Fragment>
            );
          })}
          {visibleConversationCount < filteredConversations.length && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="mt-1 w-full"
              onClick={() => setVisibleConversationCount((count) => count + CONVERSATION_LIST_PAGE)}
            >
              Load more
            </Button>
          )}
        </div>
      </ScrollArea>
    </div>
  );

  return (
    <Sheet open={conversationsOpen} onOpenChange={setConversationsOpen}>
      <div
        data-content-padding="false"
        className="flex h-[calc(100dvh-3rem)] min-w-0 flex-col overflow-hidden p-3 sm:p-4 md:h-[calc(100dvh-4rem)] md:p-6"
      >
        <div className="mb-3 flex shrink-0 items-center justify-between gap-3 lg:hidden">
          <h1 className="text-xl font-semibold tracking-tight">Chat</h1>
          <SheetTrigger asChild>
            <Button variant="outline">Conversations</Button>
          </SheetTrigger>
        </div>
        <SheetContent
          side="left"
          showCloseButton={false}
          aria-describedby={undefined}
          className="w-[min(24rem,calc(100vw-2rem))]! gap-0"
        >
          <SheetTitle className="sr-only">Conversations</SheetTitle>
          {navigationPanel}
        </SheetContent>
        <div className="grid min-h-0 min-w-0 flex-1 grid-cols-1 grid-rows-[minmax(0,1fr)] overflow-hidden rounded-lg border bg-card lg:grid-cols-[18rem_minmax(0,1fr)]">
          <aside className="hidden min-h-0 border-r lg:flex">{navigationPanel}</aside>

          <div className="flex min-h-0 min-w-0 flex-col overflow-x-hidden overflow-y-auto">
            {selected ? (
              <ChatView
                key={selected.id}
                conv={selected}
                agents={agents}
                profiles={profiles}
                initial={pendingByConv[selected.id]}
                onConsumeDraft={consumeDraft}
                onConvUpdated={reloadConvs}
              />
            ) : sourceRequested ? (
              <div role="status" className="p-6 text-sm text-muted-foreground">
                {convsLoaded ? "The conversation has been deleted" : "Loading the conversation…"}
              </div>
            ) : (
              <DraftChat
                agents={chatAgents}
                profiles={profiles}
                onStarted={(conversation, pending) => {
                  if (agentFilter !== null && agentFilter !== conversation.agent_key) changeAgentFilter(null);
                  // Insert immediately so this render resolves ChatView; the reload
                  // afterwards reconciles the server title and ordering.
                  if (pending) setPendingByConv((previous) => ({ ...previous, [conversation.id]: pending }));
                  setConvs((previous) => {
                    if (previous.some((item) => item.id === conversation.id)) return previous;
                    const firstUnpinned = previous.findIndex((item) => !conversationIsPinned(item));
                    const insertAt = firstUnpinned < 0 ? previous.length : firstUnpinned;
                    return [...previous.slice(0, insertAt), conversation, ...previous.slice(insertAt)];
                  });
                  setSelectedId(conversation.id);
                  void reloadConvs();
                }}
              />
            )}
          </div>
        </div>

        <AlertDialog open={bulkDeleteOpen} onOpenChange={setBulkDeleteOpen}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Delete {selectedConversationCount} selected conversations?</AlertDialogTitle>
              <AlertDialogDescription>
                Conversation messages and execution records will be deleted with them. This action cannot be undone.
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={bulkDeleting}>Cancel</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={bulkDeleting || selectedConversationCount === 0}
                onClick={(event) => {
                  event.preventDefault();
                  void deleteSelectedConversations();
                }}
              >
                {bulkDeleting && <Loader2Icon data-icon="inline-start" className="animate-spin" />}
                {bulkDeleting ? "Deleting" : "Confirm delete"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </Sheet>
  );
}
