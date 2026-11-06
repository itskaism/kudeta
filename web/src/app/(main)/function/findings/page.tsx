// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";

import {
  ArrowUpRightIcon,
  BugIcon,
  ChevronRightIcon,
  ClockIcon,
  DownloadIcon,
  InfoIcon,
  SearchIcon,
  ShieldAlertIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { toast } from "sonner";

import { FindingRetestDialog } from "@/components/finding-retest-dialog";
import { StatusBadge } from "@/components/status-badge";
import { TablePagination } from "@/components/table-pagination";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { api } from "@/lib/api";
import { getLocalStorageValue, setLocalStorageValue } from "@/lib/local-storage.client";
import { statusMeta } from "@/lib/status";
import type {
  ActiveFindingRetest,
  Finding,
  FindingAssetNode,
  FindingGroup,
  FindingStats,
  FindingStatus,
  Severity,
} from "@/lib/types";
import { cn } from "@/lib/utils";

import { AssetTree, assetPathOf } from "./_components/asset-tree";
import {
  FINDING_STATUSES,
  type FindingEdit,
  type FindingReport,
  FindingsTable,
  findingRowKey,
  fmtTime,
  isSameFinding,
  SEVERITIES,
  UNASSIGNED_TASK,
} from "./_components/findings-table";

const PREFERENCE_KEY = "kudeta_finding_list_preferences";

type FindingView = "flat" | "grouped" | "asset";
const VIEWS: FindingView[] = ["flat", "grouped", "asset"];

interface AssetTreeState {
  nodes: FindingAssetNode[];
  findingTotal: number;
  truncated: boolean;
  droppedKinds: string[];
  loaded: boolean;
  loading: boolean;
}

const EMPTY_TREE: AssetTreeState = {
  nodes: [],
  findingTotal: 0,
  truncated: false,
  droppedKinds: [],
  loaded: false,
  loading: false,
};

interface GroupFindingsState {
  items: Finding[];
  total: number;
  page: number;
  pageSize: number;
  loaded: boolean;
  loading: boolean;
}

interface FlatFindingsState {
  items: Finding[];
  total: number;
  loaded: boolean;
  loading: boolean;
}

const EMPTY_FLAT: FlatFindingsState = { items: [], total: 0, loaded: false, loading: false };

const EMPTY_STATS: FindingStats = {
  total: 0,
  pending: 0,
  critical: 0,
  high: 0,
  medium: 0,
  low: 0,
  vulnclasses: [],
  tasks: [],
};

function groupKey(group: FindingGroup) {
  return group.task_id === null ? UNASSIGNED_TASK : String(group.task_id);
}

export default function FindingsPage() {
  const [view, setView] = React.useState<FindingView>("flat");
  const [severity, setSeverity] = React.useState<"all" | Severity>("all");
  const [status, setStatus] = React.useState<"all" | FindingStatus>("all");
  const [vulnclass, setVulnclass] = React.useState("all");
  const [task, setTask] = React.useState("all");
  const [sort, setSort] = React.useState<"severity" | "time">("severity");
  const [search, setSearch] = React.useState("");
  const [query, setQuery] = React.useState("");
  const [expanded, setExpanded] = React.useState<string | null>(null);
  const [flat, setFlat] = React.useState<FlatFindingsState>(EMPTY_FLAT);
  const [flatPage, setFlatPage] = React.useState(1);
  const [flatPageSize, setFlatPageSize] = React.useState(20);
  const [assetTree, setAssetTree] = React.useState<AssetTreeState>(EMPTY_TREE);
  const [assetScope, setAssetScope] = React.useState<string | null>(null);
  const [groups, setGroups] = React.useState<FindingGroup[]>([]);
  const [groupTotal, setGroupTotal] = React.useState(0);
  const [expandedGroups, setExpandedGroups] = React.useState<Set<string>>(() => new Set());
  const [groupFindings, setGroupFindings] = React.useState<Record<string, GroupFindingsState>>({});
  const [total, setTotal] = React.useState(0);
  const [stats, setStats] = React.useState<FindingStats>(EMPTY_STATS);
  const [statsLoaded, setStatsLoaded] = React.useState(false);
  const [hydrated, setHydrated] = React.useState(false);
  const [page, setPage] = React.useState(1);
  const [pageSize, setPageSize] = React.useState(10);
  const [deepenFinding, setDeepenFinding] = React.useState<Finding | null>(null);
  const [retestFinding, setRetestFinding] = React.useState<Finding | null>(null);
  const [activeRetests, setActiveRetests] = React.useState<Record<string, ActiveFindingRetest>>({});
  const retestFingerprint = Object.values(activeRetests)
    .map((item) => item.id)
    .join(",");
  const retestVersion = React.useRef(0);
  const [deepenDescription, setDeepenDescription] = React.useState("");
  const [deepening, setDeepening] = React.useState(false);

  const filterFingerprint = JSON.stringify([severity, status, vulnclass, task, sort, query]);
  const liveFingerprint = React.useRef(filterFingerprint);
  liveFingerprint.current = filterFingerprint;

  // Active retests come from one light poll, not from every row.
  React.useEffect(() => {
    let disposed = false;
    let failed = false;
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      const version = retestVersion.current;
      try {
        const rows = await api.activeFindingRetests();
        if (disposed || version !== retestVersion.current) return;
        setActiveRetests(Object.fromEntries(rows.map((item) => [item.finding_id, item])));
        failed = false;
      } catch (cause) {
        if (!disposed && !failed) toast.error(`Failed to load retest status: ${(cause as Error).message}`);
        failed = true;
      } finally {
        if (!disposed) timer = setTimeout(() => void poll(), 3000);
      }
    }
    void poll();
    return () => {
      disposed = true;
      clearTimeout(timer);
    };
  }, []);

  React.useEffect(() => {
    const raw = getLocalStorageValue(PREFERENCE_KEY);
    if (raw) {
      try {
        const parsed = JSON.parse(raw) as Record<string, unknown>;
        if (VIEWS.includes(parsed.view as FindingView)) setView(parsed.view as FindingView);
        if (parsed.severity === "all" || SEVERITIES.includes(parsed.severity as Severity)) {
          setSeverity(parsed.severity as "all" | Severity);
        }
        if (parsed.status === "all" || FINDING_STATUSES.includes(parsed.status as FindingStatus)) {
          setStatus(parsed.status as "all" | FindingStatus);
        }
        if (typeof parsed.vulnclass === "string" && parsed.vulnclass) setVulnclass(parsed.vulnclass);
        if (typeof parsed.task === "string" && parsed.task) setTask(parsed.task);
        if (parsed.sort === "severity" || parsed.sort === "time") setSort(parsed.sort);
      } catch {
        // Malformed/legacy preferences keep the defaults.
      }
    }
    setHydrated(true);
  }, []);

  React.useEffect(() => {
    if (!hydrated) return;
    setLocalStorageValue(PREFERENCE_KEY, JSON.stringify({ view, severity, status, vulnclass, task, sort }));
  }, [hydrated, severity, sort, status, task, view, vulnclass]);

  React.useEffect(() => {
    const timer = window.setTimeout(() => setQuery(search.trim()), 300);
    return () => window.clearTimeout(timer);
  }, [search]);

  // One writer updates both cached views so a view switch cannot show stale rows.
  const setFindings = React.useCallback((update: (current: Finding[]) => Finding[]) => {
    setFlat((current) => ({ ...current, items: update(current.items) }));
    setGroupFindings((current) => {
      const next: Record<string, GroupFindingsState> = {};
      for (const [key, state] of Object.entries(current)) next[key] = { ...state, items: update(state.items) };
      return next;
    });
  }, []);

  const [selectedIds, setSelectedIds] = React.useState<Set<string>>(() => new Set());
  const [exportOpen, setExportOpen] = React.useState(false);
  const [exportScope, setExportScope] = React.useState<"filtered" | "all" | "selected">("filtered");
  const [exportFormat, setExportFormat] = React.useState<"md-single" | "md-zip" | "csv" | "json">("md-single");
  const [exporting, setExporting] = React.useState(false);

  const toggleSelected = React.useCallback((id: string, checked: boolean) => {
    setSelectedIds((previous) => {
      const next = new Set(previous);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  const toggleSelectedPage = React.useCallback((ids: string[], checked: boolean) => {
    setSelectedIds((previous) => {
      const next = new Set(previous);
      for (const id of ids) {
        if (checked) next.add(id);
        else next.delete(id);
      }
      return next;
    });
  }, []);

  function openExport() {
    setExportScope(selectedIds.size > 0 ? "selected" : "filtered");
    setExportOpen(true);
  }

  async function doExport() {
    setExporting(true);
    try {
      await api.exportFindings({
        format: exportFormat,
        scope: exportScope,
        filters: { severity, status, vulnclass, task, query, sort },
        ids: [...selectedIds],
      });
      setExportOpen(false);
      toast.success("Export download started");
    } catch (cause) {
      toast.error(`Export failed: ${(cause as Error).message}`);
    } finally {
      setExporting(false);
    }
  }

  const flatRequest = React.useRef(0);
  const treeRequest = React.useRef(0);
  const groupRequests = React.useRef<Record<string, number>>({});
  const groupsRequest = React.useRef(0);
  const flatRef = React.useRef(flat);
  const expandedGroupsRef = React.useRef(expandedGroups);
  const groupFindingsRef = React.useRef(groupFindings);
  const visibleGroupKeys = React.useRef<Set<string>>(new Set());
  flatRef.current = flat;
  expandedGroupsRef.current = expandedGroups;
  groupFindingsRef.current = groupFindings;
  visibleGroupKeys.current = new Set(groups.map(groupKey));

  const scopedAsset = view === "asset" ? assetScope : null;

  const loadFlat = React.useCallback(async () => {
    const expected = filterFingerprint;
    if (liveFingerprint.current !== expected) return;
    const request = ++flatRequest.current;
    setFlat((current) => ({ ...current, loading: true }));
    try {
      const result = await api.findingsPage({
        page: flatPage,
        pageSize: flatPageSize,
        severity,
        status,
        vulnclass,
        task,
        query,
        sort,
        assetScope: scopedAsset ?? undefined,
      });
      if (request !== flatRequest.current || liveFingerprint.current !== expected) return;
      setFlat({ items: result.items, total: result.total, loaded: true, loading: false });
    } catch {
      if (request !== flatRequest.current || liveFingerprint.current !== expected) return;
      setFlat((current) => ({ ...current, loading: false }));
    }
  }, [scopedAsset, filterFingerprint, flatPage, flatPageSize, severity, status, vulnclass, task, query, sort]);

  const loadTree = React.useCallback(async () => {
    const expected = filterFingerprint;
    if (liveFingerprint.current !== expected) return;
    const request = ++treeRequest.current;
    setAssetTree((current) => ({ ...current, loading: true }));
    try {
      const result = await api.findingAssetTree({ severity, status, vulnclass, task, query, sort });
      if (request !== treeRequest.current || liveFingerprint.current !== expected) return;
      setAssetTree({
        nodes: result.nodes ?? [],
        findingTotal: result.finding_total ?? 0,
        truncated: Boolean(result.truncated),
        droppedKinds: result.dropped_kinds ?? [],
        loaded: true,
        loading: false,
      });
    } catch (cause) {
      if (request !== treeRequest.current || liveFingerprint.current !== expected) return;
      setAssetTree((current) => ({ ...current, loading: false }));
      toast.error(`Failed to load the asset tree: ${(cause as Error).message}`);
    }
  }, [filterFingerprint, severity, status, vulnclass, task, query, sort]);

  const refreshGroups = React.useCallback(async () => {
    const expected = filterFingerprint;
    if (liveFingerprint.current !== expected) return;
    const request = ++groupsRequest.current;
    try {
      const result = await api.findingGroups({ page, pageSize, severity, status, vulnclass, task, query, sort });
      if (request !== groupsRequest.current || liveFingerprint.current !== expected) return;
      setGroups(result.items);
      setGroupTotal(result.total);
      setTotal(result.finding_total);
    } catch {
      // Keep the last snapshot on a transient failure.
    }
  }, [filterFingerprint, page, pageSize, severity, status, vulnclass, task, query, sort]);

  const loadGroup = React.useCallback(
    async (key: string, nextPage: number, nextSize: number) => {
      const request = (groupRequests.current[key] ?? 0) + 1;
      const expected = filterFingerprint;
      if (liveFingerprint.current !== expected) return;
      groupRequests.current[key] = request;
      setGroupFindings((current) => ({
        ...current,
        [key]: {
          items: current[key]?.items ?? [],
          total: current[key]?.total ?? 0,
          page: nextPage,
          pageSize: nextSize,
          loaded: current[key]?.loaded ?? false,
          loading: true,
        },
      }));
      try {
        const result = await api.findingsPage({
          page: nextPage,
          pageSize: nextSize,
          severity,
          status,
          vulnclass,
          task: key,
          query,
          sort,
        });
        if (groupRequests.current[key] !== request || liveFingerprint.current !== expected) return;
        setGroupFindings((current) => ({
          ...current,
          [key]: {
            items: result.items,
            total: result.total,
            page: result.page,
            pageSize: result.page_size,
            loaded: true,
            loading: false,
          },
        }));
      } catch {
        if (groupRequests.current[key] !== request || liveFingerprint.current !== expected) return;
        setGroupFindings((current) => ({
          ...current,
          [key]: {
            ...(current[key] ?? { items: [], total: 0, page: nextPage, pageSize: nextSize, loaded: false }),
            loading: false,
          },
        }));
      }
    },
    [filterFingerprint, severity, status, vulnclass, query, sort],
  );

  React.useEffect(() => {
    for (const [key, state] of Object.entries(groupFindings)) {
      if (!state.loaded || state.loading) continue;
      const lastPage = Math.max(1, Math.ceil(state.total / state.pageSize));
      if (state.page > lastPage) void loadGroup(key, lastPage, state.pageSize);
    }
  }, [groupFindings, loadGroup]);

  const toggleGroup = React.useCallback(
    (key: string) => {
      const opening = !expandedGroups.has(key);
      const next = new Set(expandedGroups);
      if (opening) next.add(key);
      else next.delete(key);
      setExpandedGroups(next);
      const state = groupFindings[key];
      if (opening && !state?.loaded && !state?.loading) void loadGroup(key, state?.page ?? 1, state?.pageSize ?? 10);
    },
    [expandedGroups, groupFindings, loadGroup],
  );

  const refreshAfterMutation = React.useCallback(
    (finding: Finding, removed = false) => {
      if (view === "asset") {
        void loadFlat();
        void loadTree();
        return;
      }
      if (view === "flat") {
        void loadFlat();
        return;
      }
      void refreshGroups();
      const key = finding.task_id ?? UNASSIGNED_TASK;
      const state = groupFindingsRef.current[key];
      if (state?.loaded) {
        const nextTotal = Math.max(0, state.total - (removed ? 1 : 0));
        const lastPage = Math.max(1, Math.ceil(nextTotal / state.pageSize));
        void loadGroup(key, Math.min(state.page, lastPage), state.pageSize);
      }
    },
    [loadFlat, loadTree, loadGroup, refreshGroups, view],
  );

  React.useEffect(() => {
    void filterFingerprint;
    setPage(1);
    setExpanded(null);
    setExpandedGroups(new Set());
    setGroupFindings({});
    setFlatPage(1);
    setFlat(EMPTY_FLAT);
    setAssetScope(null);
    setAssetTree(EMPTY_TREE);
  }, [filterFingerprint]);

  React.useEffect(() => {
    void assetScope;
    setFlatPage(1);
  }, [assetScope]);

  React.useEffect(() => {
    if (!hydrated || view !== "asset") return;
    void retestFingerprint;
    void loadTree();
  }, [retestFingerprint, loadTree, hydrated, view]);

  React.useEffect(() => {
    if (!hydrated) return;
    void retestFingerprint;
    const refresh = () => {
      if (view === "flat" || view === "asset") {
        if (!flatRef.current.loading) void loadFlat();
        return;
      }
      void refreshGroups();
      for (const key of expandedGroupsRef.current) {
        if (!visibleGroupKeys.current.has(key)) continue;
        const state = groupFindingsRef.current[key];
        if (state?.loaded && !state.loading) void loadGroup(key, state.page, state.pageSize);
      }
    };
    refresh();
    if (view === "asset") return;
    const timer = setInterval(refresh, 5000);
    return () => clearInterval(timer);
  }, [retestFingerprint, loadFlat, loadGroup, hydrated, refreshGroups, view]);

  React.useEffect(() => {
    const lastPage = Math.max(1, Math.ceil(groupTotal / pageSize));
    if (page > lastPage) setPage(lastPage);
  }, [groupTotal, page, pageSize]);

  React.useEffect(() => {
    if (!flat.loaded) return;
    const lastPage = Math.max(1, Math.ceil(flat.total / flatPageSize));
    if (flatPage > lastPage) setFlatPage(lastPage);
  }, [flat.loaded, flat.total, flatPage, flatPageSize]);

  // Aggregates cover the whole table, not the visible page.
  React.useEffect(() => {
    let alive = true;
    const load = () => {
      api
        .findingStats()
        .then((value) => {
          if (!alive) return;
          setStats(value);
          setStatsLoaded(true);
        })
        .catch(() => {
          // Keep the previous aggregate until the next poll.
        });
    };
    load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, []);

  React.useEffect(() => {
    if (!statsLoaded) return;
    if (vulnclass !== "all" && !stats.vulnclasses.includes(vulnclass)) setVulnclass("all");
    if (
      task !== "all" &&
      task !== UNASSIGNED_TASK &&
      !(stats.tasks ?? []).some((option) => String(option.id) === task)
    ) {
      setTask("all");
    }
  }, [stats, statsLoaded, task, vulnclass]);

  const updateStatus = React.useCallback(
    async (finding: Finding, next: FindingStatus) => {
      if (!finding.finding_id || next === finding.status) return;
      const previous = finding.status;
      setFindings((current) => current.map((row) => (isSameFinding(row, finding) ? { ...row, status: next } : row)));
      try {
        await api.setFindingStatus(finding.finding_id, next);
        toast.success(`Marked as "${statusMeta("finding", next).label}"`);
        api
          .findingStats()
          .then(setStats)
          .catch(() => {
            // The row update stands even if aggregates fail.
          });
        if (status !== "all" && next !== status) {
          setFindings((current) => current.filter((row) => !isSameFinding(row, finding)));
          setTotal((value) => Math.max(0, value - 1));
          setFlat((current) => ({ ...current, total: Math.max(0, current.total - 1) }));
        }
        refreshAfterMutation(finding);
      } catch (cause) {
        setFindings((current) =>
          current.map((row) => (isSameFinding(row, finding) ? { ...row, status: previous } : row)),
        );
        toast.error(`Update failed: ${(cause as Error).message}`);
      }
    },
    [refreshAfterMutation, setFindings, status],
  );

  const [reports, setReports] = React.useState<Record<string, FindingReport>>({});
  const [edit, setEdit] = React.useState<FindingEdit | null>(null);
  const [saving, setSaving] = React.useState(false);

  const toggleRow = React.useCallback(
    (finding: Finding) => {
      const key = findingRowKey(finding);
      const opening = expanded !== key;
      setExpanded(opening ? key : null);
      if (!opening) {
        setEdit(null);
        return;
      }
      setEdit({ name: finding.name ?? "", vulnclass: finding.vulnclass, severity: finding.severity });
      if (!finding.finding_id || reports[key]) return;
      const id = finding.finding_id;
      setReports((current) => ({ ...current, [key]: { status: "loading", text: "" } }));
      api
        .getFinding(id)
        .then((full) => setReports((current) => ({ ...current, [key]: { status: "done", text: full.report ?? "" } })))
        .catch(() => setReports((current) => ({ ...current, [key]: { status: "error", text: "" } })));
    },
    [expanded, reports],
  );

  const saveEdit = React.useCallback(
    async (finding: Finding) => {
      if (!finding.finding_id || !edit) return;
      setSaving(true);
      try {
        const updated = await api.updateFinding(finding.finding_id, {
          name: edit.name.trim(),
          vulnclass: edit.vulnclass.trim(),
          severity: edit.severity,
        });
        setFindings((current) =>
          current.map((row) =>
            isSameFinding(row, finding)
              ? { ...row, name: updated.name, vulnclass: updated.vulnclass, severity: updated.severity }
              : row,
          ),
        );
        toast.success("Saved");
        api
          .findingStats()
          .then(setStats)
          .catch(() => {
            // The edit stands even if aggregates fail.
          });
        refreshAfterMutation(finding);
      } catch (cause) {
        toast.error(`Save failed: ${(cause as Error).message}`);
      } finally {
        setSaving(false);
      }
    },
    [edit, refreshAfterMutation, setFindings],
  );

  const deleteFinding = React.useCallback(
    async (finding: Finding) => {
      if (!finding.finding_id) return;
      try {
        await api.deleteFinding(finding.finding_id);
        setFindings((current) => current.filter((row) => !isSameFinding(row, finding)));
        setSelectedIds((current) => {
          const next = new Set(current);
          next.delete(finding.finding_id as string);
          return next;
        });
        setTotal((value) => Math.max(0, value - 1));
        setFlat((current) => ({ ...current, total: Math.max(0, current.total - 1) }));
        const key = findingRowKey(finding);
        setExpanded((current) => (current === key ? null : current));
        toast.success("Vulnerability deleted");
        api
          .findingStats()
          .then(setStats)
          .catch(() => {
            // The deletion stands even if aggregates fail.
          });
        refreshAfterMutation(finding, true);
      } catch (cause) {
        toast.error(`Delete failed: ${(cause as Error).message}`);
      }
    },
    [refreshAfterMutation, setFindings],
  );

  const openDeepen = React.useCallback((finding: Finding) => {
    setDeepenFinding(finding);
    setDeepenDescription("");
  }, []);

  async function submitDeepen() {
    if (!deepenFinding?.finding_id || !deepenDescription.trim() || deepening) return;
    setDeepening(true);
    try {
      const result = await api.deepenFinding(deepenFinding.finding_id, deepenDescription.trim());
      toast.success(
        result.queued
          ? `Deepen intent #${result.intent_id} has entered the task queue`
          : `Created high-priority worker intent #${result.intent_id}`,
      );
      refreshAfterMutation(deepenFinding);
      setDeepenFinding(null);
      setDeepenDescription("");
    } catch (cause) {
      toast.error(`Submit failed: ${(cause as Error).message}`);
    } finally {
      setDeepening(false);
    }
  }

  const statCards = [
    { label: "Total findings", value: stats.total, icon: BugIcon },
    { label: "Pending", value: stats.pending, tone: "text-amber-500", icon: ClockIcon },
    { label: "Critical", value: stats.critical, tone: "text-rose-600", icon: ShieldAlertIcon },
    { label: "High", value: stats.high, tone: "text-red-500", icon: TriangleAlertIcon },
    { label: "Medium", value: stats.medium, tone: "text-amber-500", icon: TriangleAlertIcon },
    { label: "Low", value: stats.low, tone: "text-slate-500", icon: InfoIcon },
  ];

  const filteredTotal = view === "grouped" ? total : flat.total;
  const breadcrumb = React.useMemo(
    () => (view === "asset" ? assetPathOf(assetTree.nodes, assetScope) : []),
    [assetScope, assetTree.nodes, view],
  );

  const rowProps = {
    selectedIds,
    onToggleSelected: toggleSelected,
    onToggleSelectedPage: toggleSelectedPage,
    expandedKey: expanded,
    onToggleRow: toggleRow,
    reports,
    edit,
    onEditChange: setEdit,
    saving,
    onSave: saveEdit,
    onStatusChange: updateStatus,
    onRetest: setRetestFinding,
    activeRetests,
    onDeepen: openDeepen,
    onDelete: deleteFinding,
  };

  const listCard = (
    <Card className="gap-0 py-0">
      <CardContent className="px-0">
        {flat.loading && !flat.loaded ? (
          <div className="flex min-h-36 items-center justify-center">
            <Spinner />
          </div>
        ) : (
          <>
            <FindingsTable items={flat.items} selectAllLabel="Select all on this page" {...rowProps} />
            <TablePagination
              page={flatPage}
              pageSize={flatPageSize}
              total={flat.total}
              onPageChange={setFlatPage}
              onPageSizeChange={(next) => {
                setFlatPageSize(next);
                setFlatPage(1);
              }}
              pageSizeOptions={[10, 20, 50, 100]}
            />
          </>
        )}
      </CardContent>
    </Card>
  );

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">Findings</h1>
          <p className="text-muted-foreground text-sm">Cross-task vulnerability overview</p>
        </div>
        <Tabs value={view} onValueChange={(value) => setView(value as FindingView)}>
          <TabsList>
            <TabsTrigger value="flat">All findings</TabsTrigger>
            <TabsTrigger value="grouped">By task</TabsTrigger>
            <TabsTrigger value="asset">By asset</TabsTrigger>
          </TabsList>
        </Tabs>
      </div>
      <div className="flex flex-1 flex-col gap-4 md:gap-6">
        <div className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-6">
          {statCards.map((stat) => {
            const Icon = stat.icon;
            return (
              <Card key={stat.label} className="gap-1 py-4">
                <CardHeader className="px-4">
                  <CardDescription>{stat.label}</CardDescription>
                  <CardTitle className={cn("flex items-center gap-2 text-2xl tabular-nums", stat.tone)}>
                    <Icon className="size-5" aria-hidden="true" />
                    {stat.value}
                  </CardTitle>
                </CardHeader>
              </Card>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <InputGroup className="w-full sm:w-72">
            <InputGroupInput
              type="search"
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              placeholder="Search findings"
              aria-label="Search findings"
            />
            <InputGroupAddon>
              <SearchIcon aria-hidden="true" />
            </InputGroupAddon>
          </InputGroup>

          <ToggleGroup
            type="single"
            value={severity}
            onValueChange={(value) => value && setSeverity(value as "all" | Severity)}
            variant="outline"
            size="sm"
            spacing={0}
          >
            {(
              [
                ["all", "All"],
                ["critical", "Critical"],
                ["high", "High"],
                ["medium", "Medium"],
                ["low", "Low"],
              ] as const
            ).map(([value, label]) => (
              <ToggleGroupItem key={value} value={value} aria-label={`Filter by ${label} severity`}>
                {label}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>

          <Select value={status} onValueChange={(value) => setStatus(value as "all" | FindingStatus)}>
            <SelectTrigger size="sm" className="w-32">
              <SelectValue placeholder="Status" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All statuses</SelectItem>
              {FINDING_STATUSES.map((value) => (
                <SelectItem key={value} value={value}>
                  {statusMeta("finding", value).label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select value={vulnclass} onValueChange={setVulnclass}>
            <SelectTrigger size="sm" className="w-40">
              <SelectValue placeholder="Vulnerability type" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All types</SelectItem>
              {stats.vulnclasses.map((value) => (
                <SelectItem key={value} value={value}>
                  {value}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select value={task} onValueChange={setTask}>
            <SelectTrigger size="sm" className="w-48">
              <SelectValue placeholder="Task" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All tasks</SelectItem>
              <SelectItem value={UNASSIGNED_TASK}>Unlinked / task deleted</SelectItem>
              {(stats.tasks ?? []).map((option) => {
                const id = String(option.id);
                const label = option.name || option.description || `Task #${id} (deleted)`;
                return (
                  <SelectItem key={id} value={id}>
                    <span className="flex w-full items-center gap-2">
                      <span className="max-w-[14rem] truncate" title={label}>
                        {label}
                      </span>
                      <span className="inline-flex items-center gap-1 text-muted-foreground tabular-nums">
                        <BugIcon className="size-3.5" aria-hidden="true" />
                        {option.count}
                      </span>
                    </span>
                  </SelectItem>
                );
              })}
            </SelectContent>
          </Select>

          <Select value={sort} onValueChange={(value) => setSort(value as "severity" | "time")}>
            <SelectTrigger size="sm" className="w-36">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="severity">By severity</SelectItem>
              <SelectItem value="time">By time</SelectItem>
            </SelectContent>
          </Select>

          <div className="ml-auto flex items-center gap-3">
            {selectedIds.size > 0 ? (
              <span className="text-xs text-muted-foreground tabular-nums">{selectedIds.size} selected</span>
            ) : null}
            <Button size="sm" variant="outline" onClick={openExport}>
              <DownloadIcon /> Export
            </Button>
          </div>
        </div>

        {view === "flat" ? listCard : null}

        {view === "asset" ? (
          <div className="grid min-h-0 items-start gap-4 lg:grid-cols-[20rem_minmax(0,1fr)] xl:grid-cols-[24rem_minmax(0,1fr)]">
            <Card className="gap-0 py-3 lg:sticky lg:top-4">
              <CardContent className="flex flex-col px-3">
                {assetTree.loading && !assetTree.loaded ? (
                  <div className="flex min-h-36 items-center justify-center">
                    <Spinner />
                  </div>
                ) : (
                  <AssetTree
                    nodes={assetTree.nodes}
                    selected={assetScope}
                    onSelect={setAssetScope}
                    loading={assetTree.loading}
                    truncated={assetTree.truncated}
                    droppedKinds={assetTree.droppedKinds}
                    findingTotal={assetTree.findingTotal}
                    onRefresh={() => void loadTree()}
                  />
                )}
              </CardContent>
            </Card>
            <div className="flex min-w-0 flex-col gap-2">
              <div className="flex min-w-0 flex-wrap items-center gap-1 text-sm text-muted-foreground">
                <button
                  type="button"
                  className={cn("hover:text-foreground", assetScope === null && "font-medium text-foreground")}
                  onClick={() => setAssetScope(null)}
                >
                  All assets
                </button>
                {breadcrumb.map((node) => (
                  <React.Fragment key={node.key}>
                    <ChevronRightIcon className="size-3.5 shrink-0" aria-hidden="true" />
                    <button
                      type="button"
                      className={cn(
                        "max-w-[16rem] truncate hover:text-foreground",
                        node.key === assetScope && "font-medium text-foreground",
                      )}
                      title={node.label}
                      onClick={() => setAssetScope(node.key)}
                    >
                      {node.display}
                    </button>
                  </React.Fragment>
                ))}
                <span className="ml-auto shrink-0 text-xs tabular-nums">{flat.total} in total</span>
              </div>
              {listCard}
            </div>
          </div>
        ) : null}

        {view === "grouped" ? (
          <div className="flex flex-col gap-3">
            {groups.map((group) => {
              const key = groupKey(group);
              const open = expandedGroups.has(key);
              const state = groupFindings[key] ?? {
                items: [],
                total: group.count,
                page: 1,
                pageSize: 10,
                loaded: false,
                loading: false,
              };
              return (
                <Card key={key} className="gap-0 py-0">
                  <CardHeader className="px-4 py-3">
                    <div className="flex min-w-0 flex-wrap items-center gap-3">
                      <button
                        type="button"
                        className="flex min-w-0 flex-1 items-center gap-3 text-left"
                        aria-expanded={open}
                        onClick={() => toggleGroup(key)}
                      >
                        <ChevronRightIcon
                          className={cn(
                            "size-4 shrink-0 text-muted-foreground transition-transform",
                            open && "rotate-90",
                          )}
                        />
                        <div className="flex min-w-0 flex-col gap-1">
                          <CardTitle className="truncate text-sm">
                            {group.task_id === null
                              ? "Unlinked / task deleted"
                              : group.task_name
                                ? `${group.task_name} (task #${group.task_id})`
                                : `Task #${group.task_id}`}
                          </CardTitle>
                          <CardDescription className="truncate" title={group.task_description}>
                            {group.task_description || "Source task unavailable"}
                          </CardDescription>
                        </div>
                      </button>
                      <div className="flex flex-wrap items-center gap-2">
                        {group.task_status ? <StatusBadge domain="task" value={group.task_status} dot /> : null}
                        {SEVERITIES.map((level) => {
                          const count = group[level];
                          if (count === 0) return null;
                          return (
                            <span key={level} className="inline-flex items-center gap-1">
                              <StatusBadge domain="severity" value={level} dot />
                              <span className="text-xs tabular-nums text-muted-foreground">{count}</span>
                            </span>
                          );
                        })}
                        <span className="text-xs tabular-nums text-muted-foreground">
                          {fmtTime(group.last_found_at)}
                        </span>
                        {group.task_id !== null ? (
                          <Button size="icon-sm" variant="ghost" asChild>
                            <Link
                              href={`/function/tasks/detail?id=${group.task_id}`}
                              aria-label={`View task #${group.task_id}`}
                            >
                              <ArrowUpRightIcon />
                            </Link>
                          </Button>
                        ) : null}
                      </div>
                    </div>
                  </CardHeader>
                  {open ? (
                    <CardContent className="px-0">
                      {state.loading && !state.loaded ? (
                        <div className="flex min-h-36 items-center justify-center">
                          <Spinner />
                        </div>
                      ) : (
                        <>
                          <FindingsTable
                            items={state.items}
                            selectAllLabel="Select all on this page in this group"
                            {...rowProps}
                          />
                          <TablePagination
                            page={state.page}
                            pageSize={state.pageSize}
                            total={state.total}
                            onPageChange={(next) => void loadGroup(key, next, state.pageSize)}
                            onPageSizeChange={(next) => void loadGroup(key, 1, next)}
                          />
                        </>
                      )}
                    </CardContent>
                  ) : null}
                </Card>
              );
            })}
            {groups.length === 0 ? (
              <Card>
                <CardContent className="py-12 text-center text-sm text-muted-foreground">
                  No matching findings.
                </CardContent>
              </Card>
            ) : null}
            <TablePagination
              page={page}
              pageSize={pageSize}
              total={groupTotal}
              onPageChange={setPage}
              onPageSizeChange={(next) => {
                setPageSize(next);
                setPage(1);
              }}
              pageSizeOptions={[5, 10, 20]}
            />
          </div>
        ) : null}
      </div>

      {retestFinding?.finding_id ? (
        <FindingRetestDialog
          key={retestFinding.finding_id}
          findingId={retestFinding.finding_id}
          findingName={retestFinding.name || retestFinding.vulnclass || retestFinding.summary}
          onStarted={(retest) => {
            const findingId = retestFinding.finding_id;
            const retestConversationId = retest.conversation_id;
            if (!findingId || retestConversationId == null || !["pending", "running"].includes(retest.status)) return;
            retestVersion.current++;
            setActiveRetests((current) => ({
              ...current,
              [findingId]: {
                id: retest.id,
                finding_id: findingId,
                conversation_id: retestConversationId,
                status: retest.status === "pending" ? "pending" : "running",
              },
            }));
          }}
          onClose={() => setRetestFinding(null)}
        />
      ) : null}

      <Dialog
        open={deepenFinding !== null}
        onOpenChange={(open) => {
          if (open || deepening) return;
          setDeepenFinding(null);
          setDeepenDescription("");
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Deepen exploitation</DialogTitle>
            <DialogDescription className="break-words">
              A priority-10 worker intent will be created in the original task #{deepenFinding?.task_id} to run
              secondary verification based on this vulnerability:
              {deepenFinding?.name || deepenFinding?.vulnclass || deepenFinding?.summary}
            </DialogDescription>
          </DialogHeader>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="finding-deepen-description">Exploitation description</FieldLabel>
              <Textarea
                id="finding-deepen-description"
                value={deepenDescription}
                onChange={(event) => setDeepenDescription(event.target.value)}
                maxLength={4000}
                placeholder="Describe the exploitation path to verify, boundary conditions, targets, or expected evidence"
                disabled={deepening}
              />
              <FieldDescription className="flex justify-between gap-3">
                <span>The new intent inherits this vulnerability's asset anchors.</span>
                <span className="shrink-0 tabular-nums">{deepenDescription.length} / 4000</span>
              </FieldDescription>
            </Field>
          </FieldGroup>
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setDeepenFinding(null);
                setDeepenDescription("");
              }}
              disabled={deepening}
            >
              Cancel
            </Button>
            <Button onClick={submitDeepen} disabled={deepening || !deepenDescription.trim()}>
              {deepening ? <Spinner data-icon="inline-start" /> : null}
              Create deepen intent
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={exportOpen} onOpenChange={setExportOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Export findings</DialogTitle>
            <DialogDescription>
              Choose the export scope and format; the browser downloads the file automatically once generated.
            </DialogDescription>
          </DialogHeader>

          <div className="flex flex-col gap-5 py-1">
            <div className="flex flex-col gap-2">
              <span className="text-xs text-muted-foreground">Export scope</span>
              <RadioGroup value={exportScope} onValueChange={(value) => setExportScope(value as typeof exportScope)}>
                <label htmlFor="export-scope-filtered" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-scope-filtered" value="filtered" /> Export the current filter results (
                  {filteredTotal} items)
                </label>
                <label htmlFor="export-scope-all" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-scope-all" value="all" /> Export all
                </label>
                <label
                  htmlFor="export-scope-selected"
                  className={cn("flex items-center gap-2 text-sm", selectedIds.size === 0 && "text-muted-foreground")}
                >
                  <RadioGroupItem id="export-scope-selected" value="selected" disabled={selectedIds.size === 0} />
                  Export the {selectedIds.size} selected items
                </label>
              </RadioGroup>
            </div>

            <div className="flex flex-col gap-2">
              <span className="text-xs text-muted-foreground">Export format</span>
              <RadioGroup value={exportFormat} onValueChange={(value) => setExportFormat(value as typeof exportFormat)}>
                <label htmlFor="export-format-md-single" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-md-single" value="md-single" /> Markdown summary report (a single
                  .md file)
                </label>
                <label htmlFor="export-format-md-zip" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-md-zip" value="md-zip" /> Markdown per finding (one .md per
                  vulnerability, packaged as .zip)
                </label>
                <label htmlFor="export-format-csv" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-csv" value="csv" /> CSV table (.csv)
                </label>
                <label htmlFor="export-format-json" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-json" value="json" /> JSON (.json)
                </label>
              </RadioGroup>
            </div>
          </div>

          <DialogFooter>
            <Button variant="outline" onClick={() => setExportOpen(false)} disabled={exporting}>
              Cancel
            </Button>
            <Button onClick={doExport} disabled={exporting || (exportScope === "selected" && selectedIds.size === 0)}>
              <DownloadIcon /> {exporting ? "Exporting…" : "Export"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
