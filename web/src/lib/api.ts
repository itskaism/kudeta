// SPDX-License-Identifier: AGPL-3.0-or-later
// Backend client. `/api/*` is proxied to the Go service by next.config rewrites.

import type { ChatMention } from "@/lib/chat-mentions";
import { MOCK } from "@/lib/mock/enabled";
import type {
  ActiveFindingRetest,
  Activity,
  Agent,
  AgentDetail,
  AgentTrigger,
  APIToken,
  ArchiveBatchItem,
  Asset,
  AssetInterceptRule,
  AssetInterceptRuleInput,
  Audit,
  AuthorizedScope,
  BatchCategoryItem,
  BatchControlItem,
  ChatAttachment,
  CommandRecord,
  Company,
  CompanyScopeMutation,
  CompanyScopeRule,
  Conversation,
  ConvTokenSummary,
  CoverageAssetRefs,
  CoverageGraphData,
  DailyTokenBucket,
  DeleteTaskOptions,
  DeleteTaskResult,
  Edge,
  EvidenceBodyPreview,
  ExplorationNodePage,
  ExplorationNodeQuery,
  Finding,
  FindingAssetTree,
  FindingDeepenResponse,
  FindingGroupsPage,
  FindingQuery,
  FindingRetest,
  FindingStats,
  FindingStatus,
  FindingsPage,
  FindingTraffic,
  FindingTrafficDetail,
  IntentAsset,
  InterceptApprovalFilter,
  InterceptApprovalRow,
  InterceptDetail,
  InterceptExecution,
  InterceptPending,
  InterceptRule,
  JudgeConfig,
  JudgeUsage,
  LLMOAuthCompleteResponse,
  LLMOAuthPollResponse,
  LLMOAuthPoolAccountStatus,
  LLMOAuthStartRequest,
  LLMOAuthStartResponse,
  LLMPoolStatus,
  LLMProfile,
  LLMProviderCatalogEntry,
  LLMRecordDetail,
  LLMRecordItem,
  LLMRetryOverride,
  LLMRetryPolicy,
  LLMTask,
  MCPServer,
  MCPTool,
  MissingSkill,
  ModelTokenStat,
  NotificationChannel,
  NotificationDelivery,
  NotificationFilter,
  NotificationMeta,
  Operator,
  OperatorQuestion,
  OperatorRole,
  PromptVar,
  PromptVersion,
  RuntimeAgent,
  RuntimeAgentControlAction,
  RuntimeAgentControlResult,
  RuntimeMessage,
  RuntimeMessagePage,
  RuntimeRoster,
  SessionTokenUsage,
  Settings,
  Severity,
  SkillCall,
  SkillItem,
  SpawnRuntimeAgentInput,
  SpilledArtifactSlice,
  SSProject,
  SSTask,
  Stats,
  Task,
  TaskArchive,
  TaskArchivePage,
  TaskAssetMutation,
  TaskAssetScopeMutation,
  TaskBudgetUpdateInput,
  TaskBudgetUsage,
  TaskCategory,
  TaskConstraint,
  TaskCredential,
  TaskCredentialInput,
  TaskGoal,
  TaskLLMResolutions,
  TaskNode,
  TaskRuntimeTimelineResponse,
  TaskScopeRow,
  TaskTemplate,
  TaskUsageBreakdown,
  TokenTotal,
  TokenUsage,
  Tool,
  ToolStat,
  TrafficDetail,
  TrafficEvidenceRef,
  TrafficEvidenceRole,
  TrafficHost,
  TrafficPassiveResp,
  TrafficReplayRequest,
  TrafficReplayResponse,
  TrafficResp,
  UnifiedSessionItem,
  UnifiedSessionsResponse,
  UpdateCheck,
  UsageStats,
  WorkspaceFile,
  WorkspaceListing,
} from "@/lib/types";

export type FindingExportFormat = "md-single" | "md-zip" | "csv" | "json" | "sarif" | "html";

function getToken(): string | null {
  return typeof window === "undefined" ? null : localStorage.getItem("kudeta_token");
}

export async function http<T>(path: string, init?: RequestInit): Promise<T> {
  if (MOCK) {
    // A static import ships the demo fixtures in every API consumer's initial bundle.
    const { mockHandle } = await import("@/lib/mock/handler");
    return mockHandle<T>(init?.method ?? "GET", path, init?.body ?? null);
  }

  const token = getToken();
  const response = await fetch(`/api${path}`, {
    ...init,
    headers: {
      ...(init?.body ? { "Content-Type": "application/json" } : {}),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(init?.headers as Record<string, string> | undefined),
    },
  });

  if (response.status === 401) {
    let payload: { error?: unknown; totp_required?: unknown } = {};
    try {
      payload = (await response.json()) as typeof payload;
    } catch {
      // Empty body.
    }
    if (path !== "/auth/login" && typeof window !== "undefined") {
      localStorage.removeItem("kudeta_token");
      document.cookie = "kudeta_token=; path=/; max-age=0";
      window.location.href = "/login";
    }
    const error = new Error(typeof payload.error === "string" ? payload.error : "Unauthorized") as Error & {
      status?: number;
      totpRequired?: boolean;
    };
    error.status = 401;
    error.totpRequired = payload.totp_required === true;
    throw error;
  }

  if (!response.ok) {
    let message = `${init?.method ?? "GET"} ${path}: ${response.status}`;
    try {
      const payload = (await response.json()) as { error?: unknown };
      if (typeof payload.error === "string" && payload.error.trim()) message = payload.error.trim();
    } catch {
      // Keep the status-based fallback.
    }
    const error = new Error(message) as Error & { status?: number };
    error.status = response.status;
    throw error;
  }

  if (response.status === 204) return undefined as T;
  return response.json();
}

export function sseUrl(path: string): string {
  const base =
    process.env.NEXT_PUBLIC_SSE_BASE ??
    (process.env.NODE_ENV !== "production" && typeof window !== "undefined"
      ? `${window.location.protocol}//${window.location.hostname}:8787`
      : "");
  const token = getToken();
  const separator = path.includes("?") ? "&" : "?";
  return token ? `${base}${path}${separator}token=${encodeURIComponent(token)}` : `${base}${path}`;
}

const get = <T>(path: string) => http<T>(path);
const post = <T>(path: string, body?: unknown) =>
  http<T>(path, { method: "POST", body: body ? JSON.stringify(body) : undefined });
const put = <T>(path: string, body?: unknown) =>
  http<T>(path, { method: "PUT", body: body ? JSON.stringify(body) : undefined });
const patch = <T>(path: string, body?: unknown) =>
  http<T>(path, { method: "PATCH", body: body ? JSON.stringify(body) : undefined });
const del = <T>(path: string, body?: unknown) =>
  http<T>(path, { method: "DELETE", body: body ? JSON.stringify(body) : undefined });

const arr = <T>(value: T[] | null | undefined): T[] => value ?? [];
const taskQuery = (task?: string, separator: "?" | "&" = "?") =>
  task ? `${separator}task=${encodeURIComponent(task)}` : "";

function normalizeSessionTimestamp(value?: string | null, fallbackUnix?: number, fallback?: string): string {
  if (value?.trim()) return value;
  if (fallbackUnix && fallbackUnix > 0) return new Date(fallbackUnix * 1000).toISOString();
  return fallback ?? "";
}

function compareUnifiedSessions(a: UnifiedSessionItem, b: UnifiedSessionItem): number {
  if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
  if (a.updated_at !== b.updated_at) return a.updated_at > b.updated_at ? -1 : 1;
  return a.key.localeCompare(b.key);
}

function findingFilterParams(query: Omit<FindingQuery, "page" | "pageSize">): URLSearchParams {
  const params = new URLSearchParams();
  if (query.severity && query.severity !== "all") params.set("severity", query.severity);
  if (query.status && query.status !== "all") params.set("status", query.status);
  if (query.vulnclass && query.vulnclass !== "all") params.set("vulnclass", query.vulnclass);
  if (query.task && query.task !== "all") params.set("task_id", query.task);
  if (query.query?.trim()) params.set("q", query.query.trim());
  if (query.sort) params.set("sort", query.sort);
  if (query.assetScope) params.set("asset_scope", query.assetScope);
  return params;
}

function interceptPageQuery(page: number, size: number, filter: InterceptApprovalFilter) {
  const query = new URLSearchParams({ page: String(page), size: String(size) });
  if (filter.status) query.set("status", filter.status);
  if (filter.decision_source) query.set("decision_source", filter.decision_source);
  return query.toString();
}

function mockReport(_task?: string): string {
  return `# Kudeta penetration test report: Acme Corp

## Overview
- Scope: acme.com (incl. www / admin / api / shop / vpn subdomains)
- Confirmed findings: 6 (High 3 · Medium 3 · Low 2)
- Engine mode: exploring

## Key findings
1. **[High] Default admin credentials** admin.acme.com admin/admin123 → full backend takeover.
2. **[High] SQL injection** www.acme.com/search?q= → can read the acme_prod database.
3. **[High] IDOR** api.acme.com/v1/orders?id= → can read other users' orders without authorization (incl. phone numbers/addresses).
4. **[Medium] Reflected XSS**, **exposed .git source**, **login without rate limiting**.

## Recommendations
- Enforce admin password changes + enable MFA and ban default credentials.
- Parameterize search endpoint queries and encode output.
- Add object-level authorization checks to the API (IDOR) and rotate to a strong JWT secret.

> (demo) This report is generated from mock data for UI demonstration only.`;
}

async function multipart<T>(path: string, files: File[]): Promise<T> {
  const form = new FormData();
  for (const file of files) form.append("file", file);
  const token = getToken();
  const response = await fetch(`/api${path}`, {
    method: "POST",
    headers: token ? { Authorization: `Bearer ${token}` } : {},
    body: form,
  });
  if (!response.ok) throw new Error(`Upload failed: ${response.status}`);
  return response.json() as Promise<T>;
}

