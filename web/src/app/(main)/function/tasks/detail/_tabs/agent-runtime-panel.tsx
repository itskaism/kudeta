// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  CheckCheckIcon,
  CheckIcon,
  ChevronDownIcon,
  CircleXIcon,
  Clock3Icon,
  CornerDownRightIcon,
  Loader2Icon,
  SendIcon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { MentionTextarea } from "@/components/mention-textarea";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupButton } from "@/components/ui/input-group";
import { api } from "@/lib/api";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import type { RuntimeAgentRosterEntry, RuntimeLimits, RuntimeMessage, RuntimeMessageState } from "@/lib/types";
import { cn } from "@/lib/utils";

import { usePoll } from "../resource";
import { messageStateLabel, newRuntimeClientID, utf8Bytes } from "./sessions-model";

const MESSAGE_PAGE = 50;
const MESSAGE_POLL_MS = 2000;

function stateTone(state: RuntimeMessageState) {
  switch (state) {
    case "queued":
      return "text-muted-foreground";
    case "delivered":
      return "text-amber-700 dark:text-amber-400";
    case "acknowledged":
      return "text-emerald-700 dark:text-emerald-400";
  }
}

function StateIcon({ state }: { state: RuntimeMessageState }) {
  if (state === "queued") return <Clock3Icon className="size-3" />;
  if (state === "delivered") return <CheckIcon className="size-3" />;
  return <CheckCheckIcon className="size-3" />;
}

function shortRef(name: string | undefined, id: number): string {
  if (name?.trim()) return name.trim();
  if (id === 0) return "Operator";
  return `Agent #${id}`;
}

