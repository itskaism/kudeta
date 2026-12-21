// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import type { ReactNode } from "react";

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar";
import { TooltipProvider } from "@/components/ui/tooltip";
import { IntlRuntimeProvider } from "@/i18n/intl-runtime-provider";
import { buildLeftSidebarGroups, isNavLinkActive } from "@/navigation/sidebar/sidebar-items";
import { PreferencesStoreProvider } from "@/stores/preferences/preferences-provider";

import { MainContent } from "../main-content";
import { AppSidebar } from "./app-sidebar";
import { sidebarKeyMove } from "./sidebar-keys";

const route = vi.hoisted(() => ({ pathname: "/chat" }));
vi.mock("next/navigation", () => ({ usePathname: () => route.pathname, useRouter: () => ({ push: vi.fn() }) }));
vi.mock("@/lib/auth", () => ({
  auth: {
    getCurrentUser: () => ({ username: "alex", name: "Alex", role: "admin", avatar: "", email: "" }),
  },
}));
vi.mock("@/lib/api", () => ({ api: { health: async () => ({ version: "v1.2.3" }) } }));

const storageKey = "kudeta.sidebar-open-rows:alex";

beforeEach(() => {
  route.pathname = "/chat";
  vi.stubGlobal("innerWidth", 1440);
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
    },
  );
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.localStorage.removeItem(storageKey);
});

function shell(children: ReactNode = <AppSidebar />, defaultOpen = true) {
  return (
    <IntlRuntimeProvider>
      <PreferencesStoreProvider
        themeMode="light"
        themePreset="default"
        font="geist"
        contentLayout="full-width"
        navbarStyle="sticky"
      >
        <TooltipProvider>
          <SidebarProvider defaultOpen={defaultOpen}>{children}</SidebarProvider>
        </TooltipProvider>
      </PreferencesStoreProvider>
    </IntlRuntimeProvider>
  );
}

describe("role-based sidebar destinations", () => {
  it("groups the complete admin workspace and keeps settings in four disclosures", () => {
    const groups = buildLeftSidebarGroups("admin");
    expect(groups).toHaveLength(2);
    const [workspace, settings] = groups;
    expect(workspace.label).toBe("Workspace");
    expect(workspace.items.map((item) => item.title)).toEqual(["Sessions", "Dashboard", "Records"]);
    const records = workspace.items[2];
    expect(records.subItems?.map((item) => item.id)).toEqual([
      "tasks",
      "findings",
      "commands",
      "traffic",
      "llm-records",
      "assets",
      "sync",
      "workspace",
    ]);
    expect(settings.items.map((item) => [item.title, item.subItems?.map((sub) => sub.id)])).toEqual([
      ["Models & agents", ["llm", "agents", "skills"]],
      ["Integrations", ["mcp", "tools", "notify"]],
      ["Policy & review", ["intercept", "asset-intercept", "approvals"]],
      ["Administration", ["settings", "logs", "operators"]],
    ]);
    expect(isNavLinkActive({ id: "sessions", url: "/chat" }, "/function/tasks/detail/?id=42")).toBe(true);
    expect(isNavLinkActive({ id: "tasks", url: "/function/tasks" }, "/function/tasks/detail/?id=42")).toBe(false);
    expect(isNavLinkActive({ id: "findings", url: "/function/findings" }, "/function/findings/detail/?id=7")).toBe(
      true,
    );
    expect(isNavLinkActive({ id: "agents", url: "/system/agents" }, "/system/agents/detail/?id=3")).toBe(true);
  });

  it("omits empty groups and turns single operator destinations into direct links", () => {
    const [workspace, settings] = buildLeftSidebarGroups("operator");
    expect(workspace.items[2].subItems).toHaveLength(8);
    expect(settings.items.map((item) => item.title)).toEqual(["Skills", "Policy & review", "Logs"]);
    expect(settings.items[0]).toMatchObject({ url: "/system/skills" });
    expect(settings.items[1].subItems?.map((item) => item.id)).toEqual(["intercept", "asset-intercept", "approvals"]);
    expect(settings.items[2]).toMatchObject({ url: "/system/logs" });
  });
});

