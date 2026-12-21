// SPDX-License-Identifier: AGPL-3.0-or-later
import * as React from "react";

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { RuntimeAgentRosterEntry, RuntimeMessage, RuntimeRoster, Task, TaskBudgetUsage } from "@/lib/types";

import {
  defaultSubTabForSection,
  type InspectorSection,
  LEGACY_TASK_TABS,
  legacyTabForInspector,
  resolveLegacyTaskTab,
  SessionInspector,
  sessionIdForRuntimeAgent,
} from "./session-inspector";

const mockApi = vi.hoisted(() => ({
  taskAgents: vi.fn(),
  taskRuntimeMessages: vi.fn(),
  taskAgentMessages: vi.fn(),
  controlIntent: vi.fn(),
  controlRuntimeAgent: vi.fn(),
  taskEventsUrl: vi.fn((taskId: string) => `/api/tasks/${encodeURIComponent(taskId)}/events`),
}));
const mockHttp = vi.hoisted(() => vi.fn());

vi.mock("@/lib/api", () => ({
  api: mockApi,
  http: mockHttp,
  sseUrl: (path: string) => path,
}));

// Stub heavy sub-tab components so inspector routing/section switching tests stay fast and isolated.
vi.mock("@/app/(main)/function/tasks/detail/_tabs/findings-tab", () => ({
  FindingsTab: ({ taskId }: { taskId: string }) => <div data-testid="findings-tab">Findings:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/report-tab", () => ({
  ReportTab: ({ taskId }: { taskId: string }) => <div data-testid="report-tab">Report:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/retests-tab", () => ({
  RetestsTab: ({ taskId }: { taskId: string }) => <div data-testid="retests-tab">Retests:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/intercept-tab", () => ({
  InterceptTab: ({ taskId }: { taskId: string }) => <div data-testid="intercept-tab">Reviews:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/overview-tab", () => ({
  OverviewTab: ({
    taskId,
    onTaskUpdated,
    liveBudget,
  }: {
    taskId: string;
    onTaskUpdated?: () => void;
    liveBudget?: TaskBudgetUsage | null;
  }) => (
    <div data-testid="overview-tab">
      <span>Summary:{taskId}</span>
      {liveBudget && <span data-testid="live-budget-spend">${liveBudget.spend_usd.toFixed(2)}</span>}
      {onTaskUpdated && (
        <button type="button" onClick={onTaskUpdated}>
          Trigger scope sync
        </button>
      )}
    </div>
  ),
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/broadcast-tab", () => ({
  BroadcastTab: ({ taskId }: { taskId: string }) => <div data-testid="broadcast-tab">Activity:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/graph-tab", () => ({
  GraphTab: ({ taskId }: { taskId: string }) => <div data-testid="graph-tab">Relationships:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/assets-tab", () => ({
  AssetsTab: ({ taskId }: { taskId: string }) => <div data-testid="assets-tab">Assets:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/coverage-graph-tab", () => ({
  CoverageGraphTab: ({ taskId }: { taskId: string }) => <div data-testid="coverage-tab">Coverage:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/credentials-tab", () => ({
  CredentialsTab: ({ taskId }: { taskId: string }) => <div data-testid="credentials-tab">Credentials:{taskId}</div>,
}));
vi.mock("@/app/(main)/function/tasks/detail/_tabs/agent-spawn-dialog", () => ({
  AgentSpawnDialog: ({ open }: { open: boolean }) => (open ? <div data-testid="spawn-dialog">Spawn dialog</div> : null),
}));

const sampleTask: Task = {
  id: "task-7",
  name: "External API review",
  description: "Review API endpoints",
  goal: "Identify authorization issues",
  status: "running",
  created_at: "2026-12-20T00:00:00Z",
};

