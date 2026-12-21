// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { IntlRuntimeProvider } from "@/i18n/intl-runtime-provider";

import { SearchDialog, SearchTrigger } from "./search-dialog";

const router = vi.hoisted(() => ({ push: vi.fn() }));
const authState = vi.hoisted(() => ({ role: "operator" as "admin" | "operator" }));
vi.mock("next/navigation", () => ({ useRouter: () => router }));
vi.mock("@/lib/auth", () => ({
  auth: {
    getCurrentUser: () => ({ username: "alex", name: "Alex", role: authState.role, avatar: "", email: "" }),
  },
}));

beforeEach(() => {
  router.push.mockReset();
  authState.role = "operator";
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
    },
  );
  Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: vi.fn() });
});

afterEach(() => {
  cleanup();
  Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function shell(compact: boolean) {
  return (
    <IntlRuntimeProvider>
      <SearchDialog>
        <SearchTrigger compact={compact} />
        <button type="button">Task action</button>
      </SearchDialog>
    </IntlRuntimeProvider>
  );
}

describe("navigation search", () => {
  it("resets on both shortcuts and Escape, restoring focus on task detail", async () => {
    vi.spyOn(navigator, "platform", "get").mockReturnValue("Linux x86_64");
    const { rerender } = render(shell(false));
    expect(screen.getByText("Ctrl+J")).toBeVisible();
    rerender(shell(true));
    const origin = screen.getByRole("button", { name: "Task action" });
    origin.focus();
    for (const close of [{ key: "j", ctrlKey: true }, { key: "k", metaKey: true }, { key: "Escape" }]) {
      fireEvent.keyDown(origin, { key: "k", ctrlKey: true });
      const input = await screen.findByRole("combobox");
      expect(input).toHaveValue("");
      fireEvent.change(input, { target: { value: "tasks" } });
      fireEvent.keyDown(input, close);
      await waitFor(() => expect(origin).toHaveFocus());
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    }
  });

  it("uses the Mac label and clears the filter after navigation", async () => {
    vi.spyOn(navigator, "platform", "get").mockReturnValue("MacIntel");
    render(shell(false));
    const trigger = screen.getByText("⌘J");
    fireEvent.click(trigger);
    fireEvent.change(await screen.findByRole("combobox"), { target: { value: "Tasks" } });
    fireEvent.click(await screen.findByRole("option", { name: "Tasks" }));
    expect(router.push).toHaveBeenCalledWith("/function/tasks");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    fireEvent.keyDown(document, { metaKey: true, key: "j" });
    expect(await screen.findByRole("combobox")).toHaveValue("");
  });

  it("groups destinations under the left-sidebar taxonomy for admins and operators", async () => {
    authState.role = "admin";
    render(shell(false));
    fireEvent.keyDown(document, { ctrlKey: true, key: "k" });
    await screen.findByRole("combobox");
    for (const heading of [
      "Workspace",
      "Records",
      "Models & agents",
      "Integrations",
      "Policy & review",
      "Administration",
    ]) {
      expect(screen.getByText(heading)).toBeVisible();
    }
    expect(screen.queryByText("Function")).not.toBeInTheDocument();
    expect(screen.queryByText("System")).not.toBeInTheDocument();

    cleanup();
    authState.role = "operator";
    render(shell(false));
    fireEvent.keyDown(document, { ctrlKey: true, key: "k" });
    await screen.findByRole("combobox");
    for (const heading of ["Workspace", "Records", "Models & agents", "Policy & review", "Administration"]) {
      expect(screen.getByText(heading)).toBeVisible();
    }
    expect(screen.queryByText("Integrations")).not.toBeInTheDocument();
    expect(screen.queryByText("Function")).not.toBeInTheDocument();
    expect(screen.queryByText("System")).not.toBeInTheDocument();
  });
});