export const api = {
  health: () => get<{ ok: boolean; service: string; version: string }>("/health"),

  authStatus: () => get<{ initialized: boolean; setup_token_required: boolean }>("/auth/status"),
  totpStatus: () => get<{ enabled: boolean }>("/auth/totp/status"),
  totpSetup: () => post<{ otpauth_url: string; secret: string }>("/auth/totp/setup", {}),
  totpEnable: (code: string) => post<{ enabled: boolean; recovery_codes: string[] }>("/auth/totp/enable", { code }),
  totpDisable: (password: string) => post<{ enabled: boolean }>("/auth/totp/disable", { password }),
  login: (username: string, password: string, totp?: string) =>
    post<{ token: string }>("/auth/login", { username, password, ...(totp ? { totp } : {}) }),
  initPassword: (password: string, setupToken: string) =>
    post<{ token: string }>("/auth/init", { password, setup_token: setupToken.trim() }),
  changePassword: (oldPassword: string, newPassword: string) =>
    post<{ ok: boolean }>("/auth/change-password", { old_password: oldPassword, new_password: newPassword }),

  operators: () => get<{ operators: Operator[] }>("/operators").then((r) => arr(r.operators)),
  createOperator: (input: { username: string; password: string; role: OperatorRole }) =>
    post<Operator>("/operators", input),
  updateOperator: (id: number, input: { role?: OperatorRole; disabled?: boolean }) =>
    patch<Operator>(`/operators/${id}`, input),
  deleteOperator: (id: number) => del<{ ok: boolean }>(`/operators/${id}`),
  resetOperatorPassword: (id: number, password: string) =>
    post<{ ok: boolean }>(`/operators/${id}/password`, { password }),

  apiTokens: (operatorId?: number) =>
    get<{ tokens: APIToken[] }>(`/auth/tokens${operatorId ? `?operator_id=${operatorId}` : ""}`).then((r) =>
      arr(r.tokens),
    ),
  createAPIToken: (input: { name: string; role?: OperatorRole; operatorId?: number }) =>
    post<{ token: string; record: APIToken }>("/auth/tokens", {
      name: input.name,
      role: input.role,
      operator_id: input.operatorId,
    }),
  revokeAPIToken: (id: number) => del<{ ok: boolean }>(`/auth/tokens/${id}`),

  sessions: async (): Promise<UnifiedSessionsResponse> => {
    try {
      const response = await get<UnifiedSessionsResponse>("/sessions");
      return {
        sessions: arr(response.sessions),
        ...(response.degraded?.length ? { degraded: response.degraded } : {}),
      };
    } catch (error) {
      if ((error as { status?: number } | null)?.status !== 404) throw error;
      const [conversationsResult, tasksResult] = await Promise.allSettled([api.conversations(), api.tasks()]);
      if (conversationsResult.status === "rejected" && tasksResult.status === "rejected") {
        throw tasksResult.reason ?? conversationsResult.reason;
      }
      const sessions: UnifiedSessionItem[] = [];
      const degraded: string[] = [];

      if (tasksResult.status === "fulfilled") {
        for (const task of tasksResult.value.tasks) {
          const findings = task.findings;
          const findingsCount =
            (findings?.critical ?? 0) + (findings?.high ?? 0) + (findings?.medium ?? 0) + (findings?.low ?? 0);
          const title = task.name?.trim() || task.description?.trim() || task.goal?.trim() || `Task #${task.id}`;
          sessions.push({
            key: `task:${task.id}`,
            kind: "task",
            id: task.id,
            title,
            status: task.status,
            pinned: Boolean(task.pinned),
            archived: false,
            running: task.status === "running",
            active_agents: task.in_flight ?? 0,
            pending_approvals: 0,
            pending_questions: 0,
            findings_count: findingsCount,
            updated_at: normalizeSessionTimestamp(task.last_activity, task.last_activity_unix, task.created_at),
            created_at: task.created_at,
          });
        }
      } else {
        degraded.push("tasks");
      }

      if (conversationsResult.status === "fulfilled") {
        for (const conversation of conversationsResult.value) {
          const id = String(conversation.id);
          const running = Boolean(conversation.running);
          const title = conversation.title?.trim() || `Conversation #${id}`;
          sessions.push({
            key: `conversation:${id}`,
            kind: "conversation",
            id,
            title,
            status: running ? "running" : "idle",
            agent_key: conversation.agent_key,
            pinned: Boolean(conversation.pinned),
            archived: false,
            running,
            active_agents: running ? 1 : 0,
            pending_approvals: 0,
            pending_questions: 0,
            findings_count: 0,
            updated_at: conversation.updated_at || conversation.created_at,
            created_at: conversation.created_at,
          });
        }
      } else {
        degraded.push("conversations");
      }

      sessions.sort(compareUnifiedSessions);
      return {
        sessions,
        ...(degraded.length ? { degraded } : {}),
      };
    }
  },
  tasks: () =>
    get<{ tasks: Task[]; active: string }>("/tasks").then((response) => ({
      tasks: arr(response.tasks),
      active: response.active ?? "",
    })),
  task: (id: string) => get<Task>(`/tasks/${encodeURIComponent(id)}`),
  createTask: (input: {
    name?: string;
    categoryId?: number;
    description: string;
    goal: string;
    llmProfileIds?: number[];
    sourceTaskIds?: string[];
    companyIds?: number[];
    timeoutSeconds?: number;
    seedFirstIntent?: boolean;
    planHeartbeatSeconds?: number;
    coverageEnabled?: boolean;
    interceptRules?: AssetInterceptRuleInput[];
    credentials?: TaskCredentialInput[];
  }) =>
    post<Task>("/tasks", {
      name: input.name ?? "",
      category_id: input.categoryId ?? null,
      description: input.description,
      goal: input.goal,
      llm_profile_ids: input.llmProfileIds ?? [],
      source_task_ids: input.sourceTaskIds ?? [],
      company_ids: input.companyIds ?? [],
      timeout_seconds: input.timeoutSeconds ?? 0,
      seed_first_intent: input.seedFirstIntent ?? false,
      plan_heartbeat_seconds: input.planHeartbeatSeconds ?? 0,
      coverage_enabled: input.coverageEnabled ?? true,
      intercept_rules: input.interceptRules ?? [],
      credentials: input.credentials ?? [],
    }),
  taskCategories: () =>
    get<{ categories: TaskCategory[] }>("/task-categories").then((response) => arr(response.categories)),
  updateTask: (id: string, input: { name?: string; pinned?: boolean }) => patch<Task>(`/tasks/${id}`, input),
  renameTask: (id: string, name: string) => patch<Task>(`/tasks/${id}`, { name }),
  pinTask: (id: string, pinned: boolean) => patch<Task>(`/tasks/${id}`, { pinned }),
  createTaskCategory: (name: string) => post<TaskCategory>("/task-categories", { name }),
  taskCredentials: (id: string) => get<TaskCredential[]>(`/tasks/${id}/credentials`).then(arr),
  addTaskCredential: (id: string, input: TaskCredentialInput) =>
    post<TaskCredential>(`/tasks/${id}/credentials`, input),
  deleteTaskCredential: (id: string, credentialId: number) => del(`/tasks/${id}/credentials/${credentialId}`),
  renameTaskCategory: (id: number, name: string) => patch<TaskCategory>(`/task-categories/${id}`, { name }),
  deleteTaskCategory: (id: number) => del<{ deleted: number }>(`/task-categories/${id}`),
  updateTaskCategory: (taskId: string, categoryId?: number) =>
    patch<Task>(`/tasks/${taskId}/category`, { category_id: categoryId ?? null }),
  updateTasksCategory: (taskIds: string[], categoryId?: number) =>
    post<{ items: BatchCategoryItem[]; category: TaskCategory | null }>("/tasks/category/batch", {
      task_ids: taskIds,
      category_id: categoryId ?? null,
    }),
  taskTemplates: () =>
    get<{ templates: TaskTemplate[] }>("/task-templates").then((response) => arr(response.templates)),
  createTaskTemplate: (
    input: Pick<TaskTemplate, "name" | "description" | "goal" | "category_id" | "intercept_rules">,
  ) => post<TaskTemplate>("/task-templates", input),
  updateTaskTemplate: (
    id: number,
    input: Partial<Pick<TaskTemplate, "name" | "description" | "goal" | "category_id" | "intercept_rules">>,
  ) => patch<TaskTemplate>(`/task-templates/${id}`, input),
  deleteTaskTemplate: (id: number) => del<{ deleted: number }>(`/task-templates/${id}`),
  updateTaskLLMProfiles: (id: string, llmProfileIds: number[], activeLLMProfileId?: number) =>
    put<{
      id: string;
      llm_profile_ids: number[];
      active_llm_profile_id?: number;
      llm_failover_state: string;
      reopened_intents: number;
      switch_event?: Activity;
    }>(`/tasks/${id}/llm`, {
      llm_profile_ids: llmProfileIds,
      active_llm_profile_id: activeLLMProfileId ?? null,
    }),
  deleteTask: (id: string, options: DeleteTaskOptions) => del<DeleteTaskResult>(`/tasks/${id}`, options),
  controlTask: (id: string, action: "pause" | "resume") =>
    post<{ id: string; paused: boolean; queued: boolean; status: string }>(`/tasks/${id}/control`, { action }),
  controlTasksBatch: (taskIds: string[], action: "pause" | "resume") =>
    post<{ items: BatchControlItem[] }>("/tasks/control/batch", { task_ids: taskIds, action }),
  taskArchives: (input?: { page?: number; size?: number; q?: string; state?: string }) => {
    const query = new URLSearchParams();
    query.set("page", String(input?.page ?? 1));
    query.set("size", String(input?.size ?? 20));
    if (input?.q) query.set("q", input.q);
    if (input?.state) query.set("state", input.state);
    return get<TaskArchivePage>(`/task-archives?${query.toString()}`).then((response) => ({
      ...response,
      items: arr(response.items),
    }));
  },
  taskArchive: (id: number) => get<TaskArchive>(`/task-archives/${id}`),
  archiveTask: (id: string) => post<TaskArchive>(`/tasks/${id}/archive`),
  archiveTasks: (taskIds: string[]) =>
    post<{ items: ArchiveBatchItem[] }>("/tasks/archive/batch", { task_ids: taskIds }),
  restoreTaskArchive: (id: number) => post<TaskArchive>(`/task-archives/${id}/restore`),
  restoreTaskArchives: (archiveIds: number[]) =>
    post<{ items: ArchiveBatchItem[] }>("/task-archives/restore/batch", { archive_ids: archiveIds }),
  deleteTaskArchive: (id: number) => del<TaskArchive>(`/task-archives/${id}`),
  deleteTaskArchives: (archiveIds: number[]) =>
    post<{ items: ArchiveBatchItem[] }>("/task-archives/delete/batch", { archive_ids: archiveIds }),
  controlIntent: (
    taskId: string,
    intentId: string,
    action: "pause" | "resume" | "cancel",
    reason?: string,
    mode?: "soft" | "hard",
  ) =>
    post<{
      id: number;
      state: "paused" | "open" | "deleted" | "";
      deleted?: { intents: number; facts: number; findings: number; activities: number };
    }>(`/tasks/${taskId}/intents/${intentId}/control`, { action, reason: reason ?? "", mode: mode ?? "soft" }),
  taskAgents: (taskId: string) => get<RuntimeRoster>(`/tasks/${taskId}/agents`),
  spawnTaskAgent: (taskId: string, input: SpawnRuntimeAgentInput) =>
    post<{ agent: RuntimeAgent; created: boolean }>(`/tasks/${taskId}/agents`, input),
  taskAgentMessages: (taskId: string, agentId: number, after = 0, limit = 50) => {
    const query = new URLSearchParams({ after: String(after), limit: String(limit) });
    return get<RuntimeMessagePage>(`/tasks/${taskId}/agents/${agentId}/messages?${query.toString()}`).then(
      (response) => ({ messages: arr(response.messages), next_after: response.next_after ?? 0 }),
    );
  },
  taskRuntimeMessages: (taskId: string, after = 0, limit = 100): Promise<TaskRuntimeTimelineResponse> => {
    const query = new URLSearchParams({ after: String(after), limit: String(limit) });
    return get<TaskRuntimeTimelineResponse>(`/tasks/${encodeURIComponent(taskId)}/messages?${query.toString()}`).then(
      (response) => ({ messages: arr(response.messages), next_after: response.next_after ?? after }),
    );
  },
  sendTaskAgentMessage: (
    taskId: string,
    agentId: number,
    input: { client_id: string; body: string; reply_to_id?: number; resume?: boolean },
  ) => post<{ message: RuntimeMessage; created: boolean }>(`/tasks/${taskId}/agents/${agentId}/messages`, input),
  controlRuntimeAgent: (taskId: string, agentId: number, action: RuntimeAgentControlAction, message?: string) =>
    post<RuntimeAgentControlResult>(
      `/tasks/${encodeURIComponent(taskId)}/agents/${agentId}/control`,
      message !== undefined ? { action, message } : { action },
    ),
  taskLLMResolution: (id: string) => get<TaskLLMResolutions>(`/tasks/${id}/llm/resolution`),
  rerunIntent: (taskId: string, intentId: string) =>
    post<{ id: string; reopened: number }>(`/tasks/${taskId}/intents/${intentId}/rerun`),
  rerunBlocked: (taskId: string) => post<{ id: string; reopened: number }>(`/tasks/${taskId}/intents/rerun-blocked`),
  setActive: (id: string) => post<{ active: string }>("/active", { id }),

  stats: (task?: string) => get<Stats>(`/stats${taskQuery(task)}`),
  taskCoverage: (id: string) =>
    get<{
      enabled: boolean;
      scope_rows: number;
      denominator: number;
      tested: number;
      pct: number | null;
      by_type: { type: string; total: number; tested: number }[];
    }>(`/tasks/${id}/coverage`),
  taskCoverageGraph: (id: string) => get<CoverageGraphData>(`/tasks/${id}/coverage-graph`),
  usageStats: (days = 365) => get<UsageStats>(`/tokens/usage?days=${days}`),
  taskGoals: (id: string) =>
    get<{ goals: TaskGoal[] | null }>(`/tasks/${id}/goals`).then((response) => ({ goals: arr(response.goals) })),
  addGoal: (id: string, text: string, vulnclass?: string) =>
    post<TaskGoal>(`/tasks/${id}/goals`, { text, vulnclass: vulnclass ?? "" }),
  updateGoal: (id: string, goalId: string, text: string, vulnclass?: string) =>
    patch<TaskGoal>(`/tasks/${id}/goals/${goalId}`, { text, vulnclass: vulnclass ?? "" }),
  deleteGoal: (id: string, goalId: string) => del<{ ok: boolean }>(`/tasks/${id}/goals/${goalId}`),

  taskConstraints: (id: string) =>
    get<{ constraints: TaskConstraint[] | null }>(`/tasks/${id}/constraints`).then((response) => ({
      constraints: arr(response.constraints),
    })),
  addConstraint: (id: string, text: string, kind: TaskConstraint["kind"]) =>
    post<TaskConstraint>(`/tasks/${id}/constraints`, { text, kind }),
  updateConstraint: (id: string, constraintId: string, text: string, kind: TaskConstraint["kind"]) =>
    patch<TaskConstraint>(`/tasks/${id}/constraints/${constraintId}`, { text, kind }),
  deleteConstraint: (id: string, constraintId: string) =>
    del<{ ok: boolean }>(`/tasks/${id}/constraints/${constraintId}`),

  taskInterceptRules: (id: string) =>
    get<{ rules: AssetInterceptRule[] | null }>(`/tasks/${id}/intercept-rules`).then((response) => arr(response.rules)),
  createTaskInterceptRule: (id: string, rule: AssetInterceptRuleInput) =>
    post<AssetInterceptRule>(`/tasks/${id}/intercept-rules`, rule),
  updateTaskInterceptRule: (id: string, ruleId: number, rule: AssetInterceptRuleInput) =>
    put<AssetInterceptRule>(`/tasks/${id}/intercept-rules/${ruleId}`, rule),
  deleteTaskInterceptRule: (id: string, ruleId: number) =>
    del<{ deleted: boolean }>(`/tasks/${id}/intercept-rules/${ruleId}`),
  toggleTaskInterceptRule: (id: string, ruleId: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/tasks/${id}/intercept-rules/${ruleId}/toggle`, { enabled }),

  taskScope: (id: string) => get<{ scope: TaskScopeRow[] }>(`/tasks/${id}/scope`),
  addTaskScope: (id: string, kind: string, value: string, reason?: string) =>
    post<TaskScopeRow>(`/tasks/${id}/scope`, { kind, value, reason }),
  deleteTaskScope: (id: string, scopeId: number) => del<{ ok: boolean }>(`/tasks/${id}/scope/${scopeId}`),
  taskAssetRefs: (id: string, assetId: number) => get<CoverageAssetRefs>(`/tasks/${id}/asset-refs?asset_id=${assetId}`),

  workspaceList: (path = "") => get<WorkspaceListing>(`/workspace/list?path=${encodeURIComponent(path)}`),
  workspaceRead: (path: string) => get<WorkspaceFile>(`/workspace/read?path=${encodeURIComponent(path)}`),
  workspaceWrite: (path: string, content: string) =>
    post<{ ok: boolean; path: string }>("/workspace/write", { path, content }),
  workspaceMkdir: (path: string) => post<{ ok: boolean; path: string }>("/workspace/mkdir", { path }),
  workspaceDelete: (path: string) => del<{ ok: boolean }>(`/workspace/delete?path=${encodeURIComponent(path)}`),
  workspaceUpload: async (dir: string, files: File[]) => {
    if (MOCK) return { uploaded: files.length };
    return multipart<{ uploaded: number }>(`/workspace/upload?path=${encodeURIComponent(dir)}`, files);
  },
  workspaceDownload: async (path: string) => {
    let blob: Blob;
    if (MOCK) {
      blob = new Blob([`(demo) Sample download content of ${path}.`], { type: "text/plain" });
    } else {
      const token = getToken();
      const response = await fetch(`/api/workspace/download?path=${encodeURIComponent(path)}`, {
        headers: token ? { Authorization: `Bearer ${token}` } : {},
      });
      if (!response.ok) throw new Error(`Download failed: ${response.status}`);
      blob = await response.blob();
    }
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = path.split("/").pop() || "download";
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
    URL.revokeObjectURL(url);
  },

  assets: (type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(`/assets?type=${type}&limit=${limit}&offset=${offset}`).then(
      (response) => ({ assets: response?.assets ?? [], total: response?.total ?? response?.count ?? 0 }),
    ),
  searchAssets: (dsl: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?dsl=${encodeURIComponent(dsl)}${type ? `&type=${encodeURIComponent(type)}` : ""}&limit=${limit}&offset=${offset}`,
    ).then((response) => ({ assets: response?.assets ?? [], total: response?.total ?? response?.count ?? 0 })),
  assetCounts: (taskId = "") =>
    get<Record<string, number>>(`/assets/counts${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ""}`),
  deleteAssets: (ids: number[]) =>
    http<{ deleted: number }>("/assets", { method: "DELETE", body: JSON.stringify({ ids }) }),
  taskAssets: (taskId: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?task_id=${encodeURIComponent(taskId)}&type=${encodeURIComponent(type)}&limit=${limit}&offset=${offset}`,
    ).then((response) => ({ assets: response?.assets ?? [], total: response?.total ?? response?.count ?? 0 })),
  searchTaskAssets: (taskId: string, dsl: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?task_id=${encodeURIComponent(taskId)}&dsl=${encodeURIComponent(dsl)}&type=${encodeURIComponent(type)}&limit=${limit}&offset=${offset}`,
    ).then((response) => ({ assets: response?.assets ?? [], total: response?.total ?? response?.count ?? 0 })),
  attachTaskAssets: (taskId: string, assetIds: number[], sourceSummary: string) =>
    post<TaskAssetMutation>(`/tasks/${taskId}/assets`, { asset_ids: assetIds, source_summary: sourceSummary }),
  registerTaskAssetScopes: (taskId: string, scope: CompanyScopeRule[]) =>
    post<TaskAssetScopeMutation>(`/tasks/${taskId}/assets`, { scope }),
  detachTaskAsset: (taskId: string, assetId: number) => del<{ detached: number }>(`/tasks/${taskId}/assets/${assetId}`),
  taskIntentAssets: (taskId: string) =>
    get<{ assets: IntentAsset[] }>(`/tasks/${taskId}/intent-assets`).then((response) => arr(response.assets)),

  companies: () => get<Company[]>("/companies").then(arr),
  createCompany: (name: string, scope: CompanyScopeRule[]) =>
    post<{ id: number; created: boolean; scope_added?: number; scope_invalid?: number; scope_errors?: string[] }>(
      "/companies",
      { name, scope },
    ),
  addCompanyScope: (id: number, scope: CompanyScopeRule[], reason = "") =>
    post<CompanyScopeMutation>(`/companies/${id}/scope`, { scope, reason }),
  updateCompanyScope: (id: number, scope: CompanyScopeRule[], reason = "") =>
    post<CompanyScopeMutation>(`/companies/${id}/scope`, { scope, reason, reset: true }),
  deleteCompany: (id: number, deleteAssets = false) =>
    http<{ deleted: number; assets_deleted: number }>(`/companies/${id}`, {
      method: "DELETE",
      body: JSON.stringify({ delete_assets: deleteAssets }),
    }),

  frontier: (task?: string) => get<TaskNode[]>(`/exploration/frontier${taskQuery(task)}`).then(arr),
  findings: (task?: string) => get<Finding[]>(`/exploration/findings${taskQuery(task)}`).then(arr),
  findingsPage: (query: FindingQuery) => {
    const params = findingFilterParams(query);
    params.set("page", String(query.page));
    params.set("limit", String(query.pageSize));
    return get<FindingsPage>(`/exploration/findings?${params.toString()}`);
  },
  findingGroups: (query: FindingQuery) => {
    const params = findingFilterParams(query);
    params.set("page", String(query.page));
    params.set("limit", String(query.pageSize));
    return get<FindingGroupsPage>(`/exploration/findings/groups?${params.toString()}`);
  },
  findingAssetTree: (query: Omit<FindingQuery, "page" | "pageSize">) =>
    get<FindingAssetTree>(`/exploration/findings/asset-tree?${findingFilterParams(query).toString()}`),
  findingStats: () => get<FindingStats>("/exploration/findings/stats"),
  exportFindings: async (opts: {
    format: FindingExportFormat;
    scope: "filtered" | "all" | "selected";
    filters?: Omit<FindingQuery, "page" | "pageSize">;
    ids?: string[];
  }) => {
    const params = new URLSearchParams({ format: opts.format, scope: opts.scope });
    if (opts.scope === "selected") {
      params.set("ids", (opts.ids ?? []).join(","));
    } else if (opts.scope === "filtered" && opts.filters) {
      for (const [key, value] of findingFilterParams(opts.filters)) params.set(key, value);
    }
    const token = getToken();
    const response = await fetch(`/api/exploration/findings/export?${params.toString()}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!response.ok) throw new Error(`export: ${response.status}`);
    const blob = await response.blob();
    const disposition = response.headers.get("Content-Disposition") ?? "";
    const filename =
      disposition.match(/filename="?([^"]+)"?/)?.[1] ??
      (opts.format === "sarif"
        ? "findings-export.sarif.json"
        : opts.format === "html"
          ? "findings-export.html"
          : "findings-export");
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = filename;
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
    URL.revokeObjectURL(url);
  },
  getFinding: (id: string, contextTaskId?: string) =>
    get<Finding>(
      `/exploration/findings/${id}${contextTaskId ? `?context_task=${encodeURIComponent(contextTaskId)}` : ""}`,
    ),
  findingTraffic: (id: string, contextTask?: string) =>
    get<FindingTraffic>(
      `/exploration/findings/${id}/traffic${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
    ),
  bindFindingTraffic: (id: string, trafficRefs: TrafficEvidenceRef[], contextTask?: string) =>
    post<FindingTraffic>(
      `/exploration/findings/${id}/traffic${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { traffic_refs: trafficRefs },
    ),
  editFindingTraffic: (
    id: string,
    bindingId: string,
    version: number,
    fields: { role: TrafficEvidenceRole; note: string },
    contextTask?: string,
  ) =>
    patch<FindingTraffic>(
      `/exploration/findings/${id}/traffic/${bindingId}${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { version, ...fields },
    ),
  removeFindingTraffic: (id: string, bindingId: string, version: number, contextTask?: string) =>
    del<FindingTraffic>(
      `/exploration/findings/${id}/traffic/${bindingId}${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { version },
    ),
  orderFindingTraffic: (id: string, bindingIds: string[], version: number, contextTask?: string) =>
    http<FindingTraffic>(
      `/exploration/findings/${id}/traffic/order${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { method: "PUT", body: JSON.stringify({ binding_ids: bindingIds, version }) },
    ),
  findingTrafficDetail: (id: string, bindingId: string, contextTask?: string) =>
    get<FindingTrafficDetail>(
      `/exploration/findings/${id}/traffic/${bindingId}${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
    ),
  findingTrafficBody: (
    id: string,
    bindingId: string,
    side: "request" | "response",
    offset: number,
    contextTask?: string,
  ) =>
    get<EvidenceBodyPreview>(
      `/exploration/findings/${id}/traffic/${bindingId}/body?side=${side}&offset=${offset}${contextTask ? `&context_task=${encodeURIComponent(contextTask)}` : ""}`,
    ),
  downloadFindingTrafficBody: async (
    id: string,
    bindingId: string,
    side: "request" | "response",
    contextTask?: string,
  ) => {
    const token = getToken();
    const response = await fetch(
      `/api/exploration/findings/${id}/traffic/${bindingId}/body?side=${side}&download=1${contextTask ? `&context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { headers: token ? { Authorization: `Bearer ${token}` } : {} },
    );
    if (!response.ok) {
      const error = await response.json().catch(() => ({ error: "Download failed" }));
      throw new Error(error.error ?? "Download failed");
    }
    const blob = await response.blob();
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = `evidence-${bindingId}-${side}.bin`;
    anchor.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  },
  findingLineage: (id: string) => get<{ nodes: TaskNode[]; edges: Edge[] }>(`/exploration/findings/${id}/lineage`),
  setFindingStatus: (id: string, status: FindingStatus) => patch<Finding>(`/exploration/findings/${id}`, { status }),
  setFindingSeverity: (id: string, severity: Severity) => patch<Finding>(`/exploration/findings/${id}`, { severity }),
  updateFinding: (
    id: string,
    fields: {
      name?: string;
      vulnclass?: string;
      severity?: Severity;
      status?: FindingStatus;
      cvss_vector?: string;
      cvss_score?: number | null;
      cwe_id?: string;
    },
  ) => patch<Finding>(`/exploration/findings/${id}`, fields),
  deleteFinding: (id: string) => del<{ deleted: boolean; id: number }>(`/exploration/findings/${id}`),
  findingRetests: (id: string) =>
    get<{ retests: FindingRetest[] }>(`/exploration/findings/${encodeURIComponent(id)}/retests`).then((response) =>
      arr(response.retests),
    ),
  activeFindingRetests: () =>
    get<{ retests: ActiveFindingRetest[] }>("/exploration/findings/retests/active").then((response) =>
      arr(response.retests),
    ),
  startFindingRetest: (id: string, notes: string) =>
    post<{ retest: FindingRetest; created: boolean }>(`/exploration/findings/${encodeURIComponent(id)}/retests`, {
      notes,
    }),
  deepenFinding: (id: string, description: string) =>
    post<FindingDeepenResponse>(`/exploration/findings/${id}/deepen`, { description }),
  intents: (task?: string) => get<TaskNode[]>(`/exploration/intents${taskQuery(task)}`).then(arr),
  tokenStats: (task?: string) =>
    get<{ workers: TokenUsage[]; sessions: SessionTokenUsage[]; total: TokenTotal }>(
      `/exploration/tokens${taskQuery(task)}`,
    ).then((response) => ({ workers: arr(response.workers), sessions: arr(response.sessions), total: response.total })),
  tokenDaily: (days = 30) => get<DailyTokenBucket[]>(`/tokens/daily?days=${days}`).then(arr),
  conversationTokens: () => get<ConvTokenSummary[]>("/tokens/conversations").then(arr),
  explorationGraph: (task?: string) =>
    get<{ nodes: TaskNode[]; edges: Edge[] }>(`/exploration/graph${taskQuery(task)}`),
  explorationNodes: (task: string, query: ExplorationNodeQuery = {}) => {
    const params = new URLSearchParams();
    if (task) params.set("task", task);
    params.set("page", String(query.page ?? 1));
    params.set("size", String(query.size ?? 20));
    if (query.kinds?.length) params.set("kind", query.kinds.join(","));
    if (query.states?.length) params.set("state", query.states.join(","));
    if (query.q?.trim()) params.set("q", query.q.trim());
    if (query.order === "asc") params.set("order", "asc");
    return get<ExplorationNodePage>(`/exploration/nodes?${params.toString()}`).then((response) => ({
      items: arr(response.items),
      total: response.total ?? 0,
      page: response.page ?? 1,
      size: response.size ?? query.size ?? 20,
      edges: arr(response.edges),
      refs: response.refs ?? {},
      assets: response.assets ?? {},
    }));
  },
  activity: (task?: string, opts?: { intent?: string; since?: number; limit?: number; signal?: AbortSignal }) => {
    const params = new URLSearchParams();
    if (task) params.set("task", task);
    if (opts?.intent) params.set("intent", opts.intent);
    if (opts?.since) params.set("since", String(opts.since));
    if (opts?.limit) params.set("limit", String(opts.limit));
    return http<{ items: Activity[]; cursor: number }>(
      `/exploration/activity?${params.toString()}`,
      opts?.signal ? { signal: opts.signal } : undefined,
    ).then((response) => ({
      items: arr(response.items),
      cursor: response.cursor ?? 0,
    }));
  },
  activityDetail: (id: number, task?: string) =>
    get<{ detail: string }>(`/exploration/activity/${id}${taskQuery(task)}`),
  activityHistory: (task: string, session: string, before = 0, limit = 200) => {
    const params = new URLSearchParams({ session, limit: String(limit) });
    if (task) params.set("task", task);
    if (before > 0) params.set("before", String(before));
    return get<{ items: Activity[]; snapshot_cursor: number; earliest_cursor: number; has_more: boolean }>(
      `/exploration/activity/history?${params.toString()}`,
    ).then((response) => ({
      items: arr(response.items),
      snapshotCursor: response.snapshot_cursor ?? 0,
      earliestCursor: response.earliest_cursor ?? 0,
      hasMore: !!response.has_more,
    }));
  },
  intentsPage: (task: string, before = 0, limit = 300) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (task) params.set("task", task);
    params.set("before", String(before > 0 ? before : 0));
    params.set("page", "1");
    return get<{ items: TaskNode[]; has_more: boolean }>(`/exploration/intents?${params.toString()}`).then(
      (response) => ({
        items: arr(response.items),
        hasMore: !!response.has_more,
      }),
    );
  },
  mainSessions: (task: string) =>
    get<{ sessions: { seq: number; created_at: string }[]; current: number }>(
      `/exploration/main-sessions${taskQuery(task)}`,
    ).then((response) => ({ sessions: arr(response.sessions), current: response.current ?? 0 })),
  newMainSession: (task: string) =>
    post<{ seq: number; created_at: string; current: number }>(`/exploration/main-session/new${taskQuery(task)}`),

  audit: (task?: string) => get<Audit>(`/audit${taskQuery(task)}`),
  traffic: (
    page = 0,
    size = 100,
    host = "",
    method = "",
    query = "",
    opts: {
      body?: string;
      path?: string;
      status?: string;
      respMin?: string;
      respMax?: string;
      sort?: string;
      order?: string;
    } = {},
  ) =>
    get<TrafficResp>(
      `/traffic?page=${page}&size=${size}` +
        (host ? `&host=${encodeURIComponent(host)}` : "") +
        (method && method !== "all" ? `&method=${encodeURIComponent(method)}` : "") +
        (query ? `&q=${encodeURIComponent(query)}` : "") +
        (opts.body ? `&body=${encodeURIComponent(opts.body)}` : "") +
        (opts.path ? `&path=${encodeURIComponent(opts.path)}` : "") +
        (opts.status && opts.status !== "all" ? `&status=${encodeURIComponent(opts.status)}` : "") +
        (opts.respMin ? `&resp_min=${encodeURIComponent(opts.respMin)}` : "") +
        (opts.respMax ? `&resp_max=${encodeURIComponent(opts.respMax)}` : "") +
        (opts.sort ? `&sort=${encodeURIComponent(opts.sort)}` : "") +
        (opts.order ? `&order=${encodeURIComponent(opts.order)}` : ""),
    ),
  trafficExchange: (id: string) => get<TrafficDetail>(`/traffic/exchange?id=${encodeURIComponent(id)}`),
  trafficHosts: () => get<{ hosts: TrafficHost[] }>("/traffic/hosts"),
  importTrafficHAR: (rawJson: string) =>
    http<{ imported: number; skipped: number; failed: number }>("/traffic/import/har", {
      method: "POST",
      body: rawJson,
    }),
  exportTrafficHAR: async (params?: { host?: string; taskId?: string; limit?: number; redact?: boolean }) => {
    const query = new URLSearchParams();
    if (params?.host) query.set("host", params.host);
    if (params?.taskId) query.set("task_id", params.taskId);
    if (params?.limit) query.set("limit", String(params.limit));
    if (params?.redact !== false) query.set("redact", "1");
    const qs = query.toString();
    const token = getToken();
    const res = await fetch(`/api/traffic/export/har${qs ? `?${qs}` : ""}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!res.ok) throw new Error((await res.text()) || `HTTP ${res.status}`);
    return res.blob();
  },
  diffIdentityTraffic: (exchangeIdA: string, exchangeIdB: string) =>
    post<{
      exchange_a: { id: string; method: string; url: string; status: number; resp_len: number; auth_headers: string[] };
      exchange_b: { id: string; method: string; url: string; status: number; resp_len: number; auth_headers: string[] };
      status_same: boolean;
      body_exact_same: boolean;
      body_len_delta: number;
      similarity: number;
      json_keys: { compared: boolean; shared?: string[]; only_a?: string[]; only_b?: string[] };
      verdict: string;
    }>("/traffic/diff-identity", { exchange_id_a: exchangeIdA, exchange_id_b: exchangeIdB }),
  emergencyStopStatus: () =>
    get<{ active: boolean; reason?: string; updated_by?: string; updated_at?: string }>("/system/emergency-stop"),
  activateEmergencyStop: (reason: string) =>
    post<{
      freeze: { active: boolean; reason?: string; updated_by?: string; updated_at?: string };
      paused_tasks: number;
      cancelled_chats: number;
    }>("/system/emergency-stop", { reason }),
  resumeEmergencyStop: (reason = "") =>
    post<{ freeze: { active: boolean; reason?: string; updated_by?: string; updated_at?: string } }>(
      "/system/emergency-resume",
      { reason },
    ),
  auditEvents: (params?: { action?: string; limit?: number; offset?: number }) => {
    const query = new URLSearchParams();
    if (params?.action) query.set("action", params.action);
    if (params?.limit) query.set("limit", String(params.limit));
    if (params?.offset) query.set("offset", String(params.offset));
    const qs = query.toString();
    return get<{
      items: Array<{
        id: number;
        created_at: string;
        actor: string;
        action: string;
        resource_type?: string;
        resource_id?: string;
        detail?: Record<string, unknown>;
      }>;
      total: number;
    }>(`/system/audit-events${qs ? `?${qs}` : ""}`);
  },
  exportConfigSnapshot: async () => {
    const token = getToken();
    const res = await fetch("/api/system/config-snapshot", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!res.ok) throw new Error((await res.text()) || `HTTP ${res.status}`);
    return res.blob();
  },
  importConfigSnapshot: (rawJson: string) =>
    http<{ applied_settings: number; skipped_settings: number; created_categories: number }>(
      "/system/config-snapshot",
      { method: "POST", body: rawJson },
    ),
  trafficPassiveScan: (params?: { host?: string; taskId?: string; minSeverity?: string; limit?: number }) => {
    const query = new URLSearchParams();
    if (params?.host) query.set("host", params.host);
    if (params?.taskId) query.set("task_id", params.taskId);
    if (params?.minSeverity && params.minSeverity !== "all") query.set("min_severity", params.minSeverity);
    if (params?.limit) query.set("limit", String(params.limit));
    const qs = query.toString();
    return get<TrafficPassiveResp>(`/traffic/passive${qs ? `?${qs}` : ""}`).then((response) => ({
      enabled: !!response.enabled,
      count: response.count ?? 0,
      findings: arr(response.findings),
    }));
  },
  trafficReplay: (input: TrafficReplayRequest) => post<TrafficReplayResponse>("/traffic/replay", input),
  trafficDeleteHost: (host: string) => del<{ deleted: number }>(`/traffic?host=${encodeURIComponent(host)}`),
  trafficDeleteHosts: (hosts: string[]) => del<{ deleted: number }>("/traffic/hosts", { hosts }),
  trafficDeleteAll: () => del<{ deleted: number; reclaimed: number }>("/traffic/all"),

  settings: () => get<Settings>("/settings"),
  setSettings: (settings: Partial<Settings>) => put<Settings>("/settings", settings),
  testWebSearch: (payload: {
    web_search_backend?: string;
    web_search_proxy?: string;
    web_search_searxng_url?: string;
    brave_search_api_key?: string;
    tavily_search_api_key?: string;
  }) => post<{ ok: boolean; error?: string; count?: number; backend?: string }>("/settings/web-search/test", payload),

  notifyMeta: () => get<NotificationMeta>("/notify/meta"),
  notifyChannels: () =>
    get<{ channels: NotificationChannel[] }>("/notify/channels").then((response) => arr(response.channels)),
  notifyCreateChannel: (payload: {
    name: string;
    kind: string;
    enabled?: boolean;
    mode?: string;
    config: Record<string, unknown>;
    filter?: NotificationFilter;
    rate_per_min?: number;
  }) => post<{ id: number }>("/notify/channels", payload),
  notifyUpdateChannel: (
    id: number,
    payload: {
      name?: string;
      kind?: string;
      enabled?: boolean;
      mode?: string;
      config?: Record<string, unknown>;
      filter?: NotificationFilter;
      rate_per_min?: number;
    },
  ) => patch<{ id: number }>(`/notify/channels/${id}`, payload),
  notifyDeleteChannel: (id: number) => del<{ ok: boolean }>(`/notify/channels/${id}`),
  notifyTestChannel: (id: number) => post<{ ok: boolean; latency_ms: number }>(`/notify/channels/${id}/test`),
  notifyDeliveries: (query: { channelId?: number; state?: string; page?: number; pageSize?: number } = {}) => {
    const params = new URLSearchParams();
    if (query.channelId) params.set("channel_id", String(query.channelId));
    if (query.state) params.set("state", query.state);
    params.set("page", String(query.page ?? 1));
    params.set("page_size", String(query.pageSize ?? 50));
    return get<{ deliveries: NotificationDelivery[]; total: number; page: number; page_size: number }>(
      `/notify/deliveries?${params.toString()}`,
    ).then((response) => ({ ...response, deliveries: arr(response.deliveries) }));
  },
  notifyRetryDelivery: (id: number) => post<{ ok: boolean }>(`/notify/deliveries/${id}/retry`),

  report: async (task?: string) => {
    if (MOCK) return mockReport(task);
    const token = getToken();
    const response = await fetch(`/api/report${taskQuery(task)}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!response.ok) throw Object.assign(new Error(`report: ${response.status}`), { status: response.status });
    return response.text();
  },
  chatMentions: (kind: string, query: string, signal?: AbortSignal, cursor = "") =>
    http<{ items: ChatMention[]; next_cursor?: string }>(
      `/chat/mentions?${new URLSearchParams({ kind, q: query, cursor })}`,
      { signal },
    ),
  chat: (message: string, task?: string, attachments?: ChatAttachment[], seg?: number) =>
    post<{ reply: string; mode: string }>(`/chat${taskQuery(task)}`, { message, attachments, seg }),
  chatStatus: (taskId: string) => get<{ running: boolean }>(`/tasks/${taskId}/chat/status`),
  operatorQuestions: (owner: "tasks" | "conversations", id: string, signal?: AbortSignal) =>
    http<{ questions: OperatorQuestion[] }>(`/${owner}/${encodeURIComponent(id)}/operator-questions`, { signal }),
  answerOperatorQuestion: (
    owner: "tasks" | "conversations",
    id: string,
    question: string,
    answer: { run_id: string; choices: string[]; note: string; decline: boolean },
  ) =>
    post<{ status: string }>(
      `/${owner}/${encodeURIComponent(id)}/operator-questions/${encodeURIComponent(question)}/answer`,
      answer,
    ),
  operatorQuestionImage: async (
    owner: "tasks" | "conversations",
    id: string,
    question: string,
    signal?: AbortSignal,
  ) => {
    const token = getToken();
    const response = await fetch(
      `/api/${owner}/${encodeURIComponent(id)}/operator-questions/${encodeURIComponent(question)}/image`,
      { signal, headers: token ? { Authorization: `Bearer ${token}` } : {} },
    );
    if (!response.ok) throw new Error(`Screenshot could not be loaded (${response.status}).`);
    return response.blob();
  },
  chatUpload: async (scope: "task" | "session" | "staging", id: string, files: File[]) => {
    if (MOCK)
      return {
        attachments: files.map((file) => ({
          name: file.name,
          path: `uploads/${file.name}`,
          size: file.size,
          abs: `/mock/${file.name}`,
        })),
      };
    const form = new FormData();
    for (const file of files) form.append("file", file);
    const token = getToken();
    const response = await fetch(`/api/chat/upload?scope=${scope}&id=${encodeURIComponent(id)}`, {
      method: "POST",
      headers: token ? { Authorization: `Bearer ${token}` } : {},
      body: form,
    });
    if (!response.ok) throw new Error(`Upload failed: ${response.status} ${await response.text()}`);
    return response.json() as Promise<{ attachments: ChatAttachment[] }>;
  },
  stopChat: (taskId: string) => post<{ status: string }>(`/tasks/${taskId}/chat/stop`, {}),
  gc: (ttl = 86400) => post<{ removed: number }>(`/gc?ttl=${ttl}`, {}),

  getLLM: () =>
    get<{
      configured: boolean;
      provider: string;
      model: string;
      base_url: string;
      proxy?: string;
      key_set: boolean;
      rate_per_second?: number;
      rate_per_minute?: number;
      context_window_k?: number;
      thinking_type?: string;
      reasoning_effort?: string;
    }>("/llm"),
  setLLM: (
    provider: string,
    model: string,
    base_url: string,
    api_key: string,
    rate_per_second = 0,
    rate_per_minute = 0,
    proxy = "",
    context_window_k = 0,
  ) => post("/llm", { provider, model, base_url, proxy, api_key, rate_per_second, rate_per_minute, context_window_k }),
  testLLM: (
    provider: string,
    model: string,
    base_url: string,
    api_key: string,
    proxy = "",
    thinking_type = "",
    reasoning_effort = "",
    profile_id?: number,
    streaming = true,
    session_header_key = "",
  ) =>
    post<{ ok: boolean; error?: string; latency_ms?: number; model?: string; reply?: string }>("/llm/test", {
      provider,
      model,
      base_url,
      proxy,
      api_key,
      thinking_type,
      reasoning_effort,
      profile_id,
      streaming,
      session_header_key,
    }),
  llmProfiles: () => get<{ profiles: LLMProfile[] }>("/llm/profiles").then((response) => arr(response.profiles)),
  saveLLMProfile: (profile: {
    id?: number;
    name: string;
    format: string;
    model: string;
    base_url?: string;
    proxy?: string;
    api_key?: string;
    rate_per_second?: number;
    rate_per_minute?: number;
    max_concurrency?: number;
    context_window_k?: number;
    thinking_type?: string;
    reasoning_effort?: string;
    priority?: number;
    pool_exclude?: boolean;
    streaming?: boolean;
    max_tokens?: number;
    max_tokens_field?: string;
    session_header_key?: string;
    retry?: LLMRetryOverride;
  }) => post<{ id: number }>("/llm/profiles", profile),
  deleteLLMProfile: (id: string) => del<{ deleted: number }>(`/llm/profiles/${id}`),
  activateLLMProfile: (id: string) => post<{ ok: boolean }>("/llm/profiles/active", { id: Number(id) }),
  llmPool: () => get<LLMPoolStatus>("/llm/pool"),
  resetLLMPool: (id?: string) => post<LLMPoolStatus>("/llm/pool/reset", { id: id ? Number(id) : 0 }),
  llmRetryPolicy: () => get<LLMRetryPolicy>("/llm/retry-policy"),
  saveLLMRetryPolicy: (policy: LLMRetryPolicy) => post<LLMRetryPolicy>("/llm/retry-policy", policy),
  fetchLLMModels: (provider: string, base_url: string, api_key: string, proxy = "", profile_id?: number) =>
    post<{ ok: boolean; error?: string; models?: string[] }>("/llm/models", {
      provider,
      base_url,
      api_key,
      proxy,
      profile_id,
    }),
  discoverLocalLLMs: () =>
    get<{ gateways: Array<{ name: string; format: string; base_url: string; models: string[] }> }>(
      "/llm/discover-local",
    ).then((response) => arr(response.gateways)),
  llmProviders: () =>
    get<{ providers: LLMProviderCatalogEntry[] }>("/llm/providers").then((response) => arr(response.providers)),
  startLLMOAuth: (input: LLMOAuthStartRequest) => post<LLMOAuthStartResponse>("/llm/oauth/start", input),
  completeLLMOAuth: (sessionId: string, code: string) =>
    post<LLMOAuthCompleteResponse>("/llm/oauth/complete", { session_id: sessionId, code }),
  pollLLMOAuth: (sessionId: string) => post<LLMOAuthPollResponse>("/llm/oauth/poll", { session_id: sessionId }),
  refreshLLMOAuth: (profileId: string) =>
    post<{ ok: boolean; profile: LLMProfile }>(`/llm/oauth/${encodeURIComponent(profileId)}/refresh`, {}),
  disconnectLLMOAuth: (profileId: string) => del<{ ok: boolean }>(`/llm/oauth/${encodeURIComponent(profileId)}`),
  llmOAuthAccounts: (profileId: string) =>
    get<{ profile_id: string; accounts: LLMOAuthPoolAccountStatus[] }>(
      `/llm/oauth/${encodeURIComponent(profileId)}/accounts`,
    ).then((response) => arr(response.accounts)),
  llmOAuthAccountRefresh: (profileId: string, accountId: string) =>
    post<{ ok: boolean; account_id?: string; accounts?: LLMOAuthPoolAccountStatus[]; profile?: LLMProfile }>(
      `/llm/oauth/${encodeURIComponent(profileId)}/accounts/${encodeURIComponent(accountId)}/refresh`,
      {},
    ),
  llmOAuthAccountClearCooldown: (profileId: string, accountId: string) =>
    post<{ ok: boolean; account_id?: string; accounts?: LLMOAuthPoolAccountStatus[] }>(
      `/llm/oauth/${encodeURIComponent(profileId)}/accounts/${encodeURIComponent(accountId)}/clear-cooldown`,
      {},
    ),
  deleteLLMOAuthPoolAccount: (profileId: string, accountId: string) =>
    del<{ ok: boolean }>(`/llm/oauth/${encodeURIComponent(profileId)}/accounts/${encodeURIComponent(accountId)}`),

  taskBudget: (taskId: string) => get<TaskBudgetUsage>(`/tasks/${encodeURIComponent(taskId)}/budget`),
  updateTaskBudget: (taskId: string, input: TaskBudgetUpdateInput) =>
    put<TaskBudgetUsage>(`/tasks/${encodeURIComponent(taskId)}/budget`, input),
  taskUsageBreakdown: (taskId: string) =>
    get<TaskUsageBreakdown>(`/tasks/${encodeURIComponent(taskId)}/usage-breakdown`).then((response) => ({
      ...response,
      by_worker: arr(response.by_worker),
      by_role: arr(response.by_role),
    })),
  readTaskArtifact: (taskId: string, name: string, offset = 0, limit = 16384, signal?: AbortSignal) =>
    http<SpilledArtifactSlice>(
      `/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(name)}?offset=${Math.max(0, Math.floor(offset))}&limit=${Math.max(1024, Math.min(65536, Math.floor(limit)))}`,
      signal ? { signal } : undefined,
    ),
  fetchChatAttachment: async (
    scope: "task" | "session" | "staging",
    id: string,
    path: string,
    signal?: AbortSignal,
  ): Promise<Blob> => {
    const token = getToken();
    const qs = new URLSearchParams({ scope, id, path });
    const response = await fetch(`/api/chat/attachment?${qs.toString()}`, {
      method: "GET",
      headers: token ? { Authorization: `Bearer ${token}` } : {},
      signal,
    });
    if (!response.ok) {
      throw Object.assign(new Error(`Attachment unavailable (${response.status})`), { status: response.status });
    }
    return response.blob();
  },
  taskEventsUrl: (taskId: string) => sseUrl(`/api/tasks/${encodeURIComponent(taskId)}/events`),

  agents: () => get<{ agents: Agent[] }>("/agents").then((response) => arr(response.agents)),
  getAgent: (key: string) => get<AgentDetail>(`/agents/${key}`),
  createAgent: (key: string, name: string, description = "") => post<Agent>("/agents", { key, name, description }),
  updateAgent: (key: string, name: string, description = "") =>
    patch<{ ok: boolean }>(`/agents/${key}`, { name, description }),
  deleteAgent: (key: string) => del<{ deleted: string }>(`/agents/${key}`),

  conversations: () =>
    get<{ conversations: Conversation[] }>("/conversations").then((response) => arr(response.conversations)),
  createConversation: (agent_key: string, title = "", llm_profile_id?: number | null) =>
    post<Conversation>("/conversations", { agent_key, title, llm_profile_id: llm_profile_id ?? null }),
  updateConversation: (id: number, input: { title?: string; pinned?: boolean }) =>
    patch<Conversation>(`/conversations/${id}`, input),
  renameConversation: (id: number, title: string) => patch<Conversation>(`/conversations/${id}`, { title }),
  pinConversation: (id: number, pinned: boolean) => patch<Conversation>(`/conversations/${id}`, { pinned }),
  updateConversationProfile: (id: number, llm_profile_id: number | null) =>
    patch<{ ok: boolean }>(`/conversations/${id}/profile`, { llm_profile_id }),
  deleteConversation: (id: number) => del<{ deleted: number }>(`/conversations/${id}`),
  deleteConversations: (ids: number[]) =>
    post<{ items: { id: number; ok: boolean; error?: string }[] }>("/conversations/delete/batch", { ids }),
  conversationMessages: (id: number, since = 0) =>
    get<{ items: Activity[]; cursor: number; running: boolean }>(`/conversations/${id}/messages?since=${since}`).then(
      (response) => ({ items: arr(response.items), cursor: response.cursor ?? 0, running: !!response.running }),
    ),
  conversationHistory: (id: number, before = 0, limit = 200) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (before > 0) params.set("before", String(before));
    return get<{ items: Activity[]; cursor: number; running: boolean; hasMore: boolean }>(
      `/conversations/${id}/messages?${params.toString()}`,
    ).then((response) => ({
      items: arr(response.items),
      cursor: response.cursor ?? 0,
      running: !!response.running,
      hasMore: !!response.hasMore,
    }));
  },
  conversationMsgDetail: (id: number, seq: number) =>
    get<{ detail: string }>(`/conversations/${id}/messages/${seq}`).then((response) => response.detail ?? ""),
  sendConversationMessage: (id: number, message: string, attachments?: ChatAttachment[]) =>
    post<{ status: string }>(`/conversations/${id}/messages`, { message, attachments }),
  stopConversation: (id: number) => post<{ status: string }>(`/conversations/${id}/stop`, {}),
  saveAgentPrompt: (key: string, template: string, note = "") =>
    put<{ version: number }>(`/agents/${key}/prompt`, { template, note }),
  resetAgentPrompt: (key: string) => post<{ version: number }>(`/agents/${key}/prompt/reset`, {}),
  saveAgentWrapup: (key: string, prompt: string, maxTurns?: number) =>
    put<{ ok: boolean }>(`/agents/${key}/wrapup`, { prompt, max_turns: maxTurns }),
  resetAgentWrapup: (key: string) =>
    post<{ ok: boolean; wrapup_default: string; wrapup_max_turns_default: number }>(`/agents/${key}/wrapup/reset`, {}),
  saveAgentTaskTimeoutWrapup: (key: string, prompt: string, maxTurns?: number) =>
    put<{ ok: boolean }>(`/agents/${key}/wrapup/task-timeout`, { prompt, max_turns: maxTurns }),
  resetAgentTaskTimeoutWrapup: (key: string) =>
    post<{ ok: boolean; task_timeout_wrapup_default: string; task_timeout_wrapup_max_turns_default: number }>(
      `/agents/${key}/wrapup/task-timeout/reset`,
      {},
    ),
  agentTriggers: (key: string) =>
    get<{ triggers: AgentTrigger[] }>(`/agents/${key}/triggers`).then((response) => arr(response.triggers)),
  createTrigger: (key: string, trigger: Omit<AgentTrigger, "id" | "agent_key" | "last_fire">) =>
    post<AgentTrigger>(`/agents/${key}/triggers`, trigger),
  updateTrigger: (id: number, trigger: Omit<AgentTrigger, "id" | "agent_key" | "last_fire">) =>
    patch<{ ok: boolean }>(`/triggers/${id}`, trigger),
  deleteTrigger: (id: number) => del<{ deleted: number }>(`/triggers/${id}`),
  saveAgentConfig: (
    key: string,
    config: {
      llm_profile_id?: number | null;
      max_turns?: number;
      run_seconds?: number;
      web_search?: boolean;
      interactive_shell?: boolean;
      trigger_run_mode?: "serial" | "parallel";
      trigger_merge_mode?: "by_task" | "all" | "none";
      trigger_max_parallel?: number;
    },
  ) => put<{ ok: boolean }>(`/agents/${key}/config`, config),
  agentPromptVersions: (key: string) =>
    get<{ versions: PromptVersion[] }>(`/agents/${key}/prompts`).then((response) => arr(response.versions)),
  agentVariables: (key: string) =>
    get<{ variables: PromptVar[] }>(`/agents/${key}/variables`).then((response) => arr(response.variables)),
  previewAgentPrompt: (key: string, template: string, sample?: Record<string, string>) =>
    post<{ rendered: string; error?: string }>(`/agents/${key}/prompt/preview`, { template, sample }),
  getAgentVisibility: (key: string) => get<{ mcp: number[]; skill: string[] }>(`/agents/${key}/visibility`),
  setAgentVisibility: (key: string, mcp: number[], skill: string[]) =>
    put<{ ok: boolean }>(`/agents/${key}/visibility`, { mcp, skill }),

  tools: () => get<{ tools: Tool[] }>("/tools").then((response) => arr(response.tools)),
  saveTool: (key: string, tool: Pick<Tool, "description" | "schema" | "agents" | "enabled">) =>
    put<{ ok: boolean }>(`/tools/${key}`, tool),
  resetTool: (key: string) => post<{ ok: boolean }>(`/tools/${key}/reset`, {}),
  createCustomTool: (
    tool: Pick<Tool, "key" | "description" | "schema" | "agents" | "enabled" | "kind" | "exec" | "deferred">,
  ) => post<{ key: string }>("/tools/custom", tool),
  updateCustomTool: (
    key: string,
    tool: Pick<Tool, "description" | "schema" | "agents" | "enabled" | "kind" | "exec" | "deferred">,
  ) => put<{ ok: boolean }>(`/tools/custom/${key}`, tool),
  deleteCustomTool: (key: string) => del<{ deleted: string }>(`/tools/custom/${key}`),
  testCustomTool: (body: {
    kind: string;
    exec: Record<string, unknown>;
    params: Record<string, unknown>;
    task_id?: number | string;
  }) =>
    post<{ output: string; is_error: boolean }>("/tools/custom/test", {
      ...body,
      // Backend decodes testToolReq.TaskID as a string.
      ...(body.task_id !== undefined && String(body.task_id).trim() !== "" ? { task_id: String(body.task_id) } : {}),
    }),
  detectPython: () => post<{ python_interpreter: string }>("/settings/python/detect", {}),

  mcpServers: () => get<{ servers: MCPServer[] }>("/mcp").then((response) => arr(response.servers)),
  saveMcpServer: (server: Partial<MCPServer>) => post<{ id: number }>("/mcp", server),
  deleteMcpServer: (id: number) => del<{ deleted: number }>(`/mcp/${id}`),
  mcpTools: (id: number) => get<{ tools: MCPTool[] }>(`/mcp/${id}/tools`).then((response) => arr(response.tools)),
  refreshMcpServer: (id: number) =>
    post<{ tools: MCPTool[] }>(`/mcp/${id}/refresh`, {}).then((response) => arr(response.tools)),

  ssStatus: () =>
    get<{ exists: boolean; configured: boolean; enabled: boolean; reachable: boolean; url?: string; tools: string[] }>(
      "/sync/scopesentry/status",
    ),
  ssDatasource: (body: { url?: string; api_key?: string }) =>
    post<{ id: number; enabled: boolean }>("/sync/scopesentry/datasource", body),
  ssProjects: (page = 1, size = 50, search = "") =>
    get<{ projects: SSProject[]; tag: Record<string, number> }>(
      `/sync/scopesentry/projects?page=${page}&size=${size}${search ? `&search=${encodeURIComponent(search)}` : ""}`,
    ).then((response) => ({ projects: arr(response.projects), tag: response.tag ?? {} })),
  ssTasks: (page = 1, size = 50, search = "") =>
    get<{ tasks: SSTask[] }>(
      `/sync/scopesentry/tasks?page=${page}&size=${size}${search ? `&search=${encodeURIComponent(search)}` : ""}`,
    ).then((response) => arr(response.tasks)),
  ssSync: (body: {
    dimension: "project" | "task";
    targets: string[];
    asset_types: string[];
    create_company?: boolean;
    page_size?: number;
  }) =>
    post<{
      synced: Record<string, number>;
      companies: string[] | null;
      warnings: string[] | null;
      errors: string[] | null;
    }>("/sync/scopesentry/sync", body),

  skills: () => get<{ skills: SkillItem[] }>("/skills").then((response) => arr(response.skills)),
  createSkill: (skill: {
    name: string;
    description: string;
    license?: string;
    compatibility?: string;
    mcps?: string[];
    instructions?: string;
  }) => post<{ name: string }>("/skills", skill),
  uploadSkill: async (file: File, overwrite = false): Promise<{ name: string; files: number }> => {
    if (MOCK) return { name: file.name.replace(/\.zip$/i, ""), files: 1 };
    const form = new FormData();
    form.append("file", file);
    const token = getToken();
    const response = await fetch(`/api/skills/upload${overwrite ? "?overwrite=true" : ""}`, {
      method: "POST",
      body: form,
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    const body = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(body?.error || `Upload failed (${response.status})`);
    return body;
  },
  deleteSkill: (name: string) => del<{ deleted: string }>(`/skills/${name}`),
  updateSkillMeta: (
    name: string,
    meta: { mcps?: string[]; description?: string; license?: string; compatibility?: string },
  ) => put<{ ok: boolean }>(`/skills/${name}/meta`, meta),
  createSkillDir: (skill: string, path: string) => post<{ dir: string }>(`/skills/${skill}/dirs`, { path }),
  skillFiles: (name: string) => get<{ files: string[] }>(`/skills/${name}/files`).then((response) => response.files),
  readSkillFile: (name: string, file: string) =>
    get<{ content: string; file: string }>(`/skills/${name}/files/${file}`).then((response) => response.content),
  writeSkillFile: (name: string, file: string, content: string) =>
    put<{ ok: boolean }>(`/skills/${name}/files/${file}`, { content }),
  deleteSkillPath: (skill: string, path: string) => del<{ deleted: string }>(`/skills/${skill}/files/${path}`),
  skillUsage: (name: string, limit = 50) =>
    get<{ calls: SkillCall[] }>(`/skills/${name}/usage?limit=${limit}`).then((response) => arr(response.calls)),
  missingSkills: (limit = 20) =>
    get<{ missing: MissingSkill[] }>(`/skills/missing?limit=${limit}`).then((response) => arr(response.missing)),

  resourceVisibility: (kind: string, id: number) =>
    get<{ agents: string[] }>(`/visibility/${kind}/${id}`).then((response) => arr(response.agents)),
  toggleVisibility: (agentId: string, kind: string, resourceId: number, visible: boolean) =>
    post<{ ok: boolean }>("/visibility/toggle", { agent_id: agentId, kind, resource_id: resourceId, visible }),
  skillVisibility: (name: string) =>
    get<{ agents: string[] }>(`/visibility/skill/${name}`).then((response) => arr(response.agents)),
  toggleSkillVisibility: (agentId: string, skillName: string, visible: boolean) =>
    post<{ ok: boolean }>("/visibility/skill/toggle", { agent_id: agentId, skill_name: skillName, visible }),

  interceptRules: () => get<{ rules: InterceptRule[] }>("/intercept/rules").then((response) => arr(response.rules)),
  createInterceptRule: (rule: Omit<InterceptRule, "id" | "created_at" | "updated_at">) =>
    post<InterceptRule>("/intercept/rules", rule),
  updateInterceptRule: (id: number, rule: Omit<InterceptRule, "id" | "created_at" | "updated_at">) =>
    put<InterceptRule>(`/intercept/rules/${id}`, rule),
  deleteInterceptRule: (id: number) => del<{ deleted: number }>(`/intercept/rules/${id}`),
  toggleInterceptRule: (id: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/intercept/rules/${id}/toggle`, { enabled }),

  assetInterceptRules: () =>
    get<{ rules: AssetInterceptRule[] }>("/asset-intercept/rules").then((response) => arr(response.rules)),
  createAssetInterceptRule: (rule: Pick<AssetInterceptRule, "enabled" | "kind" | "pattern" | "note">) =>
    post<AssetInterceptRule>("/asset-intercept/rules", rule),
  updateAssetInterceptRule: (id: number, rule: Pick<AssetInterceptRule, "enabled" | "kind" | "pattern" | "note">) =>
    put<AssetInterceptRule>(`/asset-intercept/rules/${id}`, rule),
  deleteAssetInterceptRule: (id: number) => del<{ deleted: number }>(`/asset-intercept/rules/${id}`),
  toggleAssetInterceptRule: (id: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/asset-intercept/rules/${id}/toggle`, { enabled }),

  interceptPending: () =>
    get<{ pending: InterceptPending[] }>("/intercept/pending").then((response) => arr(response.pending)),
  interceptGetOne: (id: number) => get<InterceptPending>(`/intercept/pending/${id}`),
  interceptDecide: (id: number, decision: "allowed" | "denied") =>
    post<{ ok: boolean }>(`/intercept/pending/${id}/decide`, { decision }),
  interceptExecution: (id: number, conversationId?: number) =>
    get<InterceptExecution>(
      `/intercept/history/${id}/execution${conversationId ? `?conversation=${conversationId}` : ""}`,
    ),
  interceptDetail: (id: number) => get<InterceptDetail>(`/intercept/history/${id}`),
  interceptHistory: () =>
    get<{ items: InterceptApprovalRow[] }>("/intercept/history").then((response) => arr(response.items)),
  interceptHistoryPage: (page = 1, size = 20, filter: InterceptApprovalFilter = {}) =>
    get<{ items: InterceptApprovalRow[]; total?: number }>(
      `/intercept/history?${interceptPageQuery(page, size, filter)}`,
    ).then((response) => ({ items: arr(response.items), total: response.total ?? response.items?.length ?? 0 })),
  interceptTask: (taskId: string) =>
    get<{ items: InterceptApprovalRow[] }>(`/intercept/task/${taskId}`).then((response) => arr(response.items)),
  interceptTaskPage: (taskId: string, page = 1, size = 20, filter: InterceptApprovalFilter = {}) =>
    get<{ items: InterceptApprovalRow[]; total?: number }>(
      `/intercept/task/${encodeURIComponent(taskId)}?${interceptPageQuery(page, size, filter)}`,
    ).then((response) => ({ items: arr(response.items), total: response.total ?? response.items?.length ?? 0 })),

  interceptGetToolConfig: async (): Promise<{ enabled_tools: string[] }> => {
    if (MOCK) return { enabled_tools: ["bash"] };
    const token = getToken();
    const response = await fetch("/api/intercept/tool-config", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!response.ok) throw new Error(await response.text());
    return response.json();
  },
  interceptSetToolConfig: async (enabledTools: string[]): Promise<void> => {
    if (MOCK) return;
    const token = getToken();
    const response = await fetch("/api/intercept/tool-config", {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify({ enabled_tools: enabledTools }),
    });
    if (!response.ok) throw new Error(await response.text());
  },

  interceptGetJudgeConfig: () => get<JudgeConfig>("/intercept/judge"),
  interceptSetJudgeConfig: (config: JudgeConfig) => put<{ ok: boolean }>("/intercept/judge", config),
  interceptJudgeUsage: (days = 30) => get<JudgeUsage>(`/intercept/judge/usage?days=${days}`),

  commands: (params?: { task?: string; q?: string; page?: number; size?: number }) => {
    const query = new URLSearchParams();
    if (params?.task) query.set("task", params.task);
    if (params?.q) query.set("q", params.q);
    query.set("page", String(params?.page ?? 0));
    query.set("size", String(params?.size ?? 50));
    return get<{ commands: CommandRecord[]; total: number }>(`/commands?${query}`);
  },
  commandStats: (params?: { task?: string; q?: string }) => {
    const query = new URLSearchParams();
    if (params?.task) query.set("task", params.task);
    if (params?.q) query.set("q", params.q);
    return get<{ stats: ToolStat[] }>(`/commands/stats?${query}`);
  },

  llmRecords: (params?: { model?: string; session?: string; task?: string; page?: number; size?: number }) => {
    const query = new URLSearchParams();
    if (params?.model) query.set("model", params.model);
    if (params?.session) query.set("session", params.session);
    if (params?.task) query.set("task", params.task);
    if (params?.page !== undefined) query.set("page", String(params.page));
    query.set("size", String(params?.size ?? 50));
    return get<{ records: LLMRecordItem[]; total: number }>(`/llm/records?${query}`);
  },
  llmRecordDetail: (id: number) => get<LLMRecordDetail>(`/llm/records/${id}`),
  llmTasks: () => get<{ tasks: LLMTask[] }>("/llm/records/tasks"),
  llmRecordsDeleteTask: (task: string) => del<{ deleted: number }>(`/llm/records?task=${encodeURIComponent(task)}`),
  taskAuthorizedScope: (task: string) => get<AuthorizedScope>(`/tasks/${encodeURIComponent(task)}/authorized-scope`),
  putTaskAuthorizedScope: (task: string, source: string, digest = "", autoResume?: boolean) =>
    put<AuthorizedScope>(`/tasks/${encodeURIComponent(task)}/authorized-scope`, {
      source,
      digest,
      ...(autoResume ? { auto_resume: true } : {}),
    }),
  checkUpdate: (force = false) => get<UpdateCheck>(`/update/check${force ? "?force=1" : ""}`),
  applyUpdate: () => post<{ ok: boolean; target: string }>("/update/apply"),
  rollbackUpdate: () => post<{ ok: boolean }>("/update/rollback"),
  tokensByModel: (task: string) =>
    get<{ models: ModelTokenStat[] }>(`/llm/records/by-model?task=${encodeURIComponent(task)}`),
};
