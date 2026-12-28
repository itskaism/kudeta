// SPDX-License-Identifier: AGPL-3.0-or-later
// Wire model shared with the Go backend. Field names mirror JSON serialization.

export type TaskStatus = "created" | "queued" | "running" | "paused" | "done" | "failed" | "timeout";
export type EngineMode = "exploring" | "paused" | "stalled" | "idle";

export interface Task {
  id: string;
  name?: string;
  category_id?: number;
  category_name?: string;
  pinned?: boolean;
  pinned_at?: string | null;
  description: string;
  goal: string;
  status: TaskStatus;
  created_at: string;
  created_unix?: number;
  completed_at?: string;
  completed_unix?: number;
  last_activity_unix?: number;
  paused?: boolean;
  queued?: boolean;
  active?: boolean;
  in_flight?: number;
  findings?: { critical: number; high: number; medium: number; low: number };
  last_activity?: string;
  stalled?: boolean;
  goals_total?: number;
  goals_met?: number;
  engine_mode?: EngineMode;
  tokens?: TokenTotal;
  llm_profile_id?: number;
  llm_profile_ids?: number[];
  active_llm_profile_id?: number;
  llm_failover_state?: "default" | "ready" | "chain_exhausted" | string;
  llm_failover_reason?: string;
  source_task_ids?: string[];
  archive_blocked_by_task_id?: string;
  company_ids?: number[];
  coverage_enabled?: boolean;
}

export interface TaskCategory {
  id: number;
  name: string;
  task_count: number;
  created_at: string;
  updated_at: string;
}

export interface TaskTemplate {
  id: number;
  name: string;
  description: string;
  goal: string;
  category_id?: number | null;
  intercept_rules?: AssetInterceptRuleInput[];
  created_at: string;
  updated_at: string;
}

export interface DeleteTaskOptions {
  delete_assets: boolean;
  delete_traffic: boolean;
  delete_files: boolean;
  delete_findings: boolean;
  delete_llm_records: boolean;
}

export interface DeleteTaskResult {
  deleted: string;
  assets_deleted: number;
  assets_detached: number;
  traffic_deleted: number;
  files_deleted: boolean;
  findings_deleted: number;
  llm_records_deleted: number;
  cleanup_warning?: string;
}

export type TaskArchiveState =
  | "archive_queued"
  | "archiving"
  | "archive_failed"
  | "ready"
  | "restore_queued"
  | "restoring"
  | "restore_failed"
  | "delete_queued"
  | "deleting"
  | "delete_failed";

export interface TaskArchiveTokenStats {
  calls?: number;
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
}

export interface TaskArchive {
  id: number;
  task_id: number;
  state: TaskArchiveState;
  phase: string;
  progress: number;
  error?: string;
  warnings?: string[];
  format_version: number;
  sha256?: string;
  original_size: number;
  compressed_size: number;
  task_name: string;
  task_description: string;
  task_goal: string;
  original_status: TaskStatus;
  category_id?: number;
  category_name?: string;
  source_task_ids: number[];
  remaining_timeout_seconds: number;
  data_counts: Record<string, number>;
  aggregate_stats: {
    tokens?: TaskArchiveTokenStats;
    skills?: Record<string, number>;
    tools?: Record<string, number>;
    findings?: Record<string, number>;
  };
  archived_at?: string;
  requested_at: string;
  created_at: string;
  updated_at: string;
}

export interface TaskArchivePage {
  items: TaskArchive[];
  total: number;
  page: number;
  size: number;
}

export interface ArchiveBatchItem {
  id: string;
  archive_id?: number;
  ok: boolean;
  queued: boolean;
  error?: string;
}

export type AssetType =
  | "company"
  | "domain"
  | "ip"
  | "port"
  | "service"
  | "site"
  | "endpoint"
  | "parameter"
  | "tech"
  | "credential"
  | "data";

export type NodeState = "observed" | "confirmed" | "tombstoned";

export interface AssetNode {
  id: string;
  type: AssetType;
  name: string;
  key: string;
  value?: string;
  company_id?: string;
  state: NodeState;
  confidence: number;
  attrs?: Record<string, unknown>;
  first_seen: string;
  last_seen: string;
}

export type AssetRel =
  | "owns"
  | "resolves"
  | "exposes"
  | "runs"
  | "serves"
  | "has_endpoint"
  | "has_param"
  | "fingerprinted"
  | "authenticates_as"
  | "reachable"
  | "has_subdomain";

export interface Edge {
  src: string;
  dst: string;
  rel: AssetRel | ExploreRel;
}

export interface TaskAssetRef {
  id: string;
  name?: string;
  key: string;
  attrs?: Record<string, unknown>;
}

export interface TaskAssetItem extends AssetNode {
  techs?: TaskAssetRef[];
  auth?: TaskAssetRef[];
  params?: TaskAssetRef[];
}

export interface TaskAssetView {
  counts: Record<string, number>;
  total: number;
  items: TaskAssetItem[];
}

export type NewAssetType = "root_domain" | "ip" | "subdomain" | "app" | "service" | "endpoint";