describe("AppSidebar", () => {
  it("keeps Sessions current while opening and closing sub-tabs in place, restoring per-user choices", () => {
    const first = render(shell());
    expect(screen.getByRole("link", { name: "Sessions" })).toHaveAttribute("aria-current", "page");
    const nav = within(screen.getByRole("navigation", { name: "Main" }));
    expect(nav.getAllByRole("button", { expanded: false })).toHaveLength(5);
    expect(nav.queryByRole("link", { name: "LLM" })).not.toBeInTheDocument();
    fireEvent.click(nav.getByRole("button", { name: "Models & agents" }));
    for (const name of ["LLM", "Agent definitions", "Skills"]) {
      expect(nav.getByRole("link", { name })).toBeVisible();
    }
    expect(JSON.parse(window.localStorage.getItem(storageKey) ?? "{}")).toEqual({ "models-agents": true });
    first.unmount();
    render(shell());
    fireEvent.click(screen.getByRole("button", { name: "Models & agents", expanded: true }));
    expect(screen.queryByRole("link", { name: "LLM" })).not.toBeInTheDocument();
    expect(JSON.parse(window.localStorage.getItem(storageKey) ?? "{}")).toEqual({ "models-agents": false });
  });

  it("keeps disclosures usable when the browser blocks storage", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("Access denied", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Access denied", "SecurityError");
    });
    render(shell());
    const models = screen.getByRole("button", { name: "Models & agents" });
    fireEvent.click(models);
    expect(screen.getByRole("link", { name: "Skills" })).toBeVisible();
    fireEvent.click(models);
    expect(screen.queryByRole("link", { name: "Skills" })).not.toBeInTheDocument();
  });

  it("opens a current sub-tab even when its group was saved closed", () => {
    window.localStorage.setItem(storageKey, JSON.stringify({ "models-agents": false }));
    const { rerender } = render(shell());
    route.pathname = "/system/llm";
    rerender(shell());
    expect(screen.getByRole("link", { name: "LLM" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "Skills" })).not.toHaveAttribute("aria-current");
    const models = screen.getByRole("button", { name: "Models & agents", expanded: true });
    fireEvent.click(models);
    expect(models).toHaveAttribute("data-active", "true");
  });

  it("marks only Sessions as aria-current=page on task detail routes", () => {
    route.pathname = "/function/tasks/detail";
    const { container } = render(shell());
    expect(container.querySelectorAll('[aria-current="page"]')).toHaveLength(1);
    expect(screen.getByRole("link", { name: "Sessions" })).toHaveAttribute("aria-current", "page");
    const records = screen.getByRole("button", { name: "Records", expanded: false });
    fireEvent.click(records);
    expect(screen.getByRole("link", { name: "Tasks" })).not.toHaveAttribute("aria-current");
    expect(container.querySelectorAll('[aria-current="page"]')).toHaveLength(1);
  });

  it("selects Findings under Records and Agent definitions under Models & agents for detail routes", () => {
    route.pathname = "/function/findings/detail";
    const { container, rerender } = render(shell());
    expect(screen.getByRole("button", { name: "Records", expanded: true })).toBeVisible();
    expect(screen.getByText("Operations")).toBeVisible();
    expect(screen.getByText("Telemetry & files")).toBeVisible();
    expect(screen.getByRole("link", { name: "Findings" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "Tasks" })).not.toHaveAttribute("aria-current");
    expect(container.querySelectorAll('[aria-current="page"]')).toHaveLength(1);

    route.pathname = "/system/agents/detail";
    rerender(shell());
    expect(screen.getByRole("button", { name: "Models & agents", expanded: true })).toBeVisible();
    expect(screen.getByRole("link", { name: "Agent definitions" })).toHaveAttribute("aria-current", "page");
    expect(container.querySelectorAll('[aria-current="page"]')).toHaveLength(1);
  });

  it("moves between visible rows, enters and leaves a disclosure, and omits a duplicate Search trigger", () => {
    render(shell());
    expect(screen.queryByRole("button", { name: "Search" })).not.toBeInTheDocument();
    const sessions = screen.getByRole("link", { name: "Sessions" });
    const dashboard = screen.getByRole("link", { name: "Dashboard" });
    const records = screen.getByRole("button", { name: "Records" });
    const administration = screen.getByRole("button", { name: "Administration" });
    sessions.focus();
    fireEvent.keyDown(sessions, { key: "ArrowDown", ctrlKey: true });
    expect(sessions).toHaveFocus();
    fireEvent.keyDown(sessions, { key: "ArrowDown" });
    expect(dashboard).toHaveFocus();
    fireEvent.keyDown(dashboard, { key: "ArrowDown" });
    expect(records).toHaveFocus();
    fireEvent.keyDown(records, { key: "ArrowRight" });
    expect(records).toHaveAttribute("aria-expanded", "true");
    fireEvent.keyDown(records, { key: "ArrowRight" });
    const tasks = screen.getByRole("link", { name: "Tasks" });
    expect(tasks).toHaveFocus();
    fireEvent.keyDown(tasks, { key: "ArrowLeft" });
    expect(records).toHaveFocus();
    fireEvent.keyDown(records, { key: "ArrowLeft" });
    expect(records).toHaveAttribute("aria-expanded", "false");
    fireEvent.keyDown(records, { key: "ArrowUp" });
    expect(dashboard).toHaveFocus();
    fireEvent.keyDown(dashboard, { key: "End" });
    expect(administration).toHaveFocus();
    fireEvent.keyDown(administration, { key: "Home" });
    expect(sessions).toHaveFocus();
  });

  it("closes the mobile drawer on any nav link click including the current route", () => {
    vi.stubGlobal("innerWidth", 375);
    render(
      shell(
        <>
          <SidebarTrigger />
          <AppSidebar />
        </>,
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: "Toggle Sidebar" }));
    const drawer = screen.getByRole("dialog");
    expect(drawer).toBeVisible();
    // Clicking Sessions while already on /chat must still close the mobile drawer.
    fireEvent.click(within(drawer).getByRole("link", { name: "Sessions" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("ignores Ctrl+B while another open modal or sheet is active", () => {
    const { container } = render(
      shell(
        <>
          <AppSidebar />
          <div role="dialog" data-state="open" aria-label="Other sheet" />
        </>,
      ),
    );
    const sidebar = container.querySelector('[data-slot="sidebar"]');
    expect(sidebar).toHaveAttribute("data-state", "expanded");
    fireEvent.keyDown(window, { key: "b", ctrlKey: true });
    expect(sidebar).toHaveAttribute("data-state", "expanded");

    const otherDialog = screen.getByRole("dialog", { name: "Other sheet" });
    otherDialog.setAttribute("data-state", "closed");
    fireEvent.keyDown(window, { key: "b", ctrlKey: true });
    expect(sidebar).toHaveAttribute("data-state", "collapsed");
  });

  it("collapses the sidebar cleanly when resizing from mobile into tablet width", () => {
    const listeners: Array<() => void> = [];
    vi.stubGlobal("innerWidth", 375);
    vi.stubGlobal("matchMedia", () => ({
      matches: true,
      addEventListener: (_event: string, listener: () => void) => listeners.push(listener),
      removeEventListener: vi.fn(),
    }));
    const { container } = render(shell());
    expect(container.querySelector('[data-slot="sidebar"]')).toBeNull();

    vi.stubGlobal("innerWidth", 900);
    act(() => {
      for (const listener of listeners) listener();
    });
    const sidebar = container.querySelector('[data-slot="sidebar"]');
    expect(sidebar).toHaveAttribute("data-state", "collapsed");
  });

  it("reverses disclosure keys in RTL without changing vertical order", () => {
    const rows = [{ subItem: false, expanded: true }, { subItem: true }, { subItem: true }];
    expect(sidebarKeyMove(rows, 0, "ArrowLeft", true)).toBe(1);
    expect(sidebarKeyMove(rows, 1, "ArrowDown", true)).toBe(2);
    expect(sidebarKeyMove(rows, 2, "ArrowRight", true)).toBe(0);
    expect(sidebarKeyMove(rows, 0, "ArrowRight", true)).toBe("toggle");
  });

  it("keeps section labels and the current page in the collapsed icon menu", async () => {
    route.pathname = "/function/findings";
    render(shell(<AppSidebar />, false));
    const records = screen.getByRole("button", { name: "Records" });
    fireEvent.keyDown(records, { key: "Enter" });
    const menu = within(await screen.findByRole("menu"));
    expect(menu.getByText("Operations")).toBeVisible();
    expect(menu.getByText("Telemetry & files")).toBeVisible();
    expect(menu.getByRole("menuitem", { name: "Findings" })).toHaveAttribute("aria-current", "page");
  });
});

describe("MainContent", () => {
  it.each(["/system/llm", "/function/tasks"])("keeps the toolbar without horizontal navigation on %s", async (path) => {
    route.pathname = path;
    render(shell(<MainContent>Page content</MainContent>));
    expect(await screen.findByText("Version 1.2.3")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Search" })).toBeVisible();
    expect(screen.getByText("Page content")).toBeVisible();
    expect(screen.queryByRole("navigation", { name: /Settings sections|All records/ })).not.toBeInTheDocument();
  });
});
