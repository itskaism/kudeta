// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ApprovalRecords } from "@/components/approval-records";
import type { Activity, InterceptApprovalRow } from "@/lib/types";

import { mergeBySeq } from "./_tabs/sessions-model";
import { TaskLiveProvider, useLiveTask } from "./task-live";

const api = vi.hoisted(() => ({ task: vi.fn(), stats: vi.fn(), interceptTask: vi.fn() }));
const approvals = vi.hoisted(() => ({
  interceptTaskPage: vi.fn(),
  interceptPending: vi.fn(),
  interceptDetail: vi.fn(),
}));
vi.mock("@/lib/api", () => ({ api: { ...api, ...approvals } }));

function Consumer() {
  const { task, pending } = useLiveTask();
  return (
    <p>
      {task.name}: {task.paused ? "paused" : "active"}, {pending.length} pending
    </p>
  );
}

function mount() {
  render(
    <TaskLiveProvider id="42">
      <Consumer />
      <Consumer />
    </TaskLiveProvider>,
  );
}

beforeEach(() => {
  vi.useFakeTimers();
  api.task.mockReset().mockResolvedValue({ id: "42", name: "Inspection" });
  api.stats.mockReset().mockResolvedValue({ active_task: { paused: true } });
  api.interceptTask.mockReset().mockResolvedValue([{ status: "approved" }, { status: "pending" }]);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

describe("Live task data", () => {
  it("suspends approval history, pending requests and expanded details together", async () => {
    vi.stubGlobal("matchMedia", () => Object.assign(new EventTarget(), { matches: true }));
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe = vi.fn();
        unobserve = vi.fn();
        disconnect = vi.fn();
      },
    );
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    const row: InterceptApprovalRow = {
      id: 17,
      task_id: "42",
      tool_name: "read",
      tool_input: {},
      agent_name: "worker",
      status: "pending",
      reason: "Review requested",
      conv_title: "",
      conv_agent_key: "",
      rule_name: "",
      created_at: "2026-01-01T00:00:00Z",
    };
    approvals.interceptTaskPage.mockResolvedValue({ items: [row], total: 1 });
    approvals.interceptPending.mockResolvedValue([]);
    approvals.interceptDetail.mockResolvedValue({ ...row, audit: null });
    const { unmount } = render(<ApprovalRecords taskId="42" />);
    await advance(0);
    fireEvent.click(screen.getByRole("button", { name: "Expand approval #17" }));
    await advance(0);
    hidden.mockReturnValue(true);
    fireEvent(document, new Event("visibilitychange"));
    await advance(30000);
    for (const read of Object.values(approvals)) expect(read).toHaveBeenCalledTimes(1);
    approvals.interceptDetail.mockResolvedValue({ ...row, status: "allowed", audit: null });
    hidden.mockReturnValue(false);
    fireEvent(document, new Event("visibilitychange"));
    await advance(0);
    for (const read of Object.values(approvals)) expect(read).toHaveBeenCalledTimes(2);
    await advance(5000);
    expect(approvals.interceptTaskPage).toHaveBeenCalledTimes(3);
    expect(approvals.interceptDetail).toHaveBeenCalledTimes(2);
    unmount();
    fireEvent(document, new Event("visibilitychange"));
    await advance(20000);
    expect(approvals.interceptPending).toHaveBeenCalledTimes(3);
  });
  it("shares a single snapshot and resumes immediately after a hidden interval", async () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    mount();
    await advance(0);
    expect(screen.getAllByText("Inspection: paused, 1 pending")).toHaveLength(2);
    hidden.mockReturnValue(true);
    fireEvent(document, new Event("visibilitychange"));
    await advance(30000);
    for (const read of Object.values(api)) expect(read).toHaveBeenCalledTimes(1);
    api.stats.mockResolvedValue({ active_task: { paused: false } });
    hidden.mockReturnValue(false);
    fireEvent(document, new Event("visibilitychange"));
    await advance(0);
    expect(screen.getAllByText("Inspection: active, 1 pending")).toHaveLength(2);
    for (const read of Object.values(api)) expect(read).toHaveBeenCalledTimes(2);
  });

  it("waits for the slowest read, backs off after a failed refresh and preserves matching data", async () => {
    const delayed = Promise.withResolvers<{ id: string; name: string }>();
    api.task.mockReturnValueOnce(delayed.promise).mockRejectedValueOnce(new Error("offline"));
    mount();
    await advance(20000);
    for (const read of Object.values(api)) expect(read).toHaveBeenCalledTimes(1);
    delayed.resolve({ id: "42", name: "Inspection" });
    await advance(0);
    await advance(5000);
    expect(screen.getByText(/Could not load Task 42.*Last updated/)).toBeVisible();
    expect(screen.getAllByText("Inspection: paused, 1 pending")).toHaveLength(2);
    await advance(9999);
    expect(api.task).toHaveBeenCalledTimes(2);
    await advance(1);
    expect(api.task).toHaveBeenCalledTimes(3);
    expect(screen.queryByText(/Last updated/)).not.toBeInTheDocument();
  });

  it("offers retry for an unavailable first read, and only calls a confirmed 404 missing", async () => {
    api.task
      .mockRejectedValueOnce(Object.assign(new Error(), { status: 503 }))
      .mockRejectedValueOnce(Object.assign(new Error(), { status: 404 }));
    mount();
    await advance(0);
    expect(screen.getByText("Could not load Task 42.")).toBeVisible();
    expect(screen.queryByText(/not found/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Retry loading Task 42/ }));
    await advance(0);
    expect(screen.getByText("Task 42 not found (404).")).toBeVisible();
    expect(screen.queryByText(/Inspection/)).toBeNull();
  });
});

it("orders a live tail and reconciles overlapping history without duplicate activity", () => {
  const item = (seq: number, summary = String(seq)): Activity => ({
    seq,
    summary,
    ts: "2026-01-01T00:00:00Z",
    worker: "planner",
    kind: "text",
  });
  const old = [item(1), item(2)];
  const live = mergeBySeq(old, [item(4), item(5)]);
  const replay = mergeBySeq(live, [item(5, "corrected"), item(3), item(4)]);
  expect(replay.map((row) => row.summary)).toEqual(["1", "2", "3", "4", "corrected"]);
  expect(old.map((row) => row.seq)).toEqual([1, 2]);
});
