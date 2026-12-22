// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CheckIcon, CopyIcon, GitCompareArrowsIcon, SendIcon } from "lucide-react";
import { toast } from "sonner";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Spinner } from "@/components/ui/spinner";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Task, TrafficExchange, TrafficReplayResponse } from "@/lib/types";
import { cn, copyText } from "@/lib/utils";

import { ReadStatus, useResource } from "../../tasks/detail/resource";
import {
  type ComparableHttpResponse,
  fmtBytes,
  HTTP_METHODS,
  parseHeadersText,
  parseRawHttpRequest,
  parseRawHttpResponse,
  replayResponseToComparable,
  statusTone,
} from "./http-utils";

export interface RepeaterSeed {
  exchange?: TrafficExchange;
  rawRequest?: string;
  rawResponse?: string;
  defaultHost?: string;
}

export interface RepeaterSheetProps {
  open: boolean;
  seed: RepeaterSeed | null;
  onOpenChange: (open: boolean) => void;
  onCompareWithOriginal?: (original: ComparableHttpResponse, replayed: ComparableHttpResponse) => void;
  onRecorded?: () => void;
}

function taskOptionLabel(task: Task): string {
  const title = task.name?.trim() || task.description.trim() || `Task #${task.id}`;
  return `#${task.id} ${title}`;
}

