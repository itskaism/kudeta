// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { ArchiveIcon, PauseIcon, PlayIcon, SearchIcon, XIcon } from "lucide-react";
import { toast } from "sonner";

import { TablePagination } from "@/components/table-pagination";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Table, TableBody, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { getLocalStorageValue, setLocalStorageValue } from "@/lib/local-storage.client";
import { useStoredSortPreference } from "@/lib/sort-preference";
import type { DeleteTaskOptions, DeleteTaskResult, Task, TaskCategory, TaskStatus } from "@/lib/types";

import { ConcurrencySettingsDialog } from "./_components/concurrency-settings-dialog";
import { CreateTaskSheet } from "./_components/create-task-sheet";
import { TaskArchivesPanel } from "./_components/task-archives-panel";
import { CategoryManagementSheet } from "./_components/task-category-sheet";
import {
  BulkDeleteTasksDialog,
  deleteDetails,
  deleteSummary,
  MoveTasksCategoryDialog,
  UNCATEGORIZED_VALUE,
} from "./_components/task-delete";
import {
  ARCHIVABLE_STATUSES,
  ArchiveConfirmDialog,
  compareTasks,
  SortableTaskHead,
  TaskRow,
  type TaskSortField,
  taskControlAction,
  taskIsPinned,
} from "./_components/task-table";

const POLL_MS = 10_000;
const TASK_SORT_FIELDS: readonly TaskSortField[] = ["id", "created", "duration", "status"];
const TASK_SORT_PREFERENCE_KEY = "kudeta_task_list_sort";
const TASK_FILTER_PREFERENCE_KEY = "kudeta_task_list_filters";

const STATUS_OPTIONS: { value: TaskStatus; label: string }[] = [
  { value: "created", label: "Created" },
  { value: "queued", label: "Queued" },
  { value: "running", label: "Running" },
  { value: "paused", label: "Paused" },
  { value: "done", label: "Completed" },
  { value: "failed", label: "Failed" },
  { value: "timeout", label: "Timed out" },
];

type DeleteCounts = Omit<DeleteTaskResult, "deleted" | "cleanup_warning">;