const sampleAgents: RuntimeAgentRosterEntry[] = [
  {
    id: 1,
    exploration_id: 7,
    name: "coordinator",
    agent_key: "planner",
    state: "running",
    generation: 1,
    depth: 0,
    brief: "Coordinate task execution",
    context: "",
    context_node_ids: [],
    tool_names: [],
    max_turns: 12,
    reasoning_effort: "high",
    result: "",
    created_at: "2026-12-20T00:00:00Z",
    updated_at: "2026-12-20T00:01:00Z",
    message_summary: { queued: 0, delivered: 0, acknowledged: 2 },
    last_message_at: "2026-12-20T00:01:00Z",
  },
  {
    id: 2,
    exploration_id: 7,
    parent_id: 1,
    intent_id: 101,
    name: "recon-alpha",
    agent_key: "worker",
    state: "paused",
    generation: 1,
    depth: 1,
    brief: "Enumerate API routes",
    context: "",
    context_node_ids: [],
    tool_names: [],
    max_turns: 12,
    reasoning_effort: "medium",
    result: "",
    created_at: "2026-12-20T00:01:00Z",
    updated_at: "2026-12-20T00:02:00Z",
    message_summary: { queued: 1, delivered: 1, acknowledged: 0 },
    last_message_at: "2026-12-20T00:02:00Z",
  },
];

const sampleRoster: RuntimeRoster = {
  agents: sampleAgents,
  limits: {
    max_concurrent_workers: 4,
    max_depth: 2,
    max_lifetime_instances: 32,
    max_turns: 12,
    max_generations: 4,
    max_message_bytes: 8192,
    max_context_bytes: 16384,
    max_admitted_messages: 200,
    max_reply_hops: 8,
  },
  spawn_tools: [],
};

const sampleMessages: RuntimeMessage[] = [
  {
    id: 10,
    exploration_id: 7,
    sender_id: 0,
    recipient_id: 1,
    sender_generation: 1,
    delivery_generation: 1,
    client_id: "c1",
    body: "Prioritize auth endpoints first",
    kind: "message",
    state: "acknowledged",
    sender_name: "Operator",
    recipient_name: "coordinator",
    created_at: "2026-12-20T00:01:00Z",
  },
  {
    id: 11,
    exploration_id: 7,
    sender_id: 1,
    recipient_id: 2,
    sender_generation: 1,
    delivery_generation: 1,
    client_id: "c2",
    body: "Check /v1/tokens pagination",
    kind: "message",
    state: "delivered",
    sender_name: "coordinator",
    recipient_name: "recon-alpha",
    created_at: "2026-12-20T00:01:30Z",
  },
  {
    id: 12,
    exploration_id: 7,
    sender_id: 2,
    recipient_id: 1,
    sender_generation: 1,
    delivery_generation: 1,
    client_id: "c3",
    body: "Found unauthenticated listing on /v1/tokens",
    kind: "result",
    state: "queued",
    sender_name: "recon-alpha",
    recipient_name: "coordinator",
    created_at: "2026-12-20T00:02:00Z",
  },
];

function stubDesktopViewport(width = 1440) {
  Object.defineProperty(window, "innerWidth", { writable: true, configurable: true, value: width });
  vi.stubGlobal("matchMedia", (query: string) => {
    const matches = width < 1280 && query.includes("max-width");
    return Object.assign(new EventTarget(), {
      matches,
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    });
  });
}

async function flushTimers(ms = 0) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

function activateTab(tab: HTMLElement) {
  fireEvent.mouseDown(tab, { button: 0 });
  fireEvent.click(tab);
}

