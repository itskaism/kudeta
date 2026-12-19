// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { BarChart3Icon, ChevronLeftIcon, ChevronRightIcon, SearchIcon, TerminalIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { CommandRecord } from "@/lib/types";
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

// Bash tool inputs arrive as {"command": "..."}; show the command itself and
// pretty-print structured arguments for every other tool.
function toolInput(raw: string): string {
  try {
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed.command === "string") return parsed.command;
    return JSON.stringify(parsed, null, 2);
  } catch {
    // Not JSON.
  }
  return raw;
}

function truncate(value: string, maxLength: number) {
  const firstLine = value.split("\n")[0];
  if (firstLine.length <= maxLength) return firstLine;
  return firstLine.slice(0, maxLength) + "…";
}

const PAGE_SIZES = [25, 50, 100];
const PREVIEW_LENGTH = 80;

export default function CommandsPage() {
  const [page, setPage] = React.useState(0);
  const [size, setSize] = React.useState(50);
  const [query, setQuery] = React.useState("");
  const [settledQuery, setSettledQuery] = React.useState("");
  const [taskFilter, setTaskFilter] = React.useState("");

  const [statsOpen, setStatsOpen] = React.useState(false);
  const opener = React.useRef<HTMLButtonElement>(null);

  const [selected, setSelected] = React.useState<CommandRecord | null>(null);

  React.useEffect(() => {
    const timer = setTimeout(() => {
      if (settledQuery !== query.trim()) {
        setSettledQuery(query.trim());
        setPage(0);
      }
    }, 300);
    return () => clearTimeout(timer);
  }, [query, settledQuery]);

  const filters = { task: taskFilter || undefined, q: settledQuery || undefined };
  const list = useResource(JSON.stringify([filters, page, size]), () => api.commands({ ...filters, page, size }));
  const commands = list.data?.commands ?? [];
  const total = list.data?.total ?? 0;
  const usage = useResource(statsOpen ? JSON.stringify(filters) : null, () => api.commandStats(filters));
  const stats = usage.data?.stats ?? [];

  const statsTotal = stats.reduce((sum, stat) => sum + stat.total, 0);
  const statsErrors = stats.reduce((sum, stat) => sum + stat.errors, 0);
  const statsMax = stats.reduce((max, stat) => Math.max(max, stat.total), 0);
  const totalPages = Math.max(1, Math.ceil(total / size));
  const rangeStart = total === 0 ? 0 : page * size + 1;
  const rangeEnd = page * size + commands.length;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <div className="flex items-center justify-between gap-4">
        <div className="flex items-center gap-2">
          <TerminalIcon className="h-5 w-5 text-muted-foreground" />
          <h1 className="text-2xl font-semibold tracking-tight">Tool executions</h1>
          {list.data && <Badge variant="secondary">{total}</Badge>}
        </div>
      </div>

      <div className="flex flex-wrap items-end gap-2">
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="command-search" className="text-xs font-medium">
            Tool or arguments
          </label>{" "}
          <div className="relative max-w-sm flex-1">
            <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              id="command-search"
              placeholder="Search tools / arguments..."
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              className="h-8 pl-8"
            />
          </div>
        </div>
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="command-task" className="text-xs font-medium">
            Task ID
          </label>{" "}
          <Input
            id="command-task"
            placeholder="Task ID"
            className="h-8 w-28"
            value={taskFilter}
            onChange={(event) => {
              setPage(0);
              setTaskFilter(event.target.value.replace(/\D/g, ""));
            }}
          />
        </div>
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor="command-size" className="text-xs font-medium">
            Rows per page
          </label>{" "}
          <Select
            value={String(size)}
            onValueChange={(value) => {
              setPage(0);
              setSize(Number(value));
            }}
          >
            <SelectTrigger id="command-size" size="sm" className="w-28">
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

        <Button variant="outline" size="sm" className="h-8" onClick={() => setStatsOpen(true)}>
          <BarChart3Icon className="size-4" />
          Stats
        </Button>

        <div className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
          {list.data && (
            <span className="tabular-nums">
              {rangeStart}-{rangeEnd} / {total}
            </span>
          )}
          <Button
            aria-label="Previous execution page"
            variant="outline"
            size="icon"
            className="size-8"
            disabled={page <= 0}
            onClick={() => setPage((value) => Math.max(0, value - 1))}
          >
            <ChevronLeftIcon />
          </Button>
          {list.data && (
            <span className="tabular-nums">
              {page + 1} / {totalPages}
            </span>
          )}
          <Button
            aria-label="Next execution page"
            variant="outline"
            size="icon"
            className="size-8"
            disabled={page + 1 >= totalPages}
            onClick={() => setPage((value) => Math.min(totalPages - 1, value + 1))}
          >
            <ChevronRightIcon />
          </Button>
        </div>
      </div>

      <ReadStatus resource={list} label="tool executions" />
      <div className="flex h-[calc(100vh-13rem)] min-h-0 flex-col">
        <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
          <div className="min-h-0 flex-1 overflow-auto">
            <Table aria-label="Tool executions">
              <TableHeader className="sticky top-0 z-10 bg-card">
                <TableRow>
                  <TableHead className="w-[130px]">Time</TableHead>
                  <TableHead className="w-[60px]">Task</TableHead>
                  <TableHead className="w-[90px]">Worker</TableHead>
                  <TableHead className="w-[110px]">Tool</TableHead>
                  <TableHead>Input</TableHead>
                  <TableHead className="w-[60px]">Status</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {!list.data ? null : commands.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={6} className="py-12 text-center text-sm text-muted-foreground">
                      No tool execution records yet
                    </TableCell>
                  </TableRow>
                ) : (
                  commands.map((command) => (
                    <TableRow
                      key={command.id}
                      className={cn(selected?.id === command.id && "bg-accent hover:bg-accent")}
                    >
                      <TableCell className="text-xs text-muted-foreground tabular-nums">
                        {fmtTime(command.created_at)}
                      </TableCell>
                      <TableCell className="font-mono text-xs text-muted-foreground">
                        #{command.exploration_id}
                      </TableCell>
                      <TableCell>
                        <Badge variant="outline" className="font-mono text-xs">
                          {command.worker || "-"}
                        </Badge>
                      </TableCell>
                      <TableCell>
                        <button
                          type="button"
                          className="rounded hover:underline focus-visible:ring-2"
                          aria-label={`View ${command.tool || "tool"} execution #${command.id}`}
                          onClick={(event) => {
                            opener.current = event.currentTarget;
                            setSelected(command);
                          }}
                        >
                          {" "}
                          <Badge variant="secondary" className="font-mono text-xs">
                            {command.tool || "-"}
                          </Badge>
                        </button>
                      </TableCell>
                      <TableCell className="max-w-0">
                        <code className="block truncate font-mono text-xs">
                          {truncate(toolInput(command.command), PREVIEW_LENGTH)}
                        </code>
                      </TableCell>
                      <TableCell>
                        {command.is_error ? (
                          <Badge variant="secondary" className="bg-muted text-xs text-status-error-fg">
                            Failed
                          </Badge>
                        ) : (
                          <Badge variant="secondary" className="bg-muted text-xs text-status-success-fg">
                            Success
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
      </div>

      <Dialog open={statsOpen} onOpenChange={setStatsOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>Tool call stats</DialogTitle>
            <DialogDescription>
              {taskFilter || settledQuery ? "All records under the current filters" : "All tool execution records"}
              {stats.length > 0 ? (
                <>
                  {" · "}
                  <span className="tabular-nums">{stats.length}</span> tools ·{" "}
                  <span className="tabular-nums">{statsTotal}</span> calls
                  {statsErrors > 0 ? (
                    <>
                      {" · Failed "}
                      <span className="tabular-nums text-red-600 dark:text-red-400">{statsErrors}</span>
                    </>
                  ) : null}
                </>
              ) : null}
            </DialogDescription>
          </DialogHeader>

          <ReadStatus resource={usage} label="tool statistics" />
          {!usage.data ? null : stats.length === 0 ? (
            <div className="py-10 text-center text-sm text-muted-foreground">No stats data</div>
          ) : (
            <div className="-mr-2 max-h-[55vh] space-y-1 overflow-auto pr-2">
              {stats.map((stat) => (
                <div key={stat.tool} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-3 rounded-md p-2">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <span className="truncate font-mono text-xs font-medium">{stat.tool}</span>
                      {stat.errors > 0 ? (
                        <span className="text-[11px] tabular-nums text-red-600 dark:text-red-400">
                          Failed {stat.errors}
                        </span>
                      ) : null}
                    </div>
                    <div className="mt-1.5 h-1.5 overflow-hidden rounded-full bg-muted">
                      <div
                        className="h-full rounded-full bg-primary"
                        style={{ width: `${statsMax > 0 ? (stat.total / statsMax) * 100 : 0}%` }}
                      />
                    </div>
                  </div>
                  <div className="text-right">
                    <div className="text-xs font-semibold tabular-nums">{stat.total}</div>
                    <div className="text-[11px] tabular-nums text-muted-foreground">
                      {statsTotal > 0 ? ((stat.total / statsTotal) * 100).toFixed(1) : "0.0"}%
                    </div>
                  </div>
                </div>
              ))}
            </div>
          )}
        </DialogContent>
      </Dialog>

      <Sheet open={selected !== null} onOpenChange={(open) => !open && setSelected(null)}>
        <SheetContent
          className="w-full! gap-0 p-0 sm:max-w-3xl!"
          onCloseAutoFocus={(event) => {
            if (opener.current?.isConnected) {
              event.preventDefault();
              opener.current.focus();
            }
          }}
        >
          {selected ? (
            <>
              <SheetHeader className="border-b px-5 py-4">
                <SheetTitle className="pr-8">Tool execution details</SheetTitle>
                <SheetDescription>{fmtTime(selected.created_at)}</SheetDescription>
                <div className="flex flex-wrap items-center gap-2 pt-2">
                  <Badge variant="outline" className="font-mono text-xs">
                    #{selected.exploration_id}
                  </Badge>
                  <Badge variant="outline" className="font-mono text-xs">
                    {selected.worker || "-"}
                  </Badge>
                  <Badge variant="secondary" className="font-mono text-xs">
                    {selected.tool || "-"}
                  </Badge>
                  {selected.is_error ? (
                    <Badge variant="secondary" className="bg-muted text-xs text-status-error-fg">
                      Failed
                    </Badge>
                  ) : (
                    <Badge variant="secondary" className="bg-muted text-xs text-status-success-fg">
                      Success
                    </Badge>
                  )}
                </div>
              </SheetHeader>
              <div className="grid min-h-0 flex-1 grid-rows-2 divide-y">
                <div className="flex min-h-0 min-w-0 flex-col">
                  <div className="border-b px-5 py-2 text-xs font-medium text-muted-foreground">Input</div>
                  <div className="min-h-0 flex-1 overflow-auto">
                    <pre className="p-5 font-mono text-xs break-all whitespace-pre-wrap">
                      {toolInput(selected.command)}
                    </pre>
                  </div>
                </div>
                <div className="flex min-h-0 min-w-0 flex-col">
                  <div className="border-b px-5 py-2 text-xs font-medium text-muted-foreground">Output</div>
                  <div className="min-h-0 flex-1 overflow-auto">
                    <pre
                      className={cn(
                        "p-5 font-mono text-xs break-all whitespace-pre-wrap",
                        selected.is_error && "text-red-600 dark:text-red-400",
                      )}
                    >
                      {selected.output || "(empty)"}
                    </pre>
                  </div>
                </div>
              </div>
            </>
          ) : null}
        </SheetContent>
      </Sheet>
    </div>
  );
}
