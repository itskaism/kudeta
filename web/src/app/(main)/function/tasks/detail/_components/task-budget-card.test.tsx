// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { TaskBudgetUsage } from "@/lib/types";

import { TaskBudgetCard } from "./task-budget-card";

const mockApi = vi.hoisted(() => ({
  taskBudget: vi.fn<(taskId: string) => Promise<TaskBudgetUsage>>(),
  updateTaskBudget:
    vi.fn<(taskId: string, input: { max_cost_usd?: number; max_total_tokens?: number }) => Promise<TaskBudgetUsage>>(),
}));

const mockToast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
}));

vi.mock("@/lib/api", () => ({ api: mockApi }));
vi.mock("sonner", () => ({ toast: mockToast }));

const sampleUsage: TaskBudgetUsage = {
  exploration_id: 42,
  input_tokens: 120_000,
  output_tokens: 30_000,
  cache_read_tokens: 340_000,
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
  mockToast.success.mockReset();
  mockToast.error.mockReset();
});

afterEach(cleanup);

describe("TaskBudgetCard", () => {
  it("renders estimated spend, compact token usage, cache hit rate, and limit progress bars", async () => {
    mockApi.taskBudget.mockResolvedValueOnce(sampleUsage);
    render(<TaskBudgetCard taskId="42" />);

    expect(await screen.findByText("$0.42")).toBeVisible();
    expect(screen.getByText("500k")).toBeVisible();
    expect(screen.getByText("74%")).toBeVisible();
    expect(screen.getByText("Reused prompt prefix reduces latency and cost")).toBeVisible();
    expect(screen.getByText(/Limit: \$2\.00/)).toBeVisible();
    expect(screen.getByText(/Limit: 1\.0M/)).toBeVisible();
    expect(screen.queryByText("Budget limit reached, session paused")).toBeNull();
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
});
