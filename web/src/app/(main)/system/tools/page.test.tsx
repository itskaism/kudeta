// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Agent, Task, Tool } from "@/lib/types";

import ToolsPage from "./page";

const { tools, agents, settings, tasks, testCustomTool } = vi.hoisted(() => ({
  tools: vi.fn(),
  agents: vi.fn(),
  settings: vi.fn(),
  tasks: vi.fn(),
  testCustomTool: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: {
    tools,
    agents,
    settings,
    tasks,
    testCustomTool,
  },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

const sampleAgents: Agent[] = [
  { id: "1", key: "worker", name: "Worker", role: "worker", builtin: true, enabled: true },
];

const httpTool: Tool = {
  key: "probe_api",
  system: false,
  description: "Query an internal API",
  kind: "http",
  schema: { type: "object", properties: { target: { type: "string" } } },
  exec: { method: "GET", url: "https://{target}/health", headers: {}, body: "" },
  agents: ["worker"],
  enabled: true,
};

const sampleTasks: Task[] = [
  {
    id: "12",
    name: "Staging API",
    description: "Test staging.example.com",
    goal: "Check health",
    status: "running",
    created_at: "2026-01-01T00:00:00Z",
  },
];

async function openCustomTool(taskList: Task[]) {
  tools.mockResolvedValueOnce([httpTool]);
  agents.mockResolvedValueOnce(sampleAgents);
  settings.mockResolvedValueOnce({ traffic_capture: false });
  tasks.mockResolvedValueOnce({ tasks: taskList, active: taskList[0]?.id ?? "" });

  render(<ToolsPage />);
  const customTab = await screen.findByRole("tab", { name: "Custom tools" });
  fireEvent.mouseDown(customTab);
  fireEvent.click(customTab);
  const card = await screen.findByRole("button", { name: /probe_api/i });
  fireEvent.click(card);
}

describe("Custom tool editor and test dialog", () => {
  it("replaces dead HTTP proxy fields with the execution gateway note and runs tests with task_id", async () => {
    testCustomTool.mockResolvedValueOnce({ output: '{"status":200}', is_error: false });
    await openCustomTool(sampleTasks);

    expect(
      await screen.findByText("HTTP requests always route through the task's scope-enforced execution gateway."),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Proxy URL/i)).toBeNull();
    expect(screen.queryByText(/Use recording proxy/i)).toBeNull();

    const runButton = screen.getByRole("button", { name: /Test run/i });
    await act(async () => {
      await Promise.resolve();
    });
    expect(runButton).toBeEnabled();

    await act(async () => {
      fireEvent.click(runButton);
    });

    expect(testCustomTool).toHaveBeenCalledWith({
      kind: "http",
      exec: { method: "GET", url: "https://{target}/health", headers: {}, body: "", timeout_ms: undefined },
      params: {},
      task_id: "12",
    });
    expect(await screen.findByText('{"status":200}')).toBeInTheDocument();
  });

  it("disables Test run and shows guidance when no tasks exist", async () => {
    await openCustomTool([]);

    expect(
      await screen.findByText("Create a task with authorized scope first to test execution tools."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Test run/i })).toBeDisabled();
  });
});
