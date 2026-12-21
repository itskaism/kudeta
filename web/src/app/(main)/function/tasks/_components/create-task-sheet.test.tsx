// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { CreateTaskSheet } from "./create-task-sheet";

const create = vi.hoisted(() => vi.fn());
const getScope = vi.hoisted(() => vi.fn());
const putScope = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api", () => ({
  api: {
    createTask: create,
    taskAuthorizedScope: getScope,
    putTaskAuthorizedScope: putScope,
    llmProfiles: async () => [],
    companies: async () => [],
    taskTemplates: async () => [],
  },
}));

class TestObserver {
  observe = vi.fn();
  unobserve = vi.fn();
  disconnect = vi.fn();
}

const onCreatedMock = vi.fn();

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", TestObserver);
  create.mockReset().mockResolvedValue({ id: "task-42" });
  getScope.mockReset().mockResolvedValue({ source: "", digest: "digest-0", open: true });
  putScope.mockReset().mockResolvedValue({ source: "allow staging.example.com", digest: "digest-1", open: false });
  onCreatedMock.mockReset();
  render(<CreateTaskSheet tasks={[]} categories={[]} onCreated={onCreatedMock} onCategoriesChanged={vi.fn()} />);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function click(name: string | RegExp) {
  fireEvent.click(screen.getByRole("button", { name }));
}
function fill(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}
function openDraft() {
  click("New task");
  fill("Target and scope", "Check the test site");
  fill("Goal", "Confirm access");
}
function openAdvancedOptions() {
  click(/Advanced options/i);
}

describe("Create task sheet", () => {
  it("keeps advanced options collapsed by default, shows configured count, passes taskId to onCreated, and never reuses accounts", async () => {
    openDraft();
    expect(screen.queryByRole("button", { name: "Add account" })).not.toBeInTheDocument();

    openAdvancedOptions();
    click("Add account");
    expect(screen.getByText("1 configured")).toBeVisible();

    fill("Domain", "test.example");
    fill("Email or username", "test-user");
    expect(screen.getByLabelText("Password (optional)")).toHaveAttribute("type", "password");
    fill("Password (optional)", "test-password");
    fill("Note (optional)", "test account");
    click("Create");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(onCreatedMock).toHaveBeenCalledWith("task-42");
    expect(create.mock.calls[0][0].credentials).toEqual([
      { domain: "test.example", username: "test-user", password: "test-password", note: "test account" },
    ]);

    click("New task");
    expect(screen.queryByLabelText("Domain")).not.toBeInTheDocument();
    expect(screen.queryByText("1 configured")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Target and scope")).toHaveValue("");
    expect(screen.getByLabelText("Goal")).toHaveValue("");
    fill("Target and scope", "Another test site");
    fill("Goal", "Check availability");
    click("Create");
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
    expect(create.mock.calls[1][0].credentials).toEqual([]);
  });

  it("rejects partial accounts and keeps the draft for retry on failure", async () => {
    create.mockRejectedValueOnce(new Error("Unavailable"));
    openDraft();
    openAdvancedOptions();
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

  it("saves authorized scope allow rules immediately after task creation when provided", async () => {
    openDraft();
    fill("Authorized scope (allow rules)", "allow staging.example.com\nallow 10.0.0.0/24");
    click("Create");

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(create).toHaveBeenCalledTimes(1);
    expect(getScope).toHaveBeenCalledWith("task-42");
    expect(putScope).toHaveBeenCalledWith("task-42", "allow staging.example.com\nallow 10.0.0.0/24", "digest-0");
    expect(onCreatedMock).toHaveBeenCalledWith("task-42");

    // Reopening resets the authorized scope field and skips scope PUT when empty.
    click("New task");
    expect(screen.getByLabelText("Authorized scope (allow rules)")).toHaveValue("");
    fill("Target and scope", "Second site");
    fill("Goal", "Check endpoints");
    click("Create");
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
    expect(getScope).toHaveBeenCalledTimes(1);
    expect(putScope).toHaveBeenCalledTimes(1);
  });

  it("detects targets from description and goal and fills authorized scope in one click", () => {
    click("New task");
    fill("Target and scope", "Audit https://refuseless.com/login for auth bypass");
    fill("Goal", "Verify admin access on 10.0.0.0/24");

    const suggestionButton = screen.getByRole("button", {
      name: "Use detected target: allow refuseless.com (+1)",
    });
    expect(suggestionButton).toBeVisible();

    fireEvent.click(suggestionButton);

    expect(screen.getByLabelText("Authorized scope (allow rules)")).toHaveValue(
      "allow refuseless.com\nallow 10.0.0.0/24",
    );
    expect(screen.queryByRole("button", { name: /Use detected target:/ })).not.toBeInTheDocument();
  });

  it("fills apex and wildcard subdomain rules in one click with + subdomains", () => {
    click("New task");
    fill("Target and scope", "Audit https://www.refuseless.com/login for auth bypass");
    fill("Goal", "Verify admin access on 10.0.0.0/24");

    const wildcardChip = screen.getByRole("button", { name: "+ subdomains" });
    expect(wildcardChip).toBeVisible();

    fireEvent.click(wildcardChip);

    expect(screen.getByLabelText("Authorized scope (allow rules)")).toHaveValue(
      "allow refuseless.com\nallow *.refuseless.com\nallow 10.0.0.0/24",
    );
    expect(screen.queryByRole("button", { name: "+ subdomains" })).not.toBeInTheDocument();

    // Clear scope and enter an IP-only target: + subdomains should not appear.
    fill("Authorized scope (allow rules)", "");
    fill("Target and scope", "Scan 10.0.0.5");
    fill("Goal", "Check open ports");
    expect(screen.getByRole("button", { name: "Use detected target: allow 10.0.0.5" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "+ subdomains" })).not.toBeInTheDocument();
  });
});
