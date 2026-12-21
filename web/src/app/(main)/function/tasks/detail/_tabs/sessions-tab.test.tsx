// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Activity } from "@/lib/types";

import { TaskLiveProvider } from "../task-live";
import { SessionsTab } from "./sessions-tab";

vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const apiMock = vi.hoisted(() => ({
  task: vi.fn(),
  stats: vi.fn(),
  interceptTask: vi.fn(),
  operatorQuestions: vi.fn(),
  mainSessions: vi.fn(),
  activityHistory: vi.fn(),
  activityDetail: vi.fn(),
  intentsPage: vi.fn(),
  taskIntentAssets: vi.fn(),
  tokenStats: vi.fn(),
  taskLLMResolution: vi.fn(),
  chatStatus: vi.fn(),
  taskAgents: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: apiMock,
  sseUrl: (path: string) => path,
}));

let stream: MockEventSource | null = null;

class MockEventSource {
  static CLOSED = 2;
  readyState = 1;
  onopen?: () => void;
  onerror?: () => void;
  onmessage?: (event: MessageEvent) => void;
  close = vi.fn();

  constructor() {
    stream = this;
  }
}

function sendEvent(activity: Activity) {
  stream?.onmessage?.(
    new MessageEvent("message", {
      data: JSON.stringify(activity),
      lastEventId: String(activity.seq),
    }),
  );
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

beforeEach(() => {
  stream = null;
  vi.useFakeTimers();
  vi.stubGlobal("EventSource", MockEventSource);
  vi.stubGlobal("matchMedia", () => Object.assign(new EventTarget(), { matches: true }));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
    },
  );

  apiMock.task.mockReset().mockResolvedValue({
    id: "42",
    name: "Task 42",
    description: "Audit",
    goal: "Check",
    status: "running",
    created_at: "2026-01-01T00:00:00Z",
    active: true,
  });
  apiMock.stats.mockReset().mockResolvedValue({
    assets: 0,
    engine_mode: "exploring",
    llm_configured: true,
    roe_enabled: false,
    findings_confirmed: 0,
    active_task: { paused: false },
  });
  apiMock.interceptTask.mockReset().mockResolvedValue([]);
  apiMock.operatorQuestions.mockReset().mockResolvedValue({ questions: [] });
  apiMock.mainSessions.mockReset().mockResolvedValue({
    current: 0,
    sessions: [{ seq: 0, created_at: "2026-01-01T00:00:00Z" }],
  });
  apiMock.activityHistory.mockReset().mockResolvedValue({
    items: [],
    hasMore: false,
    snapshotCursor: 10,
  });
  apiMock.activityDetail.mockReset().mockResolvedValue({ detail: "" });
  apiMock.intentsPage.mockReset().mockResolvedValue({ items: [], hasMore: false });
  apiMock.taskIntentAssets.mockReset().mockResolvedValue([]);
  apiMock.tokenStats.mockReset().mockResolvedValue({
    total: { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 },
    sessions: [],
  });
  apiMock.taskLLMResolution.mockReset().mockResolvedValue(null);
  apiMock.chatStatus.mockReset().mockResolvedValue({ running: false });
  apiMock.taskAgents.mockReset().mockResolvedValue({ agents: [], limits: {}, spawn_tools: [] });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("SessionsTab SSE batching and intent polling", () => {
  it("batches SSE events per animation frame, ignores background usage unread churn, and refreshes intents on lifecycle events with a 30s fallback", async () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);

    render(
      <TaskLiveProvider id="42">
        <SessionsTab taskId="42" />
      </TaskLiveProvider>,
    );

    await advance(0);
    expect(stream).not.toBeNull();
    expect(apiMock.intentsPage).toHaveBeenCalledTimes(1);

    act(() => {
      stream?.onopen?.();
    });
    await advance(0);

    // Burst multiple active messages before the next animation frame.
    act(() => {
      sendEvent({
        seq: 11,
        worker: "mainagent",
        main_seg: 0,
        ts: "2026-01-01T00:00:01Z",
        kind: "text",
        summary: "First batched line",
      });
      sendEvent({
        seq: 12,
        worker: "mainagent",
        main_seg: 0,
        ts: "2026-01-01T00:00:02Z",
        kind: "text",
        summary: "Second batched line",
      });
      sendEvent({
        seq: 13,
        worker: "worker#1",
        intent_id: "99",
        ts: "2026-01-01T00:00:03Z",
        kind: "usage",
        summary: "",
        input_tokens: 500,
        output_tokens: 100,
      });
    });

    // Not flushed synchronously before rAF fires.
    expect(screen.queryByText("First batched line")).toBeNull();
    expect(screen.queryByText("Second batched line")).toBeNull();

    await act(async () => {
      vi.advanceTimersToNextFrame();
    });

    expect(screen.getByText("First batched line")).toBeVisible();
    expect(screen.getByText("Second batched line")).toBeVisible();
    // Background usage event must not create an unread badge.
    expect(screen.queryByText("1")).toBeNull();

    // Hidden tab uses fallback timer to deliver queued events without waiting on rAF.
    hidden.mockReturnValue(true);
    act(() => {
      sendEvent({
        seq: 14,
        worker: "mainagent",
        main_seg: 0,
        ts: "2026-01-01T00:00:04Z",
        kind: "text",
        summary: "Delivered while hidden",
      });
    });
    expect(screen.queryByText("Delivered while hidden")).toBeNull();
    await advance(100);
    expect(screen.getByText("Delivered while hidden")).toBeVisible();

    // Return to visible; SSE lifecycle events trigger a single debounced intentsPage refresh.
    hidden.mockReturnValue(false);
    const beforeLifecycle = apiMock.intentsPage.mock.calls.length;
    act(() => {
      sendEvent({
        seq: 15,
        worker: "planner",
        ts: "2026-01-01T00:00:05Z",
        kind: "round",
        summary: "Round 2",
      });
      sendEvent({
        seq: 16,
        worker: "planner",
        ts: "2026-01-01T00:00:06Z",
        kind: "result",
        summary: "Round 2 complete",
      });
    });
    await advance(20);
    expect(apiMock.intentsPage).toHaveBeenCalledTimes(beforeLifecycle);
    await advance(500);
    expect(apiMock.intentsPage).toHaveBeenCalledTimes(beforeLifecycle + 1);

    // Calm 30s fallback interval: no extra intentsPage polls at 15s while SSE is live.
    await advance(29_000);
    expect(apiMock.intentsPage).toHaveBeenCalledTimes(beforeLifecycle + 1);
    await advance(1_500);
    expect(apiMock.intentsPage).toHaveBeenCalledTimes(beforeLifecycle + 2);
  });
});
