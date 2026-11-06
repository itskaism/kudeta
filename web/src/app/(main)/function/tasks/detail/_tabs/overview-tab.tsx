// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ActivityIcon,
  AlertTriangleIcon,
  BugIcon,
  CheckIcon,
  ClockIcon,
  CoinsIcon,
  ListChecksIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
  TargetIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";

import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Progress } from "@/components/ui/progress";
import { api } from "@/lib/api";
import type {
  AuthorizedScope,
  Finding,
  ModelTokenStat,
  Stats,
  Task,
  TaskConstraint,
  TaskGoal,
  TaskNode,
  TaskScopeRow,
} from "@/lib/types";

import { TaskInterceptRulesCard } from "./task-intercept-rules-card";

const POLL_MS = 3000;

function fmtTokens(value: number): string {
  if (value >= 1_000_000) return (value / 1_000_000).toFixed(value >= 10_000_000 ? 0 : 1) + "M";
  if (value >= 1000) return (value / 1000).toFixed(value >= 10000 ? 0 : 1) + "k";
  return String(value);
}

function cacheHitRate(cacheRead: number, input: number): string {
  if (input <= 0) return "-";
  return Math.round((cacheRead / input) * 100) + "%";
}

function scopeValue(row: TaskScopeRow): string {
  if (row.value) return row.value;
  if (row.domain) return row.domain;
  if (row.net) return row.net;
  if (row.company_id) return row.company_name?.trim() ? row.company_name : `Company #${row.company_id}`;
  return "-";
}

const SCOPE_KIND_LABELS: Record<TaskScopeRow["kind"], string> = {
  company: "Company",
  root_domain: "Root domain",
  subdomain: "Subdomain",
  ip: "IP",
  cidr: "CIDR",
  icp: "ICP",
  keyword: "Keyword",
};

const SCOPE_SOURCE_LABELS: Record<TaskScopeRow["source"], string> = {
  auto: "Auto",
  agent: "Agent",
  manual: "Manual",
};

function StatCard({
  label,
  value,
  sub,
  icon: Icon,
}: {
  label: string;
  value: React.ReactNode;
  sub?: string;
  icon: React.ElementType;
}) {
  return (
    <Card className="gap-1.5">
      <CardHeader className="pb-0">
        <CardDescription className="flex items-center gap-1.5">
          <Icon className="size-3.5" /> {label}
        </CardDescription>
        <CardTitle className="text-2xl tabular-nums">{value}</CardTitle>
      </CardHeader>
      {sub && <CardContent className="text-muted-foreground text-xs">{sub}</CardContent>}
    </Card>
  );
}

function GoalRow({
  goal,
  busy,
  editing,
  editText,
  editVuln,
  onEditText,
  onEditVuln,
  onStartEdit,
  onCancel,
  onSave,
  onRemove,
}: {
  goal: TaskGoal;
  busy: boolean;
  editing: boolean;
  editText: string;
  editVuln: string;
  onEditText: (value: string) => void;
  onEditVuln: (value: string) => void;
  onStartEdit: () => void;
  onCancel: () => void;
  onSave: () => void;
  onRemove: () => void;
}) {
  if (editing) {
    return (
      <div className="flex flex-wrap items-center gap-2 rounded-md border px-2.5 py-1.5">
        <Input
          className="h-7 min-w-56 flex-1 text-sm"
          value={editText}
          onChange={(event) => onEditText(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter") onSave();
            if (event.key === "Escape") onCancel();
          }}
          disabled={busy}
          autoFocus
        />
        <Input
          className="h-7 w-32 text-sm"
          placeholder="Vulnerability class (optional)"
          value={editVuln}
          onChange={(event) => onEditVuln(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter") onSave();
            if (event.key === "Escape") onCancel();
          }}
          disabled={busy}
        />
        <Button
          size="sm"
          variant="ghost"
          className="h-6 shrink-0 px-1.5"
          disabled={busy || !editText.trim()}
          onClick={onSave}
        >
          <CheckIcon className="size-3.5 text-emerald-500" />
        </Button>
        <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy} onClick={onCancel}>
          <XIcon className="size-3.5" />
        </Button>
      </div>
    );
  }
  return (
    <div className="flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-sm">
      <StatusBadge domain="goal" value={goal.state} />
      <span className="min-w-0 flex-1 break-words">{goal.text}</span>
      {goal.vulnclass && (
        <span className="bg-muted text-muted-foreground shrink-0 rounded px-1.5 py-0.5 text-xs">{goal.vulnclass}</span>
      )}
      <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy} onClick={onStartEdit}>
        <PencilIcon className="size-3.5" />
      </Button>
      <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy} onClick={onRemove}>
        <Trash2Icon className="size-3.5 text-red-500" />
      </Button>
    </div>
  );
}