export interface Asset {
  id: number;
  type: NewAssetType;
  company_id?: number;
  task_ids: number[];
  domain?: string;
  root_domain?: string;
  ip?: string;
  c_segment?: string;
  port?: number;
  icp?: string;
  bound_domains?: string[];
  open_ports?: { port: number; service?: string }[];
  record_type?: string;
  record_value?: string[] | string;
  bundle_id?: string;
  app_name?: string;
  category?: string;
  app_description?: string;
  app_icp?: string;
  url?: string;
  service_type?: string;
  service_name?: string;
  favicon_mmh3?: string;
  status_code?: number;
  content_length?: number;
  page_title?: string;
  technologies?: string[];
  auth?: Record<string, unknown>[];
  method?: string;
  params?: Record<string, unknown>[];
  extra?: Record<string, unknown>;
  last_seen: string;
  task_source?: string;
  task_source_summary?: string;
  task_source_node_id?: number;
}

export interface IntentAsset {
  intent_id: number | string;
  asset_id: number;
  type: NewAssetType;
  label: string;
  source: string;
  source_summary: string;
  source_node_id?: number;
  source_task_id: number;
  inherited: boolean;
}

export interface TaskAssetMutation {
  requested: number;
  attached: number;
  existing: number;
}

export interface TaskAssetScopeMutation {
  requested: number;
  assets_linked: number;
  assets_existing: number;
  scopes_added: number;
  scopes_existing: number;
}

export interface CoverageGraphNode {
  key: string;
  kind: "company" | "root_domain" | "subdomain" | "ip" | "service" | "app" | "endpoint";
  label: string;
  tested: boolean;
  in_scope: boolean;
  asset_id?: number;
  company_id?: number;
  domain?: string;
  root_domain?: string;
  ip?: string;
  url?: string;
  port?: number;
  service_type?: string;
  app_name?: string;
  page_title?: string;
  status_code?: number;
}

export interface CoverageGraphEdge {
  src: string;
  dst: string;
}

export interface CoverageGraphData {
  nodes: CoverageGraphNode[];
  edges: CoverageGraphEdge[];
}

export interface CoverageAssetRef {
  id: number;
  kind: string;
  state: string;
  summary: string;
  source_task_id?: string;
  inherited?: boolean;
}

export interface CoverageAssetRefs {
  intents: CoverageAssetRef[];
  facts: CoverageAssetRef[];
  findings: CoverageAssetRef[];
}

export interface WorkspaceEntry {
  name: string;
  path: string;
  dir: boolean;
  size: number;
  mtime: number;
}

export interface WorkspaceListing {
  path: string;
  entries: WorkspaceEntry[];
}

export interface WorkspaceFile {
  path: string;
  size: number;
  binary: boolean;
  too_large?: boolean;
  content?: string;
}

export interface TaskScopeRow {
  id: number;
  task_id: number;
  kind: "company" | "root_domain" | "subdomain" | "ip" | "cidr" | "icp" | "keyword";
  company_id?: number;
  company_name?: string;
  domain?: string;
  net?: string;
  value?: string;
  source: "auto" | "agent" | "manual";
  reason?: string;
}

export type CompanyScopeKind = "domain" | "ip" | "cidr" | "icp" | "keyword";

export interface CompanyScopeRule {
  kind: CompanyScopeKind;
  value: string;
}

export interface CompanyScopeMutation {
  added: number;
  skipped: number;
  invalid: number;
  errors?: string[];
  warnings?: string[];
}

export interface ScopeRow {
  id: number;
  company_id: number;
  kind: CompanyScopeKind;
  domain?: string;
  net?: string;
  value?: string;
  raw: string;
  reason?: string;
}

export interface Company {
  id: number;
  name: string;
  logo?: string;
  asset_count: number;
  scope?: ScopeRow[];
}

export type ExploreKind = "task" | "begin" | "goal" | "intent" | "fact" | "finding" | "hint" | "digest";
export type GoalState = "open" | "met" | "abandoned";
export type IntentState = "open" | "running" | "paused" | "done" | "blocked" | "exhausted" | "stopped";
export type FindingState = "confirmed" | "dismissed";
export type HintState = "active" | "consumed";
export type ExploreRel = "spawns" | "derived_from" | "yields" | "proves" | "covers";

export interface TaskNode {
  id: string;
  type: ExploreKind;
  payload?: string;
  priority: number;
  state: string;
  origin: string;
  ts: string;
  source_task_id?: string;
  inherited?: boolean;
  delete_reason?: string;
}

export interface ExplorationNodePage {
  items: TaskNode[];
  total: number;
  page: number;
  size: number;
  edges: Edge[];
  refs: Record<string, TaskNode>;
  assets: Record<string, FindingAsset[]>;
}

export interface ExplorationNodeQuery {
  page?: number;
  size?: number;
  kinds?: ExploreKind[];
  states?: string[];
  q?: string;
  order?: "asc" | "desc";
}

export interface TaskGoal {
  id: string;
  text: string;
  vulnclass?: string;
  state: string;
  origin?: string;
  ts: string;
}

export type ConstraintKind = "allow" | "deny";

export interface TaskConstraint {
  id: string;
  kind: ConstraintKind;
  text: string;
  origin?: string;
  ts?: string;
}

export type Severity = "critical" | "high" | "medium" | "low";