export default function TasksPage() {
  const router = useRouter();
  const [activeTab, setActiveTab] = React.useState("current");
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [categories, setCategories] = React.useState<TaskCategory[]>([]);
  const [categoriesLoaded, setCategoriesLoaded] = React.useState(false);
  const [tasksLoaded, setTasksLoaded] = React.useState(false);
  const [loadError, setLoadError] = React.useState(false);
  const [categoryError, setCategoryError] = React.useState(false);
  const [query, setQuery] = React.useState("");
  const [statusFilter, setStatusFilter] = React.useState<TaskStatus | "all">("all");
  const [categoryFilter, setCategoryFilter] = React.useState("all");
  const [filtersHydrated, setFiltersHydrated] = React.useState(false);
  const [sortPreference, setSortPreference] = useStoredSortPreference(
    TASK_SORT_PREFERENCE_KEY,
    TASK_SORT_FIELDS,
    "id",
    "desc",
  );
  const { field: sortField, direction: sortDirection } = sortPreference;
  const [page, setPage] = React.useState(1);
  const [pageSize, setPageSize] = React.useState(20);
  const [nowSec, setNowSec] = React.useState(() => Math.floor(Date.now() / 1000));
  const [batchControlling, setBatchControlling] = React.useState<"pause" | "resume" | null>(null);
  const [movingCategory, setMovingCategory] = React.useState(false);

  React.useEffect(() => {
    const raw = getLocalStorageValue(TASK_FILTER_PREFERENCE_KEY);
    if (raw) {
      try {
        const parsed = JSON.parse(raw) as { status?: unknown; category?: unknown };
        if (parsed.status === "all" || STATUS_OPTIONS.some((option) => option.value === parsed.status)) {
          setStatusFilter(parsed.status as TaskStatus | "all");
        }
        if (
          typeof parsed.category === "string" &&
          (parsed.category === "all" || parsed.category === UNCATEGORIZED_VALUE || /^\d+$/.test(parsed.category))
        ) {
          setCategoryFilter(parsed.category);
        }
      } catch {
        // Ignore malformed or legacy preferences and retain the defaults.
      }
    }
    setFiltersHydrated(true);
  }, []);

  React.useEffect(() => {
    if (!filtersHydrated) return;
    setLocalStorageValue(
      TASK_FILTER_PREFERENCE_KEY,
      JSON.stringify({ status: statusFilter, category: categoryFilter }),
    );
  }, [categoryFilter, filtersHydrated, statusFilter]);

  const filtered = React.useMemo(() => {
    const needle = query.trim().toLowerCase();
    return tasks.filter((task) => {
      if (statusFilter !== "all" && task.status !== statusFilter) return false;
      if (categoryFilter === UNCATEGORIZED_VALUE && task.category_id != null) return false;
      if (
        categoryFilter !== "all" &&
        categoryFilter !== UNCATEGORIZED_VALUE &&
        String(task.category_id) !== categoryFilter
      ) {
        return false;
      }
      if (!needle) return true;
      return (
        (task.name ?? "").toLowerCase().includes(needle) ||
        (task.category_name ?? "").toLowerCase().includes(needle) ||
        task.description.toLowerCase().includes(needle) ||
        task.goal.toLowerCase().includes(needle) ||
        task.id.toLowerCase().includes(needle)
      );
    });
  }, [tasks, query, statusFilter, categoryFilter]);

  const sortNowSec = sortField === "duration" ? nowSec : 0;
  const ordered = React.useMemo(
    () => [...filtered].sort((left, right) => compareTasks(left, right, sortField, sortDirection, sortNowSec)),
    [filtered, sortDirection, sortField, sortNowSec],
  );

  const sortTasksBy = React.useCallback(
    (field: TaskSortField) => {
      setSortPreference((current) =>
        current.field !== field
          ? { field, direction: "desc" }
          : { field, direction: current.direction === "asc" ? "desc" : "asc" },
      );
    },
    [setSortPreference],
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: filters and ordering reset pagination.
  React.useEffect(() => setPage(1), [query, statusFilter, categoryFilter, sortField, sortDirection]);

  const paginated = React.useMemo(
    () => ordered.slice((page - 1) * pageSize, page * pageSize),
    [ordered, page, pageSize],
  );

  const [selectedIds, setSelectedIds] = React.useState<Set<string>>(() => new Set());

  React.useEffect(() => {
    setSelectedIds((previous) => {
      if (previous.size === 0) return previous;
      const live = new Set(tasks.map((task) => task.id));
      const next = new Set([...previous].filter((id) => live.has(id)));
      return next.size === previous.size ? previous : next;
    });
  }, [tasks]);

  const toggleSelected = React.useCallback((id: string, checked: boolean) => {
    setSelectedIds((previous) => {
      const next = new Set(previous);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  const pageIds = React.useMemo(() => paginated.map((task) => task.id), [paginated]);
  const pageSelectedCount = React.useMemo(
    () => pageIds.filter((id) => selectedIds.has(id)).length,
    [pageIds, selectedIds],
  );
  let headerChecked: boolean | "indeterminate" = false;
  if (pageIds.length > 0 && pageSelectedCount === pageIds.length) headerChecked = true;
  else if (pageSelectedCount > 0) headerChecked = "indeterminate";

  const toggleSelectedPage = React.useCallback(
    (checked: boolean) => {
      setSelectedIds((previous) => {
        const next = new Set(previous);
        for (const id of pageIds) {
          if (checked) next.add(id);
          else next.delete(id);
        }
        return next;
      });
    },
    [pageIds],
  );

  const lastRef = React.useRef("");
  const requests = React.useRef({
    mounted: false,
    tasks: 0,
    categories: 0,
    loadingTasks: false,
    loadingCategories: false,
  });

  const load = React.useCallback(async () => {
    const state = requests.current;
    if (!state.mounted) return;
    const seq = ++state.tasks;
    state.loadingTasks = true;
    try {
      const result = await api.tasks();
      if (seq !== state.tasks) return;
      setTasksLoaded(true);
      setLoadError(false);
      const next = result.tasks.map((task) => (task.id === result.active ? { ...task, active: true } : task));
      const signature = JSON.stringify(next);
      if (signature === lastRef.current) return;
      lastRef.current = signature;
      setTasks(next);
    } catch {
      if (seq === state.tasks) setLoadError(true);
    } finally {
      if (seq === state.tasks) state.loadingTasks = false;
    }
  }, []);

  const loadCategories = React.useCallback(async () => {
    const state = requests.current;
    if (!state.mounted) return;
    const seq = ++state.categories;
    state.loadingCategories = true;
    try {
      const next = await api.taskCategories();
      if (seq !== state.categories) return;
      setCategories(next);
      setCategoriesLoaded(true);
      setCategoryError(false);
    } catch {
      if (seq === state.categories) setCategoryError(true);
    } finally {
      if (seq === state.categories) state.loadingCategories = false;
    }
  }, []);

  const refreshCategoriesAndTasks = React.useCallback(() => {
    void loadCategories();
    void load();
  }, [load, loadCategories]);

  const handleTaskCreated = React.useCallback(
    (taskId: string) => {
      if (taskId) {
        router.push(`/function/tasks/detail?id=${encodeURIComponent(taskId)}`);
        return;
      }
      refreshCategoriesAndTasks();
    },
    [refreshCategoriesAndTasks, router],
  );

  React.useEffect(() => {
    const state = requests.current;
    state.mounted = true;
    let hasLoadedInitially = false;
    let timer: ReturnType<typeof setInterval> | undefined;

    const pollTasks = () => {
      if (document.visibilityState === "hidden" || state.loadingTasks) return;
      void load();
    };

    const stopPolling = () => {
      if (timer !== undefined) {
        clearInterval(timer);
        timer = undefined;
      }
    };

    const syncPolling = () => {
      stopPolling();
      if (document.visibilityState === "hidden") return;
      if (!hasLoadedInitially) {
        hasLoadedInitially = true;
        refreshCategoriesAndTasks();
      } else {
        pollTasks();
      }
      timer = setInterval(pollTasks, POLL_MS);
    };

    syncPolling();
    document.addEventListener("visibilitychange", syncPolling);
    return () => {
      stopPolling();
      document.removeEventListener("visibilitychange", syncPolling);
      state.mounted = false;
      state.tasks++;
      state.categories++;
    };
  }, [load, refreshCategoriesAndTasks]);

  const applyTaskCategoryMove = React.useCallback(
    (taskID: string, category: TaskCategory | null) => {
      const state = requests.current;
      if (!state.mounted) return;
      state.tasks++;
      state.loadingTasks = false;
      lastRef.current = "";
      setTasks((current) =>
        current.map((task) =>
          task.id === taskID ? { ...task, category_id: category?.id, category_name: category?.name } : task,
        ),
      );
      void loadCategories();
    },
    [loadCategories],
  );

  React.useEffect(() => {
    if (!categoriesLoaded) return;
    if (categoryFilter === "all" || categoryFilter === UNCATEGORIZED_VALUE) return;
    if (!categories.some((category) => String(category.id) === categoryFilter)) setCategoryFilter("all");
  }, [categories, categoriesLoaded, categoryFilter]);

  const timedTasks = sortField === "duration" ? filtered : paginated;
  const needsClock = activeTab === "current" && timedTasks.some((task) => task.status === "running");

  React.useEffect(() => {
    if (!needsClock) return;
    let timer: number | undefined;
    const tick = () => setNowSec(Math.floor(Date.now() / 1000));
    const syncClock = () => {
      window.clearInterval(timer);
      if (document.hidden) return;
      tick();
      timer = window.setInterval(tick, 1000);
    };
    syncClock();
    document.addEventListener("visibilitychange", syncClock);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", syncClock);
    };
  }, [needsClock]);

  const deleteTask = React.useCallback(
    async (id: string, options: DeleteTaskOptions) => {
      try {
        const result = await api.deleteTask(id, options);
        if (result.cleanup_warning) {
          toast.warning(
            `${deleteSummary(result)}; some external data cleanup did not finish: ${result.cleanup_warning}`,
          );
        } else {
          toast.success(deleteSummary(result));
        }
        void load();
      } catch (error) {
        toast.error("Delete failed: " + (error as Error).message);
        throw error;
      }
    },
    [load],
  );

  const controlTask = React.useCallback(
    async (id: string, action: "pause" | "resume") => {
      try {
        const result = await api.controlTask(id, action);
        toast.success(
          action === "pause" ? `Task #${id} paused` : `Task #${id} resumed${result.queued ? ", queued" : ""}`,
        );
      } catch (error) {
        toast.error(`${action === "pause" ? "Pause" : "Resume"} failed: ${(error as Error).message}`);
      } finally {
        void load();
      }
    },
    [load],
  );

  const renameTask = React.useCallback(
    async (task: Task, name: string) => {
      try {
        await api.renameTask(task.id, name);
        toast.success(`Task #${task.id} renamed`);
        void load();
      } catch (error) {
        toast.error(`Rename failed: ${(error as Error).message}`);
        throw error;
      }
    },
    [load],
  );

  const toggleTaskPinned = React.useCallback(
    async (task: Task) => {
      const pinned = taskIsPinned(task);
      try {
        await api.pinTask(task.id, !pinned);
        toast.success(pinned ? `Task #${task.id} unpinned` : `Task #${task.id} pinned`);
        void load();
      } catch (error) {
        toast.error(`${pinned ? "Unpin" : "Pin"} failed: ${(error as Error).message}`);
        throw error;
      }
    },
    [load],
  );

  const queueTaskArchive = React.useCallback(
    async (task: Task) => {
      try {
        await api.archiveTask(task.id);
        toast.success(`Task #${task.id} queued for archiving`);
        setActiveTab("archived");
        void load();
      } catch (error) {
        toast.error(`Archive failed: ${(error as Error).message}`);
        throw error;
      }
    },
    [load],
  );

  const deleteTasks = React.useCallback(
    async (ids: string[], options: DeleteTaskOptions, onProgress: (done: number) => void) => {
      const total: DeleteCounts = {
        assets_deleted: 0,
        assets_detached: 0,
        traffic_deleted: 0,
        files_deleted: false,
        findings_deleted: 0,
        llm_records_deleted: 0,
      };
      const deleted: string[] = [];
      const failed: { id: string; message: string }[] = [];
      const warnings: string[] = [];

      for (const id of ids) {
        try {
          const result = await api.deleteTask(id, options);
          total.assets_deleted += result.assets_deleted;
          total.assets_detached += result.assets_detached;
          total.traffic_deleted += result.traffic_deleted;
          total.files_deleted = total.files_deleted || result.files_deleted;
          total.findings_deleted += result.findings_deleted;
          total.llm_records_deleted += result.llm_records_deleted;
          if (result.cleanup_warning) warnings.push(`#${id}: ${result.cleanup_warning}`);
          deleted.push(id);
        } catch (error) {
          failed.push({ id, message: (error as Error).message });
        }
        onProgress(deleted.length + failed.length);
      }

      if (deleted.length > 0) {
        setSelectedIds((previous) => {
          const next = new Set(previous);
          for (const id of deleted) next.delete(id);
          return next;
        });
        const details = deleteDetails(total);
        const summary = `Deleted ${deleted.length} tasks` + (details.length > 0 ? ` (${details.join(", ")})` : "");
        if (warnings.length > 0) {
          toast.warning(`${summary}; some external data cleanup did not finish: ${warnings.join("; ")}`);
        } else {
          toast.success(summary);
        }
      }
      if (failed.length > 0) {
        const head = failed
          .slice(0, 3)
          .map((entry) => `#${entry.id} (${entry.message})`)
          .join("; ");
        toast.error(`${failed.length} tasks failed to delete: ${head}${failed.length > 3 ? " and more" : ""}`);
      }
      void load();
    },
    [load],
  );

  const selectedTasks = React.useMemo(() => tasks.filter((task) => selectedIds.has(task.id)), [tasks, selectedIds]);
  const pausableTaskIDs = React.useMemo(
    () => selectedTasks.filter((task) => taskControlAction(task.status) === "pause").map((task) => task.id),
    [selectedTasks],
  );
  const resumableTaskIDs = React.useMemo(
    () => selectedTasks.filter((task) => taskControlAction(task.status) === "resume").map((task) => task.id),
    [selectedTasks],
  );
  const archivableTaskIDs = React.useMemo(
    () => selectedTasks.filter((task) => ARCHIVABLE_STATUSES[task.status] && !task.queued).map((task) => task.id),
    [selectedTasks],
  );

  const archiveSelectedTasks = React.useCallback(async () => {
    if (archivableTaskIDs.length === 0) return;
    const result = await api.archiveTasks(archivableTaskIDs);
    const succeeded = result.items.filter((item) => item.ok);
    const failed = result.items.filter((item) => !item.ok);
    if (succeeded.length > 0) toast.success(`Queued ${succeeded.length} tasks for archiving`);
    if (failed.length > 0) {
      toast.error(
        `${failed.length} tasks could not be archived: ${failed
          .slice(0, 3)
          .map((item) => `#${item.id} (${item.error || "state changed"})`)
          .join("; ")}`,
      );
    }
    setSelectedIds(new Set());
    setActiveTab("archived");
    void load();
  }, [archivableTaskIDs, load]);

  const controlSelectedTasks = React.useCallback(
    async (action: "pause" | "resume", ids: string[]) => {
      if (ids.length === 0 || batchControlling) return;
      if (ids.length > 100) {
        toast.error("You can control at most 100 tasks at once");
        return;
      }
      setBatchControlling(action);
      try {
        const result = await api.controlTasksBatch(ids, action);
        const succeeded = result.items.filter((item) => item.ok);
        const failed = result.items.filter((item) => !item.ok);
        if (succeeded.length > 0) {
          toast.success(
            action === "pause"
              ? `Paused ${succeeded.length} tasks`
              : `Resumed ${succeeded.length} tasks${succeeded.some((item) => item.queued) ? ", some tasks were queued" : ""}`,
          );
        }
        if (failed.length > 0) {
          const details = failed
            .slice(0, 3)
            .map((item) => `#${item.id} (${item.error || "state changed"})`)
            .join("; ");
          toast.error(`${failed.length} tasks failed: ${details}${failed.length > 3 ? " and more" : ""}`);
        }
        void load();
      } catch (error) {
        toast.error(`${action === "pause" ? "Bulk pause" : "Bulk resume"} failed: ${(error as Error).message}`);
      } finally {
        setBatchControlling(null);
      }
    },
    [batchControlling, load],
  );

  const moveSelectedTasksCategory = React.useCallback(
    async (categoryID?: number) => {
      const ids = [...selectedIds];
      if (ids.length === 0 || movingCategory) return;
      if (ids.length > 100) {
        toast.error("You can change the category of at most 100 tasks at once");
        return;
      }
      setMovingCategory(true);
      try {
        const result = await api.updateTasksCategory(ids, categoryID);
        const succeeded = result.items.filter((item) => item.ok);
        const failed = result.items.filter((item) => !item.ok);
        const target = result.category?.name ?? "Uncategorized";
        if (succeeded.length > 0) {
          toast.success(`Moved ${succeeded.length} tasks to "${target}"`);
          setSelectedIds(new Set());
        }
        if (failed.length > 0) {
          const details = failed
            .slice(0, 3)
            .map((item) => `#${item.id} (${item.error || "task no longer exists"})`)
            .join("; ");
          toast.error(`${failed.length} tasks could not be moved: ${details}${failed.length > 3 ? " and more" : ""}`);
        }
        refreshCategoriesAndTasks();
      } catch (error) {
        toast.error(`Failed to change category: ${(error as Error).message}`);
      } finally {
        setMovingCategory(false);
      }
    },
    [movingCategory, refreshCategoriesAndTasks, selectedIds],
  );

  return (
    <Tabs value={activeTab} onValueChange={setActiveTab} className="gap-5">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Tasks</h1>
          <p className="mt-1 text-sm text-muted-foreground">Review progress, manage runs, and inspect their records.</p>
        </div>
        <CreateTaskSheet
          tasks={tasks}
          categories={categories}
          onCreated={handleTaskCreated}
          onCategoriesChanged={refreshCategoriesAndTasks}
        />
      </div>
      {(loadError || categoryError) && (
        <div
          role="status"
          className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-destructive/40 bg-card px-4 py-3 text-sm"
        >
          <div>
            {loadError && (
              <p>
                {tasksLoaded ? "Task updates unavailable. Showing the last received list." : "Could not load tasks."}
              </p>
            )}
            {categoryError && (
              <p>
                {categoriesLoaded
                  ? "Category updates unavailable. Showing the last received categories."
                  : "Could not load task categories."}
              </p>
            )}
          </div>
          <Button variant="outline" size="sm" onClick={refreshCategoriesAndTasks}>
            Retry
          </Button>
        </div>
      )}
      <TabsList>
        <TabsTrigger value="current">Current tasks</TabsTrigger>
        <TabsTrigger value="archived">Archived</TabsTrigger>
      </TabsList>
      <TabsContent value="current">
        <Card>
          <CardContent className="flex flex-col gap-4 px-0">
            <div className="flex flex-wrap items-end gap-3 px-4">
              <div className="w-full space-y-1.5 sm:max-w-xs">
                <label htmlFor="task-search" className="text-xs font-medium">
                  Search tasks
                </label>
                <div className="relative">
                  <SearchIcon
                    aria-hidden
                    className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground"
                  />
                  <Input
                    id="task-search"
                    placeholder="Name, description, goal, or ID"
                    value={query}
                    onChange={(event) => setQuery(event.target.value)}
                    className="pr-10 pl-8"
                  />
                  {query && (
                    <button
                      type="button"
                      onClick={() => setQuery("")}
                      aria-label="Clear search"
                      className="absolute top-1/2 right-0 flex size-8 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:text-foreground max-sm:size-11"
                    >
                      <XIcon aria-hidden className="size-4" />
                    </button>
                  )}
                </div>
              </div>
              <div className="space-y-1.5">
                <span id="task-status-label" className="block text-xs font-medium">
                  Status
                </span>
                <Select value={statusFilter} onValueChange={(value) => setStatusFilter(value as TaskStatus | "all")}>
                  <SelectTrigger aria-labelledby="task-status-label" className="w-36">
                    <SelectValue placeholder="Status" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="all">All statuses</SelectItem>
                      {STATUS_OPTIONS.map((status) => (
                        <SelectItem key={status.value} value={status.value}>
                          {status.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1.5">
                <span id="task-category-label" className="block text-xs font-medium">
                  Category
                </span>
                <Select value={categoryFilter} onValueChange={setCategoryFilter}>
                  <SelectTrigger aria-labelledby="task-category-label" className="w-40">
                    <SelectValue placeholder="Task category" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="all">All categories</SelectItem>
                      <SelectItem value={UNCATEGORIZED_VALUE}>Uncategorized</SelectItem>
                      {categories.map((category) => (
                        <SelectItem key={category.id} value={String(category.id)}>
                          {category.name}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </div>
              <span className="text-muted-foreground text-xs tabular-nums">
                {tasksLoaded ? `${filtered.length}/${tasks.length} tasks` : "Waiting for tasks"}
              </span>
              {selectedIds.size > 0 && (
                <>
                  <span className="text-xs tabular-nums">{selectedIds.size} selected</span>
                  <Button size="sm" variant="ghost" onClick={() => setSelectedIds(new Set())}>
                    Clear selection
                  </Button>
                  {pausableTaskIDs.length > 0 && (
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={batchControlling !== null}
                      onClick={() => void controlSelectedTasks("pause", pausableTaskIDs)}
                    >
                      {batchControlling === "pause" ? (
                        <Spinner data-icon="inline-start" />
                      ) : (
                        <PauseIcon data-icon="inline-start" />
                      )}
                      Pause {pausableTaskIDs.length}
                    </Button>
                  )}
                  {resumableTaskIDs.length > 0 && (
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={batchControlling !== null}
                      onClick={() => void controlSelectedTasks("resume", resumableTaskIDs)}
                    >
                      {batchControlling === "resume" ? (
                        <Spinner data-icon="inline-start" />
                      ) : (
                        <PlayIcon data-icon="inline-start" />
                      )}
                      Resume {resumableTaskIDs.length}
                    </Button>
                  )}
                  {archivableTaskIDs.length > 0 && (
                    <ArchiveConfirmDialog
                      count={archivableTaskIDs.length}
                      onConfirm={archiveSelectedTasks}
                      trigger={
                        <Button size="sm" variant="outline">
                          <ArchiveIcon data-icon="inline-start" />
                          Archive {archivableTaskIDs.length}
                        </Button>
                      }
                    />
                  )}
                  <MoveTasksCategoryDialog
                    categories={categories}
                    count={selectedIds.size}
                    moving={movingCategory}
                    onMove={moveSelectedTasksCategory}
                  />
                  <BulkDeleteTasksDialog ids={[...selectedIds]} onDelete={deleteTasks} />
                </>
              )}
              <ConcurrencySettingsDialog />
              <CategoryManagementSheet
                categories={categories}
                tasks={tasks}
                onChanged={refreshCategoriesAndTasks}
                onTaskMoved={applyTaskCategoryMove}
              />
            </div>
            {tasksLoaded && filtered.length > 0 && (
              <p className="px-4 text-xs text-muted-foreground lg:hidden">
                Scroll horizontally to see status and actions.
              </p>
            )}

            {!tasksLoaded ? (
              <div role="status" className="px-4 py-16 text-center text-sm text-muted-foreground">
                {loadError ? "Task list unavailable." : "Loading tasks…"}
              </div>
            ) : tasks.length === 0 ? (
              <div className="text-muted-foreground mx-4 flex items-center justify-center rounded-lg border border-dashed py-20 text-sm lg:mx-6">
                No tasks yet. Choose "New task" to start.
              </div>
            ) : filtered.length === 0 ? (
              <div className="text-muted-foreground mx-4 flex items-center justify-center rounded-lg border border-dashed py-20 text-sm lg:mx-6">
                No matching tasks.
              </div>
            ) : (
              <Table
                aria-label="Current tasks"
                className="**:data-[slot='table-cell']:px-4 **:data-[slot='table-head']:px-4"
              >
                <TableHeader className="[&_tr]:border-t">
                  <TableRow>
                    <TableHead className="w-10">
                      <Checkbox
                        checked={headerChecked}
                        onCheckedChange={(checked) => toggleSelectedPage(checked === true)}
                        aria-label="Select all tasks on this page"
                      />
                    </TableHead>
                    <SortableTaskHead
                      field="id"
                      label="ID"
                      activeField={sortField}
                      direction={sortDirection}
                      className="font-mono"
                      onSort={sortTasksBy}
                    />
                    <TableHead>Name</TableHead>
                    <TableHead>Description</TableHead>
                    <TableHead>Goal</TableHead>
                    <SortableTaskHead
                      field="status"
                      label="Status"
                      activeField={sortField}
                      direction={sortDirection}
                      onSort={sortTasksBy}
                    />
                    <TableHead className="text-center">Goal progress</TableHead>
                    <TableHead className="text-center" title="Critical / High / Medium / Low">
                      Findings <span className="text-muted-foreground font-normal">C/H/M/L</span>
                    </TableHead>
                    <TableHead className="text-center">Running workers</TableHead>
                    <SortableTaskHead
                      field="created"
                      label="Created at"
                      activeField={sortField}
                      direction={sortDirection}
                      align="right"
                      onSort={sortTasksBy}
                    />
                    <SortableTaskHead
                      field="duration"
                      label="Duration"
                      activeField={sortField}
                      direction={sortDirection}
                      align="right"
                      onSort={sortTasksBy}
                    />
                    <TableHead className="text-right">Token</TableHead>
                    <TableHead className="bg-card text-right lg:sticky lg:right-0 lg:z-10 lg:border-l">
                      Actions
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {paginated.map((task) => (
                    <TaskRow
                      key={task.id}
                      task={task}
                      nowSec={task.status === "running" ? nowSec : 0}
                      onDelete={deleteTask}
                      onControl={controlTask}
                      onRename={renameTask}
                      onTogglePinned={toggleTaskPinned}
                      onArchive={queueTaskArchive}
                      selected={selectedIds.has(task.id)}
                      onSelectedChange={toggleSelected}
                    />
                  ))}
                </TableBody>
              </Table>
            )}
            {tasksLoaded && (
              <TablePagination
                page={page}
                pageSize={pageSize}
                total={filtered.length}
                onPageChange={setPage}
                onPageSizeChange={(nextPageSize) => {
                  setPageSize(nextPageSize);
                  setPage(1);
                }}
              />
            )}
          </CardContent>
        </Card>
      </TabsContent>
      <TabsContent value="archived">
        <TaskArchivesPanel onChanged={() => void load()} />
      </TabsContent>
    </Tabs>
  );
}