function ConstraintRow({
  constraint,
  busy,
  editing,
  editText,
  editKind,
  onEditText,
  onEditKind,
  onStartEdit,
  onCancel,
  onSave,
  onRemove,
}: {
  constraint: TaskConstraint;
  busy: boolean;
  editing: boolean;
  editText: string;
  editKind: TaskConstraint["kind"];
  onEditText: (value: string) => void;
  onEditKind: (value: TaskConstraint["kind"]) => void;
  onStartEdit: () => void;
  onCancel: () => void;
  onSave: () => void;
  onRemove: () => void;
}) {
  if (editing) {
    return (
      <div className="flex flex-wrap items-center gap-2 rounded-md border px-2.5 py-1.5">
        <NativeSelect
          size="sm"
          value={editKind}
          onChange={(event) => onEditKind(event.target.value as TaskConstraint["kind"])}
        >
          <NativeSelectOption value="deny">Deny</NativeSelectOption>
          <NativeSelectOption value="allow">Allow</NativeSelectOption>
        </NativeSelect>
        <Input
          className="h-7 min-w-56 flex-1 text-sm"
          value={editText}
          onChange={(event) => onEditText(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter") onSave();
            if (event.key === "Escape") onCancel();
          }}
          disabled={busy}
          autoFocus
        />
        <Button
          size="sm"
          variant="ghost"
          className="h-6 shrink-0 px-1.5"
          disabled={busy || !editText.trim()}
          onClick={onSave}
        >
          <CheckIcon className="size-3.5 text-emerald-500" />
        </Button>
        <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy} onClick={onCancel}>
          <XIcon className="size-3.5" />
        </Button>
      </div>
    );
  }
  return (
    <div className="flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-sm">
      <span
        className={`shrink-0 rounded px-1.5 py-0.5 text-xs ${
          constraint.kind === "allow"
            ? "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
            : "bg-red-500/15 text-red-600 dark:text-red-400"
        }`}
      >
        {constraint.kind === "allow" ? "Allow" : "Deny"}
      </span>
      <span className="min-w-0 flex-1 break-words">{constraint.text}</span>
      <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy} onClick={onStartEdit}>
        <PencilIcon className="size-3.5" />
      </Button>
      <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy} onClick={onRemove}>
        <Trash2Icon className="size-3.5 text-red-500" />
      </Button>
    </div>
  );
}

