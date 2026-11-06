// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ArrowDownWideNarrowIcon,
  ArrowUpNarrowWideIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  EraserIcon,
  FilterXIcon,
  ListChecksIcon,
  Loader2Icon,
  RadioTowerIcon,
  SearchIcon,
  Trash2Icon,
} from "lucide-react";
import { toast } from "sonner";

import { HttpCodeBlock } from "@/components/http-code-block";
import { LinkTrafficDialog } from "@/components/link-traffic-dialog";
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
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { SortableHead } from "@/components/ui/sortable-head";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { useStoredSortPreference } from "@/lib/sort-preference";
import type { TrafficDetail, TrafficExchange, TrafficHost, TrafficResp } from "@/lib/types";
import { cn } from "@/lib/utils";

function fmtTime(ts: string) {
  return new Date(ts).toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function fmtBytes(bytes: number) {
  if (bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  const scale = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  const value = bytes / 1024 ** scale;
  return `${scale === 0 ? value : value.toFixed(1)} ${units[scale]}`;
}

function statusTone(status: number) {
  if (status >= 500) return "text-red-500";
  if (status >= 400) return "text-amber-500";
  if (status >= 300) return "text-blue-500";
  if (status >= 200) return "text-emerald-500";
  return "text-muted-foreground";
}

function MethodBadge({ method }: { method: string }) {
  return <Badge className="shrink-0 font-mono">{method}</Badge>;
}

// net/http keeps Host outside Header, so older rows can lack it. Restore it for
// display only; newly recorded traffic already carries it.
function requestWithHost(raw: string, exchange: TrafficExchange) {
  if (!raw.trim() || /^host\s*:/im.test(raw)) return raw;
  let host = exchange.host;
  try {
    host = new URL(exchange.url).host || host;
  } catch {
    // Relative/legacy URL: keep the indexed host.
  }
  const newline = raw.includes("\r\n") ? "\r\n" : "\n";
  const firstBreak = raw.indexOf(newline);
  if (firstBreak < 0) return `${raw}${newline}Host: ${host}`;
  return `${raw.slice(0, firstBreak + newline.length)}Host: ${host}${newline}${raw.slice(firstBreak + newline.length)}`;
}

const METHODS = ["GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"];
const PAGE_SIZES = [25, 50, 100, 200];

// The backend whitelists exactly these names for `sort`.
const SORT_FIELDS = ["ts", "status", "resp_len"] as const;
type SortField = (typeof SORT_FIELDS)[number];

const STATUS_BUCKETS = ["2xx", "3xx", "4xx", "5xx"];

type DeleteMode = "filter" | "selected" | "all" | null;

function debounce(setter: (next: string) => void, value: string) {
  const timer = setTimeout(() => setter(value.trim()), 300);
  return () => clearTimeout(timer);
}

export default function TrafficPage() {
  const [selectedFlows, setSelectedFlows] = React.useState<Set<string>>(() => new Set());
  const [linking, setLinking] = React.useState(false);
  const [page, setPage] = React.useState(0);
  const [size, setSize] = React.useState(50);
  const [host, setHost] = React.useState("");
  const [hostQuery, setHostQuery] = React.useState("");
  const [query, setQuery] = React.useState("");
  const [querySettled, setQuerySettled] = React.useState("");
  const [method, setMethod] = React.useState("all");

  const [body, setBody] = React.useState("");
  const [bodySettled, setBodySettled] = React.useState("");
  const [path, setPath] = React.useState("");
  const [pathSettled, setPathSettled] = React.useState("");
  const [statusFilter, setStatusFilter] = React.useState("all");
  const [respMin, setRespMin] = React.useState("");
  const [respMinSettled, setRespMinSettled] = React.useState("");
  const [respMax, setRespMax] = React.useState("");
  const [respMaxSettled, setRespMaxSettled] = React.useState("");
  const [sort, setSort] = useStoredSortPreference<SortField>("traffic-sort", SORT_FIELDS, "ts", "desc");

  const [traffic, setTraffic] = React.useState<TrafficResp | null>(null);
  const [selected, setSelected] = React.useState<TrafficExchange | null>(null);
  const [detail, setDetail] = React.useState<TrafficDetail | null>(null);
  const [detailLoading, setDetailLoading] = React.useState(false);

  const [hosts, setHosts] = React.useState<TrafficHost[]>([]);
  const [selectedHosts, setSelectedHosts] = React.useState<string[]>([]);
  const [pickerOpen, setPickerOpen] = React.useState(false);
  const [hostCountDirection, setHostCountDirection] = React.useState<"asc" | "desc">("desc");

  const [deleteMode, setDeleteMode] = React.useState<DeleteMode>(null);
  const [deleting, setDeleting] = React.useState(false);
  const [reloadTick, setReloadTick] = React.useState(0);

  React.useEffect(() => debounce(setHostQuery, host), [host]);
  React.useEffect(() => debounce(setQuerySettled, query), [query]);
  React.useEffect(() => debounce(setBodySettled, body), [body]);
  React.useEffect(() => debounce(setPathSettled, path), [path]);
  React.useEffect(() => debounce(setRespMinSettled, respMin), [respMin]);
  React.useEffect(() => debounce(setRespMaxSettled, respMax), [respMax]);

  const hasAdvancedFilter =
    Boolean(bodySettled || pathSettled || respMinSettled || respMaxSettled) || statusFilter !== "all";

  const resetAdvancedFilters = () => {
    setBody("");
    setBodySettled("");
    setPath("");
    setPathSettled("");
    setStatusFilter("all");
    setRespMin("");
    setRespMinSettled("");
    setRespMax("");
    setRespMaxSettled("");
  };

  // biome-ignore lint/correctness/useExhaustiveDependencies: these filters restart paging.
  React.useEffect(() => {
    setPage(0);
  }, [
    hostQuery,
    querySettled,
    method,
    size,
    bodySettled,
    pathSettled,
    statusFilter,
    respMinSettled,
    respMaxSettled,
    sort,
  ]);

  // Only the newest page auto-refreshes, so paging through history is stable.
  // biome-ignore lint/correctness/useExhaustiveDependencies: reloadTick is the manual refetch trigger.
  React.useEffect(() => {
    let alive = true;
    const load = () => {
      api
        .traffic(page, size, hostQuery, method, querySettled, {
          body: bodySettled,
          path: pathSettled,
          status: statusFilter,
          respMin: respMinSettled,
          respMax: respMaxSettled,
          sort: sort.field,
          order: sort.direction,
        })
        .then((result) => {
          if (alive) setTraffic(result);
        })
        .catch(() => {
          // Keep the last good snapshot during transient failures.
        });
      api
        .trafficHosts()
        .then((result) => {
          if (alive) setHosts(result.hosts ?? []);
        })
        .catch(() => {
          // Keep the last good host list.
        });
    };
    load();
    const timer = setInterval(() => {
      if (page !== 0) return;
      load();
    }, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [
    page,
    size,
    hostQuery,
    method,
    querySettled,
    bodySettled,
    pathSettled,
    statusFilter,
    respMinSettled,
    respMaxSettled,
    sort,
    reloadTick,
  ]);

  const allHostsSelected = hosts.length > 0 && hosts.every((entry) => selectedHosts.includes(entry.host));
  const sortedHosts = React.useMemo(
    () =>
      [...hosts].sort((a, b) => {
        const byCount = hostCountDirection === "asc" ? a.count - b.count : b.count - a.count;
        return byCount || a.host.localeCompare(b.host);
      }),
    [hosts, hostCountDirection],
  );

  const deleteVerb = deleteMode === "all" ? "Purge" : "Delete";
  const deleteTitle = deleteMode
    ? {
        all: "Purge all traffic records?",
        selected: `Delete all traffic for the ${selectedHosts.length} selected targets?`,
        filter: "Delete all traffic for this target?",
      }[deleteMode]
    : "";

  const requestDelete = (mode: Exclude<DeleteMode, null>): Promise<{ deleted: number; reclaimed?: number }> => {
    if (mode === "all") return api.trafficDeleteAll();
    if (mode === "selected") return api.trafficDeleteHosts(selectedHosts);
    return api.trafficDeleteHost(hostQuery);
  };

  const confirmDelete = () => {
    if (!deleteMode) return;
    setDeleting(true);
    const mode = deleteMode;
    requestDelete(mode)
      .then((result) => {
        setDeleteMode(null);
        setSelected(null);
        setDetail(null);
        if (mode !== "filter") {
          setSelectedHosts([]);
          setPickerOpen(false);
        }
        if (mode === "all") {
          const reclaimed = result.reclaimed ?? 0;
          const freed = reclaimed > 0 ? `, freeing ${fmtBytes(reclaimed)} of storage` : "";
          toast.success(`Purged ${result.deleted} traffic records${freed}`);
        }
        setPage(0);
        setReloadTick((value) => value + 1);
      })
      .catch((cause) => {
        // Keep the confirmation open for a retry.
        if (mode === "all") toast.error(`Purge failed: ${(cause as Error).message}`);
      })
      .finally(() => setDeleting(false));
  };

  React.useEffect(() => {
    if (!selected) {
      setDetail(null);
      return;
    }
    let alive = true;
    setDetailLoading(true);
    setDetail(null);
    api
      .trafficExchange(selected.id)
      .then((result) => {
        if (alive) setDetail(result);
      })
      .catch(() => {
        if (alive) setDetail({ req: "(failed to load the messages)", resp: "" });
      })
      .finally(() => {
        if (alive) setDetailLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [selected]);

  const toggleSort = (field: SortField) =>
    setSort((previous) =>
      previous.field === field
        ? { field, direction: previous.direction === "asc" ? "desc" : "asc" }
        : { field, direction: "desc" },
    );

  const exchanges = React.useMemo(() => traffic?.exchanges ?? [], [traffic]);
  const total = traffic?.total ?? exchanges.length;
  const pageCount = Math.max(1, Math.ceil(total / size));
  const rangeStart = total === 0 ? 0 : page * size + 1;
  const rangeEnd = page * size + exchanges.length;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <div className="flex items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">Traffic</h1>
          <p className="text-muted-foreground text-sm">Global recording proxy · all HTTP traffic</p>
        </div>
        <div className="flex items-center gap-4 text-sm">
          <span
            className={cn(
              "inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-xs font-medium",
              traffic?.enabled
                ? "border-emerald-500/20 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                : "border-transparent bg-muted text-muted-foreground",
            )}
          >
            <RadioTowerIcon className="size-3.5" />
            {traffic?.enabled ? "Recording" : "Disabled"}
          </span>
          {traffic?.proxy ? <span className="font-mono text-xs text-muted-foreground">{traffic.proxy}</span> : null}
          <span className="text-xs text-muted-foreground">
            <span className="tabular-nums">{traffic?.count ?? 0}</span> records
          </span>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
          <PopoverTrigger asChild>
            <Button variant="outline" size="sm" className="h-8">
              <ListChecksIcon className="size-3.5" />
              {selectedHosts.length > 0 ? `Select targets (${selectedHosts.length})` : "Select targets…"}
            </Button>
          </PopoverTrigger>
          <PopoverContent
            className="w-[calc(100vw-2rem)] p-0 data-open:animate-none data-closed:animate-none sm:w-80"
            align="start"
            collisionPadding={16}
          >
            <div className="flex items-center justify-between border-b px-3 py-2">
              <span className="text-xs font-medium text-muted-foreground">Batch delete by target</span>
              <div className="flex items-center gap-1">
                {hosts.length > 0 ? (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        onClick={() => setHostCountDirection((current) => (current === "desc" ? "asc" : "desc"))}
                        aria-label={
                          hostCountDirection === "desc"
                            ? "Packet count is currently descending; click to switch to ascending"
                            : "Packet count is currently ascending; click to switch to descending"
                        }
                      >
                        {hostCountDirection === "desc" ? <ArrowDownWideNarrowIcon /> : <ArrowUpNarrowWideIcon />}
                      </Button>
                    </TooltipTrigger>
                    <TooltipContent>
                      By packet count, {hostCountDirection === "desc" ? "descending" : "ascending"}
                    </TooltipContent>
                  </Tooltip>
                ) : null}
                {hosts.length > 0 ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    className="h-6 px-2 text-xs"
                    onClick={() => setSelectedHosts(allHostsSelected ? [] : hosts.map((entry) => entry.host))}
                  >
                    {allHostsSelected ? "Clear all" : "Select all"}
                  </Button>
                ) : null}
              </div>
            </div>
            <div className="max-h-64 overflow-y-auto">
              {hosts.length === 0 ? (
                <div className="px-3 py-6 text-center text-xs text-muted-foreground">No traffic records</div>
              ) : (
                sortedHosts.map((entry, index) => (
                  <label
                    key={entry.host}
                    htmlFor={`traffic-host-${index}`}
                    className="flex cursor-pointer items-center gap-2 px-3 py-1.5 text-xs hover:bg-accent"
                  >
                    <Checkbox
                      id={`traffic-host-${index}`}
                      checked={selectedHosts.includes(entry.host)}
                      onCheckedChange={() =>
                        setSelectedHosts((previous) =>
                          previous.includes(entry.host)
                            ? previous.filter((value) => value !== entry.host)
                            : [...previous, entry.host],
                        )
                      }
                    />
                    <span className="truncate font-mono">{entry.host}</span>
                    <span className="ml-auto shrink-0 tabular-nums text-muted-foreground">{entry.count}</span>
                  </label>
                ))
              )}
            </div>
            <div className="border-t p-2">
              <Button
                variant="destructive"
                size="sm"
                className="w-full"
                disabled={selectedHosts.length === 0}
                onClick={() => {
                  setDeleteMode("selected");
                  setPickerOpen(false);
                }}
              >
                Delete selected ({selectedHosts.length})
              </Button>
            </div>
          </PopoverContent>
        </Popover>
        <div className="relative w-48">
          <Input placeholder="host…" value={host} onChange={(event) => setHost(event.target.value)} className="h-8" />
        </div>
        <Button
          variant="destructive"
          size="sm"
          className="h-8"
          disabled={!hostQuery || deleting}
          title={hostQuery ? undefined : "Select a target on the left or enter a host first"}
          onClick={() => setDeleteMode("filter")}
        >
          <Trash2Icon className="size-3.5" />
          Delete this target
        </Button>
        {/* Outline, because this button ignores every filter and must not read as
            one more click away from "Delete this target". */}
        <Button
          variant="outline"
          size="sm"
          className="h-8 text-destructive hover:bg-destructive/10 hover:text-destructive"
          disabled={!traffic?.count || deleting}
          title={traffic?.count ? "Delete all traffic and compact storage" : "No traffic records yet"}
          onClick={() => setDeleteMode("all")}
        >
          <EraserIcon className="size-3.5" />
          Purge all
        </Button>
        <div className="relative max-w-sm flex-1">
          <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            placeholder="Search everything (URL / method / type / status…)"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            className="h-8 pl-8"
          />
        </div>
        <Select value={method} onValueChange={setMethod}>
          <SelectTrigger size="sm" className="w-32">
            <SelectValue placeholder="Method" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All methods</SelectItem>
            {METHODS.map((value) => (
              <SelectItem key={value} value={value}>
                {value}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={String(size)} onValueChange={(value) => setSize(Number(value))}>
          <SelectTrigger size="sm" className="w-28">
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

        <div className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
          <span className="tabular-nums">
            {rangeStart}–{rangeEnd} / {total}
          </span>
          <Button
            variant="outline"
            size="icon"
            className="size-8"
            disabled={page <= 0}
            onClick={() => setPage((value) => Math.max(0, value - 1))}
          >
            <ChevronLeftIcon />
          </Button>
          <span className="tabular-nums">
            {page + 1} / {pageCount}
          </span>
          <Button
            variant="outline"
            size="icon"
            className="size-8"
            disabled={page + 1 >= pageCount}
            onClick={() => setPage((value) => Math.min(pageCount - 1, value + 1))}
          >
            <ChevronRightIcon />
          </Button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2 rounded-md border bg-muted/30 px-2 py-1.5">
        <span className="pl-1 text-xs font-medium text-muted-foreground">Advanced filters</span>
        <div className="relative w-56">
          <Input
            placeholder="Response content (body keyword, ≥3 chars)"
            value={body}
            onChange={(event) => setBody(event.target.value)}
            className="h-8"
          />
        </div>
        <div className="relative w-52">
          <Input
            placeholder="Path (e.g. /api/user/…)"
            value={path}
            onChange={(event) => setPath(event.target.value)}
            className="h-8"
          />
        </div>
        <Select value={statusFilter} onValueChange={setStatusFilter}>
          <SelectTrigger size="sm" className="w-28">
            <SelectValue placeholder="Status" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All statuses</SelectItem>
            {STATUS_BUCKETS.map((bucket) => (
              <SelectItem key={bucket} value={bucket}>
                {bucket}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <div className="flex items-center gap-1 text-xs text-muted-foreground">
          <span>Response size</span>
          <Input
            type="number"
            min={0}
            placeholder="Min (B)"
            value={respMin}
            onChange={(event) => setRespMin(event.target.value)}
            className="h-8 w-24"
          />
          <span>–</span>
          <Input
            type="number"
            min={0}
            placeholder="Max (B)"
            value={respMax}
            onChange={(event) => setRespMax(event.target.value)}
            className="h-8 w-24"
          />
        </div>
        {hasAdvancedFilter ? (
          <Button variant="ghost" size="sm" className="h-8" onClick={resetAdvancedFilters}>
            <FilterXIcon className="size-3.5" />
            Clear filters
          </Button>
        ) : null}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <span className="text-sm text-muted-foreground">{selectedFlows.size} flows selected</span>
        <Button variant="outline" size="sm" disabled={selectedFlows.size === 0} onClick={() => setLinking(true)}>
          Link to finding
        </Button>
        {selectedFlows.size > 0 ? (
          <Button variant="ghost" size="sm" onClick={() => setSelectedFlows(new Set())}>
            Clear selection
          </Button>
        ) : null}
      </div>

      <div className="flex h-[calc(100vh-15rem)] min-h-0 flex-col">
        <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
          <div className="min-h-0 flex-1 overflow-auto">
            <Table>
              <TableHeader className="sticky top-0 z-10 bg-card">
                <TableRow>
                  <TableHead className="w-10">
                    <Checkbox
                      aria-label="Select this page's traffic"
                      checked={exchanges.length > 0 && exchanges.every((exchange) => selectedFlows.has(exchange.id))}
                      onCheckedChange={(checked) =>
                        setSelectedFlows((previous) => {
                          const next = new Set(previous);
                          for (const exchange of exchanges) {
                            if (checked === true) next.add(exchange.id);
                            else next.delete(exchange.id);
                          }
                          return next;
                        })
                      }
                    />
                  </TableHead>
                  <SortableHead
                    field="ts"
                    label="Time"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-36"
                  />
                  <TableHead className="w-44">host</TableHead>
                  <TableHead className="w-20">Method</TableHead>
                  <TableHead>URL</TableHead>
                  <SortableHead
                    field="status"
                    label="Status"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-20"
                  />
                  <TableHead className="w-36">content-type</TableHead>
                  <SortableHead
                    field="resp_len"
                    label="Response size"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    align="right"
                    className="w-24 text-right"
                  />
                </TableRow>
              </TableHeader>
              <TableBody>
                {exchanges.map((exchange) => (
                  <TableRow
                    key={exchange.id}
                    className={cn("cursor-pointer", selected?.id === exchange.id && "bg-accent hover:bg-accent")}
                    onClick={() => setSelected(exchange)}
                  >
                    <TableCell>
                      <Checkbox
                        aria-label={`Select traffic ${exchange.id}`}
                        checked={selectedFlows.has(exchange.id)}
                        onClick={(event) => event.stopPropagation()}
                        onCheckedChange={(checked) =>
                          setSelectedFlows((previous) => {
                            const next = new Set(previous);
                            if (checked === true) next.add(exchange.id);
                            else next.delete(exchange.id);
                            return next;
                          })
                        }
                      />
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground tabular-nums">{fmtTime(exchange.ts)}</TableCell>
                    <TableCell className="font-mono text-xs">{exchange.host}</TableCell>
                    <TableCell>
                      <MethodBadge method={exchange.method} />
                    </TableCell>
                    <TableCell className="max-w-0">
                      <span className="block truncate font-mono text-xs">{exchange.url}</span>
                    </TableCell>
                    <TableCell>
                      <span className={cn("font-mono text-xs font-semibold tabular-nums", statusTone(exchange.status))}>
                        {exchange.status}
                      </span>
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground">{exchange.content_type}</TableCell>
                    <TableCell className="text-right text-xs tabular-nums">{fmtBytes(exchange.resp_len)}</TableCell>
                  </TableRow>
                ))}
                {exchanges.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={8} className="py-12 text-center text-sm text-muted-foreground">
                      {traffic === null ? "Loading…" : "No matching traffic."}
                    </TableCell>
                  </TableRow>
                ) : null}
              </TableBody>
            </Table>
          </div>
        </Card>
      </div>

      {linking ? (
        <LinkTrafficDialog
          trafficIds={[...selectedFlows]}
          onClose={() => setLinking(false)}
          onBound={() => setSelectedFlows(new Set())}
        />
      ) : null}

      <Sheet open={selected !== null} onOpenChange={(open) => !open && setSelected(null)}>
        <SheetContent className="w-full! max-w-none! gap-0 p-0 sm:w-[48rem]! sm:max-w-[48rem]!">
          {selected ? (
            <>
              <SheetHeader className="border-b px-5 py-4">
                <div className="flex items-center gap-2 pr-8">
                  <MethodBadge method={selected.method} />
                  <Badge variant="secondary" className={cn("font-mono tabular-nums", statusTone(selected.status))}>
                    {selected.status}
                  </Badge>
                  <span className="ml-auto text-xs text-muted-foreground tabular-nums">{fmtTime(selected.ts)}</span>
                </div>
                <SheetTitle className="break-all font-mono">{selected.host}</SheetTitle>
                <SheetDescription className="break-all font-mono">{selected.url}</SheetDescription>
              </SheetHeader>
              <Tabs defaultValue="request" className="min-h-0 flex-1 gap-0">
                <TabsList className="mx-5 mt-4 grid w-auto grid-cols-2">
                  <TabsTrigger value="request">Request</TabsTrigger>
                  <TabsTrigger value="response">Response</TabsTrigger>
                </TabsList>
                <TabsContent value="request" className="min-h-0 overflow-auto">
                  {detailLoading ? (
                    <div className="flex items-center gap-2 p-5 text-xs text-muted-foreground">
                      <Loader2Icon className="size-3.5 animate-spin" />
                      Loading messages…
                    </div>
                  ) : (
                    <HttpCodeBlock raw={requestWithHost(detail?.req ?? "", selected)} />
                  )}
                </TabsContent>
                <TabsContent value="response" className="min-h-0 overflow-auto">
                  {detailLoading ? (
                    <div className="flex items-center gap-2 p-5 text-xs text-muted-foreground">
                      <Loader2Icon className="size-3.5 animate-spin" />
                      Loading messages…
                    </div>
                  ) : (
                    <HttpCodeBlock raw={detail?.resp ?? ""} />
                  )}
                </TabsContent>
              </Tabs>
            </>
          ) : null}
        </SheetContent>
      </Sheet>

      <AlertDialog
        open={deleteMode !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteMode(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{deleteTitle}</AlertDialogTitle>
            <AlertDialogDescription>
              {deleteMode === "all" ? (
                <>
                  This will permanently delete all{" "}
                  <span className="font-semibold tabular-nums">{traffic?.count ?? 0}</span> traffic records (including
                  raw requests/responses), ignoring the current filters. This action cannot be undone. Traffic evidence
                  already bound to findings lives in a separate evidence store and is unaffected.
                  <br />
                  <span className="text-muted-foreground">
                    Purging also compacts storage, returning the index's disk space to the system; traffic recording
                    pauses briefly during this time.
                  </span>
                </>
              ) : null}
              {deleteMode === "selected" ? (
                <>
                  This will permanently delete all traffic records for{" "}
                  <span className="font-semibold tabular-nums">{selectedHosts.length}</span> targets (
                  <span className="font-mono">
                    {selectedHosts.slice(0, 3).join(", ")}
                    {selectedHosts.length > 3 ? "…" : ""}
                  </span>
                  ), including raw requests/responses. This action cannot be undone.
                </>
              ) : null}
              {deleteMode === "filter" ? (
                <>
                  This will permanently delete all traffic records for hosts containing{" "}
                  <span className="font-mono font-semibold">{hostQuery}</span> (including raw requests/responses). This
                  action cannot be undone.
                </>
              ) : null}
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
              {deleting ? `${deleteVerb}…` : `Confirm ${deleteVerb}`}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
