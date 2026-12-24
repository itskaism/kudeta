// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { useVirtualizer } from "@tanstack/react-virtual";
import {
  ArrowDownWideNarrowIcon,
  ArrowUpNarrowWideIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  DownloadIcon,
  EraserIcon,
  FilterXIcon,
  GitCompareArrowsIcon,
  ListChecksIcon,
  RadioTowerIcon,
  RefreshCwIcon,
  SearchIcon,
  SendIcon,
  Trash2Icon,
  UploadIcon,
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
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { useStoredSortPreference } from "@/lib/sort-preference";
import type { TrafficExchange, TrafficPassiveFinding } from "@/lib/types";
import { cn } from "@/lib/utils";

import { ReadStatus, useResource } from "../tasks/detail/resource";
import { CompareDialog, type CompareIdentityDiff } from "./_components/compare-dialog";
import {
  type ComparableHttpResponse,
  fmtBytes,
  HTTP_METHODS,
  parseRawHttpRequest,
  parseRawHttpResponse,
  statusTone,
} from "./_components/http-utils";
import { PassiveFindingsPanel } from "./_components/passive-findings-panel";
import { type RepeaterSeed, RepeaterSheet } from "./_components/repeater-sheet";

function fmtTime(ts: string) {
  return new Date(ts).toLocaleString("en-US", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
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

const PAGE_SIZES = [25, 50, 100, 200];

// The backend whitelists exactly these names for `sort`.
const SORT_FIELDS = ["ts", "status", "resp_len"] as const;
type SortField = (typeof SORT_FIELDS)[number];

const STATUS_BUCKETS = ["2xx", "3xx", "4xx", "5xx"];
// Calm idle polling intervals; useResource pauses timers while document.hidden is true.
const TRAFFIC_POLL_MS = 15_000;
const HOSTS_POLL_MS = 30_000;
const TRAFFIC_VIRTUALIZE_THRESHOLD = 50;
const TRAFFIC_VIRTUAL_ROW_ESTIMATE = 41;
const TRAFFIC_VIRTUAL_OVERSCAN = 10;

function TrafficExchangeRow({
  exchange,
  checked,
  selected,
  onToggleFlow,
  onSelectExchange,
  rowIndex,
  dataIndex,
  measureRef,
}: {
  exchange: TrafficExchange;
  checked: boolean;
  selected: boolean;
  onToggleFlow: (id: string, checked: boolean) => void;
  onSelectExchange: (exchange: TrafficExchange, trigger: HTMLButtonElement) => void;
  rowIndex?: number;
  dataIndex?: number;
  measureRef?: (node: HTMLTableRowElement | null) => void;
}) {
  return (
    <TableRow
      ref={measureRef}
      data-index={dataIndex}
      aria-rowindex={rowIndex}
      className={cn(selected && "bg-accent hover:bg-accent")}
    >
      <TableCell>
        <Checkbox
          aria-label={`Select traffic ${exchange.id}`}
          checked={checked}
          onCheckedChange={(nextChecked) => onToggleFlow(exchange.id, nextChecked === true)}
        />
      </TableCell>
      <TableCell className="text-xs text-muted-foreground tabular-nums">{fmtTime(exchange.ts)}</TableCell>
      <TableCell className="font-mono text-xs">{exchange.host}</TableCell>
      <TableCell>
        <MethodBadge method={exchange.method} />
      </TableCell>
      <TableCell className="max-w-0 min-w-52">
        <button
          type="button"
          className="block max-w-full cursor-pointer truncate rounded font-mono text-xs underline-offset-4 hover:underline focus-visible:ring-2"
          aria-label={`View ${exchange.method} ${exchange.url} exchange #${exchange.id}`}
          onClick={(event) => onSelectExchange(exchange, event.currentTarget)}
        >
          {exchange.url || exchange.host}
        </button>
      </TableCell>
      <TableCell>
        <span className={cn("font-mono text-xs font-semibold tabular-nums", statusTone(exchange.status))}>
          {exchange.status}
        </span>
      </TableCell>
      <TableCell className="text-xs text-muted-foreground">{exchange.content_type}</TableCell>
      <TableCell className="text-right text-xs tabular-nums">{fmtBytes(exchange.resp_len)}</TableCell>
    </TableRow>
  );
}

// Opt out of React Compiler memoization here because useVirtualizer mutates its
// stable instance across scroll and resize updates.
function VirtualizedTrafficRows({
  exchanges,
  scrollElement,
  viewportHeight,
  selectedFlows,
  selectedId,
  onToggleFlow,
  onSelectExchange,
}: {
  exchanges: TrafficExchange[];
  scrollElement: HTMLElement;
  viewportHeight: number;
  selectedFlows: Set<string>;
  selectedId: string | null;
  onToggleFlow: (id: string, checked: boolean) => void;
  onSelectExchange: (exchange: TrafficExchange, trigger: HTMLButtonElement) => void;
}) {
  "use no memo";

  const virtualizer = useVirtualizer<HTMLElement, HTMLTableRowElement>({
    count: exchanges.length,
    getScrollElement: () => scrollElement,
    estimateSize: () => TRAFFIC_VIRTUAL_ROW_ESTIMATE,
    getItemKey: (index) => exchanges[index]?.id ?? index,
    measureElement: (element, entry, instance) => {
      const boxHeight = entry?.borderBoxSize?.[0]?.blockSize;
      if (boxHeight && boxHeight > 0) return Math.round(boxHeight);
      const rectHeight = element.getBoundingClientRect().height;
      if (rectHeight > 0) return Math.round(rectHeight);
      if (element.offsetHeight > 0) return element.offsetHeight;
      const index = instance.indexFromElement(element);
      const cached = instance.measurementsCache[index]?.size;
      return cached && cached > 0 ? cached : TRAFFIC_VIRTUAL_ROW_ESTIMATE;
    },
    overscan: TRAFFIC_VIRTUAL_OVERSCAN,
    initialRect: { width: scrollElement.clientWidth, height: viewportHeight },
    initialOffset: () => scrollElement.scrollTop,
    useFlushSync: false,
  });

  const virtualRows = virtualizer.getVirtualItems();
  const paddingTop = virtualRows.length > 0 ? virtualRows[0].start : 0;
  const paddingBottom =
    virtualRows.length > 0 ? Math.max(0, virtualizer.getTotalSize() - virtualRows[virtualRows.length - 1].end) : 0;

  return (
    <TableBody data-virtualized="true">
      {paddingTop > 0 ? (
        <tr className="border-0">
          <td colSpan={8} className="p-0" style={{ height: `${paddingTop}px` }} />
        </tr>
      ) : null}
      {virtualRows.map((virtualRow) => {
        const exchange = exchanges[virtualRow.index];
        if (!exchange) return null;
        return (
          <TrafficExchangeRow
            key={exchange.id}
            exchange={exchange}
            checked={selectedFlows.has(exchange.id)}
            selected={selectedId === exchange.id}
            onToggleFlow={onToggleFlow}
            onSelectExchange={onSelectExchange}
            rowIndex={virtualRow.index + 2}
            dataIndex={virtualRow.index}
            measureRef={virtualizer.measureElement}
          />
        );
      })}
      {paddingBottom > 0 ? (
        <tr className="border-0">
          <td colSpan={8} className="p-0" style={{ height: `${paddingBottom}px` }} />
        </tr>
      ) : null}
    </TableBody>
  );
}

type DeleteTarget =
  | { mode: "filter"; host: string }
  | { mode: "selected"; hosts: string[] }
  | { mode: "all"; count: number };

function debounce(setter: (next: string) => void, value: string) {
  const timer = setTimeout(() => setter(value.trim()), 300);
  return () => clearTimeout(timer);
}

type TrafficViewTab = "traffic" | "passive";

interface CompareState {
  open: boolean;
  left: ComparableHttpResponse | null;
  right: ComparableHttpResponse | null;
  identityDiff?: CompareIdentityDiff | null;
  loading: boolean;
  error: string | null;
  pair?: [TrafficExchange, TrafficExchange];
}

export default function TrafficPage() {
  const [activeTab, setActiveTab] = React.useState<TrafficViewTab>("traffic");
  const [selectedFlows, setSelectedFlows] = React.useState<Set<string>>(() => new Set());
  const [linking, setLinking] = React.useState(false);
  const [repeaterOpen, setRepeaterOpen] = React.useState(false);
  const [repeaterSeed, setRepeaterSeed] = React.useState<RepeaterSeed | null>(null);
  const [compareA, setCompareA] = React.useState<TrafficExchange | null>(null);
  const [compareB, setCompareB] = React.useState<TrafficExchange | null>(null);
  const [compareState, setCompareState] = React.useState<CompareState>({
    open: false,
    left: null,
    right: null,
    loading: false,
    error: null,
  });
  const compareRequestId = React.useRef(0);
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

  const opener = React.useRef<HTMLButtonElement>(null);
  const harInputRef = React.useRef<HTMLInputElement>(null);
  const tableScrollRef = React.useRef<HTMLElement>(null);
  const [tableScrollContainer, setTableScrollContainer] = React.useState<{
    element: HTMLElement | null;
    height: number;
  }>({ element: null, height: 0 });
  const [selected, setSelected] = React.useState<TrafficExchange | null>(null);
  const details = useResource(selected ? String(selected.id) : null, () =>
    selected ? api.trafficExchange(selected.id) : Promise.reject(new Error("no exchange selected")),
  );
  const detail = details.data;
  const targets = useResource("traffic-hosts", () => api.trafficHosts(), HOSTS_POLL_MS);
  const hosts = targets.data?.hosts ?? [];
  const [selectedHosts, setSelectedHosts] = React.useState<string[]>([]);
  const [pickerOpen, setPickerOpen] = React.useState(false);
  const [hostCountDirection, setHostCountDirection] = React.useState<"asc" | "desc">("desc");

  const [deleteTarget, setDeleteTarget] = React.useState<DeleteTarget | null>(null);
  const [deleteError, setDeleteError] = React.useState("");
  const [deleting, setDeleting] = React.useState(false);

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

  const filters = {
    body: bodySettled,
    path: pathSettled,
    status: statusFilter,
    respMin: respMinSettled,
    respMax: respMaxSettled,
    sort: sort.field,
    order: sort.direction,
  };
  const list = useResource(
    JSON.stringify([page, size, hostQuery, method, querySettled, filters]),
    () => api.traffic(page, size, hostQuery, method, querySettled, filters),
    TRAFFIC_POLL_MS,
  );
  const traffic = list.data;
  const refreshTraffic = () => {
    list.retry();
    targets.retry();
  };

  const allHostsSelected = hosts.length > 0 && hosts.every((entry) => selectedHosts.includes(entry.host));
  const sortedHosts = React.useMemo(
    () =>
      [...hosts].sort((a, b) => {
        const byCount = hostCountDirection === "asc" ? a.count - b.count : b.count - a.count;
        return byCount || a.host.localeCompare(b.host);
      }),
    [hosts, hostCountDirection],
  );

  const deleteVerb = deleteTarget?.mode === "all" ? "Purge" : "Delete";
  const deleteTitle = deleteTarget
    ? deleteTarget.mode === "all"
      ? "Purge all traffic records?"
      : deleteTarget.mode === "selected"
        ? `Delete all traffic for the ${deleteTarget.hosts.length} selected targets?`
        : "Delete all traffic for this target?"
    : "";

  const requestDelete = (target: DeleteTarget): Promise<{ deleted: number; reclaimed?: number }> => {
    if (target.mode === "all") return api.trafficDeleteAll();
    if (target.mode === "selected") return api.trafficDeleteHosts(target.hosts);
    return api.trafficDeleteHost(target.host);
  };

  const confirmDelete = () => {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    setDeleteError("");
    const target = deleteTarget;
    requestDelete(target)
      .then((result) => {
        setDeleteTarget(null);
        setDeleteError("");
        setSelected(null);
        if (target.mode === "all") {
          setSelectedHosts([]);
          setPickerOpen(false);
          const reclaimed = result.reclaimed ?? 0;
          const freed = reclaimed > 0 ? `, freeing ${fmtBytes(reclaimed)} of storage` : "";
          toast.success(`Purged ${result.deleted} traffic records${freed}`);
        } else if (target.mode === "selected") {
          const removed = new Set(target.hosts);
          setSelectedHosts((previous) => previous.filter((item) => !removed.has(item)));
          setPickerOpen(false);
          toast.success(`Deleted ${result.deleted} traffic records`);
        } else {
          toast.success(`Deleted ${result.deleted} traffic records for ${target.host}`);
        }
        setPage(0);
        if (page === 0) list.retry();
        targets.retry();
      })
      .catch((cause) => {
        // Keep the confirmation open for retry and report all delete failures.
        const detail = cause instanceof Error && cause.message ? cause.message : "Request failed";
        const message = target.mode === "all" ? `Purge failed: ${detail}` : `Delete failed: ${detail}`;
        setDeleteError(message);
        toast.error(message);
      })
      .finally(() => setDeleting(false));
  };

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

  React.useLayoutEffect(() => {
    const element = tableScrollRef.current;
    if (!element) {
      setTableScrollContainer((prev) =>
        prev.element === null && prev.height === 0 ? prev : { element: null, height: 0 },
      );
      return;
    }
    const update = () => {
      const nextHeight = element.clientHeight;
      setTableScrollContainer((prev) =>
        prev.element === element && prev.height === nextHeight ? prev : { element, height: nextHeight },
      );
    };
    update();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(update);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  // Reset the table scroll position when switching pages, page size, or sort order.
  // biome-ignore lint/correctness/useExhaustiveDependencies: explicit pagination and sort triggers.
  React.useEffect(() => {
    if (tableScrollRef.current) tableScrollRef.current.scrollTop = 0;
  }, [page, size, sort]);

  const toggleFlow = React.useCallback((id: string, checked: boolean) => {
    setSelectedFlows((previous) => {
      const next = new Set(previous);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  const selectExchange = React.useCallback((exchange: TrafficExchange, trigger: HTMLButtonElement) => {
    opener.current = trigger;
    setSelected(exchange);
  }, []);

  const inspectPassiveExchange = React.useCallback(
    (finding: TrafficPassiveFinding, trigger: HTMLButtonElement) => {
      opener.current = trigger;
      const existing = exchanges.find((item) => item.id === finding.exchange_id);
      if (existing) {
        setSelected(existing);
        return;
      }
      setSelected({
        id: finding.exchange_id,
        ts: "",
        host: finding.host,
        method: "GET",
        url: finding.sample_url || finding.path_template || "",
        status: 0,
        content_type: "",
        resp_len: 0,
      });
    },
    [exchanges],
  );

  const openBlankRepeater = React.useCallback(() => {
    setRepeaterSeed(hostQuery ? { defaultHost: hostQuery } : null);
    setRepeaterOpen(true);
  }, [hostQuery]);

  const resolvedSelectedRequest = React.useMemo(() => {
    if (!selected || !detail?.req) return null;
    return parseRawHttpRequest(requestWithHost(detail.req, selected), {
      method: selected.method,
      url: selected.url,
      host: selected.host,
    });
  }, [selected, detail]);

  const resolvedSelectedMethod = React.useMemo(() => {
    if (!selected) return "";
    if (selected.status > 0 || !resolvedSelectedRequest) return selected.method;
    return resolvedSelectedRequest.method;
  }, [selected, resolvedSelectedRequest]);

  const resolvedSelectedUrl = React.useMemo(() => {
    if (!selected) return "";
    if (selected.status === 0 && !selected.ts && resolvedSelectedRequest?.url) {
      return resolvedSelectedRequest.url;
    }
    return selected.url;
  }, [selected, resolvedSelectedRequest]);

  const resolvedSelectedStatus = React.useMemo(() => {
    if (!selected) return 0;
    if (selected.status > 0) return selected.status;
    if (!detail?.resp) return 0;
    return parseRawHttpResponse(detail.resp, { label: "" }).status;
  }, [selected, detail]);

  const sendSelectedToRepeater = React.useCallback(() => {
    if (!selected || details.loading) return;
    const isSyntheticPassive = selected.status === 0 && !selected.ts;
    const effectiveExchange =
      isSyntheticPassive && resolvedSelectedRequest
        ? {
            ...selected,
            method: resolvedSelectedRequest.method,
            url: resolvedSelectedRequest.url || selected.url,
            status: resolvedSelectedStatus,
          }
        : selected;
    setRepeaterSeed({
      exchange: effectiveExchange,
      rawRequest: detail ? requestWithHost(detail.req ?? "", effectiveExchange) : "",
      rawResponse: detail?.resp ?? "",
    });
    setRepeaterOpen(true);
  }, [selected, details.loading, resolvedSelectedRequest, resolvedSelectedStatus, detail]);

  const openDirectCompare = React.useCallback((left: ComparableHttpResponse, right: ComparableHttpResponse) => {
    compareRequestId.current += 1;
    setCompareState({ open: true, left, right, loading: false, error: null });
  }, []);

  const openExchangePairCompare = React.useCallback(async (leftEx: TrafficExchange, rightEx: TrafficExchange) => {
    const requestId = ++compareRequestId.current;
    setCompareState({
      open: true,
      left: null,
      right: null,
      loading: true,
      error: null,
      pair: [leftEx, rightEx],
    });
    try {
      const [leftDetail, rightDetail, identityDiff] = await Promise.all([
        api.trafficExchange(leftEx.id),
        api.trafficExchange(rightEx.id),
        typeof api.diffIdentityTraffic === "function"
          ? api.diffIdentityTraffic(leftEx.id, rightEx.id).catch(() => null)
          : Promise.resolve(null),
      ]);
      if (compareRequestId.current !== requestId) return;
      setCompareState({
        open: true,
        left: parseRawHttpResponse(leftDetail.resp ?? "", {
          label: `A (#${leftEx.id})`,
          sublabel: `${leftEx.method} ${leftEx.url}`,
          status: leftEx.status,
          bytes: leftEx.resp_len,
        }),
        right: parseRawHttpResponse(rightDetail.resp ?? "", {
          label: `B (#${rightEx.id})`,
          sublabel: `${rightEx.method} ${rightEx.url}`,
          status: rightEx.status,
          bytes: rightEx.resp_len,
        }),
        identityDiff,
        loading: false,
        error: null,
        pair: [leftEx, rightEx],
      });
    } catch (cause) {
      if (compareRequestId.current !== requestId) return;
      const message = cause instanceof Error && cause.message ? cause.message : "Failed to load responses to compare";
      setCompareState({
        open: true,
        left: null,
        right: null,
        loading: false,
        error: message,
        pair: [leftEx, rightEx],
      });
    }
  }, []);

  const compareSelectedPair = React.useCallback(() => {
    if (selectedFlows.size !== 2) return;
    const ids = [...selectedFlows];
    const first = exchanges.find((item) => item.id === ids[0]);
    const second = exchanges.find((item) => item.id === ids[1]);
    if (!first || !second) {
      toast.error("Select two exchanges on the current page to compare");
      return;
    }
    setCompareA(first);
    setCompareB(second);
    void openExchangePairCompare(first, second);
  }, [selectedFlows, exchanges, openExchangePairCompare]);

  const shouldVirtualize =
    exchanges.length >= TRAFFIC_VIRTUALIZE_THRESHOLD &&
    tableScrollContainer.element !== null &&
    tableScrollContainer.height > 0;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Traffic</h1>
          <p className="text-muted-foreground text-sm">Global recording proxy · all HTTP traffic</p>
        </div>
        <div className="flex flex-wrap items-center gap-3 text-sm">
          {traffic && (
            <>
              <span
                className={cn(
                  "inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-xs font-medium",
                  traffic.enabled
                    ? "bg-muted text-status-success-fg"
                    : "border-transparent bg-muted text-muted-foreground",
                )}
              >
                <RadioTowerIcon aria-hidden="true" className="size-3.5" />
                {traffic.enabled ? "Recording" : "Disabled"}
              </span>
              {traffic.proxy ? <span className="font-mono text-xs text-muted-foreground">{traffic.proxy}</span> : null}
              <span className="text-xs text-muted-foreground">
                <span className="tabular-nums">{traffic.count ?? 0}</span> records
              </span>
            </>
          )}
          {activeTab === "traffic" ? (
            <Button type="button" variant="outline" size="sm" className="min-h-11 sm:min-h-9" onClick={refreshTraffic}>
              <RefreshCwIcon aria-hidden="true" className={cn("size-3.5", list.loading && "animate-spin")} />
              Refresh
            </Button>
          ) : null}
        </div>
      </div>

      <Tabs
        value={activeTab}
        onValueChange={(value) => setActiveTab(value as TrafficViewTab)}
        className="flex min-h-0 flex-1 flex-col gap-4"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <TabsList className="h-auto max-w-full flex-wrap">
            <TabsTrigger value="traffic" className="min-h-11 sm:min-h-9">
              Recorded traffic
            </TabsTrigger>
            <TabsTrigger value="passive" className="min-h-11 sm:min-h-9">
              Passive findings
            </TabsTrigger>
          </TabsList>
          <div className="flex flex-wrap items-center gap-2">
            <input
              ref={harInputRef}
              type="file"
              accept=".har,application/json"
              className="hidden"
              aria-label="Import HAR archive"
              onChange={(event) => {
                const file = event.target.files?.[0];
                event.target.value = "";
                if (!file) return;
                void (async () => {
                  try {
                    const text = await file.text();
                    const res = await api.importTrafficHAR(text);
                    toast.success(
                      `Imported ${res.imported} HAR entries (${res.skipped} skipped, ${res.failed} failed)`,
                    );
                    refreshTraffic();
                  } catch (cause) {
                    toast.error(`HAR import failed: ${(cause as Error).message}`);
                  }
                })();
              }}
            />
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-11 sm:min-h-9"
              onClick={() => harInputRef.current?.click()}
            >
              <UploadIcon aria-hidden="true" className="size-3.5" />
              Import HAR
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-11 sm:min-h-9"
              title="Export HAR 1.2 archive (auth and cookie headers redacted)"
              onClick={() => {
                void (async () => {
                  try {
                    const blob = await api.exportTrafficHAR({
                      host: host.trim() || undefined,
                      limit: 500,
                      redact: true,
                    });
                    const url = URL.createObjectURL(blob);
                    const link = document.createElement("a");
                    link.href = url;
                    link.download = "kudeta-traffic.har";
                    link.click();
                    URL.revokeObjectURL(url);
                    toast.success("Exported HAR 1.2 archive (auth headers redacted)");
                  } catch (cause) {
                    toast.error(`HAR export failed: ${(cause as Error).message}`);
                  }
                })();
              }}
            >
              <DownloadIcon aria-hidden="true" className="size-3.5" />
              Export HAR
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-11 sm:min-h-9"
              onClick={openBlankRepeater}
            >
              <SendIcon aria-hidden="true" className="size-3.5" />
              Repeater
            </Button>
          </div>
        </div>

        <TabsContent value="traffic" className="mt-0 flex min-h-0 flex-1 flex-col gap-4">
          <div className="flex flex-wrap items-center gap-2">
            <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
              <PopoverTrigger asChild>
                <Button variant="outline" size="sm" className="min-h-11 sm:min-h-9">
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
                  <ReadStatus resource={targets} label="traffic hosts" />
                  {targets.data && hosts.length === 0 ? (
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
                      const hostsToDelete = [...selectedHosts];
                      if (hostsToDelete.length === 0) return;
                      setDeleteError("");
                      setDeleteTarget({ mode: "selected", hosts: hostsToDelete });
                      setPickerOpen(false);
                    }}
                  >
                    Delete selected ({selectedHosts.length})
                  </Button>
                </div>
              </PopoverContent>
            </Popover>
            <div className="relative w-48">
              <Input
                aria-label="Traffic host"
                placeholder="host…"
                value={host}
                onChange={(event) => setHost(event.target.value)}
                className="h-8"
              />
            </div>
            <Button
              variant="destructive"
              size="sm"
              className="min-h-11 sm:min-h-9"
              disabled={!hostQuery || deleting}
              title={hostQuery ? undefined : "Select a target on the left or enter a host first"}
              onClick={() => {
                if (!hostQuery) return;
                setDeleteError("");
                setDeleteTarget({ mode: "filter", host: hostQuery });
              }}
            >
              <Trash2Icon className="size-3.5" />
              Delete this target
            </Button>
            {/* Outline, because this button ignores every filter and must not read as
            one more click away from "Delete this target". */}
            <Button
              variant="outline"
              size="sm"
              className="min-h-11 text-destructive hover:bg-destructive/10 hover:text-destructive sm:min-h-9"
              disabled={!traffic?.count || deleting}
              title={
                !traffic
                  ? "Traffic count unavailable"
                  : traffic.count
                    ? "Delete all traffic and compact storage"
                    : "No traffic records yet"
              }
              onClick={() => {
                setDeleteError("");
                setDeleteTarget({ mode: "all", count: traffic?.count ?? 0 });
              }}
            >
              <EraserIcon className="size-3.5" />
              Purge all
            </Button>
            <div className="relative max-w-sm flex-1">
              <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                aria-label="Search traffic"
                placeholder="Search everything (URL / method / type / status…)"
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                className="h-8 pl-8"
              />
            </div>
            <Select value={method} onValueChange={setMethod}>
              <SelectTrigger aria-label="HTTP method" size="sm" className="w-32">
                <SelectValue placeholder="Method" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">All methods</SelectItem>
                {HTTP_METHODS.map((value) => (
                  <SelectItem key={value} value={value}>
                    {value}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Select value={String(size)} onValueChange={(value) => setSize(Number(value))}>
              <SelectTrigger aria-label="Traffic rows per page" size="sm" className="w-28">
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
              {traffic && (
                <span className="tabular-nums">
                  {rangeStart}-{rangeEnd} / {total}
                </span>
              )}
              <Button
                aria-label="Previous traffic page"
                variant="outline"
                size="icon"
                className="min-h-11 min-w-11 sm:min-h-9 sm:min-w-9"
                disabled={page <= 0}
                onClick={() => setPage((value) => Math.max(0, value - 1))}
              >
                <ChevronLeftIcon />
              </Button>
              {traffic && (
                <span className="tabular-nums">
                  {page + 1} / {pageCount}
                </span>
              )}
              <Button
                aria-label="Next traffic page"
                variant="outline"
                size="icon"
                className="min-h-11 min-w-11 sm:min-h-9 sm:min-w-9"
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
                aria-label="Response body"
                placeholder="Response content (body keyword, ≥3 chars)"
                value={body}
                onChange={(event) => setBody(event.target.value)}
                className="h-8"
              />
            </div>
            <div className="relative w-52">
              <Input
                aria-label="URL path"
                placeholder="Path (e.g. /api/user/…)"
                value={path}
                onChange={(event) => setPath(event.target.value)}
                className="h-8"
              />
            </div>
            <Select value={statusFilter} onValueChange={setStatusFilter}>
              <SelectTrigger aria-label="HTTP status" size="sm" className="w-28">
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
            <div className="flex flex-wrap items-center gap-1 text-xs text-muted-foreground">
              <span>Response size</span>
              <Input
                aria-label="Minimum response bytes"
                type="number"
                min={0}
                placeholder="Min (B)"
                value={respMin}
                onChange={(event) => setRespMin(event.target.value)}
                className="h-8 w-24"
              />
              <span>-</span>
              <Input
                aria-label="Maximum response bytes"
                type="number"
                min={0}
                placeholder="Max (B)"
                value={respMax}
                onChange={(event) => setRespMax(event.target.value)}
                className="h-8 w-24"
              />
            </div>
            {hasAdvancedFilter ? (
              <Button variant="ghost" size="sm" className="min-h-11 sm:min-h-9" onClick={resetAdvancedFilters}>
                <FilterXIcon className="size-3.5" />
                Clear filters
              </Button>
            ) : null}
          </div>

          <ReadStatus resource={list} label="traffic records" />
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-sm text-muted-foreground">{selectedFlows.size} flows selected</span>
            <Button
              variant="outline"
              size="sm"
              className="min-h-11 sm:min-h-9"
              disabled={selectedFlows.size === 0}
              onClick={() => setLinking(true)}
            >
              Link to finding
            </Button>
            {selectedFlows.size === 2 ? (
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-11 sm:min-h-9"
                onClick={compareSelectedPair}
              >
                <GitCompareArrowsIcon aria-hidden="true" className="size-3.5" />
                Compare selected (2)
              </Button>
            ) : null}
            {selectedFlows.size > 0 ? (
              <Button
                variant="ghost"
                size="sm"
                className="min-h-11 sm:min-h-9"
                onClick={() => setSelectedFlows(new Set())}
              >
                Clear selection
              </Button>
            ) : null}
            {compareA || compareB ? (
              <div className="ml-auto flex flex-wrap items-center gap-1.5 text-xs">
                <Badge variant="outline" className="font-mono">
                  A: {compareA ? `#${compareA.id}` : "-"}
                </Badge>
                <Badge variant="outline" className="font-mono">
                  B: {compareB ? `#${compareB.id}` : "-"}
                </Badge>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  className="min-h-11 sm:min-h-9"
                  disabled={!compareA || !compareB}
                  onClick={() => {
                    if (compareA && compareB) void openExchangePairCompare(compareA, compareB);
                  }}
                >
                  <GitCompareArrowsIcon aria-hidden="true" className="size-3.5" />
                  Compare
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  className="min-h-11 sm:min-h-9"
                  onClick={() => {
                    setCompareA(null);
                    setCompareB(null);
                  }}
                >
                  Clear compare
                </Button>
              </div>
            ) : null}
          </div>

          <div className="flex h-[calc(100vh-18rem)] min-h-0 flex-col">
            <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
              <section
                ref={tableScrollRef}
                data-slot="traffic-scroll-viewport"
                aria-label="HTTP traffic"
                className="min-h-0 flex-1 overflow-auto"
              >
                <table
                  data-slot="table"
                  className="w-full caption-bottom text-sm"
                  aria-label="HTTP traffic"
                  aria-rowcount={shouldVirtualize ? exchanges.length + 1 : undefined}
                >
                  <TableHeader className="sticky top-0 z-10 bg-card">
                    <TableRow>
                      <TableHead className="w-10">
                        <Checkbox
                          aria-label="Select this page's traffic"
                          checked={
                            exchanges.length > 0 && exchanges.every((exchange) => selectedFlows.has(exchange.id))
                          }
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
                  {shouldVirtualize && tableScrollContainer.element ? (
                    <VirtualizedTrafficRows
                      exchanges={exchanges}
                      scrollElement={tableScrollContainer.element}
                      viewportHeight={tableScrollContainer.height}
                      selectedFlows={selectedFlows}
                      selectedId={selected?.id ?? null}
                      onToggleFlow={toggleFlow}
                      onSelectExchange={selectExchange}
                    />
                  ) : (
                    <TableBody>
                      {exchanges.map((exchange) => (
                        <TrafficExchangeRow
                          key={exchange.id}
                          exchange={exchange}
                          checked={selectedFlows.has(exchange.id)}
                          selected={selected?.id === exchange.id}
                          onToggleFlow={toggleFlow}
                          onSelectExchange={selectExchange}
                        />
                      ))}
                      {traffic && exchanges.length === 0 ? (
                        <TableRow>
                          <TableCell colSpan={8} className="py-12 text-center text-sm text-muted-foreground">
                            No matching traffic.
                          </TableCell>
                        </TableRow>
                      ) : null}
                    </TableBody>
                  )}
                </table>
              </section>
            </Card>
          </div>
        </TabsContent>

        <TabsContent value="passive" className="mt-0 flex min-h-0 flex-1 flex-col">
          {activeTab === "passive" ? (
            <PassiveFindingsPanel
              host={host}
              hostQuery={hostQuery}
              onHostChange={setHost}
              onInspectExchange={inspectPassiveExchange}
            />
          ) : null}
        </TabsContent>
      </Tabs>

      {linking ? (
        <LinkTrafficDialog
          trafficIds={[...selectedFlows]}
          onClose={() => setLinking(false)}
          onBound={() => setSelectedFlows(new Set())}
        />
      ) : null}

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
                <div className="flex items-center gap-2 pr-8">
                  <MethodBadge method={resolvedSelectedMethod || selected.method} />
                  {resolvedSelectedStatus > 0 ? (
                    <Badge
                      variant="secondary"
                      className={cn("font-mono tabular-nums", statusTone(resolvedSelectedStatus))}
                    >
                      {resolvedSelectedStatus}
                    </Badge>
                  ) : null}
                  {selected.ts ? (
                    <span className="ml-auto text-xs text-muted-foreground tabular-nums">{fmtTime(selected.ts)}</span>
                  ) : (
                    <span className="ml-auto font-mono text-xs text-muted-foreground">#{selected.id}</span>
                  )}
                </div>
                <SheetTitle className="break-all font-mono">{selected.host}</SheetTitle>
                <SheetDescription className="break-all font-mono">
                  {resolvedSelectedUrl || selected.url}
                </SheetDescription>
                <div className="flex flex-wrap items-center gap-2 pt-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    className="min-h-11 sm:min-h-9"
                    disabled={details.loading}
                    onClick={sendSelectedToRepeater}
                  >
                    <SendIcon aria-hidden="true" className="size-3.5" />
                    Send to Repeater
                  </Button>
                  <Button
                    type="button"
                    variant={compareA?.id === selected.id ? "default" : "outline"}
                    size="xs"
                    className="min-h-11 sm:min-h-9"
                    aria-pressed={compareA?.id === selected.id}
                    onClick={() => setCompareA(selected)}
                  >
                    {compareA?.id === selected.id ? "A selected" : "Set A"}
                  </Button>
                  <Button
                    type="button"
                    variant={compareB?.id === selected.id ? "default" : "outline"}
                    size="xs"
                    className="min-h-11 sm:min-h-9"
                    aria-pressed={compareB?.id === selected.id}
                    onClick={() => setCompareB(selected)}
                  >
                    {compareB?.id === selected.id ? "B selected" : "Set B"}
                  </Button>
                  {compareA && compareB ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      className="min-h-11 sm:min-h-9"
                      onClick={() => void openExchangePairCompare(compareA, compareB)}
                    >
                      <GitCompareArrowsIcon aria-hidden="true" className="size-3.5" />
                      Compare
                    </Button>
                  ) : null}
                </div>
              </SheetHeader>
              <ReadStatus resource={details} label="HTTP messages" />
              {detail && (
                <Tabs defaultValue="request" className="min-h-0 flex-1 gap-0">
                  <TabsList className="mx-5 mt-4 grid w-auto grid-cols-2">
                    <TabsTrigger value="request">Request</TabsTrigger>
                    <TabsTrigger value="response">Response</TabsTrigger>
                  </TabsList>
                  <TabsContent value="request" className="min-h-0 overflow-auto">
                    <HttpCodeBlock raw={requestWithHost(detail?.req ?? "", selected)} />
                  </TabsContent>
                  <TabsContent value="response" className="min-h-0 overflow-auto">
                    <HttpCodeBlock raw={detail?.resp ?? ""} />
                  </TabsContent>
                </Tabs>
              )}
            </>
          ) : null}
        </SheetContent>
      </Sheet>

      <RepeaterSheet
        open={repeaterOpen}
        seed={repeaterSeed}
        onOpenChange={setRepeaterOpen}
        onCompareWithOriginal={openDirectCompare}
        onRecorded={refreshTraffic}
      />

      <CompareDialog
        open={compareState.open}
        onOpenChange={(open) => setCompareState((current) => ({ ...current, open }))}
        left={compareState.left}
        right={compareState.right}
        identityDiff={compareState.identityDiff}
        loading={compareState.loading}
        error={compareState.error}
        onRetry={
          compareState.pair
            ? () => {
                if (compareState.pair) void openExchangePairCompare(compareState.pair[0], compareState.pair[1]);
              }
            : undefined
        }
      />

      <AlertDialog
        open={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open && !deleting) {
            setDeleteTarget(null);
            setDeleteError("");
          }
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{deleteTitle}</AlertDialogTitle>
            <AlertDialogDescription>
              {deleteTarget?.mode === "all" ? (
                <>
                  This will permanently delete all{" "}
                  <span className="font-semibold tabular-nums">{deleteTarget.count}</span> traffic records (including
                  raw requests/responses), ignoring the current filters. This action cannot be undone. Traffic evidence
                  already bound to findings lives in a separate evidence store and is unaffected.
                  <br />
                  <span className="text-muted-foreground">
                    Purging also compacts storage, returning the index's disk space to the system; traffic recording
                    pauses briefly during this time.
                  </span>
                </>
              ) : null}
              {deleteTarget?.mode === "selected" ? (
                <>
                  This will permanently delete all traffic records for{" "}
                  <span className="font-semibold tabular-nums">{deleteTarget.hosts.length}</span> targets (
                  <span className="font-mono">
                    {deleteTarget.hosts.slice(0, 3).join(", ")}
                    {deleteTarget.hosts.length > 3 ? "…" : ""}
                  </span>
                  ), including raw requests/responses. This action cannot be undone.
                </>
              ) : null}
              {deleteTarget?.mode === "filter" ? (
                <>
                  This will permanently delete all traffic records for hosts containing{" "}
                  <span className="font-mono font-semibold">{deleteTarget.host}</span> (including raw
                  requests/responses). This action cannot be undone.
                </>
              ) : null}
            </AlertDialogDescription>
          </AlertDialogHeader>
          {deleteError ? (
            <p role="alert" className="text-sm text-destructive">
              {deleteError}
            </p>
          ) : null}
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