export function OverviewTab({ taskId }: { taskId: string }) {
  const [task, setTask] = React.useState<Task | null>(null);
  const [stats, setStats] = React.useState<Stats | null>(null);
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const [findings, setFindings] = React.useState<Finding[]>([]);
  const [coverage, setCoverage] = React.useState<{
    enabled: boolean;
    scope_rows: number;
    denominator: number;
    tested: number;
    pct: number | null;
    by_type: { type: string; total: number; tested: number }[];
  } | null>(null);
  const [rerunning, setRerunning] = React.useState<Set<string>>(() => new Set());
  const [scope, setScope] = React.useState<TaskScopeRow[]>([]);
  const [scopeKind, setScopeKind] = React.useState<TaskScopeRow["kind"]>("root_domain");
  const [scopeValueInput, setScopeValueInput] = React.useState("");
  const [scopeBusy, setScopeBusy] = React.useState(false);
  const [scopeError, setScopeError] = React.useState("");
  const [modelTokens, setModelTokens] = React.useState<ModelTokenStat[]>([]);
  const [goals, setGoals] = React.useState<TaskGoal[]>([]);
  const [goalText, setGoalText] = React.useState("");
  const [goalVuln, setGoalVuln] = React.useState("");
  const [goalBusy, setGoalBusy] = React.useState(false);
  const [goalError, setGoalError] = React.useState("");
  const [editingGoalId, setEditingGoalId] = React.useState<string | null>(null);
  const [editGoalText, setEditGoalText] = React.useState("");
  const [editGoalVuln, setEditGoalVuln] = React.useState("");
  const [constraints, setConstraints] = React.useState<TaskConstraint[]>([]);
  const [constraintText, setConstraintText] = React.useState("");
  const [constraintKind, setConstraintKind] = React.useState<TaskConstraint["kind"]>("deny");
  const [constraintBusy, setConstraintBusy] = React.useState(false);
  const [constraintError, setConstraintError] = React.useState("");
  const [editingConstraintId, setEditingConstraintId] = React.useState<string | null>(null);
  const [editConstraintText, setEditConstraintText] = React.useState("");
  const [editConstraintKind, setEditConstraintKind] = React.useState<TaskConstraint["kind"]>("deny");
  const [authScope, setAuthScope] = React.useState<AuthorizedScope | null>(null);
  const [authText, setAuthText] = React.useState("");
  const [authBusy, setAuthBusy] = React.useState(false);
  const [authError, setAuthError] = React.useState("");
  const authHelpId = React.useId();

  const loadTokens = React.useCallback(async () => {
    try {
      setModelTokens((await api.tokensByModel(taskId)).models);
    } catch {
      // Without PG the endpoint errors and the card stays empty.
    }
  }, [taskId]);

  const loadScope = React.useCallback(async () => {
    try {
      setScope((await api.taskScope(taskId)).scope);
    } catch {
      // Without an asset store the endpoint 503s and the card stays empty.
    }
  }, [taskId]);

  const loadGoals = React.useCallback(async () => {
    try {
      setGoals((await api.taskGoals(taskId)).goals);
    } catch {
      // The next poll retries.
    }
  }, [taskId]);

  const loadConstraints = React.useCallback(async () => {
    try {
      setConstraints((await api.taskConstraints(taskId)).constraints);
    } catch {
      // The next poll retries.
    }
  }, [taskId]);

  const loadAuthScope = React.useCallback(async () => {
    setAuthScope(null);
    setAuthText("");
    setAuthError("");
    try {
      const response = await api.taskAuthorizedScope(taskId);
      setAuthScope(response);
      setAuthText(response.source);
    } catch (reason) {
      setAuthError(reason instanceof Error ? reason.message : "Failed to load authorized scope. Reload and try again.");
    }
  }, [taskId]);

  async function addGoal() {
    const text = goalText.trim();
    if (!text) return;
    setGoalBusy(true);
    setGoalError("");
    try {
      await api.addGoal(taskId, text, goalVuln.trim() || undefined);
      setGoalText("");
      setGoalVuln("");
      await loadGoals();
    } catch (reason) {
      setGoalError(reason instanceof Error ? reason.message : "Failed to add");
    } finally {
      setGoalBusy(false);
    }
  }

  async function saveEditGoal(goal: TaskGoal) {
    const text = editGoalText.trim();
    if (!text) return;
    setGoalBusy(true);
    setGoalError("");
    try {
      await api.updateGoal(taskId, goal.id, text, editGoalVuln.trim() || undefined);
      setEditingGoalId(null);
      setEditGoalText("");
      setEditGoalVuln("");
      await loadGoals();
    } catch (reason) {
      setGoalError(reason instanceof Error ? reason.message : "Failed to save");
    } finally {
      setGoalBusy(false);
    }
  }

  async function removeGoal(goal: TaskGoal) {
    setGoals((current) => current.filter((entry) => entry.id !== goal.id));
    try {
      await api.deleteGoal(taskId, goal.id);
    } catch {
      await loadGoals();
    }
  }

  async function saveAuthScope() {
    if (authBusy || !authScope) return;
    setAuthBusy(true);
    setAuthError("");
    try {
      const response = await api.putTaskAuthorizedScope(taskId, authText, authScope.digest);
      setAuthScope(response);
      setAuthText((current) => (current === authText ? response.source : current));
    } catch (reason) {
      setAuthError(reason instanceof Error ? reason.message : "Failed to save");
    } finally {
      setAuthBusy(false);
    }
  }

  async function addConstraint() {
    const text = constraintText.trim();
    if (!text) return;
    setConstraintBusy(true);
    setConstraintError("");
    try {
      await api.addConstraint(taskId, text, constraintKind);
      setConstraintText("");
      await loadConstraints();
    } catch (reason) {
      setConstraintError(reason instanceof Error ? reason.message : "Failed to add");
    } finally {
      setConstraintBusy(false);
    }
  }

  async function saveEditConstraint(constraint: TaskConstraint) {
    const text = editConstraintText.trim();
    if (!text) return;
    setConstraintBusy(true);
    setConstraintError("");
    try {
      await api.updateConstraint(taskId, constraint.id, text, editConstraintKind);
      setEditingConstraintId(null);
      setEditConstraintText("");
      setEditConstraintKind("deny");
      await loadConstraints();
    } catch (reason) {
      setConstraintError(reason instanceof Error ? reason.message : "Failed to save");
    } finally {
      setConstraintBusy(false);
    }
  }

  async function removeConstraint(constraint: TaskConstraint) {
    setConstraints((current) => current.filter((entry) => entry.id !== constraint.id));
    try {
      await api.deleteConstraint(taskId, constraint.id);
    } catch {
      await loadConstraints();
    }
  }

  async function addScope() {
    const value = scopeValueInput.trim();
    if (!value) return;
    setScopeBusy(true);
    setScopeError("");
    try {
      await api.addTaskScope(taskId, scopeKind, value);
      setScopeValueInput("");
      await loadScope();
    } catch (reason) {
      setScopeError(reason instanceof Error ? reason.message : "Failed to add");
    } finally {
      setScopeBusy(false);
    }
  }

  async function removeScope(row: TaskScopeRow) {
    setScope((current) => current.filter((entry) => entry.id !== row.id));
    try {
      await api.deleteTaskScope(taskId, row.id);
    } catch {
      await loadScope();
    }
  }

  const markRerun = (key: string, on: boolean) =>
    setRerunning((current) => {
      const next = new Set(current);
      if (on) next.add(key);
      else next.delete(key);
      return next;
    });

  async function rerunOne(id: string) {
    markRerun(id, true);
    try {
      await api.rerunIntent(taskId, id);
      setIntents((current) => current.map((node) => (node.id === id ? { ...node, state: "open" } : node)));
    } catch {
      // The next poll shows the block again and the user can retry.
    } finally {
      markRerun(id, false);
    }
  }

  async function rerunAll() {
    markRerun("__all__", true);
    try {
      await api.rerunBlocked(taskId);
      setIntents((current) => current.map((node) => (node.state === "blocked" ? { ...node, state: "open" } : node)));
    } catch {
      // Retryable.
    } finally {
      markRerun("__all__", false);
    }
  }

  React.useEffect(() => {
    let cancelled = false;
    let loading = false;

    const load = async () => {
      if (loading) return;
      loading = true;
      try {
        const [taskResponse, statsResponse, intentsResponse, findingsResponse] = await Promise.all([
          api.task(taskId),
          api.stats(taskId),
          api.intents(taskId),
          api.findings(taskId),
        ]);
        if (cancelled) return;
        const activeTask = statsResponse.active_task;
        setTask(
          activeTask
            ? {
                ...taskResponse,
                in_flight: activeTask.in_flight,
                goals_total: activeTask.goals_total,
                goals_met: activeTask.goals_met,
                engine_mode: statsResponse.engine_mode ?? activeTask.engine_mode,
                paused: activeTask.paused,
              }
            : taskResponse,
        );
        setStats(statsResponse);
        setIntents(intentsResponse);
        setFindings(findingsResponse);
        api
          .taskCoverage(taskId)
          .then((value) => {
            if (!cancelled) setCoverage(value);
          })
          .catch(() => {
            // Coverage may 503 without an asset store; the next poll retries.
          });
      } catch {
        // Transient errors are retried by the next poll.
      } finally {
        loading = false;
      }
    };

    void load();
    void loadScope();
    void loadTokens();
    void loadGoals();
    void loadConstraints();
    void loadAuthScope();
    const timer = setInterval(() => {
      void load();
      void loadTokens();
      void loadGoals();
      void loadConstraints();
    }, POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [taskId, loadScope, loadTokens, loadGoals, loadConstraints, loadAuthScope]);

  const running = intents.filter((node) => node.state === "running");
  const open = intents.filter((node) => node.state === "open");
  const blocked = intents.filter((node) => node.state === "blocked");
  const taskFindings = findings.filter((finding) => finding.task_id === taskId);
  const goalsPct = task?.goals_total ? Math.round(((task.goals_met ?? 0) / task.goals_total) * 100) : 0;
  const tokenTotals = modelTokens.reduce(
    (acc, model) => {
      acc.input += model.input_tokens;
      acc.output += model.output_tokens;
      acc.cacheRead += model.cache_read_tokens;
      acc.cacheWrite += model.cache_write_tokens;
      acc.calls += model.calls;
      return acc;
    },
    { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, calls: 0 },
  );

  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <TargetIcon className="text-primary size-4" /> Task description & goal
          </CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <div className="text-xs font-medium text-muted-foreground">Description</div>
            <p className="text-sm break-words whitespace-pre-wrap">{task?.description?.trim() || "-"}</p>
          </div>
          <div className="flex flex-col gap-1.5">
            <div className="text-xs font-medium text-muted-foreground">Goal</div>
            <p className="text-sm break-words whitespace-pre-wrap">{task?.goal?.trim() || "-"}</p>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <ListChecksIcon className="text-primary size-4" /> Goal management
            <span className="text-muted-foreground text-xs font-normal">
              (final verifiable goals, {goals.length} in total; adds/edits notify the planner and revive the task)
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <Input
              className="h-7 min-w-56 flex-1 text-sm"
              placeholder="Add a goal, e.g. 'gain unauthorized access with an admin account'"
              value={goalText}
              onChange={(event) => setGoalText(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") void addGoal();
              }}
              disabled={goalBusy}
            />
            <Input
              className="h-7 w-32 text-sm"
              placeholder="Vulnerability class (optional)"
              value={goalVuln}
              onChange={(event) => setGoalVuln(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") void addGoal();
              }}
              disabled={goalBusy}
            />
            <Button size="sm" variant="outline" disabled={goalBusy || !goalText.trim()} onClick={() => void addGoal()}>
              <PlusIcon className="size-3.5" /> Add
            </Button>
            {goalError && <span className="text-xs text-red-500">{goalError}</span>}
          </div>
          {goals.length > 0 ? (
            <div className="flex flex-col gap-1.5">
              {goals.map((goal) => (
                <GoalRow
                  key={goal.id}
                  goal={goal}
                  busy={goalBusy}
                  editing={editingGoalId === goal.id}
                  editText={editGoalText}
                  editVuln={editGoalVuln}
                  onEditText={setEditGoalText}
                  onEditVuln={setEditGoalVuln}
                  onStartEdit={() => {
                    setEditingGoalId(goal.id);
                    setEditGoalText(goal.text);
                    setEditGoalVuln(goal.vulnclass ?? "");
                  }}
                  onCancel={() => {
                    setEditingGoalId(null);
                    setEditGoalText("");
                    setEditGoalVuln("");
                  }}
                  onSave={() => void saveEditGoal(goal)}
                  onRemove={() => void removeGoal(goal)}
                />
              ))}
            </div>
          ) : (
            <p className="text-muted-foreground text-sm">
              No goals yet. Once added, the planner dispatches exploration intents from them and judges completion.
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <ShieldCheckIcon className="size-4 shrink-0 text-emerald-500" /> Authorized scope
            <span className="text-muted-foreground text-xs font-normal">
              (program-enforced; deny wins, digest{" "}
              {authScope ? authScope.digest.slice(0, 12) || "unsaved" : authError ? "unavailable" : "loading"}
              {authScope?.open ? ", network execution blocked until an allow rule is saved" : ""})
            </span>
          </CardTitle>
          <CardDescription id={authHelpId}>
            One rule per line: <code>allow example.com</code>, <code>allow *.example.com:8443</code>,{" "}
            <code>allow 10.0.0.0/16</code>, <code>deny admin.example.com</code>. An explicit allow rule is required for
            network execution. DNS results, redirects and HTTP requests are checked by the engagement gateway.
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2" aria-busy={authBusy || (!authScope && !authError)}>
          <textarea
            aria-label="Authorized scope rules"
            aria-describedby={authError ? `${authHelpId} ${authHelpId}-error` : authHelpId}
            readOnly={!authScope}
            className="border-input bg-background placeholder:text-muted-foreground focus-visible:ring-foreground min-h-28 w-full rounded-md border px-3 py-2 font-mono text-xs focus-visible:ring-2 focus-visible:outline-none"
            value={authText}
            placeholder={"allow example.com\ndeny admin.example.com"}
            onChange={(event) => setAuthText(event.target.value)}
            spellCheck={false}
          />
          <div className="flex items-center gap-2">
            <Button
              size="sm"
              aria-disabled={authBusy || !authScope}
              className="focus-visible:ring-foreground"
              onClick={() => void saveAuthScope()}
            >
              {authBusy ? "Saving…" : authScope ? "Save scope" : authError ? "Scope unavailable" : "Loading scope…"}
            </Button>
            {authError ? (
              <span id={`${authHelpId}-error`} role="alert" className="text-destructive min-w-0 break-words text-xs">
                {authError}
              </span>
            ) : null}
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <ShieldAlertIcon className="size-4 text-amber-500" /> Operation constraints
            <span className="text-muted-foreground text-xs font-normal">
              (bounds planner/worker exploration, {constraints.length} in total; changes take effect at the next
              planning round)
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <NativeSelect
              size="sm"
              value={constraintKind}
              onChange={(event) => setConstraintKind(event.target.value as TaskConstraint["kind"])}
            >
              <NativeSelectOption value="deny">Deny</NativeSelectOption>
              <NativeSelectOption value="allow">Allow</NativeSelectOption>
            </NativeSelect>
            <Input
              className="h-7 min-w-56 flex-1 text-sm"
              placeholder="One operation constraint, e.g. 'test only the current port, do not scan other ports'"
              value={constraintText}
              onChange={(event) => setConstraintText(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") void addConstraint();
              }}
              disabled={constraintBusy}
            />
            <Button
              size="sm"
              variant="outline"
              disabled={constraintBusy || !constraintText.trim()}
              onClick={() => void addConstraint()}
            >
              <PlusIcon className="size-3.5" /> Add
            </Button>
            {constraintError && <span className="text-xs text-red-500">{constraintError}</span>}
          </div>
          {constraints.length > 0 ? (
            <div className="flex flex-col gap-1.5">
              {constraints.map((constraint) => (
                <ConstraintRow
                  key={constraint.id}
                  constraint={constraint}
                  busy={constraintBusy}
                  editing={editingConstraintId === constraint.id}
                  editText={editConstraintText}
                  editKind={editConstraintKind}
                  onEditText={setEditConstraintText}
                  onEditKind={setEditConstraintKind}
                  onStartEdit={() => {
                    setEditingConstraintId(constraint.id);
                    setEditConstraintText(constraint.text);
                    setEditConstraintKind(constraint.kind);
                  }}
                  onCancel={() => {
                    setEditingConstraintId(null);
                    setEditConstraintText("");
                    setEditConstraintKind("deny");
                  }}
                  onSave={() => void saveEditConstraint(constraint)}
                  onRemove={() => void removeConstraint(constraint)}
                />
              ))}
            </div>
          ) : (
            <p className="text-muted-foreground text-sm">
              No operation constraints yet. They are extracted automatically from the description/goal at task creation;
              you can also add, edit, or delete them here to bound which operations are allowed/denied.
            </p>
          )}
        </CardContent>
      </Card>

      <TaskInterceptRulesCard taskId={taskId} />

      {coverage && coverage.enabled && coverage.scope_rows > 0 && (
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <TargetIcon className="size-4 text-emerald-500" /> Asset test coverage
              <span className="text-muted-foreground text-xs font-normal">(rough estimate, for reference only)</span>
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex items-baseline gap-3">
              <span className="text-2xl font-semibold tabular-nums">
                {coverage.pct != null ? Math.round(coverage.pct * 100) + "%" : "-"}
              </span>
              <span className="text-muted-foreground text-sm">
                Tested {coverage.tested} / in scope {coverage.denominator}
              </span>
            </div>
            {coverage.pct != null && <Progress value={Math.round(coverage.pct * 100)} />}
            {coverage.by_type.length > 0 && (
              <div className="flex flex-wrap gap-1.5 text-xs">
                {coverage.by_type.map((bucket) => (
                  <span key={bucket.type} className="bg-muted rounded px-1.5 py-0.5">
                    <span className="text-muted-foreground">{bucket.type}</span>{" "}
                    <span className="font-medium tabular-nums">
                      {bucket.tested}/{bucket.total}
                    </span>
                  </span>
                ))}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <CoinsIcon className="size-4 text-amber-500" /> LLM token usage
            <span className="text-muted-foreground text-xs font-normal">
              (per model{tokenTotals.calls > 0 ? `, ${tokenTotals.calls} calls in total` : ""})
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          {modelTokens.length > 0 ? (
            <>
              <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1 text-sm">
                <span className="tabular-nums">
                  <span className="text-muted-foreground">Input </span>
                  <span className="font-semibold">{fmtTokens(tokenTotals.input)}</span>
                </span>
                <span className="tabular-nums">
                  <span className="text-muted-foreground">Output </span>
                  <span className="font-semibold">{fmtTokens(tokenTotals.output)}</span>
                </span>
                <span className="tabular-nums">
                  <span className="text-muted-foreground">Cache read </span>
                  <span className="font-semibold">{fmtTokens(tokenTotals.cacheRead)}</span>
                </span>
                <span className="tabular-nums">
                  <span className="text-muted-foreground">Cache hit rate </span>
                  <span className="font-semibold text-emerald-500">
                    {cacheHitRate(tokenTotals.cacheRead, tokenTotals.input)}
                  </span>
                </span>
              </div>
              <div className="overflow-x-auto">
                <table className="w-full text-sm">
                  <thead>
                    <tr className="text-muted-foreground border-b text-left text-xs">
                      <th className="py-1.5 pr-3 font-medium">Model</th>
                      <th className="py-1.5 pr-3 text-right font-medium">Calls</th>
                      <th className="py-1.5 pr-3 text-right font-medium">Input</th>
                      <th className="py-1.5 pr-3 text-right font-medium">Output</th>
                      <th className="py-1.5 pr-3 text-right font-medium">Cache read</th>
                      <th className="py-1.5 text-right font-medium">Hit rate</th>
                    </tr>
                  </thead>
                  <tbody>
                    {modelTokens.map((model) => (
                      <tr key={model.model} className="border-b last:border-0">
                        <td className="max-w-[16rem] truncate py-1.5 pr-3 font-mono text-xs" title={model.model}>
                          {model.model}
                        </td>
                        <td className="py-1.5 pr-3 text-right tabular-nums">{model.calls}</td>
                        <td className="py-1.5 pr-3 text-right tabular-nums">{fmtTokens(model.input_tokens)}</td>
                        <td className="py-1.5 pr-3 text-right tabular-nums">{fmtTokens(model.output_tokens)}</td>
                        <td className="py-1.5 pr-3 text-right tabular-nums">{fmtTokens(model.cache_read_tokens)}</td>
                        <td className="py-1.5 text-right tabular-nums text-emerald-500">
                          {cacheHitRate(model.cache_read_tokens, model.input_tokens)}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          ) : (
            <p className="text-muted-foreground text-sm">
              No LLM usage yet (the task has made no calls, or records are still being written).
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <ShieldCheckIcon className="size-4 text-emerald-500" /> Test scope
            <span className="text-muted-foreground text-xs font-normal">
              (coverage denominator + authorization boundary, {scope.length} in total)
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <NativeSelect
              size="sm"
              value={scopeKind}
              onChange={(event) => setScopeKind(event.target.value as TaskScopeRow["kind"])}
            >
              <NativeSelectOption value="root_domain">Root domain</NativeSelectOption>
              <NativeSelectOption value="subdomain">Subdomain</NativeSelectOption>
              <NativeSelectOption value="ip">IP</NativeSelectOption>
              <NativeSelectOption value="cidr">CIDR</NativeSelectOption>
              <NativeSelectOption value="icp">ICP</NativeSelectOption>
              <NativeSelectOption value="keyword">Keyword</NativeSelectOption>
              <NativeSelectOption value="company">Company</NativeSelectOption>
            </NativeSelect>
            <Input
              className="h-7 w-56 text-sm"
              placeholder={
                scopeKind === "company"
                  ? "Company name or id"
                  : scopeKind === "ip" || scopeKind === "cidr"
                    ? "e.g. 10.0.0.1 or 10.0.0.0/24"
                    : scopeKind === "icp"
                      ? "e.g. Beijing ICP No.12345678-1"
                      : scopeKind === "keyword"
                        ? "e.g. a company-name keyword"
                        : "e.g. example.com"
              }
              value={scopeValueInput}
              onChange={(event) => setScopeValueInput(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") void addScope();
              }}
              disabled={scopeBusy}
            />
            <Button
              size="sm"
              variant="outline"
              disabled={scopeBusy || !scopeValueInput.trim()}
              onClick={() => void addScope()}
            >
              <PlusIcon className="size-3.5" /> Add
            </Button>
            {scopeError && <span className="text-xs text-red-500">{scopeError}</span>}
          </div>
          {scope.length > 0 ? (
            <div className="flex flex-col gap-1.5">
              {scope.map((row) => (
                <div key={row.id} className="flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-sm">
                  <span className="bg-muted text-muted-foreground shrink-0 rounded px-1.5 py-0.5 text-xs">
                    {SCOPE_KIND_LABELS[row.kind]}
                  </span>
                  <span className="min-w-0 flex-1 truncate font-mono text-xs">{scopeValue(row)}</span>
                  <span className="text-muted-foreground shrink-0 text-xs">{SCOPE_SOURCE_LABELS[row.source]}</span>
                  {row.task_id.toString() === taskId ? (
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 shrink-0 px-1.5"
                      onClick={() => void removeScope(row)}
                    >
                      <Trash2Icon className="size-3.5 text-red-500" />
                    </Button>
                  ) : (
                    <span className="text-muted-foreground shrink-0 text-xs">Inherited</span>
                  )}
                </div>
              ))}
            </div>
          ) : (
            <p className="text-muted-foreground text-sm">
              No test scope yet; once added it serves as the asset coverage denominator.
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <ActivityIcon className="size-4 text-blue-500" /> Heartbeat
          </CardTitle>
        </CardHeader>
        <CardContent className="grid grid-cols-2 gap-4 sm:grid-cols-4">
          <div>
            <div className="text-xs text-muted-foreground">Engine state</div>
            <StatusBadge
              domain="engine"
              value={stats?.engine_mode ?? task?.engine_mode ?? "idle"}
              dot
              className="mt-1"
            />
          </div>
          <div>
            <div className="text-xs text-muted-foreground">Running workers</div>
            <div className="mt-1 text-lg font-semibold tabular-nums">{running.length}</div>
          </div>
          <div>
            <div className="text-xs text-muted-foreground">Last activity</div>
            <div className="mt-1 inline-flex items-center gap-1 text-sm">
              <ClockIcon className="size-3.5" />
              {task?.last_activity ? new Date(task.last_activity).toLocaleTimeString("en-US") : "-"}
            </div>
          </div>
          <div>
            <div className="text-xs text-muted-foreground">
              Goals {task?.goals_met ?? 0}/{task?.goals_total ?? 0}
            </div>
            <Progress value={goalsPct} className="mt-2" />
          </div>
          {task?.completed_unix && task.completed_unix > 0 ? (
            <div>
              <div className="text-xs text-muted-foreground">Completed at</div>
              <div className="mt-1 inline-flex items-center gap-1 text-sm">
                <ClockIcon className="size-3.5" />
                {new Date(task.completed_unix * 1000).toLocaleString("en-US")}
              </div>
            </div>
          ) : null}
        </CardContent>
      </Card>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-3">
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-sm">
              <TargetIcon className="size-4" /> Running intents
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {running.slice(0, 6).map((intent) => (
              <div key={intent.id} className="flex items-center gap-2 text-sm">
                <StatusBadge domain="intent" value={intent.state} />
                <span className="min-w-0 flex-1 truncate">{intent.payload}</span>
              </div>
            ))}
            {running.length === 0 && <p className="text-sm text-muted-foreground">No running intents</p>}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-sm">
              <AlertTriangleIcon className="size-4 text-amber-500" /> Needs attention
            </CardTitle>
          </CardHeader>
          <CardContent className="grid grid-cols-2 gap-3 text-sm">
            <div>
              <div className="text-2xl font-semibold tabular-nums text-red-600">{taskFindings.length}</div>
              <div className="text-xs text-muted-foreground">Confirmed vulnerabilities</div>
            </div>
            <div>
              <div className="text-2xl font-semibold tabular-nums text-blue-600">{running.length}</div>
              <div className="text-xs text-muted-foreground">Running</div>
            </div>
            <div>
              <div className="text-2xl font-semibold tabular-nums">{open.length}</div>
              <div className="text-xs text-muted-foreground">frontier open</div>
            </div>
            <div>
              <div className="text-2xl font-semibold tabular-nums text-red-600">{blocked.length}</div>
              <div className="text-xs text-muted-foreground">Blocked intents</div>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-sm">
              <BugIcon className="size-4 text-red-500" /> Recent findings
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {taskFindings.slice(0, 6).map((finding) => (
              <div key={finding.id} className="flex items-center gap-2 text-sm">
                <StatusBadge domain="severity" value={finding.severity} dot />
                <span className="min-w-0 flex-1 truncate">{finding.summary}</span>
              </div>
            ))}
            {taskFindings.length === 0 && <p className="text-sm text-muted-foreground">No findings yet</p>}
          </CardContent>
        </Card>
      </div>

      {blocked.length > 0 && (
        <Card className="border-red-500/30">
          <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
            <CardTitle className="flex items-center gap-2 text-sm">
              <AlertTriangleIcon className="size-4 text-red-500" /> Blocked/errored intents
              <span className="text-muted-foreground text-xs font-normal">
                ({blocked.length} in total, re-runnable)
              </span>
            </CardTitle>
            <Button size="sm" variant="outline" disabled={rerunning.has("__all__")} onClick={() => void rerunAll()}>
              <RefreshCwIcon className={`size-3.5 ${rerunning.has("__all__") ? "animate-spin" : ""}`} />
              Re-run all
            </Button>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {blocked.slice(0, 20).map((intent) => (
              <div key={intent.id} className="flex items-center gap-2 text-sm">
                <StatusBadge domain="intent" value={intent.state} />
                <span className="min-w-0 flex-1 truncate">{intent.payload}</span>
                <Button
                  size="sm"
                  variant="ghost"
                  className="h-7 shrink-0 px-2 text-xs"
                  disabled={rerunning.has(intent.id)}
                  onClick={() => void rerunOne(intent.id)}
                >
                  <RefreshCwIcon className={`size-3 ${rerunning.has(intent.id) ? "animate-spin" : ""}`} />
                  Re-run
                </Button>
              </div>
            ))}
            {blocked.length > 20 && (
              <p className="text-xs text-muted-foreground">
                Only the first 20 are shown; click "Re-run all" to handle the remaining {blocked.length - 20}.
              </p>
            )}
          </CardContent>
        </Card>
      )}

      <div className="grid grid-cols-2 gap-4 lg:grid-cols-3">
        <StatCard label="Open intents" value={open.length} icon={ShieldCheckIcon} sub="frontier open" />
        <StatCard label="Confirmed findings" value={taskFindings.length} icon={BugIcon} sub="this task" />
        <StatCard
          label="Total intents"
          value={intents.length}
          icon={AlertTriangleIcon}
          sub="all intents of this task"
        />
      </div>
    </div>
  );
}