export function RepeaterSheet({ open, seed, onOpenChange, onCompareWithOriginal, onRecorded }: RepeaterSheetProps) {
  const [method, setMethod] = React.useState("GET");
  const [url, setUrl] = React.useState("");
  const [headersText, setHeadersText] = React.useState("");
  const [body, setBody] = React.useState("");
  const [taskId, setTaskId] = React.useState("");
  const [record, setRecord] = React.useState(true);
  const [sending, setSending] = React.useState(false);
  const [replayError, setReplayError] = React.useState("");
  const [response, setResponse] = React.useState<TrafficReplayResponse | null>(null);
  const [copiedBody, setCopiedBody] = React.useState(false);
  const [seedBodyTruncated, setSeedBodyTruncated] = React.useState(false);
  const requestSeqRef = React.useRef(0);
  const abortControllerRef = React.useRef<AbortController | null>(null);

  const tasksResource = useResource(open ? "repeater-tasks" : null, () => api.tasks());
  const tasks = React.useMemo(() => tasksResource.data?.tasks ?? [], [tasksResource.data]);
  const activeTaskId = tasksResource.data?.active ?? "";

  React.useEffect(() => {
    requestSeqRef.current += 1;
    abortControllerRef.current?.abort();
    abortControllerRef.current = null;
    setSending(false);

    if (!open) return;
    if (seed?.rawRequest || seed?.exchange) {
      const parsed = parseRawHttpRequest(seed.rawRequest ?? "", {
        method: seed.exchange?.method,
        url: seed.exchange?.url,
        host: seed.exchange?.host,
      });
      setMethod(parsed.method);
      setUrl(parsed.url);
      setHeadersText(parsed.headersText);
      setBody(parsed.body);
      setSeedBodyTruncated(parsed.bodyTruncated);
    } else {
      setMethod("GET");
      setUrl(seed?.defaultHost ? `https://${seed.defaultHost}/` : "");
      setHeadersText("");
      setBody("");
      setSeedBodyTruncated(false);
    }
    setRecord(true);
    setReplayError("");
    setResponse(null);
  }, [open, seed]);

  React.useEffect(() => {
    return () => {
      requestSeqRef.current += 1;
      abortControllerRef.current?.abort();
      abortControllerRef.current = null;
    };
  }, []);

  React.useEffect(() => {
    if (!open || tasks.length === 0) return;
    setTaskId((current) => {
      if (current && tasks.some((item) => item.id === current)) return current;
      if (activeTaskId && tasks.some((item) => item.id === activeTaskId)) return activeTaskId;
      if (tasks.length === 1) return tasks[0].id;
      return current;
    });
  }, [open, tasks, activeTaskId]);

  React.useEffect(() => {
    if (!copiedBody) return;
    const timer = window.setTimeout(() => setCopiedBody(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copiedBody]);

  const sortedResponseHeaders = React.useMemo(() => {
    if (!response?.headers) return [];
    const entries: Array<{ name: string; value: string }> = [];
    for (const key of Object.keys(response.headers).sort((a, b) => a.toLowerCase().localeCompare(b.toLowerCase()))) {
      for (const value of response.headers[key] ?? []) {
        entries.push({ name: key, value });
      }
    }
    return entries;
  }, [response]);

  const canSend = Boolean(taskId && url.trim()) && !sending;

  async function handleSend(event: React.FormEvent) {
    event.preventDefault();
    if (!taskId) {
      setReplayError("Select a task to enforce authorized scope before sending.");
      return;
    }
    const trimmedUrl = url.trim();
    if (!trimmedUrl) {
      setReplayError("Enter a target URL before sending.");
      return;
    }

    const seq = ++requestSeqRef.current;
    abortControllerRef.current?.abort();
    const controller = new AbortController();
    abortControllerRef.current = controller;

    setSending(true);
    setReplayError("");
    try {
      const headers = parseHeadersText(headersText);
      const result = await api.trafficReplay({
        task_id: taskId,
        method,
        url: trimmedUrl,
        ...(Object.keys(headers).length > 0 ? { headers } : {}),
        ...(body ? { body } : {}),
        record,
      });
      if (seq !== requestSeqRef.current || controller.signal.aborted) return;
      setResponse(result);
      if (record) onRecorded?.();
    } catch (cause) {
      if (seq !== requestSeqRef.current || controller.signal.aborted) return;
      const message = cause instanceof Error && cause.message ? cause.message : "Replay request failed";
      setReplayError(message);
    } finally {
      if (seq === requestSeqRef.current) {
        abortControllerRef.current = null;
        setSending(false);
      }
    }
  }

  function handleCompare() {
    if (!response || !seed?.exchange || !onCompareWithOriginal) return;
    const original = parseRawHttpResponse(seed.rawResponse ?? "", {
      label: `Original (#${seed.exchange.id})`,
      sublabel: `${seed.exchange.method} ${seed.exchange.url}`,
      status: seed.exchange.status,
      bytes: seed.exchange.resp_len,
    });
    const replayed = replayResponseToComparable(
      response,
      response.exchange_id ? `Replayed (#${response.exchange_id})` : "Replayed",
      `${method} ${url.trim()}`,
    );
    onCompareWithOriginal(original, replayed);
  }

  async function copyResponseBody() {
    if (!response) return;
    if (await copyText(response.body)) {
      setCopiedBody(true);
      toast.success("Response body copied");
      return;
    }
    toast.error("Copy failed; select the response body manually");
  }

  const canCompareWithOriginal = Boolean(response && seed?.exchange && onCompareWithOriginal);

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="w-full! gap-0 p-0 sm:max-w-4xl!">
        <SheetHeader className="border-b px-5 py-4">
          <SheetTitle>HTTP Repeater</SheetTitle>
          <SheetDescription>
            {seed?.exchange
              ? `Editing request from exchange #${seed.exchange.id} on ${seed.exchange.host}`
              : "Craft and replay an HTTP request through a task's authorized scope policy."}
          </SheetDescription>
        </SheetHeader>

        <div className="grid min-h-0 flex-1 divide-y overflow-y-auto lg:grid-cols-2 lg:divide-x lg:divide-y-0">
          <form onSubmit={(event) => void handleSend(event)} className="flex flex-col gap-4 p-5">
            <div className="flex flex-col gap-1.5">
              <label htmlFor="repeater-task" className="font-medium text-foreground text-xs">
                Task <span className="text-destructive">*</span>
              </label>
              <ReadStatus resource={tasksResource} label="tasks" />
              <Select value={taskId} onValueChange={setTaskId} disabled={tasks.length === 0}>
                <SelectTrigger id="repeater-task" aria-label="Task" size="sm" className="min-h-11 w-full sm:min-h-9">
                  <SelectValue placeholder={tasks.length === 0 ? "No tasks available" : "Select a task..."} />
                </SelectTrigger>
                <SelectContent>
                  {tasks.map((task) => (
                    <SelectItem key={task.id} value={task.id}>
                      <span className="truncate">{taskOptionLabel(task)}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-muted-foreground text-xs">
                Required. Requests run through the selected task's authorized scope policy.
              </p>
            </div>

            <div className="flex flex-col gap-1.5">
              <label htmlFor="repeater-url" className="font-medium text-foreground text-xs">
                Method and URL
              </label>
              <div className="flex items-center gap-2">
                <Select value={method} onValueChange={setMethod}>
                  <SelectTrigger
                    aria-label="Repeater HTTP method"
                    size="sm"
                    className="min-h-11 w-28 shrink-0 font-mono sm:min-h-9"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {HTTP_METHODS.map((value) => (
                      <SelectItem key={value} value={value} className="font-mono">
                        {value}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <Input
                  id="repeater-url"
                  aria-label="Request URL"
                  placeholder="https://target.example.com/api/v1/resource"
                  value={url}
                  onChange={(event) => setUrl(event.target.value)}
                  className="min-h-11 flex-1 font-mono text-xs sm:min-h-9"
                />
              </div>
            </div>

            <div className="flex flex-col gap-1.5">
              <label htmlFor="repeater-headers" className="font-medium text-foreground text-xs">
                Request headers
              </label>
              <Textarea
                id="repeater-headers"
                aria-label="Request headers"
                placeholder={"Authorization: Bearer ...\nContent-Type: application/json"}
                value={headersText}
                onChange={(event) => setHeadersText(event.target.value)}
                rows={6}
                className="font-mono text-xs leading-relaxed"
              />
              <p className="text-muted-foreground text-xs">One header per line in Key: Value format.</p>
            </div>

            <div className="flex flex-1 flex-col gap-1.5">
              <label htmlFor="repeater-body" className="font-medium text-foreground text-xs">
                Request body
              </label>
              {seedBodyTruncated ? (
                <p
                  role="note"
                  className="rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-900 text-xs dark:border-amber-400/40 dark:bg-amber-950/40 dark:text-amber-200"
                >
                  Captured request body was truncated at the storage preview limit and the @blob marker was stripped.
                  Supply the complete body before sending.
                </p>
              ) : null}
              <Textarea
                id="repeater-body"
                aria-label="Request body"
                placeholder="Optional raw request body"
                value={body}
                onChange={(event) => setBody(event.target.value)}
                rows={7}
                className="min-h-28 flex-1 font-mono text-xs leading-relaxed"
              />
            </div>

            {replayError ? (
              <Alert variant="destructive" role="alert">
                <AlertDescription>{replayError}</AlertDescription>
              </Alert>
            ) : null}

            <div className="flex flex-wrap items-center justify-between gap-3 border-t pt-4">
              <label htmlFor="repeater-record" className="flex cursor-pointer items-center gap-2 font-medium text-xs">
                <Switch id="repeater-record" checked={record} onCheckedChange={setRecord} />
                Record in traffic log
              </label>
              <Button type="submit" size="sm" className="min-h-11 sm:min-h-9" disabled={!canSend}>
                {sending ? <Spinner data-icon="inline-start" /> : <SendIcon aria-hidden="true" className="size-3.5" />}
                {sending ? "Sending..." : "Send"}
              </Button>
            </div>
          </form>

          <section aria-label="Live response" className="flex min-h-0 flex-col gap-4 bg-muted/20 p-5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h2 className="font-semibold text-sm">Response</h2>
              {canCompareWithOriginal ? (
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  className="min-h-11 sm:min-h-9"
                  onClick={handleCompare}
                >
                  <GitCompareArrowsIcon aria-hidden="true" className="size-3.5" />
                  Compare with original
                </Button>
              ) : null}
            </div>

            {!response && !sending ? (
              <div className="flex flex-1 items-center justify-center rounded-md border border-dashed bg-background p-8 text-center text-muted-foreground text-sm">
                Send a request to inspect the live response headers and body.
              </div>
            ) : null}

            {sending && !response ? (
              <div
                role="status"
                className="flex flex-1 items-center justify-center gap-2 rounded-md border bg-background p-8 text-muted-foreground text-sm"
              >
                <Spinner />
                Waiting for response...
              </div>
            ) : null}

            {response ? (
              <div className="flex min-h-0 flex-1 flex-col gap-3">
                <div className="flex flex-wrap items-center gap-2 rounded-md border bg-background px-3 py-2 text-xs">
                  <Badge variant="secondary" className={cn("font-mono tabular-nums", statusTone(response.status))}>
                    {response.status}
                    {response.status_text ? ` ${response.status_text}` : ""}
                  </Badge>
                  <span className="font-mono text-muted-foreground tabular-nums">{response.duration_ms} ms</span>
                  <span className="font-mono text-muted-foreground tabular-nums">{fmtBytes(response.bytes)}</span>
                  {response.exchange_id ? (
                    <Badge variant="outline" className="font-mono text-[11px]">
                      Logged #{response.exchange_id}
                    </Badge>
                  ) : null}
                  {response.body_truncated ? (
                    <span className="text-amber-700 dark:text-amber-400">Body truncated</span>
                  ) : null}
                </div>

                <div className="flex flex-col gap-1.5">
                  <h3 className="font-semibold text-muted-foreground text-xs">
                    Headers (<span className="tabular-nums">{sortedResponseHeaders.length}</span>)
                  </h3>
                  <div className="max-h-44 overflow-auto rounded-md border bg-background p-2.5 font-mono text-xs">
                    {sortedResponseHeaders.length === 0 ? (
                      <span className="text-muted-foreground">(no response headers)</span>
                    ) : (
                      <dl className="flex flex-col gap-1">
                        {sortedResponseHeaders.map((entry, index) => (
                          // biome-ignore lint/suspicious/noArrayIndexKey: duplicate HTTP response headers (e.g. Set-Cookie) are positional.
                          <div key={`${entry.name}-${index}`} className="break-all">
                            <dt className="inline font-semibold text-primary">{entry.name}:</dt>{" "}
                            <dd className="inline text-foreground">{entry.value}</dd>
                          </div>
                        ))}
                      </dl>
                    )}
                  </div>
                </div>

                <div className="flex min-h-0 flex-1 flex-col gap-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <h3 className="font-semibold text-muted-foreground text-xs">Body</h3>
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      className="min-h-11 sm:min-h-9"
                      disabled={!response.body}
                      onClick={() => void copyResponseBody()}
                    >
                      {copiedBody ? (
                        <CheckIcon aria-hidden="true" className="size-3.5" />
                      ) : (
                        <CopyIcon aria-hidden="true" className="size-3.5" />
                      )}
                      {copiedBody ? "Copied" : "Copy body"}
                    </Button>
                  </div>
                  <pre className="min-h-40 flex-1 overflow-auto whitespace-pre-wrap break-words rounded-md border bg-background p-3 font-mono text-xs leading-relaxed">
                    {response.body || "(empty body)"}
                  </pre>
                </div>
              </div>
            ) : null}
          </section>
        </div>
      </SheetContent>
    </Sheet>
  );
}
