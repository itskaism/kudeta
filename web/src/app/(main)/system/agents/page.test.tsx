// SPDX-License-Identifier: AGPL-3.0-or-later
import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import AgentsPage from "./page";

const agentsMock = vi.fn();

vi.mock("@/lib/api", () => ({
  api: {
    agents: () => agentsMock(),
    deleteAgent: vi.fn(),
    createAgent: vi.fn(),
  },
}));

describe("AgentsPage", () => {
  beforeEach(() => {
    agentsMock.mockReset();
  });

  it("renders the empty state after loading", async () => {
    agentsMock.mockResolvedValue([]);
    render(<AgentsPage />);

    expect(await screen.findByText("(no agents)")).toBeTruthy();
    expect(screen.getByText("Agent list")).toBeTruthy();
  });

  it("renders a card for each agent", async () => {
    agentsMock.mockResolvedValue([
      { key: "worker", name: "Worker", builtin: true, enabled: true, description: "does work" },
    ]);
    render(<AgentsPage />);

    expect(await screen.findByText("Worker")).toBeTruthy();
    expect(screen.getByText("1 total")).toBeTruthy();
  });
});
