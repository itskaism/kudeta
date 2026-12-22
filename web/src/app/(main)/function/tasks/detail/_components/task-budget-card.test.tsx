// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { TaskBudgetUsage, TaskUsageBreakdown } from "@/lib/types";

import { TaskBudgetCard } from "./task-budget-card";

const mockApi = vi.hoisted(() => ({
  taskBudget: vi.fn<(taskId: string) => Promise<TaskBudgetUsage>>(),
  updateTaskBudget:
    vi.fn<(taskId: string, input: { max_cost_usd?: number; max_total_tokens?: number }) => Promise<TaskBudgetUsage>>(),
  taskUsageBreakdown: vi.fn<(taskId: string) => Promise<TaskUsageBreakdown>>(),
}));

const mockToast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
}));

vi.mock("@/lib/api", () => ({ api: mockApi }));
vi.mock("sonner", () => ({ toast: mockToast }));

const sampleUsage: TaskBudgetUsage = {
  exploration_id: 42,
  input_tokens: 470_000,
  output_tokens: 30_000,
  cache_read_tokens: 348_000,
  cache_write_tokens: 10_000,
  total_tokens: 500_000,
  spend_usd: 0.42,
  cache_hit_rate: 0.74,
  max_cost_usd: 2.0,
  max_total_tokens: 1_000_000,
  cost_exceeded: false,
  tokens_exceeded: false,
  exceeded: false,
  profile_id: 3,
  profile_name: "Primary Claude",
};

