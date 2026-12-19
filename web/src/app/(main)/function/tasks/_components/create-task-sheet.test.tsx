// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { CreateTaskSheet } from "./create-task-sheet";

const create = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api", () => ({
  api: { createTask: create, llmProfiles: async () => [], companies: async () => [], taskTemplates: async () => [] },
}));

class TestObserver {
  observe = vi.fn();
  unobserve = vi.fn();
  disconnect = vi.fn();
}

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", TestObserver);
  create.mockReset();
  render(<CreateTaskSheet tasks={[]} categories={[]} onCreated={vi.fn()} onCategoriesChanged={vi.fn()} />);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function click(name: string) {
  fireEvent.click(screen.getByRole("button", { name }));
}
function fill(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}
function openDraft() {
  click("New task");
  fill("Description", "Check the test site");
  fill("Goal", "Confirm access");
}

describe("Create task accounts", () => {
  it("never reuses accounts on the next task in the same tab", async () => {
    openDraft();
    click("Add account");
    fill("Domain", "test.example");
    fill("Email or username", "test-user");
    expect(screen.getByLabelText("Password (optional)")).toHaveAttribute("type", "password");
    fill("Password (optional)", "test-password");
    fill("Note (optional)", "test account");
    click("Create");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(create.mock.calls[0][0].credentials).toEqual([
      { domain: "test.example", username: "test-user", password: "test-password", note: "test account" },
    ]);
    click("New task");
    expect(screen.queryByLabelText("Domain")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Description")).toHaveValue("");
    expect(screen.getByLabelText("Goal")).toHaveValue("");
    fill("Description", "Another test site");
    fill("Goal", "Check availability");
    click("Create");
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
    expect(create.mock.calls[1][0].credentials).toEqual([]);
  });

  it("rejects partial accounts and keeps the draft for retry on failure", async () => {
    create.mockRejectedValueOnce(new Error("Unavailable"));
    openDraft();
    click("Add account");
    fill("Domain", "account.example");
    click("Create");
    expect(create).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Email or username")).toHaveFocus();
    fill("Email or username", "test-user");
    click("Create");
    await waitFor(() => expect(screen.getByRole("button", { name: "Create" })).toBeEnabled());
    expect(screen.getByLabelText("Email or username")).toHaveValue("test-user");
    expect(screen.getByLabelText("Goal")).toHaveValue("Confirm access");
    click("Create");
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
    expect(create.mock.calls[1][0].credentials).toEqual([
      { domain: "account.example", username: "test-user", password: "", note: "" },
    ]);
  });
});