export type FindingStatus =
  | "pending"
  | "in_progress"
  | "confirmed"
  | "resolved"
  | "fixed"
  | "false_positive"
  | "ignored"
  | "duplicate"
  | "risk_accepted";

export interface FindingAsset {
  id: string;
  type: string;
  label: string;
}

export interface Finding {
  traffic_count?: number;
  evidence_version?: number;
  report_evidence_version?: number;
  report_stale?: boolean;
  id: string;
  finding_id?: string;
  vulnclass: string;
  name?: string;
  severity: Severity;
  status: FindingStatus;
  cvss_vector?: string;
  cvss_score?: number;
  cwe_id?: string;
  summary: string;
  evidence: string;
  report?: string;
  intent_id?: string;
  param_id?: string;
  task_id?: string;
  task_description?: string;
  source_task_id?: string;
  inherited?: boolean;
  assets?: FindingAsset[];
  ts: string;
}

export interface FindingsPage {
  items: Finding[];
  total: number;
  page: number;
  page_size: number;
}

export interface FindingGroup {
  task_id: string | number | null;
  task_name?: string;
  task_description: string;
  task_status: string;
  count: number;
  critical: number;
  high: number;
  medium: number;
  low: number;
  last_found_at: string;
}

export interface FindingGroupsPage {
  items: FindingGroup[];
  total: number;
  finding_total: number;
  page: number;
  page_size: number;
}

export interface FindingDeepenResponse {
  task_id: string;
  intent_id: string;
  state: IntentState;
  queued: boolean;
}

export interface FindingStats {
  total: number;
  pending: number;
  critical: number;
  high: number;
  medium: number;
  low: number;
  vulnclasses: string[];
  tasks: FindingTaskOption[];
}

export interface FindingTaskOption {
  id: string | number;
  name?: string;
  description: string;
  count: number;
}

export interface FindingQuery {
  page: number;
  pageSize: number;
  severity?: "all" | Severity;
  status?: "all" | FindingStatus;
  vulnclass?: string;
  task?: string;
  query?: string;
  sort?: "severity" | "time";
  assetScope?: string;
}

export type FindingAssetKind = "company" | "root_domain" | "subdomain" | "ip" | "service" | "app" | "endpoint" | "none";

export interface FindingAssetNode {
  key: string;
  parent?: string;
  kind: FindingAssetKind;
  label: string;
  asset_id?: number;
  company_id?: number;
  self: number;
  total: number;
  critical: number;
  high: number;
  medium: number;
  low: number;
  last_found_at: string;
}

export interface FindingAssetTree {
  nodes: FindingAssetNode[];
  finding_total: number;
  truncated: boolean;
  dropped_kinds?: string[];
}

export const FINDING_UNASSIGNED_ASSET = "__none__";

export type ActivityKind =
  | "tool_use"
  | "tool_result"
  | "progress"
  | "text"
  | "thinking"
  | "result"
  | "user"
  | "intent"
  | "round"
  | "usage"
  | "llm_switch"
  | "llm_failover"
  | "intercept_request";

export interface ChatAttachment {
  name: string;
  path: string;
  size: number;
  abs?: string;
}

export interface Activity {
  seq: number;
  intent_id?: string;
  worker: string;
  ts: string;
  kind: ActivityKind;
  tool?: string;
  tool_use_id?: string;
  is_error?: boolean;
  summary: string;
  detail?: string;
  metadata?: { llm_transition?: LLMTransition };
  source_task_id?: string;
  inherited?: boolean;
  main_seg?: number;
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
}

export interface LLMAuditProfile {
  id: number;
  name: string;
  format: string;
  model: string;
}

export interface LLMTransition {
  mode: "automatic" | "manual" | "exhausted";
  reason: string;
  previous?: LLMAuditProfile;
  next?: LLMAuditProfile;
}

export interface TaskLLMResolution {
  profile_id?: number;
  name: string;
  format: string;
  model: string;
  source: "task_chain" | "agent_binding" | "global_profile" | "environment" | "global";
  available: boolean;
  reason?: string;
}

export interface TaskLLMResolutions {
  mainagent: TaskLLMResolution;
  planner: TaskLLMResolution;
  worker: TaskLLMResolution;
}

export interface AgentTrigger {
  id: number;
  agent_key: string;
  enabled: boolean;
  interval_sec: number;
  on_finding: boolean;
  on_goal_met: boolean;
  on_task_timeout: boolean;
  on_tool_call: boolean;
  on_task_create: boolean;
  interval_message: string;
  finding_message: string;
  goal_message: string;
  task_timeout_message: string;
  tool_call_message: string;
  task_create_message: string;
  tool_names: string[];
  last_fire?: string;
}

export interface ActiveFindingRetest {
  id: number;
  finding_id: string;
  conversation_id: number;
  status: "pending" | "running";
}