beforeEach(() => {
  mockApi.taskBudget.mockReset();
  mockApi.updateTaskBudget.mockReset();
  mockApi.taskUsageBreakdown.mockReset();
  mockToast.success.mockReset();
  mockToast.error.mockReset();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

describe("TaskBudgetCard", () => {
  it("renders estimated spend, compact token usage, cache hit rate, and limit progress bars", async () => {
    mockApi.taskBudget.mockResolvedValueOnce(sampleUsage);
    render(<TaskBudgetCard taskId="42" />);

    expect(await screen.findByText("$0.42")).toBeVisible();
    expect(screen.getByText("500k")).toBeVisible();
    expect(screen.getByText("Non-cached 112k / Cached 348k / Out 30k")).toBeVisible();
    expect(screen.getByText("74%")).toBeVisible();
    expect(screen.getByText("Cached read 348k / Non-cached in 112k")).toBeVisible();
    expect(screen.getByText("Cache write 10k")).toBeVisible();
    expect(screen.getByText(/Limit: \$2\.00/)).toBeVisible();
    expect(screen.getByText(/Limit: 1\.0M/)).toBeVisible();
    expect(screen.queryByText("Budget limit reached, session paused")).toBeNull();
  });

  it("displays true 92% prompt-cache hit rate and exact non-cached, cached, and output token breakdown", async () => {
    mockApi.taskBudget.mockResolvedValueOnce({
      ...sampleUsage,
      input_tokens: 500_000,
      cache_read_tokens: 460_000,
      cache_write_tokens: 10_000,
      output_tokens: 30_000,
      total_tokens: 530_000,
      cache_hit_rate: 0.92,
    });
    render(<TaskBudgetCard taskId="42" />);

    expect(await screen.findByText("92%")).toBeVisible();
    expect(screen.getByText("530k")).toBeVisible();
    expect(screen.getByText("Non-cached 30k / Cached 460k / Out 30k")).toBeVisible();
    expect(screen.getByText("Cached read 460k / Non-cached in 30k")).toBeVisible();
    expect(screen.getByText("Cache write 10k")).toBeVisible();
  });

  it("clamps non-cached input at zero and shows an honest empty input message before tokens arrive", async () => {
    mockApi.taskBudget.mockResolvedValueOnce({
      ...sampleUsage,
      input_tokens: 0,
      cache_read_tokens: 0,
      cache_write_tokens: 0,
      output_tokens: 0,
      total_tokens: 0,
      cache_hit_rate: 0,
    });
    render(<TaskBudgetCard taskId="42" />);

    expect(await screen.findByText("No prompt input tokens recorded yet")).toBeVisible();
    expect(screen.getByText("Non-cached 0 / Cached 0 / Out 0")).toBeVisible();
  });

  it("shows the exceeded status badge when budget limits are reached", async () => {
    mockApi.taskBudget.mockResolvedValueOnce({
      ...sampleUsage,
      spend_usd: 2.15,
      cost_exceeded: true,
      exceeded: true,
    });
    render(<TaskBudgetCard taskId="42" />);

    expect(await screen.findByText("Budget limit reached, session paused")).toBeVisible();
    expect(screen.getByText("$2.15")).toBeVisible();
  });

  it("validates and saves updated limits through api.updateTaskBudget", async () => {
    const saveDeferred = Promise.withResolvers<TaskBudgetUsage>();
    mockApi.taskBudget.mockResolvedValueOnce({
      ...sampleUsage,
      spend_usd: 0,
      max_cost_usd: 0,
      max_total_tokens: 0,
    });
    mockApi.updateTaskBudget.mockReturnValueOnce(saveDeferred.promise);

    render(<TaskBudgetCard taskId="42" />);
    expect(await screen.findByText("$0.00")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Edit limits" }));

    const costInput = screen.getByLabelText("Max spend (USD)");
    const tokensInput = screen.getByLabelText("Max total tokens");

    fireEvent.change(costInput, { target: { value: "-1" } });
    fireEvent.click(screen.getByRole("button", { name: "Save limits" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Max spend (USD) must be 0 or a positive number.");
    expect(mockApi.updateTaskBudget).not.toHaveBeenCalled();

    fireEvent.change(costInput, { target: { value: "5.5" } });
    fireEvent.change(tokensInput, { target: { value: "250000" } });
    fireEvent.click(screen.getByRole("button", { name: "Save limits" }));

    expect(mockApi.updateTaskBudget).toHaveBeenCalledWith("42", {
      max_cost_usd: 5.5,
      max_total_tokens: 250000,
    });
    expect(screen.getByRole("button", { name: "Saving limits..." })).toBeDisabled();

    saveDeferred.resolve({
      ...sampleUsage,
      spend_usd: 0,
      max_cost_usd: 5.5,
      max_total_tokens: 250_000,
    });

    await waitFor(() => {
      expect(screen.getByText(/Limit: \$5\.50/)).toBeVisible();
    });
    expect(screen.getByText(/Limit: 250k/)).toBeVisible();
    expect(mockToast.success).toHaveBeenCalledWith("Task budget limits updated");
  });

  it("shows an error without fake zeros on load failure and retries cleanly", async () => {
    mockApi.taskBudget.mockRejectedValueOnce(new Error("Budget endpoint offline")).mockResolvedValueOnce(sampleUsage);

    render(<TaskBudgetCard taskId="42" />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Budget endpoint offline");
    expect(screen.queryByText("$0.00")).toBeNull();
    expect(screen.queryByText("74%")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("$0.42")).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(mockApi.taskBudget).toHaveBeenCalledTimes(2);
  });

  it("renders context window gauge, ticking warm cache pill, and collapsible role and worker breakdown", async () => {
    vi.useFakeTimers();
    const breakdown: TaskUsageBreakdown = {
      task_id: "42",
      context_window_tokens: 200_000,
      last_input_tokens: 144_000,
      context_fill_pct: 72,
      last_llm_at: "2026-12-22T02:00:00Z",
      cache_ttl_seconds: 300,
      cache_warm_remaining_seconds: 125,
      by_role: [
        {
          role: "planner",
          calls: 4,
          avg_latency_ms: 1250,
          input_tokens: 120_000,
          output_tokens: 8_000,
          cache_read_tokens: 90_000,
          cache_write_tokens: 4_000,
        },
        {
          role: "worker",
          calls: 12,
          avg_latency_ms: 840,
          input_tokens: 350_000,
          output_tokens: 22_000,
          cache_read_tokens: 258_000,
          cache_write_tokens: 6_000,
        },
      ],
      by_worker: [
        {
          worker: "worker#1",
          role: "worker",
          calls: 7,
          avg_latency_ms: 780,
          input_tokens: 200_000,
          output_tokens: 12_000,
          cache_read_tokens: 150_000,
          cache_write_tokens: 3_000,
        },
      ],
    };

    mockApi.taskBudget.mockResolvedValueOnce(sampleUsage);
    mockApi.taskUsageBreakdown.mockResolvedValueOnce(breakdown);

    render(<TaskBudgetCard taskId="42" active={false} />);

    await act(async () => {
      await Promise.resolve();
    });

    expect(screen.getByText("Context window")).toBeVisible();
    expect(screen.getByText("144k / 200k (72%)")).toBeVisible();
    const contextBar = screen.getByRole("progressbar", { name: "Context window fill" });
    expect(contextBar).toHaveAttribute("aria-valuenow", "72");
    expect(contextBar.className).toContain("bg-amber-500");
    expect(screen.getByText("Cache warm (~2m 5s)")).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(screen.getByText("Cache warm (~2m 0s)")).toBeVisible();

    const toggle = screen.getByRole("button", { name: /Usage by role & worker/i });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");

    expect(screen.getByText("By role")).toBeVisible();
    expect(screen.getByText("planner")).toBeVisible();
    expect(screen.getByText("1,250 ms")).toBeVisible();
    expect(screen.getByText("By worker")).toBeVisible();
    expect(screen.getByText("worker#1")).toBeVisible();
    expect(screen.getByText("780 ms")).toBeVisible();
  });

  it("shows destructive context accent at 85%+ fill and cold cache pill when TTL has expired", async () => {
    mockApi.taskBudget.mockResolvedValueOnce(sampleUsage);
    mockApi.taskUsageBreakdown.mockResolvedValueOnce({
      task_id: "42",
      context_window_tokens: 200_000,
      last_input_tokens: 176_000,
      context_fill_pct: 88,
      last_llm_at: "2026-12-22T01:00:00Z",
      cache_ttl_seconds: 300,
      cache_warm_remaining_seconds: 0,
      by_role: [],
      by_worker: [],
    });

    render(<TaskBudgetCard taskId="42" active={false} />);

    expect(await screen.findByText("176k / 200k (88%)")).toBeVisible();
    const contextBar = screen.getByRole("progressbar", { name: "Context window fill" });
    expect(contextBar.className).toContain("bg-destructive");
    expect(screen.getByText("Cache cold")).toBeVisible();
  });

  it("swallows breakdown fetch errors softly without disrupting core budget telemetry", async () => {
    mockApi.taskBudget.mockResolvedValueOnce(sampleUsage);
    mockApi.taskUsageBreakdown.mockRejectedValueOnce(new Error("breakdown endpoint offline"));

    render(<TaskBudgetCard taskId="42" active={false} />);

    expect(await screen.findByText("$0.42")).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByText("Context window")).toBeNull();
  });

  it("refreshes usage breakdown when SSE liveUsage updates on a paused or terminal task", async () => {
    const initialBreakdown: TaskUsageBreakdown = {
      task_id: "42",
      context_window_tokens: 200_000,
      last_input_tokens: 80_000,
      context_fill_pct: 40,
      last_llm_at: "2026-12-22T01:00:00Z",
      cache_ttl_seconds: 300,
      cache_warm_remaining_seconds: 0,
      by_role: [],
      by_worker: [],
    };
    const updatedBreakdown: TaskUsageBreakdown = {
      task_id: "42",
      context_window_tokens: 200_000,
      last_input_tokens: 150_000,
      context_fill_pct: 75,
      last_llm_at: "2026-12-22T02:05:00Z",
      cache_ttl_seconds: 300,
      cache_warm_remaining_seconds: 280,
      by_role: [
        {
          role: "mainagent",
          calls: 2,
          avg_latency_ms: 910,
          input_tokens: 150_000,
          output_tokens: 12_000,
          cache_read_tokens: 110_000,
          cache_write_tokens: 5_000,
        },
      ],
      by_worker: [],
    };

    mockApi.taskUsageBreakdown.mockResolvedValueOnce(initialBreakdown).mockResolvedValueOnce(updatedBreakdown);

    const { rerender } = render(<TaskBudgetCard taskId="42" active={false} liveStreaming liveUsage={sampleUsage} />);

    expect(await screen.findByText("80k / 200k (40%)")).toBeVisible();
    expect(screen.getByText("Cache cold")).toBeVisible();
    expect(mockApi.taskUsageBreakdown).toHaveBeenCalledTimes(1);

    // Same token and spend values should not trigger a redundant breakdown fetch.
    rerender(<TaskBudgetCard taskId="42" active={false} liveStreaming liveUsage={{ ...sampleUsage }} />);
    expect(mockApi.taskUsageBreakdown).toHaveBeenCalledTimes(1);

    // Updated liveUsage from MainAgent chat SSE immediately refreshes breakdown telemetry.
    rerender(
      <TaskBudgetCard
        taskId="42"
        active={false}
        liveStreaming
        liveUsage={{
          ...sampleUsage,
          total_tokens: 560_000,
          spend_usd: 0.51,
        }}
      />,
    );

    expect(await screen.findByText("150k / 200k (75%)")).toBeVisible();
    expect(screen.getByText(/Cache warm/)).toBeVisible();
    expect(mockApi.taskUsageBreakdown).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByRole("button", { name: /Usage by role & worker/i }));
    expect(screen.getByText("mainagent")).toBeVisible();
  });
});