beforeEach(() => {
  vi.useFakeTimers();
  stubDesktopViewport(1440);
  mockApi.taskAgents.mockReset().mockResolvedValue(sampleRoster);
  mockApi.taskRuntimeMessages.mockReset().mockResolvedValue({
    messages: sampleMessages,
    next_after: 12,
  });
  mockApi.taskAgentMessages.mockReset().mockResolvedValue({
    messages: [],
    next_after: 0,
  });
  mockApi.controlIntent.mockReset().mockResolvedValue({});
  mockApi.controlRuntimeAgent.mockReset().mockResolvedValue({ ok: true });
  mockApi.taskEventsUrl
    .mockReset()
    .mockImplementation((taskId: string) => `/api/tasks/${encodeURIComponent(taskId)}/events`);
  mockHttp.mockReset().mockResolvedValue({
    items: [],
    current: null,
    next_cursor: 0,
    snapshot: null,
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("SessionInspector", () => {
  it("stays closed by default and does not poll when closed", async () => {
    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={false}
        onOpenChange={vi.fn()}
        section="agents"
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(6000);
    expect(screen.queryByRole("complementary", { name: "Task inspector" })).not.toBeInTheDocument();
    expect(mockApi.taskAgents).not.toHaveBeenCalled();
    expect(mockApi.taskRuntimeMessages).not.toHaveBeenCalled();
  });

  it("renders hierarchical subagent roster, chronological IRC states, drill-down back nav, and Escape-to-close", async () => {
    const onOpenChange = vi.fn();
    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={onOpenChange}
        section="agents"
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(0);

    // Section subtitle and polling fallback indicator (jsdom has no EventSource by default)
    expect(screen.getByText(/Live team members, their current status/)).toBeVisible();
    expect(screen.getByText("Syncing")).toBeVisible();

    // Roster entries with agent:// notation, state, readable hierarchy/run/effort labels, and unread badge
    expect(screen.getByText("agent://coordinator")).toBeVisible();
    expect(screen.getByText("agent://recon-alpha")).toBeVisible();
    expect(screen.getByText("Running")).toBeVisible();
    expect(screen.getByText("Paused")).toBeVisible();
    expect(screen.getByText("Effort: high")).toBeVisible();
    expect(screen.getByText("Effort: medium")).toBeVisible();
    expect(screen.getByText("Lead")).toBeVisible();
    expect(screen.getByText("Sub-agent")).toBeVisible();
    expect(screen.getAllByText("Run 1")).toHaveLength(2);
    expect(screen.getByText("2 unread")).toBeVisible();

    // Chronological IRC messages distinguishing queued, delivered, acknowledged, and result
    expect(screen.getByText("Prioritize auth endpoints first")).toBeVisible();
    expect(screen.getByText("Check /v1/tokens pagination")).toBeVisible();
    expect(screen.getByText("Found unauthenticated listing on /v1/tokens")).toBeVisible();
    expect(screen.getByText("Acknowledged")).toBeVisible();
    expect(screen.getByText("Delivered")).toBeVisible();
    expect(screen.getByText("Queued")).toBeVisible();
    expect(screen.getByText("Result")).toBeVisible();

    // Drill down into one member's mailbox inline (no nested sheet) and navigate back
    fireEvent.click(screen.getByRole("button", { name: /agent:\/\/recon-alpha/ }));
    await flushTimers(0);
    expect(screen.getByRole("button", { name: /Back to agents/ })).toBeVisible();
    expect(screen.getByText("Sub-agent")).toBeVisible();
    expect(screen.getByText("Run 1")).toBeVisible();
    expect(screen.getByText("Effort: medium")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: /Back to agents/ }));
    expect(screen.getByText("Agents in this session")).toBeVisible();

    // Escape closes the desktop drawer
    fireEvent.keyDown(window, { key: "Escape" });
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("streams live SSE agents and messages while preserving scroll position when scrolled up", async () => {
    const instances: MockEventSource[] = [];
    class MockEventSource extends EventTarget {
      readonly url: string;
      closed = false;
      constructor(url: string) {
        super();
        this.url = url;
        instances.push(this);
      }
      emit(type: string, data?: unknown) {
        if (data === undefined) {
          this.dispatchEvent(new Event(type));
          return;
        }
        this.dispatchEvent(new MessageEvent(type, { data: typeof data === "string" ? data : JSON.stringify(data) }));
      }
      close() {
        this.closed = true;
      }
    }
    vi.stubGlobal("EventSource", MockEventSource);

    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={vi.fn()}
        section="agents"
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(0);

    expect(instances).toHaveLength(1);
    expect(instances[0].url).toBe("/api/tasks/task-7/events");
    expect(screen.getByText("Syncing")).toBeVisible();
    // REST fallback is delayed while EventSource connects so initial open does not double-fetch.
    expect(mockApi.taskAgents).not.toHaveBeenCalled();
    expect(mockApi.taskRuntimeMessages).not.toHaveBeenCalled();

    // Opening SSE pushes initial snapshots and flips status pill to Live without REST double-fetch.
    act(() => {
      instances[0].emit("open");
      instances[0].emit("agents", sampleRoster);
      instances[0].emit("messages", { messages: sampleMessages, next_after: 12 });
    });
    expect(screen.getByText("Live")).toBeVisible();
    expect(mockApi.taskAgents).not.toHaveBeenCalled();
    expect(mockApi.taskRuntimeMessages).not.toHaveBeenCalled();

    // Scroll up in IRC history before SSE delivers new traffic.
    const log = screen.getByRole("log", { name: "Chronological inter-agent messages" });
    let currentScrollTop = 0;
    let currentScrollHeight = 800;
    Object.defineProperty(log, "clientHeight", { configurable: true, get: () => 200 });
    Object.defineProperty(log, "scrollHeight", { configurable: true, get: () => currentScrollHeight });
    Object.defineProperty(log, "scrollTop", {
      configurable: true,
      get: () => currentScrollTop,
      set: (value: number) => {
        currentScrollTop = value;
      },
    });
    currentScrollTop = 30;
    fireEvent.scroll(log);

    // Emit live `agents` event with a newly spawned sub-agent.
    const nextAgent: RuntimeAgentRosterEntry = {
      ...sampleAgents[1],
      id: 3,
      name: "auth-verifier",
      state: "running",
      generation: 2,
      depth: 1,
      reasoning_effort: "max",
      message_summary: { queued: 0, delivered: 0, acknowledged: 0 },
    };
    act(() => {
      instances[0].emit("agents", {
        ...sampleRoster,
        agents: [...sampleAgents, nextAgent],
      });
    });

    expect(screen.getByText("agent://auth-verifier")).toBeVisible();
    expect(screen.getByText("Run 2")).toBeVisible();
    expect(screen.getByText("Effort: max")).toBeVisible();

    // Emit live `messages` event with a new inter-agent message.
    currentScrollHeight = 960;
    act(() => {
      instances[0].emit("messages", {
        messages: [
          {
            id: 14,
            exploration_id: 7,
            sender_id: 3,
            recipient_id: 1,
            sender_generation: 2,
            delivery_generation: 1,
            client_id: "c5",
            body: "Verified token leak via live SSE stream",
            kind: "result",
            state: "queued",
            sender_name: "auth-verifier",
            recipient_name: "coordinator",
            created_at: "2026-12-20T00:03:00Z",
          },
        ],
        next_after: 14,
      });
    });

    expect(screen.getByText("Verified token leak via live SSE stream")).toBeVisible();
    expect(currentScrollTop).toBe(30);
    const pill = screen.getByRole("button", { name: /New messages \(1\)/ });
    expect(pill).toBeVisible();

    fireEvent.click(pill);
    expect(currentScrollTop).toBe(960);

    // SSE error gracefully falls back to Syncing pill.
    act(() => {
      instances[0].emit("error");
    });
    expect(screen.getByText("Syncing")).toBeVisible();
  });

  it("preserves reading position when scrolled up and reveals a New messages pill for incoming IRC traffic", async () => {
    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={vi.fn()}
        section="agents"
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(0);

    const log = screen.getByRole("log", { name: "Chronological inter-agent messages" });
    let currentScrollTop = 0;
    let currentScrollHeight = 800;
    Object.defineProperty(log, "clientHeight", { configurable: true, get: () => 200 });
    Object.defineProperty(log, "scrollHeight", { configurable: true, get: () => currentScrollHeight });
    Object.defineProperty(log, "scrollTop", {
      configurable: true,
      get: () => currentScrollTop,
      set: (value: number) => {
        currentScrollTop = value;
      },
    });

    // User scrolls up into older IRC history
    currentScrollTop = 40;
    fireEvent.scroll(log);

    // Next poll delivers a brand-new message while user is reading history
    const incoming: RuntimeMessage = {
      id: 13,
      exploration_id: 7,
      sender_id: 1,
      recipient_id: 0,
      sender_generation: 1,
      delivery_generation: 1,
      client_id: "c4",
      body: "Summary ready for operator review",
      kind: "result",
      state: "queued",
      sender_name: "coordinator",
      recipient_name: "Operator",
      created_at: "2026-12-20T00:02:30Z",
    };
    currentScrollHeight = 960;
    mockApi.taskRuntimeMessages.mockResolvedValueOnce({
      messages: [...sampleMessages, incoming],
      next_after: 13,
    });

    await flushTimers(3000);

    expect(screen.getByText("Summary ready for operator review")).toBeVisible();
    // Scroll position must remain untouched while reading history
    expect(currentScrollTop).toBe(40);
    const pill = screen.getByRole("button", { name: /New messages/ });
    expect(pill).toBeVisible();

    // Clicking the pill jumps back to latest and clears the indicator
    fireEvent.click(pill);
    expect(currentScrollTop).toBe(960);
    expect(screen.queryByRole("button", { name: /New messages/ })).not.toBeInTheDocument();
  });

  it("maps all 11 legacy ?tab= values accurately and round-trips cleanly", () => {
    expect(LEGACY_TASK_TABS).toHaveLength(11);

    const expectations: Record<(typeof LEGACY_TASK_TABS)[number], { open: boolean; section: string; subTab?: string }> =
      {
        sessions: { open: false, section: "agents" },
        overview: { open: true, section: "context", subTab: "summary" },
        graph: { open: true, section: "context", subTab: "relationships" },
        broadcast: { open: true, section: "context", subTab: "activity" },
        findings: { open: true, section: "evidence", subTab: "findings" },
        retests: { open: true, section: "evidence", subTab: "retests" },
        assets: { open: true, section: "context", subTab: "assets" },
        credentials: { open: true, section: "context", subTab: "credentials" },
        coverage: { open: true, section: "context", subTab: "coverage" },
        intercept: { open: true, section: "evidence", subTab: "reviews" },
        report: { open: true, section: "evidence", subTab: "report" },
      };

    for (const tab of LEGACY_TASK_TABS) {
      const resolved = resolveLegacyTaskTab(tab);
      expect(resolved).toEqual(expectations[tab]);
      expect(legacyTabForInspector(resolved.open, resolved.section, resolved.subTab)).toBe(tab);
    }

    // Unknown or missing tab defaults to closed primary conversation stage
    expect(resolveLegacyTaskTab(null)).toEqual({ open: false, section: "agents" });
    expect(resolveLegacyTaskTab("nonexistent")).toEqual({ open: false, section: "agents" });
  });

  it("switches Evidence and Context sub-tabs cleanly and invokes onSubTabChange", async () => {
    const onSubTabChange = vi.fn();
    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={vi.fn()}
        section="evidence"
        subTab="findings"
        onSubTabChange={onSubTabChange}
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(0);
    expect(screen.getByTestId("findings-tab")).toHaveTextContent("Findings:task-7");
    expect(screen.getByText(/Findings, reports, retests, and actions awaiting your approval/)).toBeVisible();

    activateTab(screen.getByRole("tab", { name: "Reviews" }));
    await flushTimers(0);
    expect(onSubTabChange).toHaveBeenCalledWith("reviews");
    expect(screen.getByTestId("intercept-tab")).toHaveTextContent("Reviews:task-7");

    activateTab(screen.getByRole("tab", { name: "Context" }));
    await flushTimers(0);
    expect(screen.getByTestId("overview-tab")).toHaveTextContent("Summary:task-7");
    expect(screen.getByText(/Task summary, activity feed, discovered assets/)).toBeVisible();

    activateTab(screen.getByRole("tab", { name: "Session assets" }));
    await flushTimers(0);
    expect(onSubTabChange).toHaveBeenCalledWith("assets");
    expect(screen.getByTestId("assets-tab")).toHaveTextContent("Assets:task-7");
  });

  it("navigates sections and sub-tabs atomically with a single URL write (no stale closure overwrite)", async () => {
    const replaceStateSpy = vi.spyOn(window.history, "replaceState").mockImplementation(() => undefined);

    function Harness() {
      const [section, setSection] = React.useState<InspectorSection>("agents");
      const [subTab, setSubTab] = React.useState<string | undefined>(undefined);
      const handleNavigate = React.useCallback((nextSection: InspectorSection, nextSub?: string) => {
        const resolvedSub = nextSub ?? defaultSubTabForSection(nextSection);
        setSection(nextSection);
        setSubTab(resolvedSub);
        const url = new URL("http://localhost/function/tasks/detail?id=task-7");
        url.searchParams.set("tab", legacyTabForInspector(true, nextSection, resolvedSub));
        window.history.replaceState(null, "", url);
      }, []);

      return (
        <SessionInspector
          taskId="task-7"
          task={sampleTask}
          open={true}
          onOpenChange={vi.fn()}
          section={section}
          subTab={subTab}
          onNavigateInspector={handleNavigate}
          onTaskUpdated={vi.fn()}
        />
      );
    }

    render(<Harness />);
    await flushTimers(0);
    replaceStateSpy.mockClear();

    activateTab(screen.getByRole("tab", { name: "Evidence" }));
    await flushTimers(0);
    expect(replaceStateSpy).toHaveBeenCalledTimes(1);
    expect(String(replaceStateSpy.mock.calls[0][2])).toContain("tab=findings");

    activateTab(screen.getByRole("tab", { name: "Reviews" }));
    await flushTimers(0);
    expect(replaceStateSpy).toHaveBeenCalledTimes(2);
    expect(String(replaceStateSpy.mock.calls[1][2])).toContain("tab=intercept");

    activateTab(screen.getByRole("tab", { name: "Context" }));
    await flushTimers(0);
    expect(replaceStateSpy).toHaveBeenCalledTimes(3);
    expect(String(replaceStateSpy.mock.calls[2][2])).toContain("tab=overview");

    activateTab(screen.getByRole("tab", { name: "Session assets" }));
    await flushTimers(0);
    expect(replaceStateSpy).toHaveBeenCalledTimes(4);
    expect(String(replaceStateSpy.mock.calls[3][2])).toContain("tab=assets");
  });

  it("unifies sessionIdForRuntimeAgent with sessions-model and exposes Radix Tabs keyboard semantics", async () => {
    expect(sessionIdForRuntimeAgent({ id: 9, agent_key: "mainagent" }, 3)).toBe("s-main-3");
    expect(sessionIdForRuntimeAgent({ id: 1, agent_key: "planner" })).toBe("s-planner");
    expect(sessionIdForRuntimeAgent({ id: 2, agent_key: "worker" })).toBe("agent-2");

    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={vi.fn()}
        section="agents"
        activeSessionId="s-planner"
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(0);

    // Coordinator matches s-planner and shows Viewing badge.
    expect(screen.getByText("Viewing")).toBeVisible();

    const tabList = screen.getByRole("tablist", { name: "Inspector sections" });
    const agentsTab = screen.getByRole("tab", { name: "Agents" });
    const evidenceTab = screen.getByRole("tab", { name: "Evidence" });
    const contextTab = screen.getByRole("tab", { name: "Context" });

    // Radix Tabs provides roving tabindex and aria-controls pointing at a real tabpanel.
    fireEvent.focus(tabList);
    await flushTimers(0);
    expect(agentsTab).toHaveAttribute("tabindex", "0");
    expect(evidenceTab).toHaveAttribute("tabindex", "-1");
    expect(agentsTab.getAttribute("aria-controls")).toBeTruthy();

    fireEvent.keyDown(agentsTab, { key: "ArrowRight" });
    await flushTimers(0);
    expect(evidenceTab).toHaveAttribute("aria-selected", "true");
    expect(evidenceTab).toHaveAttribute("tabindex", "0");
    expect(agentsTab).toHaveAttribute("tabindex", "-1");

    fireEvent.keyDown(evidenceTab, { key: "End" });
    await flushTimers(0);
    expect(contextTab).toHaveAttribute("aria-selected", "true");

    fireEvent.keyDown(contextTab, { key: "Home" });
    await flushTimers(0);
    expect(agentsTab).toHaveAttribute("aria-selected", "true");
  });

  it("supports Pause, Stop, and inline Steer controls on running workers and caps rendered IRC history at 300", async () => {
    const runningWorker: RuntimeAgentRosterEntry = { ...sampleAgents[1], state: "running" };
    const manyMessages: RuntimeMessage[] = Array.from({ length: 325 }, (_, index) => ({
      id: index + 1,
      exploration_id: 7,
      sender_id: 1,
      recipient_id: 2,
      sender_generation: 1,
      delivery_generation: 1,
      client_id: `msg-${index + 1}`,
      body: `IRC message #${index + 1}`,
      kind: "message",
      state: "acknowledged",
      sender_name: "coordinator",
      recipient_name: "recon-alpha",
      created_at: "2026-12-20T00:01:00Z",
    }));

    mockApi.taskAgents.mockResolvedValue({ ...sampleRoster, agents: [sampleAgents[0], runningWorker] });
    mockApi.taskRuntimeMessages.mockResolvedValue({ messages: manyMessages, next_after: 325 });

    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={vi.fn()}
        section="agents"
        onTaskUpdated={vi.fn()}
      />,
    );

    await flushTimers(0);

    // Bounded IRC window renders the latest 300 messages and reveals older ones on click.
    expect(screen.getByText("IRC message #325")).toBeVisible();
    expect(screen.queryByText("IRC message #1")).not.toBeInTheDocument();
    const showOlder = screen.getByRole("button", { name: /Show older \(25 of 25 hidden\)/ });
    fireEvent.click(showOlder);
    expect(screen.getByText("IRC message #1")).toBeVisible();

    // Pause, Stop, and Steer controls on the running worker invoke api.controlRuntimeAgent.
    fireEvent.click(screen.getByRole("button", { name: "Pause recon-alpha" }));
    await flushTimers(0);
    expect(mockApi.controlRuntimeAgent).toHaveBeenCalledWith("task-7", 2, "pause", undefined);

    fireEvent.click(screen.getByRole("button", { name: "Stop recon-alpha" }));
    await flushTimers(0);
    expect(mockApi.controlRuntimeAgent).toHaveBeenCalledWith("task-7", 2, "stop", undefined);

    fireEvent.click(screen.getByRole("button", { name: "Steer recon-alpha" }));
    const steerInput = screen.getByLabelText("Steer message for recon-alpha");
    fireEvent.change(steerInput, { target: { value: "Focus on /v2/admin" } });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await flushTimers(0);
    expect(mockApi.controlRuntimeAgent).toHaveBeenCalledWith("task-7", 2, "steer", "Focus on /v2/admin");
  });

  it("highlights the active agent, opens its transcript on click, preserves state across tab toggles, and forwards SSE budget + onTaskUpdated", async () => {
    const instances: MockEventSource[] = [];
    class MockEventSource extends EventTarget {
      readonly url: string;
      closed = false;
      constructor(url: string) {
        super();
        this.url = url;
        instances.push(this);
      }
      emit(type: string, data?: unknown) {
        if (data === undefined) {
          this.dispatchEvent(new Event(type));
          return;
        }
        this.dispatchEvent(new MessageEvent(type, { data: typeof data === "string" ? data : JSON.stringify(data) }));
      }
      close() {
        this.closed = true;
      }
    }
    vi.stubGlobal("EventSource", MockEventSource);

    const onSelectAgentTranscript = vi.fn();
    const onTaskUpdated = vi.fn();

    render(
      <SessionInspector
        taskId="task-7"
        task={sampleTask}
        open={true}
        onOpenChange={vi.fn()}
        section="agents"
        activeSessionId="agent-2"
        onSelectAgentTranscript={onSelectAgentTranscript}
        onTaskUpdated={onTaskUpdated}
      />,
    );

    await flushTimers(0);
    act(() => {
      instances[0].emit("open");
      instances[0].emit("agents", sampleRoster);
      instances[0].emit("messages", { messages: sampleMessages, next_after: 12 });
      instances[0].emit("budget", {
        exploration_id: 7,
        input_tokens: 50_000,
        output_tokens: 10_000,
        cache_read_tokens: 40_000,
        cache_write_tokens: 0,
        total_tokens: 100_000,
        spend_usd: 1.25,
        cache_hit_rate: 0.8,
        max_cost_usd: 5,
        max_total_tokens: 500_000,
        cost_exceeded: false,
        tokens_exceeded: false,
        exceeded: false,
      } satisfies TaskBudgetUsage);
    });

    // Active agent is highlighted with a Viewing badge and exposes Open transcript.
    expect(screen.getByText("Viewing")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Open transcript for recon-alpha" }));
    expect(onSelectAgentTranscript).toHaveBeenCalledWith(sampleAgents[1]);

    // Switch Agents -> Context -> Summary: OverviewTab receives live SSE budget + onTaskUpdated.
    activateTab(screen.getByRole("tab", { name: "Context" }));
    await flushTimers(0);
    expect(screen.getByTestId("live-budget-spend")).toHaveTextContent("$1.25");
    fireEvent.click(screen.getByRole("button", { name: "Trigger scope sync" }));
    expect(onTaskUpdated).toHaveBeenCalledTimes(1);

    // Switch back Context -> Agents: cached roster and IRC messages stay visible immediately without wiping.
    activateTab(screen.getByRole("tab", { name: "Agents" }));
    expect(screen.getByText("agent://recon-alpha")).toBeVisible();
    expect(screen.getByText("Prioritize auth endpoints first")).toBeVisible();

    // Drill down into a running worker and verify Pause + Open transcript controls work.
    act(() => {
      instances[1].emit("agents", {
        ...sampleRoster,
        agents: [sampleAgents[0], { ...sampleAgents[1], state: "running" }],
      });
    });
    fireEvent.click(screen.getByRole("button", { name: /agent:\/\/recon-alpha/ }));
    await flushTimers(0);
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    await flushTimers(0);
    expect(mockApi.controlIntent).toHaveBeenCalledWith("task-7", "101", "pause");
  });
});