export interface FindingRetest {
  id: number;
  finding_id: number;
  conversation_id: number | null;
  status: "pending" | "running" | "completed" | "failed" | "stopped";
  verdict: "" | "reproduced" | "fixed" | "inconclusive";
  notes: string;
  summary: string;
  evidence: string;
  error: string;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface Conversation {
  id: number;
  running?: boolean;
  agent_key: string;
  title: string;
  llm_profile_id?: number;
  pinned?: boolean;
  pinned_at?: string | null;
  created_at: string;
  updated_at: string;
}

export interface LogLine {
  seq: number;
  db_id?: number;
  ts: string;
  level: "info" | "warn" | "error";
  tag: string;
  text: string;
}

export type SessionRole = "mainagent" | "planner" | "worker" | "system";
export type SessionStatus =
  | "running"
  | "queued"
  | "idle"
  | "paused"
  | "done"
  | "blocked"
  | "exhausted"
  | "pending"
  | "stopped"
  | "deleted";

export type RuntimeAgentState = "queued" | "running" | "idle" | "paused" | "blocked" | "stopped";
export type RuntimeAgentControlAction = "pause" | "stop" | "steer";
export type RuntimeReasoningEffort = "low" | "medium" | "high" | "max";
export type RuntimeMessageKind = "message" | "result";
export type RuntimeMessageState = "queued" | "delivered" | "acknowledged";

export interface RuntimeAgentControlResult {
  ok: boolean;
  agent?: RuntimeAgent;
}

export interface RuntimeAgent {
  id: number;
  exploration_id: number;
  parent_id?: number;
  intent_id?: number;
  name: string;
  agent_key: string;
  state: RuntimeAgentState;
  generation: number;
  depth: number;
  brief: string;
  context: string;
  context_node_ids: number[];
  tool_names: string[];
  max_turns: number;
  reasoning_effort?: RuntimeReasoningEffort | "";
  result: string;
  created_at: string;
  updated_at: string;
}

export interface RuntimeAgentMessageSummary {
  queued: number;
  delivered: number;
  acknowledged: number;
}

export interface RuntimeAgentRosterEntry extends RuntimeAgent {
  message_summary: RuntimeAgentMessageSummary;
  last_message_at: string | null;
}

export interface RuntimeLimits {
  max_concurrent_workers: number;
  max_depth: number;
  max_lifetime_instances: number;
  max_turns: number;
  max_generations: number;
  max_message_bytes: number;
  max_context_bytes: number;
  max_admitted_messages: number;
  max_reply_hops: number;
}

export interface RuntimeRoster {
  agents: RuntimeAgentRosterEntry[];
  limits: RuntimeLimits;
  spawn_tools: string[];
}

export interface RuntimeMessage {
  id: number;
  exploration_id: number;
  sender_id: number;
  recipient_id: number;
  reply_to_id?: number;
  sender_generation: number;
  delivery_generation: number;
  client_id: string;
  body: string;
  kind: RuntimeMessageKind;
  state: RuntimeMessageState;
  sender_name?: string;
  recipient_name?: string;
  created_at: string;
  delivered_at?: string | null;
  acknowledged_at?: string | null;
}

export interface RuntimeMessagePage {
  messages: RuntimeMessage[];
  next_after: number;
}

export interface UnifiedSessionItem {
  key: string; // "conversation:<id>" | "task:<id>"
  kind: "conversation" | "task";
  id: string;
  title: string;
  status: string;
  agent_key?: string;
  pinned: boolean;
  archived: boolean;
  running: boolean;
  active_agents: number;
  pending_approvals: number;
  pending_questions: number;
  findings_count: number;
  authorized_scope_configured?: boolean;
  updated_at: string;
  created_at: string;
}

export interface UnifiedSessionsResponse {
  sessions: UnifiedSessionItem[];
  degraded?: string[];
}

export interface TaskRuntimeTimelineResponse {
  messages: RuntimeMessage[];
  next_after: number;
}

export interface SpawnRuntimeAgentInput {
  client_id: string;
  name: string;
  brief: string;
  context: string;
  parent_id: number;
  context_node_ids: number[];
  tool_names: string[];
  max_turns: number;
  reasoning_effort?: RuntimeReasoningEffort | "";
}

export interface DailyTokenBucket {
  date: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface TokenUsage {
  worker: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface SessionTokenUsage {
  session: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface BatchControlItem {
  id: string;
  ok: boolean;
  status?: string;
  queued?: boolean;
  error?: string;
}

export interface BatchCategoryItem {
  id: string;
  ok: boolean;
  error?: string;
}

export interface TokenTotal {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface ProfileUsage {
  profile_name: string;
  calls: number;
  tasks: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_eur?: number | null;
}

export interface ProfileDayUsage {
  profile_name: string;
  date: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
}

export interface UsageStats {
  by_profile: ProfileUsage[];
  daily: ProfileDayUsage[];
}

export interface ModelTokenStat {
  model: string;
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface Session {
  id: string;
  role: SessionRole;
  title: string;
  status: SessionStatus;
  live: boolean;
  last_activity: string;
  intent_id?: string;
  source_task_id?: string;
  inherited?: boolean;
  seg?: number;
  runtime?: RuntimeAgentRosterEntry;
  runtime_missing?: boolean;
}

export interface AuditEntry {
  ts: string;
  tool: string;
  action: "allow" | "block";
  reason?: string;
  command?: string;
}

export interface Audit {
  entries?: AuditEntry[];
  attributions?: Record<string, number>;
}

export interface TrafficExchange {
  id: string;
  ts: string;
  host: string;
  method: string;
  url: string;
  status: number;
  content_type: string;
  resp_len: number;
}

export interface TrafficResp {
  enabled: boolean;
  proxy?: string;
  count?: number;
  total?: number;
  page?: number;
  size?: number;
  exchanges?: TrafficExchange[];
}

export interface TrafficDetail {
  req: string;
  resp: string;
}

export interface TrafficHost {
  host: string;
  count: number;
}

export interface Settings {
  traffic_capture: boolean;
  agent_traffic_binding: boolean;
  finding_retest_auto?: boolean;
  llm_record: boolean;
  web_search_enabled: boolean;
  web_search_backend: string;
  brave_key_set: boolean;
  tavily_key_set: boolean;
  brave_search_api_key?: string;
  tavily_search_api_key?: string;
  web_search_searxng_url?: string;
  web_search_proxy?: string;
  global_proxy?: string;
  python_interpreter?: string;
  workers?: number;
  target_rps?: number;
  target_burst?: number;
  retention_days?: number;
  retention_tasks?: boolean;
  task_concurrency_enabled?: boolean;
  task_concurrency_limit?: number;
  llm_pool_enabled?: boolean;
  llm_pool_bind_fallback?: boolean;
  constraints_inject_planner?: boolean;
  constraints_inject_worker?: boolean;
  antislop_responses?: boolean;
  noa_compaction?: boolean;
  opsec_mode?: boolean;
  opsec_proxy_pool?: string;
  opsec_strict?: boolean;
  opsec_vpn?: boolean;
  notify_enabled?: boolean;
  notify_public_base_url?: string;
  notify_digest_interval_min?: number;
}

export interface NotificationFilter {
  min_severity?: string;
  task_ids?: number[];
  asset_ids?: number[];
  vulnclass_include?: string[];
  vulnclass_exclude?: string[];
  on_status_change?: boolean;
}

export interface NotificationChannel {
  id: number;
  name: string;
  kind: string;
  enabled: boolean;
  mode: "realtime" | "digest";
  config: Record<string, unknown>;
  filter: NotificationFilter;
  rate_per_min: number;
  created_at: string;
  updated_at: string;
  secret_keys: string[];
}

export interface NotificationKind {
  kind: string;
  default_rate_per_min: number;
  secret_keys: string[];
}

export interface NotificationMeta {
  kinds: NotificationKind[];
  enabled: boolean;
  public_base_url: string;
  digest_interval_min: string;
  defaults: { digest_interval_min: number };
  stats: {
    channels: number;
    channels_on: number;
    pending: number;
    failed: number;
    sent_today: number;
    backlog_age_ms: number;
  };
}

export interface NotificationDelivery {
  id: number;
  finding_id: string;
  event_kind: string;
  channel_id: number;
  channel_name: string;
  channel_kind: string;
  state: "pending" | "sending" | "sent" | "failed" | "skipped";
  attempts: number;
  last_error: string;
  batch_id?: number;
  created_at: string;
  sent_at?: string;
  next_attempt_at: string;
  title: string;
  severity: string;
}

export interface LLMProfile {
  id: string;
  name: string;
  format: "openai" | "anthropic" | "openai-responses" | "ollama";
  base_url?: string;
  proxy?: string;
  model: string;
  api_key_hint?: string;
  rate_per_second: number;
  rate_per_minute: number;
  max_concurrency?: number;
  context_window_k?: number;
  thinking_type?: string;
  reasoning_effort?: string;
  is_default: boolean;
  priority?: number;
  pool_exclude?: boolean;
  streaming?: boolean;
  price_input_per_m?: number;
  price_output_per_m?: number;
  price_cache_read_per_m?: number;
  price_cache_write_per_m?: number;
  max_tokens?: number;
  max_tokens_field?: string;
  session_header_key?: string;
  retry?: LLMRetryOverride;
  oauth_provider?: string;
  oauth_auth_mode?: "oauth_pkce" | "device_code";
  oauth_email?: string;
  oauth_account_id?: string;
  oauth_expires_at?: string;
  oauth_refreshable?: boolean;
}

export type LLMProviderAuthMode = "api_key" | "oauth_pkce" | "device_code" | "local" | "gateway_bridge";
export type LLMProviderCategory = "oauth" | "device" | "api_key" | "local" | "bridge";

export interface LLMProviderCatalogEntry {
  id: string;
  name: string;
  category: LLMProviderCategory;
  auth_mode: LLMProviderAuthMode;
  format: "openai" | "anthropic" | "openai-responses" | "ollama";
  base_url: string;
  default_model: string;
  sample_models?: string[];
  supports_domain?: boolean;
  env_required?: string[];
  env_configured: boolean;
  recommended_alternative?: string;
  loopback_blocked?: boolean;
  key_url?: string;
  key_hint?: string;
  description?: string;
  refreshable: boolean;
}

export interface LLMOAuthStartRequest {
  provider_id: string;
  profile_id?: string | number;
  profile_name?: string;
  model?: string;
  base_url?: string;
  domain?: string;
  client_id?: string;
  redirect_uri?: string;
  auto_callback?: boolean;
  add_to_pool?: boolean;
}

export interface LLMOAuthStartResponse {
  session_id: string;
  provider_id: string;
  provider_name: string;
  auth_mode: "oauth_pkce" | "device_code";
  authorize_url?: string;
  redirect_uri?: string;
  auto_callback?: boolean;
  auto_callback_reason?: string;
  recommended_alternative?: string;
  callback_url?: string;

  user_code?: string;
  verification_uri?: string;
  verification_uri_complete?: string;
  interval_seconds?: number;
  instructions: string;
  expires_at: string;
}

export interface LLMOAuthCompleteResponse {
  status: "completed";
  profile: LLMProfile;
  pool_account_id?: string;
}

export interface LLMOAuthPollResponse {
  status: "pending" | "slow_down" | "expired" | "denied" | "error" | "completed";
  auto_callback?: boolean;
  interval_seconds?: number;
  message?: string;
  profile?: LLMProfile;
  pool_account_id?: string;
}

export interface LLMOAuthPoolAccountStatus {
  id: string;
  provider_id: string;
  auth_mode: "oauth_pkce" | "device_code";
  account_id?: string;
  email?: string;
  is_primary: boolean;
  active: boolean;
  on_cooldown: boolean;
  cooldown_until?: string;
  expires_at?: string;
  refreshable: boolean;
  last_error?: string;
}

export interface TaskBudgetUsage {
  exploration_id: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  total_tokens: number;
  spend_usd: number;
  cache_hit_rate: number;
  max_cost_usd: number;
  max_total_tokens: number;
  cost_exceeded: boolean;
  tokens_exceeded: boolean;
  exceeded: boolean;
  profile_id?: number;
  profile_name?: string;
}

export interface TaskBudgetUpdateInput {
  max_cost_usd?: number;
  max_total_tokens?: number;
}

export interface SpilledArtifactSlice {
  name: string;
  path: string;
  size_bytes: number;
  sha256: string;
  offset: number;
  next_offset: number;
  has_more: boolean;
  content: string;
}

export interface LLMRetryRule {
  attempts: number;
  interval_ms: number;
}

export interface LLMRetryOverride {
  connect: LLMRetryRule;
  empty: LLMRetryRule;
  stream: LLMRetryRule;
}

export interface LLMRetryPolicy extends LLMRetryOverride {
  breaker: LLMRetryRule;
  intent: LLMRetryRule;
}

export interface LLMPoolMember {
  profile_id: string;
  name: string;
  model: string;
  format: string;
  priority: number;
  active: boolean;
  excluded: boolean;
  state: "ok" | "degraded" | "tripped";
  fails: number;
  trips: number;
  cooldown_secs: number;
  last_error?: string;
  last_at?: string;
}

export interface LLMPoolStatus {
  enabled: boolean;
  bind_fallback: boolean;
  chain: LLMPoolMember[];
}

export interface Agent {
  id: string;
  key: string;
  name: string;
  description?: string;
  role: string;
  builtin: boolean;
  enabled: boolean;
  llm_profile_id?: number | null;
  max_turns?: number;
  run_seconds?: number;
  web_search?: boolean;
  interactive_shell?: boolean;
  trigger_run_mode?: "serial" | "parallel";
  trigger_merge_mode?: "by_task" | "all" | "none";
  trigger_max_parallel?: number;
  mcp_count?: number;
  skill_count?: number;
  tool_count?: number;
}

export interface PromptVar {
  name: string;
  description: string;
  example: string;
  source: "exploration" | "runtime" | "distilled";
}

export interface PromptVersion {
  version: number;
  ts: string;
  note: string;
  template_text: string;
}

export interface AgentDetail {
  agent: Agent;
  prompt: string;
  variables: PromptVar[];
  versions: PromptVersion[];
  visibility: { mcp: number[]; skill: string[] };
  llm_profiles?: { id: number; name: string; model: string; is_default: boolean }[];
  wrapup_prompt?: string;
  wrapup_default?: string;
  wrapup_max_turns?: number;
  wrapup_max_turns_default?: number;
  task_timeout_wrapup_supported?: boolean;
  task_timeout_wrapup_prompt?: string;
  task_timeout_wrapup_default?: string;
  task_timeout_wrapup_max_turns?: number;
  task_timeout_wrapup_max_turns_default?: number;
}

export interface MCPServer {
  id: number;
  name: string;
  transport: "stdio" | "http" | "sse";
  command?: string;
  args: string[];
  env: Record<string, string>;
  url?: string;
  enabled: boolean;
  insecure?: boolean;
  timeout_seconds?: number;
  last_connect_at?: string | null;
  last_connect_ok?: boolean | null;
  last_connect_err?: string | null;
  tools?: string[];
}

export interface MCPTool {
  name: string;
  description: string;
}

export interface SkillItem {
  name: string;
  description?: string;
  license?: string;
  compatibility?: string;
  mcps?: string[];
  files: string[];
  calls: number;
  tasks: number;
  usage_agents: string[];
  last_used?: string;
}

export interface SkillCall {
  ts: string;
  agent_key: string;
  task_id: number;
  session_id: string;
  args_len: number;
}

export interface MissingSkill {
  skill: string;
  calls: number;
  agents: string[];
  last_used?: string;
}

export interface Tool {
  key: string;
  system: boolean;
  description: string;
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  schema: Record<string, any>;
  agents: string[];
  enabled: boolean;
  kind?: "builtin" | "shell" | "command" | "script" | "http";
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  exec?: Record<string, any>;
  deferred?: boolean;
  calls?: number;
}

export interface Stats {
  assets: number;
  engine_mode: EngineMode;
  llm_configured: boolean;
  roe_enabled: boolean;
  findings_confirmed: number;
  active_task?: Partial<Task>;
}

export type InterceptAction = "allow" | "deny" | "ask";
export type InterceptMatchTarget = "tool_name" | "tool_input";
export type InterceptMatchType = "string" | "regex";

export interface InterceptRule {
  id: number;
  name: string;
  enabled: boolean;
  priority: number;
  match_target: InterceptMatchTarget;
  match_type: InterceptMatchType;
  pattern: string;
  action: InterceptAction;
  message: string;
  timeout_enabled: boolean;
  timeout_seconds: number;
  timeout_action: "deny" | "allow";
  created_at: string;
  updated_at: string;
}

export type AssetInterceptKind =
  | "exact_domain"
  | "exact_ip"
  | "exact_url"
  | "fuzzy_domain"
  | "fuzzy_ip"
  | "fuzzy_url"
  | "cidr";

export type AssetInterceptAction = "block" | "allow";

export interface AssetInterceptRuleInput {
  action: AssetInterceptAction;
  kind: AssetInterceptKind;
  pattern: string;
  note: string;
  enabled: boolean;
}

export type TaskCredentialInput = {
  domain: string;
  username: string;
  password: string;
  note?: string;
};

export type TaskCredential = TaskCredentialInput & {
  id: number;
  task_id: number;
  source: "user" | "agent";
  note: string;
  created_at: string;
  updated_at: string;
};

export interface AssetInterceptRule {
  id: number;
  enabled: boolean;
  action?: AssetInterceptAction;
  kind: AssetInterceptKind;
  pattern: string;
  note: string;
  builtin: boolean;
  created_at: string;
  updated_at: string;
}

export interface InterceptPending {
  decision_source?: "rule" | "model" | "unknown" | "";
  id: number;
  rule_id?: number;
  conversation_id?: number;
  task_id?: string;
  agent_name: string;
  tool_name: string;
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  tool_input: Record<string, any>;
  status: "pending" | "allowed" | "denied" | "timeout";
  reason: string;
  decided_at?: string;
  created_at: string;
}

export interface JudgeConfig {
  enabled: boolean;
  profile_id: number;
  prompt: string;
  timeout_seconds: number;
  fail_action: "allow" | "ask" | "deny";
  ask_timeout_seconds: number;
  ask_timeout_action: "allow" | "deny";
}

export interface JudgeDayUsage {
  date: string;
  calls: number;
  input_tokens: number;
  output_tokens: number;
}

export interface JudgeUsage {
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  daily: JudgeDayUsage[];
}

export interface InterceptApprovalFilter {
  status?: InterceptPending["status"];
  decision_source?: "rule" | "model" | "unknown";
}

export interface InterceptApprovalRow extends InterceptPending {
  conv_title: string;
  conv_agent_key: string;
  rule_name: string;
}

export interface SSProject {
  id: string;
  name: string;
  logo?: string;
  AssetCount?: number;
  tag?: string;
}

export interface SSTask {
  id: string;
  name: string;
  status?: number;
  progress?: number;
  creatTime?: string;
  endTime?: string;
}

export interface ConvTokenSummary {
  llm_profile_id: number | null;
  created_at: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface CommandRecord {
  id: number;
  exploration_id: number;
  worker: string;
  tool: string;
  command: string;
  output: string;
  is_error: boolean;
  created_at: string;
}

export interface ToolStat {
  tool: string;
  total: number;
  errors: number;
}

export interface LLMRecordItem {
  id: number;
  ts: string;
  model: string;
  profile_name: string;
  session_id: string;
  task_id: string;
  worker: string;
  latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  status: string;
  error?: string;
}

export interface LLMRecordDetail extends LLMRecordItem {
  request_body: string;
  response_body: string;
  raw_request?: string;
  raw_response?: string;
}

export interface LLMTask {
  task_id: string;
  count: number;
}

export interface InterceptReviewInput {
  version: number;
  background?: {
    // worker_summary is retained only for immutable v2/v3 snapshots.
    source: "user_message" | "worker_summary";
    text: string;
    truncated?: boolean;
  };
  task?: {
    task_id: number;
    description: string;
    goal: string;
    constraints: { id: number; kind: string; text: string; origin: string; created_at: number }[];
    truncated?: boolean;
  };
  working_directory?: string;
  worker_intent?: string;
  turn_input?: string;
  background_truncated?: boolean;
  history?: {
    tool_use_id: string;
    tool: string;
    arguments_preview: string;
    result: string;
    status: "succeeded" | "failed";
    truncated?: boolean;
  }[];
  history_truncated?: boolean;
  correlation?: "exact" | "ambiguous" | "unavailable";
  tool_name: string;
  arguments: Record<string, unknown>;
}

export interface InterceptAudit {
  model_input?: InterceptReviewInput;
  model_input_digest?: string;
  run_id?: string;
  tool_use_id?: string;
  correlation: "exact" | "ambiguous" | "unavailable";
  input_digest: string;
  user_message: string;
  user_truncated?: boolean;
  context:
    | { kind: string; tool?: string; tool_use_id?: string; text: string; is_error?: boolean; truncated?: boolean }[]
    | null;
  context_truncated?: boolean;
  captured_at: string;
  model_fallback?: boolean;
  initial_action: "allow" | "ask" | "deny";
  initial_reason: string;
  effective_action?: "allow" | "deny";
  decision_reason?: string;
  rule_name?: string;
  config_digest?: string;
  profile_id?: number;
  execution_status: "not_started" | "not_executed" | "awaiting_result" | "succeeded" | "failed" | "unknown";
  output?: string;
  output_truncated?: boolean;
  execution_ended_at?: string;
}

export interface InterceptDetail extends InterceptApprovalRow {
  audit: InterceptAudit | null;
}

export type TrafficEvidenceRole = "baseline" | "proof" | "verification" | "supporting";

export interface TrafficEvidenceRef {
  traffic_id: string;
  role?: TrafficEvidenceRole;
  note?: string;
}

export interface TrafficEvidenceSnapshot {
  id: string;
  source_traffic_id: string;
  captured_at: number;
  url: string;
  method: string;
  status: number;
  content_type: string;
  req_head?: string;
  resp_head?: string;
  req_hash: string;
  resp_hash: string;
  req_len: number;
  resp_len: number;
}

export interface FindingTrafficBinding {
  id: string;
  finding_id: string;
  snapshot_id: string;
  role: TrafficEvidenceRole;
  note: string;
  position: number;
  created_at: string;
  snapshot: TrafficEvidenceSnapshot;
}

export interface FindingTraffic {
  finding_id: string;
  version: number;
  report_version: number;
  bindings: FindingTrafficBinding[];
}

export interface EvidenceBodyPreview {
  content: string;
  offset: number;
  total: number;
  next_offset: number;
  truncated: boolean;
  binary: boolean;
}

export interface FindingTrafficDetail {
  binding: FindingTrafficBinding;
  request: EvidenceBodyPreview;
  response: EvidenceBodyPreview;
}

export interface InterceptExecution {
  conversation_id: number | null;
  task_id: string | null;
  session: string;
  seq: number;
  items: Activity[];
}

export interface UpdateCheck {
  current: string;
  mode: "docker" | "binary";
  os: string;
  arch: string;
  repo: string;
  has_backup: boolean;
  boot_notice?: string;
  rolled_back?: boolean;
  error?: string;
  has_update?: boolean;
  comparable?: boolean;
  reason?: string;
  published_at?: string;
  asset?: string;
  asset_available?: boolean;
  size?: number;
  latest?: string;
  notes?: string;
  html_url?: string;
}

export interface UpdateProgress {
  phase: "idle" | "downloading" | "verifying" | "extracting" | "staged" | "failed";
  percent: number;
  message: string;
  version?: string;
  error?: string;
}

export interface AuthorizedScope {
  source: string;
  digest: string;
  open: boolean;
  resumed?: boolean;
}

export type OperatorRole = "admin" | "operator";

export interface Operator {
  id: number;
  username: string;
  role: OperatorRole;
  disabled: boolean;
  created_at: string;
}

export interface APIToken {
  id: number;
  operator_id: number;
  operator?: string;
  name: string;
  role: OperatorRole;
  last_used?: string;
  created_at: string;
}

export interface OperatorQuestion {
  id: string;
  run_id: string;
  tool_use_id: string;
  agent_key: string;
  intent_id?: number;
  request: {
    question: string;
    options: { id: string; label: string; description?: string }[];
    multiple: boolean;
    recommended?: string;
  };
  state: "pending" | "answered" | "delivered" | "declined" | "cancelled" | "timed_out" | "interrupted";
  answer: { choices: string[]; note: string } | null;
  answered_by: string;
  created_at: string;
  expires_at: string;
  answered_at: string | null;
  delivered_at: string | null;
  has_image: boolean;
}

export interface TrafficPassiveFinding {
  rule_id: string;
  severity: "high" | "medium" | "low" | "info" | string;
  title: string;
  host: string;
  path_template: string;
  exchange_id: string;
  sample_url: string;
  evidence: string;
  count: number;
}

export interface TrafficPassiveResp {
  enabled: boolean;
  count: number;
  findings: TrafficPassiveFinding[];
}

export interface TrafficReplayRequest {
  task_id: string;
  method: string;
  url: string;
  headers?: Record<string, string | string[]>;
  body?: string;
  record?: boolean;
}

export interface TrafficReplayResponse {
  status: number;
  status_text: string;
  headers: Record<string, string[]>;
  body: string;
  body_truncated?: boolean;
  duration_ms: number;
  bytes: number;
  exchange_id?: string;
}

export interface TaskRoleUsage {
  role: string;
  calls: number;
  avg_latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface TaskWorkerUsage {
  worker: string;
  role: string;
  calls: number;
  avg_latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface TaskUsageBreakdown {
  task_id: string;
  by_worker: TaskWorkerUsage[];
  by_role: TaskRoleUsage[];
  context_window_tokens: number;
  last_input_tokens: number;
  context_fill_pct: number;
  last_llm_at?: string;
  cache_ttl_seconds: number;
  cache_warm_remaining_seconds: number;
}
