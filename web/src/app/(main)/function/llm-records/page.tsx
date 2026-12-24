// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  CheckIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  CopyIcon,
  RadioIcon,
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
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { LLMRecordItem } from "@/lib/types";
import { cn } from "@/lib/utils";

import { ReadStatus, useResource } from "../tasks/detail/resource";

function fmtTime(ts: string) {
  return new Date(ts).toLocaleString("en-US", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function fmtLatency(ms: number) {
  return ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(1)}s`;
}

function fmtTokens(count: number) {
  return count >= 1000 ? `${(count / 1000).toFixed(1)}k` : String(count);
}

function tryFormatJSON(source: string) {
  try {
    return JSON.stringify(JSON.parse(source), null, 2);
  } catch {
    return source;
  }
}

function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = React.useState(false);
  const timer = React.useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  React.useEffect(
    () => () => {
      clearTimeout(timer.current);
    },
    [],
  );

  const copy = async () => {
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      // Non-secure contexts have no clipboard API; use a hidden textarea.
      const area = document.createElement("textarea");
      area.value = text;
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      try {
        document.execCommand("copy");
      } catch {
        // Stay silent if even execCommand is unavailable.
      }
      document.body.removeChild(area);
    }
    setCopied(true);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setCopied(false), 1500);
  };

  return (
    <Button
      variant="ghost"
      size="icon"
      className="size-5 shrink-0"
      disabled={!text}
      aria-label={copied ? "Copied" : "Copy content"}
      title={copied ? "Copied" : "Copy content"}
      onClick={copy}
    >
      {copied ? <CheckIcon className="size-3 text-emerald-600" /> : <CopyIcon className="size-3" />}
    </Button>
  );
}

const PAGE_SIZES = [25, 50, 100];

export default function LLMRecordsPage() {
  const [page, setPage] = React.useState(0);
  const [size, setSize] = React.useState(50);
  const [session, setSession] = React.useState("");
  const [settledSession, setSettledSession] = React.useState("");
  const [model, setModel] = React.useState("");

  const settings = useResource("recording", async () => Boolean((await api.settings()).llm_record));
  const { data: recording, update: setRecording } = settings;
  const [recordingBusy, setRecordingBusy] = React.useState(false);

  const [selection, setSelection] = React.useState<{ key: string; record: LLMRecordItem } | null>(null);
  const opener = React.useRef<HTMLButtonElement>(null);
  const [rawView, setRawView] = React.useState(false);

  const [pickedTask, setPickedTask] = React.useState("");
  const [deleteOpen, setDeleteOpen] = React.useState(false);
  const [deleting, setDeleting] = React.useState(false);
  const key = JSON.stringify([pickedTask, model, settledSession, page, size]);
  const list = useResource(key, () =>
    api.llmRecords({
      model: model || undefined,
      session: settledSession || undefined,
      task: pickedTask || undefined,
      page,
      size,
    }),
  );
  const records = list.data?.records ?? [];
  const total = list.data?.total ?? 0;
  const index = useResource("llm-tasks", () => api.llmTasks());
  const tasks = index.data?.tasks ?? [];
  const selected = selection?.key === key ? selection.record : null;
  const details = useResource(selected ? String(selected.id) : null, () =>
    selected ? api.llmRecordDetail(selected.id) : Promise.reject(new Error("no record selected")),
  );
  const detail = details.data;

  const hasRaw = Boolean(detail?.raw_request || detail?.raw_response);
  const showRaw = rawView && hasRaw;
  const requestText = showRaw
    ? detail?.raw_request && tryFormatJSON(detail.raw_request)
    : detail?.request_body && tryFormatJSON(detail.request_body);
  const responseText = showRaw ? detail?.raw_response : detail?.response_body && tryFormatJSON(detail.response_body);

  const toggleRecording = async (on: boolean) => {
    setRecordingBusy(true);
    setRecording(on);
    try {
      const settings = await api.setSettings({ llm_record: on });
      setRecording(Boolean(settings.llm_record));
    } catch {
      setRecording(!on);
    } finally {
      setRecordingBusy(false);
    }
  };

  React.useEffect(() => {
    const timer = setTimeout(() => {
      if (settledSession !== session.trim()) {
        setSettledSession(session.trim());
        setPage(0);
        setSelection(null);
      }
    }, 300);
    return () => clearTimeout(timer);
  }, [session, settledSession]);

  const confirmDelete = () => {
    setDeleting(true);
    api
      .llmRecordsDeleteTask(pickedTask)
      .then(() => {
        setDeleteOpen(false);
        setSelection(null);
        setPickedTask("");
        setPage(0);
        index.retry();
      })
      .catch(() => toast.error("Could not delete task conversations."))
      .finally(() => setDeleting(false));
  };

  const totalPages = Math.max(1, Math.ceil(total / size));
  const rangeStart = total === 0 ? 0 : page * size + 1;
  const rangeEnd = page * size + records.length;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <div className="flex items-center justify-between gap-4">
        <div className="flex items-center gap-2">
          <RadioIcon className="h-5 w-5 text-muted-foreground" />
          <h1 className="text-2xl font-semibold tracking-tight">LLM recording</h1>
          {list.data && <Badge variant="secondary">{total}</Badge>}
        </div>
      </div>

      <div className="flex flex-wrap items-end gap-2">
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="llm-session" className="text-xs font-medium">
            Session ID
          </label>{" "}
          <div className="relative max-w-sm flex-1">
            <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              id="llm-session"
              placeholder="Search Session ID..."
              value={session}
              onChange={(event) => setSession(event.target.value)}
              className="h-8 pl-8"
            />
          </div>
        </div>
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="llm-model" className="text-xs font-medium">
            Model
          </label>{" "}
          <Input
            id="llm-model"
            placeholder="Model"
            className="h-8 w-48"
            value={model}
            onChange={(event) => {
              setPage(0);
              setSelection(null);
              setModel(event.target.value);
            }}
          />
        </div>
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="llm-task" className="text-xs font-medium">
            Task
          </label>{" "}
          <Select
            value={pickedTask}
            onValueChange={(value) => {
              setPage(0);
              setSelection(null);
              setPickedTask(value === "all" ? "" : value);
            }}
          >
            <SelectTrigger id="llm-task" size="sm" className="w-56">
              <SelectValue placeholder="Select a task…" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All tasks</SelectItem>
              {index.data && tasks.length === 0 ? (
                <SelectItem value="__none__" disabled>
                  No task records yet
                </SelectItem>
              ) : (
                tasks.map((task) => (
                  <SelectItem key={task.task_id} value={task.task_id}>
                    <span className="font-mono">#{task.task_id}</span>
                    <span className="ml-2 text-muted-foreground"> ({task.count})</span>
                  </SelectItem>
                ))
              )}
            </SelectContent>
          </Select>
        </div>
        <Button
          variant="destructive"
          size="sm"
          className="h-8"
          disabled={!pickedTask || deleting}
          title={pickedTask ? undefined : "Select a task above first"}
          onClick={() => setDeleteOpen(true)}
        >
          <Trash2Icon className="size-3.5" />
          Delete task conversations
        </Button>
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="llm-size" className="text-xs font-medium">
            Rows per page
          </label>{" "}
          <Select
            value={String(size)}
            onValueChange={(value) => {
              setPage(0);
              setSelection(null);
              setSize(Number(value));
            }}
          >
            <SelectTrigger id="llm-size" size="sm" className="w-28">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {PAGE_SIZES.map((value) => (
                <SelectItem key={value} value={String(value)}>
                  {value} / page
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>

        <div className="flex items-center gap-2 rounded-md border px-2.5 py-1">
          <Switch
            id="llm-rec-toggle"
            size="sm"
            checked={recording ?? false}
            onCheckedChange={toggleRecording}
            disabled={recordingBusy || recording === undefined}
          />
          <label
            htmlFor="llm-rec-toggle"
            className={cn(
              "cursor-pointer text-xs font-medium select-none",
              recording ? "text-foreground" : "text-muted-foreground",
            )}
          >
            {recording === undefined ? "Recording status unavailable" : recording ? "Recording" : "Off"}
          </label>
        </div>

        <div className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
          {list.data && (
            <span className="tabular-nums">
              {rangeStart}-{rangeEnd} / {total}
            </span>
          )}
          <Button
            aria-label="Previous LLM record page"
            variant="outline"
            size="icon"
            className="size-8"
            disabled={page <= 0}
            onClick={() => {
              setSelection(null);
              setPage((value) => Math.max(0, value - 1));
            }}
          >
            <ChevronLeftIcon />
          </Button>
          {list.data && (
            <span className="tabular-nums">
              {page + 1} / {totalPages}
            </span>
          )}
          <Button
            aria-label="Next LLM record page"
            variant="outline"
            size="icon"
            className="size-8"
            disabled={page + 1 >= totalPages}
            onClick={() => {
              setSelection(null);
              setPage((value) => Math.min(totalPages - 1, value + 1));
            }}
          >
            <ChevronRightIcon />
          </Button>
        </div>
      </div>

      <ReadStatus resource={settings} label="recording status" />
      <ReadStatus resource={index} label="recorded tasks" />
      <ReadStatus resource={list} label="LLM records" />
      <div className="flex h-[calc(100vh-13rem)] min-h-0 flex-col gap-3">
        <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
          <div className="min-h-0 flex-1 overflow-auto">
            <Table aria-label="LLM call records">
              <TableHeader className="sticky top-0 z-10 bg-card">
                <TableRow>
                  <TableHead className="w-[130px]">Time</TableHead>
                  <TableHead className="w-[60px]">Task</TableHead>
                  <TableHead className="w-[90px]">Worker</TableHead>
                  <TableHead className="w-[100px]">Profile</TableHead>
                  <TableHead className="w-[140px]">Model</TableHead>
                  <TableHead className="w-[70px]">Latency</TableHead>
                  <TableHead className="w-[90px]">Tokens</TableHead>
                  <TableHead className="w-[60px]">Status</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {!list.data ? null : records.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={8} className="py-12 text-center text-sm text-muted-foreground">
                      No LLM call records yet
                    </TableCell>
                  </TableRow>
                ) : (
                  records.map((record) => (
                    <TableRow key={record.id} className={cn(selected?.id === record.id && "bg-accent hover:bg-accent")}>
                      <TableCell className="text-xs text-muted-foreground tabular-nums">{fmtTime(record.ts)}</TableCell>
                      <TableCell className="font-mono text-xs text-muted-foreground">
                        {record.task_id ? `#${record.task_id}` : "-"}
                      </TableCell>
                      <TableCell>
                        <Badge variant="outline" className="font-mono text-xs">
                          {record.worker || "-"}
                        </Badge>
                      </TableCell>
                      <TableCell>
                        <span className="text-xs">{record.profile_name || "-"}</span>
                      </TableCell>
                      <TableCell>
                        <button
                          type="button"
                          className="rounded font-mono text-xs underline-offset-4 hover:underline focus-visible:ring-2"
                          aria-label={`View ${record.model || "LLM"} record #${record.id}`}
                          onClick={(event) => {
                            opener.current = event.currentTarget;
                            setSelection({ key, record });
                          }}
                        >
                          {record.model || `#${record.id}`}
                        </button>
                      </TableCell>
                      <TableCell>
                        <span className={cn("text-xs", record.latency_ms > 30000 && "text-amber-500")}>
                          {fmtLatency(record.latency_ms)}
                        </span>
                      </TableCell>
                      <TableCell>
                        <span className="text-xs">
                          {fmtTokens(record.input_tokens)} / {fmtTokens(record.output_tokens)}
                        </span>
                      </TableCell>
                      <TableCell>
                        {record.status === "ok" ? (
                          <Badge variant="secondary" className="bg-muted text-xs text-status-success-fg">
                            OK
                          </Badge>
                        ) : (
                          <Badge variant="secondary" className="bg-muted text-xs text-status-error-fg">
                            Error
                          </Badge>
                        )}
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>
        </Card>

        {selected ? (
          <Card className="flex h-[42%] min-h-0 flex-col overflow-hidden py-0">
            <div className="flex flex-wrap items-center gap-2 border-b px-3 py-2">
              <Badge variant="outline" className="font-mono text-xs">
                #{selected.id}
              </Badge>
              <Badge variant="outline" className="font-mono text-xs">
                {selected.profile_name || "-"}
              </Badge>
              <Badge variant="outline" className="font-mono text-xs">
                {selected.model || "-"}
              </Badge>
              {selected.task_id ? (
                <Badge variant="outline" className="font-mono text-xs">
                  Task #{selected.task_id}
                </Badge>
              ) : null}
              <span className="text-xs text-muted-foreground">{fmtTime(selected.ts)}</span>
              <span className={cn("text-xs", selected.latency_ms > 30000 && "text-amber-500")}>
                {fmtLatency(selected.latency_ms)}
              </span>
              {selected.status === "ok" ? (
                <Badge variant="secondary" className="bg-muted text-xs text-status-success-fg">
                  OK
                </Badge>
              ) : (
                <Badge variant="secondary" className="bg-muted text-xs text-status-error-fg">
                  Error
                </Badge>
              )}
              <Button
                variant={showRaw ? "secondary" : "ghost"}
                size="sm"
                className="ml-auto h-7 shrink-0 text-xs"
                disabled={!hasRaw}
                aria-pressed={showRaw}
                title={
                  hasRaw
                    ? "View the raw HTTP actually exchanged with the provider"
                    : "This record was captured before the feature launched; no raw data"
                }
                onClick={() => setRawView((value) => !value)}
              >
                Raw
              </Button>
              <Button
                variant="ghost"
                size="icon"
                className="size-7 shrink-0"
                aria-label="Close LLM record"
                onClick={() => {
                  setSelection(null);
                  opener.current?.focus();
                }}
              >
                <XIcon />
              </Button>
            </div>
            <ReadStatus resource={details} label="LLM record details" />
            {detail && (
              <div className="grid min-h-0 flex-1 grid-cols-2 divide-x">
                <div className="flex min-h-0 min-w-0 flex-col">
                  <div className="flex items-center gap-2 border-b py-0.5 pr-1.5 pl-3 text-[11px] font-medium text-muted-foreground">
                    <span>Request{showRaw ? " · raw" : ""}</span>
                    <CopyButton text={requestText || ""} />
                  </div>
                  <div className="min-h-0 flex-1 overflow-auto">
                    <pre className="p-3 font-mono text-xs break-all whitespace-pre-wrap">
                      {requestText || "(empty)"}
                    </pre>
                  </div>
                </div>
                <div className="flex min-h-0 min-w-0 flex-col">
                  <div className="flex items-center gap-2 border-b py-0.5 pr-1.5 pl-3 text-[11px] font-medium text-muted-foreground">
                    <span>Response{showRaw ? " · raw (SSE)" : ""}</span>
                    <CopyButton text={responseText || ""} />
                  </div>
                  <div className="min-h-0 flex-1 overflow-auto">
                    <pre
                      className={cn(
                        "p-3 font-mono text-xs break-all whitespace-pre-wrap",
                        selected.status !== "ok" && "text-red-600 dark:text-red-400",
                      )}
                    >
                      {responseText || "(empty)"}
                    </pre>
                  </div>
                </div>
              </div>
            )}
          </Card>
        ) : null}
      </div>

      <AlertDialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete all LLM conversations for task "{pickedTask}"?</AlertDialogTitle>
            <AlertDialogDescription>
              This will permanently delete all LLM call records for this task (including raw requests/responses). This
              action cannot be undone.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(event) => {
                event.preventDefault();
                confirmDelete();
              }}
              disabled={deleting}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {deleting ? "Deleting…" : "Confirm delete"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
