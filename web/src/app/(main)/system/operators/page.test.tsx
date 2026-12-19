// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import OperatorsPage from "./page";

const { tokens, revoke } = vi.hoisted(() => ({ tokens: vi.fn(), revoke: vi.fn() }));
vi.mock("@/lib/api", () => ({
  api: {
    operators: async () => ["Alice", "Bob"].map((username, i) => ({ id: i + 1, username, role: "operator" })),
    apiTokens: tokens,
    revokeAPIToken: revoke,
  },
}));

class TestObserver {
  observe = vi.fn();
  unobserve = vi.fn();
  disconnect = vi.fn();
}

function click(name: string) {
  fireEvent.click(screen.getByRole("button", { name }));
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", TestObserver);
  tokens.mockReset();
  revoke.mockReset();
  render(<OperatorsPage />);
});

describe("Operator tokens", () => {
  it("ignores stale accounts on retry and names both the token and the operator on revoke", async () => {
    const late = Promise.withResolvers<{ id: number; operator_id: number; name: string }[]>();
    const bob = { id: 20, operator_id: 2, name: "Build token" };
    tokens
      .mockReturnValueOnce(late.promise)
      .mockRejectedValueOnce(new Error("Unavailable"))
      .mockResolvedValueOnce([bob])
      .mockResolvedValueOnce([]);
    const buttons = await screen.findAllByRole("button", { name: "Tokens" });
    fireEvent.click(buttons[0]);
    click("Close");
    fireEvent.click(buttons[1]);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load tokens");
    await act(async () => late.resolve([{ id: 10, operator_id: 1, name: "Old token" }]));
    expect(screen.queryByText("Old token")).not.toBeInTheDocument();
    click("Retry");
    fireEvent.click(await screen.findByRole("button", { name: "Revoke token Build token" }));
    const dialog = screen.getByRole("alertdialog");
    expect(dialog).toHaveTextContent("Build token");
    expect(dialog).toHaveTextContent("Bob");
    expect(revoke).not.toHaveBeenCalled();
    click("Revoke");
    await waitFor(() => expect(revoke).toHaveBeenCalledWith(20));
  });
});