export function AgentRuntimePanel({
  taskId,
  agent,
  limits,
  onAgentRefresh,
  onPause,
  pausing,
  onCommand,
}: {
  taskId: string;
  agent: RuntimeAgentRosterEntry;
  limits: RuntimeLimits;
  onAgentRefresh: () => void;
  onPause?: () => void;
  pausing?: boolean;
  onCommand?: (text: string) => boolean;
}) {
  const [open, setOpen] = React.useState(true);
  const [messages, setMessages] = React.useState<RuntimeMessage[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");
  const [body, setBody] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [resumeNext, setResumeNext] = React.useState(false);
  const [resumed, setResumed] = React.useState(false);
  const [replyTo, setReplyTo] = React.useState<number | null>(null);
  const clientIDRef = React.useRef("");
  const cursorRef = React.useRef(0);
  const requestRef = React.useRef(0);
  const pollingRef = React.useRef(false);
  const listRef = React.useRef<HTMLUListElement>(null);
  const sendMode = useChatSendMode();
  const maxBytes = limits.max_message_bytes;
  const bytes = utf8Bytes(body);
  const paused = agent.state === "paused" && !resumed;
  // Every non-stopped identity accepts durable mail. Paused recipients need an
  // explicit resume flag; queued and blocked ones simply wait for a claim.
  const canCompose = agent.state !== "stopped";
  const queuesOnly = agent.state === "queued" || agent.state === "blocked";
  const sendNoteId = `agent-send-note-${agent.id}`;
  const pendingCount = agent.message_summary.queued + agent.message_summary.delivered;

  const mergeMessages = React.useCallback((incoming: RuntimeMessage[]) => {
    if (!incoming.length) return;
    setMessages((current) => {
      const byID = new Map(current.map((message) => [message.id, message]));
      for (const message of incoming) {
        const previous = byID.get(message.id);
        byID.set(message.id, previous ? { ...previous, ...message } : message);
      }
      return [...byID.values()].sort((left, right) => left.id - right.id);
    });
  }, []);

  const load = React.useCallback(
    async (initial: boolean) => {
      if (pollingRef.current) return;
      pollingRef.current = true;
      const request = ++requestRef.current;
      if (initial) setLoading(true);
      try {
        let after = 0;
        for (let page = 0; page < 4; page++) {
          const result = await api.taskAgentMessages(taskId, agent.id, after, MESSAGE_PAGE);
          if (requestRef.current !== request) return;
          mergeMessages(result.messages);
          cursorRef.current = Math.max(cursorRef.current, result.next_after);
          if (result.messages.length < MESSAGE_PAGE || !result.next_after) break;
          after = result.next_after;
        }
        setError("");
        return true;
      } catch (reason) {
        if (requestRef.current !== request) return;
        setError((reason as Error).message || "Failed to load mailbox");
        return false;
      } finally {
        if (requestRef.current === request) {
          setLoading(false);
          pollingRef.current = false;
        }
      }
    },
    [agent.id, mergeMessages, taskId],
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: reset only when the selected agent changes; roster refreshes must not clear the draft.
  React.useEffect(() => {
    setMessages([]);
    setError("");
    setBody("");
    setReplyTo(null);
    setResumeNext(false);
    setResumed(false);
    clientIDRef.current = "";
    cursorRef.current = 0;
    requestRef.current++;
    pollingRef.current = false;
    setOpen(
      agent.state === "running" ||
        agent.state === "idle" ||
        agent.state === "paused" ||
        agent.state === "queued" ||
        agent.message_summary.queued + agent.message_summary.delivered > 0 ||
        Boolean(agent.result.trim()),
    );
    setLoading(true);
  }, [agent.id, load]);

  usePoll(open ? JSON.stringify([taskId, agent.id]) : null, async () => (await load(false)) !== false, MESSAGE_POLL_MS);

  // biome-ignore lint/correctness/useExhaustiveDependencies: new messages scroll the open log.
  React.useLayoutEffect(() => {
    const element = listRef.current;
    if (element) element.scrollTop = element.scrollHeight;
  }, [messages, open]);

  React.useEffect(() => {
    if (agent.state !== "paused") setResumed(false);
  }, [agent.state]);

  React.useEffect(() => {
    if (!paused) setResumeNext(false);
  }, [paused]);

  function updateBody(value: string) {
    setBody(value);
    clientIDRef.current = "";
  }

  function reply(message: RuntimeMessage) {
    setReplyTo(message.id);
    setOpen(true);
    requestAnimationFrame(() => document.getElementById(`agent-composer-${agent.id}`)?.focus());
  }

  function submit() {
    const text = body.trim();
    if (!text || sending || !canCompose) return;
    if (onCommand?.(text)) {
      setBody("");
      clientIDRef.current = "";
      return;
    }
    if (bytes > maxBytes) {
      toast.error(`Message is ${bytes} bytes; the limit is ${maxBytes}`);
      return;
    }
    const clientID = clientIDRef.current || newRuntimeClientID("agent-message");
    clientIDRef.current = clientID;
    const resume = paused || resumeNext;
    setSending(true);
    api
      .sendTaskAgentMessage(taskId, agent.id, {
        client_id: clientID,
        body: text,
        ...(replyTo ? { reply_to_id: replyTo } : {}),
        ...(resume ? { resume: true } : {}),
      })
      .then(({ message, created }) => {
        mergeMessages([message]);
        cursorRef.current = Math.max(cursorRef.current, message.id);
        setBody("");
        setReplyTo(null);
        setResumeNext(false);
        if (resume) setResumed(true);
        clientIDRef.current = "";
        toast.success(
          created
            ? resume
              ? "Message queued; agent resumed"
              : "Message queued for durable delivery"
            : "Identical message already recorded; nothing duplicated",
        );
        onAgentRefresh();
      })
      .catch((reason) => {
        const failure = reason as Error & { status?: number };
        const remainsPaused = failure.status === 409 && /paused/i.test(failure.message);
        if (remainsPaused) {
          setResumeNext(true);
          toast.error("Agent is paused. Send again to resume it with this message.");
        } else {
          if (failure.status === 409) clientIDRef.current = "";
          toast.error(`Send failed: ${failure.message || "please retry"}`);
        }
        if (failure.status === 409 || failure.status === 404) onAgentRefresh();
      })
      .finally(() => {
        setSending(false);
        requestAnimationFrame(() => {
          if (document.activeElement === document.body) {
            document.getElementById(`agent-composer-${agent.id}`)?.focus({ preventScroll: true });
          }
        });
      });
  }

  const target = replyTo ? messages.find((message) => message.id === replyTo) : undefined;

  return (
    <div className="border-t">
      <button
        type="button"
        onClick={() => setOpen((value) => !value)}
        aria-expanded={open}
        aria-controls={`agent-mailbox-${agent.id}`}
        title={`Durable delivery record · ${limits.max_admitted_messages} messages per engagement · ${limits.max_reply_hops} reply hops`}
        className="hover:bg-accent/40 flex w-full flex-wrap items-center gap-2 px-3 py-2 text-left text-xs"
      >
        <ChevronDownIcon className={cn("text-muted-foreground size-3.5 shrink-0", !open && "-rotate-90")} />
        <span className="font-medium">Mailbox</span>
        {pendingCount > 0 && (
          <span
            className="rounded bg-blue-500/15 px-1.5 py-0.5 text-[10px] font-medium tabular-nums text-blue-800 dark:text-blue-300"
            title={`${agent.message_summary.queued} waiting for delivery, ${agent.message_summary.delivered} delivered but not acknowledged`}
          >
            {pendingCount} pending
          </span>
        )}
        {agent.message_summary.acknowledged > 0 && (
          <span className="text-muted-foreground text-[10px] tabular-nums">
            {agent.message_summary.acknowledged} acked
          </span>
        )}
        <span className="text-muted-foreground ml-auto text-[10px]">
          {agent.state === "queued"
            ? "Queued · send queues"
            : agent.state === "blocked"
              ? "Blocked · send queues"
              : agent.state === "paused"
                ? paused
                  ? "Paused · send resumes"
                  : "Paused"
                : agent.state === "idle"
                  ? "Idle"
                  : agent.state === "running"
                    ? "Running"
                    : "Read only"}
        </span>
      </button>

      {open && (
        <div id={`agent-mailbox-${agent.id}`} className="border-t px-3 pb-3 pt-2">
          {agent.result.trim() && (
            <div className="mb-2 rounded-md border border-emerald-500/30 bg-emerald-500/5 px-2 py-1.5">
              <div className="text-[10px] font-medium text-emerald-800 dark:text-emerald-400">Recorded result</div>
              <p className="mt-1 max-h-40 overflow-y-auto text-xs whitespace-pre-wrap [overflow-wrap:anywhere]">
                {agent.result}
              </p>
            </div>
          )}

          {error && messages.length ? (
            <div className="mb-1.5 flex flex-wrap items-center gap-2 px-1 text-[11px] text-red-600 dark:text-red-400">
              <CircleXIcon className="size-3 shrink-0" />
              <span className="min-w-0 [overflow-wrap:anywhere]">Refresh failed: {error}</span>
              <Button size="sm" variant="ghost" className="h-6 px-2 text-xs" onClick={() => void load(false)}>
                Retry
              </Button>
            </div>
          ) : null}

          {loading && !messages.length ? (
            <div className="text-muted-foreground flex items-center gap-2 px-1 py-2 text-xs" role="status">
              <Loader2Icon className="size-3.5 animate-spin" />
              Loading mailbox…
            </div>
          ) : error && !messages.length ? (
            <div className="flex flex-wrap items-center gap-2 px-1 py-2 text-xs text-red-600 dark:text-red-400">
              <CircleXIcon className="size-3.5 shrink-0" />
              <span className="min-w-0 [overflow-wrap:anywhere]">{error}</span>
              <Button size="sm" variant="ghost" className="h-6 px-2 text-xs" onClick={() => void load(true)}>
                Retry
              </Button>
            </div>
          ) : messages.length ? (
            <ul
              ref={listRef}
              role="log"
              aria-live="polite"
              aria-label={`Messages for ${agent.name}`}
              className="flex max-h-64 flex-col gap-1.5 overflow-y-auto pr-1"
            >
              {messages.map((message) => {
                const outbound = message.sender_id === 0;
                const quoted = message.reply_to_id
                  ? messages.find((candidate) => candidate.id === message.reply_to_id)
                  : undefined;
                return (
                  <li
                    key={message.id}
                    className={cn(
                      "rounded-md border px-2 py-1.5 text-xs",
                      outbound ? "border-blue-500/25 bg-blue-500/5" : "bg-muted/30",
                      message.kind === "result" && "border-emerald-500/30 bg-emerald-500/5",
                    )}
                  >
                    <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                      <span className="min-w-0 truncate font-medium">
                        {outbound ? "You" : shortRef(message.sender_name, message.sender_id)}
                      </span>
                      <span className="text-muted-foreground min-w-0 max-w-[60%] truncate">
                        → {shortRef(message.recipient_name, message.recipient_id)}
                      </span>
                      {message.kind === "result" && (
                        <Badge
                          variant="outline"
                          className="border-emerald-500/40 text-emerald-800 dark:text-emerald-400"
                        >
                          Result
                        </Badge>
                      )}
                      <span
                        className={cn("inline-flex items-center gap-1", stateTone(message.state))}
                        title={
                          message.state === "queued"
                            ? `Waiting for the recipient to take delivery (generation ${message.delivery_generation || "pending"})`
                            : message.state === "delivered"
                              ? "Delivered under the recipient lease, not acknowledged until durable session consumption"
                              : "Acknowledged after the recipient consumed it in a durable session"
                        }
                      >
                        <StateIcon state={message.state} />
                        {messageStateLabel[message.state]}
                      </span>
                      <time
                        className="text-muted-foreground ml-auto text-[10px]"
                        dateTime={message.created_at}
                        title={new Date(message.created_at).toLocaleString("en-US")}
                      >
                        {new Date(message.created_at).toLocaleTimeString("en-US", {
                          hour: "2-digit",
                          minute: "2-digit",
                        })}
                      </time>
                      <Button
                        type="button"
                        size="xs"
                        variant="ghost"
                        className="h-6 px-1.5 text-[10px]"
                        onClick={() => reply(message)}
                        disabled={!canCompose}
                        title={canCompose ? "Reply to this message" : "Stopped agents cannot receive messages"}
                        aria-label={`Reply to message ${message.id}`}
                      >
                        Reply
                      </Button>
                    </div>
                    {quoted && (
                      <div className="text-muted-foreground mt-1 flex min-w-0 gap-1 border-l-2 pl-1.5 text-[10px]">
                        <span className="shrink-0">{shortRef(quoted.sender_name, quoted.sender_id)}:</span>
                        <span className="min-w-0 truncate">{quoted.body}</span>
                      </div>
                    )}
                    <p className="mt-1 whitespace-pre-wrap [overflow-wrap:anywhere]">{message.body}</p>
                  </li>
                );
              })}
            </ul>
          ) : (
            <p className="text-muted-foreground px-1 py-1 text-xs">
              No mailbox messages. Delivery and acknowledgment are recorded separately from execution activity.
            </p>
          )}

          {canCompose ? (
            <div className="mt-2">
              {paused && (
                <div
                  id={sendNoteId}
                  className="mb-1.5 rounded border border-amber-500/30 bg-amber-500/10 px-2 py-1 text-[11px] text-amber-900 dark:text-amber-300"
                >
                  This agent is paused. Sending a message with the button below explicitly resumes it.
                </div>
              )}
              {queuesOnly && (
                <div
                  id={sendNoteId}
                  className="bg-muted/40 mb-1.5 rounded border px-2 py-1 text-[11px] text-muted-foreground"
                >
                  {agent.state === "queued"
                    ? "This agent is queued. Messages wait in its mailbox until it takes a claim."
                    : "This agent is blocked. Messages wait in its mailbox until it resumes."}
                </div>
              )}
              {target && (
                <div className="bg-muted/40 mb-1.5 flex min-w-0 items-center gap-1.5 rounded border px-2 py-1 text-[10px]">
                  <CornerDownRightIcon className="text-muted-foreground size-3 shrink-0" />
                  <span className="text-muted-foreground shrink-0">
                    Replying to {shortRef(target.sender_name, target.sender_id)}:
                  </span>
                  <span className="min-w-0 flex-1 truncate">{target.body}</span>
                  <button
                    type="button"
                    onClick={() => setReplyTo(null)}
                    className="text-muted-foreground hover:text-foreground"
                    aria-label="Clear reply target"
                  >
                    <XIcon className="size-3" />
                  </button>
                </div>
              )}
              <InputGroup className="min-h-9 has-disabled:opacity-100">
                <MentionTextarea
                  id={`agent-composer-${agent.id}`}
                  inputGroup
                  rows={1}
                  aria-label={`Message ${agent.name}`}
                  aria-describedby={paused || queuesOnly ? sendNoteId : undefined}
                  placeholder={
                    resumeNext && !paused
                      ? "Agent changed state; send again to retry with the same message…"
                      : paused
                        ? "Message this agent; sending resumes execution…"
                        : queuesOnly
                          ? "Message this agent; delivery waits for a claim…"
                          : "Message this agent; @ references are accepted…"
                  }
                  value={body}
                  onValueChange={updateBody}
                  onKeyDown={(event) => {
                    if (!shouldSubmitOnKey(event, sendMode)) return;
                    event.preventDefault();
                    submit();
                  }}
                  disabled={sending}
                  aria-invalid={bytes > maxBytes}
                  className="max-h-36 min-h-9 overflow-y-auto"
                />
                <InputGroupAddon align="block-end">
                  <span
                    className={cn(
                      "text-muted-foreground px-1 text-[10px] tabular-nums",
                      bytes > maxBytes && "text-destructive",
                    )}
                  >
                    {bytes}/{maxBytes}
                  </span>
                  {onPause && agent.state === "running" && (
                    <InputGroupButton
                      size="xs"
                      variant="ghost"
                      onClick={onPause}
                      // biome-ignore lint/nursery/useNullishCoalescing: pausing=false must still keep a sending pause disabled.
                      disabled={pausing || sending}
                      title="Pause after the current step"
                    >
                      {pausing ? <Loader2Icon className="animate-spin" /> : "Pause"}
                    </InputGroupButton>
                  )}
                  <InputGroupButton
                    className="ml-auto"
                    size="icon-xs"
                    variant="default"
                    onClick={submit}
                    disabled={sending || !body.trim() || bytes > maxBytes}
                    title={paused || resumeNext ? "Send and resume" : queuesOnly ? "Queue message" : "Send message"}
                    aria-label={
                      paused || resumeNext ? "Send message and resume" : queuesOnly ? "Queue message" : "Send message"
                    }
                  >
                    {sending ? <Loader2Icon className="animate-spin" /> : <SendIcon />}
                  </InputGroupButton>
                </InputGroupAddon>
              </InputGroup>
            </div>
          ) : (
            <p className="text-muted-foreground mt-2 text-[11px]">
              {agent.state === "stopped"
                ? "This agent is stopped and cannot receive messages. Its mailbox and delivery record stay readable."
                : "This agent cannot receive messages right now. Its mailbox and delivery record stay readable."}
            </p>
          )}
        </div>
      )}
    </div>
  );
}
