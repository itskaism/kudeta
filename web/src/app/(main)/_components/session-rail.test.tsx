// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { UnifiedSessionItem, UnifiedSessionsResponse } from "@/lib/types";

import { SessionRail, SessionRailSheet } from "./session-rail";

const sessionsMock = vi.hoisted(() => vi.fn<() => Promise<UnifiedSessionsResponse>>());
const createTaskMock = vi.hoisted(() => vi.fn());
const renameConversationMock = vi.hoisted(() => vi.fn());
const pinConversationMock = vi.hoisted(() => vi.fn());
const deleteConversationMock = vi.hoisted(() => vi.fn());
const controlTaskMock = vi.hoisted(() => vi.fn());
const archiveTaskMock = vi.hoisted(() => vi.fn());
const pushMock = vi.hoisted(() => vi.fn());

vi.mock("next/navigation", () => ({
  useRouter: () => ({
    push: pushMock,
  }),
}));

vi.mock("@/lib/api", () => ({
  api: {
    sessions: sessionsMock,
    createTask: createTaskMock,
    renameConversation: renameConversationMock,
    pinConversation: pinConversationMock,
    deleteConversation: deleteConversationMock,
    controlTask: controlTaskMock,
    archiveTask: archiveTaskMock,
    llmProfiles: async () => [],
    companies: async () => [],
    taskTemplates: async () => [],
    tasks: async () => ({ tasks: [] }),
    taskCategories: async () => [],
  },
}));

function makeSession(
  overrides: Partial<UnifiedSessionItem> & Pick<UnifiedSessionItem, "kind" | "id">,
): UnifiedSessionItem {
  const now = new Date(Date.now() - 5 * 60_000).toISOString();
  return {
    key: `${overrides.kind}:${overrides.id}`,
    title: overrides.kind === "task" ? `Task #${overrides.id}` : `Conversation #${overrides.id}`,
    status: "idle",
    pinned: false,
    archived: false,
    running: false,
    active_agents: 0,
    pending_approvals: 0,
    pending_questions: 0,
    findings_count: 0,
    updated_at: now,
    created_at: now,
    ...overrides,
  };
}

beforeEach(() => {
  sessionsMock.mockReset();
  createTaskMock.mockReset().mockResolvedValue({ id: "task-55" });
  renameConversationMock.mockReset().mockResolvedValue({});
  pinConversationMock.mockReset().mockResolvedValue({});
  deleteConversationMock.mockReset().mockResolvedValue({ deleted: 42 });
  controlTaskMock.mockReset().mockResolvedValue({ id: "t-101", paused: true, queued: false, status: "paused" });
  archiveTaskMock.mockReset().mockResolvedValue({ id: 1 });
  pushMock.mockReset();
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
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("SessionRail", () => {
  it("renders pinned and recent unified sessions with cues, kind labels, and routing", async () => {
    const onSelectConversation = vi.fn();
    const onNewSession = vi.fn();

    sessionsMock.mockResolvedValue({
      sessions: [
        makeSession({
          kind: "task",
          id: "t-101",
          title: "Production API audit",
          pinned: true,
          running: true,
          active_agents: 2,
          pending_approvals: 1,
          pending_questions: 2,
          authorized_scope_configured: false,
        }),
        makeSession({
          kind: "conversation",
          id: "42",
          title: "Triage auth headers",
          agent_key: "assistant",
          running: false,
          active_agents: 0,
        }),
      ],
    });

    render(
      <SessionRail
        activeKey="conversation:42"
        onSelectConversation={onSelectConversation}
        onNewSession={onNewSession}
      />,
    );

    const pinnedSection = await screen.findByRole("region", { name: "Pinned sessions" });
    const recentSection = screen.getByRole("region", { name: "Recent sessions" });

    const taskLink = within(pinnedSection).getByRole("link", { name: /Production API audit/i });
    expect(taskLink).toHaveAttribute("href", "/function/tasks/detail?id=t-101");
    expect(within(taskLink).getByText("Task")).toBeVisible();
    expect(within(taskLink).getByText("Running")).toBeVisible();
    expect(within(taskLink).getByText("2 agents")).toBeVisible();
    expect(within(taskLink).getByText("1 review")).toBeVisible();
    expect(within(taskLink).getByText("2 questions")).toBeVisible();
    expect(within(taskLink).getByText("Scope needed")).toBeVisible();
    expect(taskLink.innerHTML).not.toContain("animate-pulse");

    const convButton = within(recentSection).getByRole("button", { name: /Triage auth headers/i });
    expect(convButton).toHaveAttribute("aria-current", "page");
    expect(within(convButton).getByText("Conversation")).toBeVisible();

    fireEvent.click(convButton);
    expect(onSelectConversation).toHaveBeenCalledWith("42");

    fireEvent.click(screen.getByRole("button", { name: "New session" }));
    expect(onNewSession).toHaveBeenCalledTimes(1);

    expect(screen.getByRole("button", { name: "New task" })).toBeVisible();
    expect(screen.getByRole("link", { name: "All tasks" })).toHaveAttribute("href", "/function/tasks");

    fireEvent.click(screen.getByRole("button", { name: "New task" }));
    fireEvent.change(await screen.findByLabelText("Target and scope", undefined, { timeout: 5000 }), {
      target: { value: "api.example.com" },
    });
    fireEvent.change(screen.getByLabelText("Goal"), {
      target: { value: "Verify auth rules" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() => expect(pushMock).toHaveBeenCalledWith("/function/tasks/detail?id=task-55"));
  });

  it("filters sessions by title, ID, or kind and resets empty search results", async () => {
    sessionsMock.mockResolvedValue({
      sessions: [
        makeSession({ kind: "task", id: "900", title: "Staging recon" }),
        makeSession({ kind: "conversation", id: "7", title: "JWT expiry notes" }),
      ],
    });

    render(<SessionRail />);
    await screen.findByText("Staging recon");

    const searchInput = screen.getByLabelText("Search sessions");
    fireEvent.change(searchInput, { target: { value: "900" } });
    expect(screen.getByText("Staging recon")).toBeVisible();
    expect(screen.queryByText("JWT expiry notes")).not.toBeInTheDocument();

    fireEvent.change(searchInput, { target: { value: "conversation" } });
    expect(screen.getByText("JWT expiry notes")).toBeVisible();
    expect(screen.queryByText("Staging recon")).not.toBeInTheDocument();

    fireEvent.change(searchInput, { target: { value: "no-such-session" } });
    expect(screen.getByText("No matching sessions.")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(screen.getByText("Staging recon")).toBeVisible();
    expect(screen.getByText("JWT expiry notes")).toBeVisible();
  });

  it("filters sessions with All, Tasks, and Chats pills and exposes contextual row actions", async () => {
    sessionsMock.mockResolvedValue({
      sessions: [
        makeSession({ kind: "task", id: "900", title: "Staging recon", status: "paused" }),
        makeSession({ kind: "conversation", id: "7", title: "JWT expiry notes", pinned: false }),
      ],
    });

    render(<SessionRail />);
    await screen.findByText("Staging recon");

    const tasksFilter = screen.getByRole("button", { name: "Tasks" });
    const chatsFilter = screen.getByRole("button", { name: "Chats" });
    const allFilter = screen.getByRole("button", { name: "All" });

    fireEvent.click(tasksFilter);
    expect(tasksFilter).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("Staging recon")).toBeVisible();
    expect(screen.queryByText("JWT expiry notes")).not.toBeInTheDocument();

    fireEvent.click(chatsFilter);
    expect(chatsFilter).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("JWT expiry notes")).toBeVisible();
    expect(screen.queryByText("Staging recon")).not.toBeInTheDocument();

    fireEvent.click(allFilter);
    expect(screen.getByText("Staging recon")).toBeVisible();
    expect(screen.getByText("JWT expiry notes")).toBeVisible();

    // Open contextual menu on conversation row and trigger Pin.
    const convMenuTrigger = screen.getByRole("button", { name: "Actions for conversation #7" });
    fireEvent.pointerDown(convMenuTrigger);
    fireEvent.click(convMenuTrigger);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Pin" }));
    await waitFor(() => expect(pinConversationMock).toHaveBeenCalledWith(7, true));

    // Open contextual menu on paused task row and trigger Resume.
    const taskMenuTrigger = screen.getByRole("button", { name: "Actions for task #900" });
    fireEvent.pointerDown(taskMenuTrigger);
    fireEvent.click(taskMenuTrigger);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Resume" }));
    await waitFor(() => expect(controlTaskMock).toHaveBeenCalledWith("900", "resume"));

    // Open contextual menu on paused task row and trigger Archive -> Confirm archive.
    fireEvent.pointerDown(taskMenuTrigger);
    fireEvent.click(taskMenuTrigger);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Archive" }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm archive" }));
    await waitFor(() => expect(archiveTaskMock).toHaveBeenCalledWith("900"));
  });

  it("renders an explicit error with Retry instead of faking an empty list on initial failure", async () => {
    sessionsMock.mockRejectedValueOnce(new Error("network down")).mockResolvedValueOnce({
      sessions: [makeSession({ kind: "conversation", id: "5", title: "Recovered thread" })],
    });

    render(<SessionRail />);

    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText("Could not load sessions.")).toBeVisible();
    expect(screen.queryByText("No sessions yet.")).not.toBeInTheDocument();

    fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("Recovered thread")).toBeVisible();
  });

  it("preserves the previous snapshot on refresh error and surfaces partial degraded notices", async () => {
    sessionsMock
      .mockResolvedValueOnce({
        sessions: [makeSession({ kind: "task", id: "12", title: "Kept snapshot task" })],
        degraded: ["approvals", "operator_questions"],
      })
      .mockRejectedValueOnce(new Error("temporary 503"));

    const { rerender } = render(<SessionRail refreshNonce={0} />);

    expect(await screen.findByText("Kept snapshot task")).toBeVisible();
    expect(screen.getByText("Partial data: approvals and questions unavailable.")).toBeVisible();

    rerender(<SessionRail refreshNonce={1} />);

    await waitFor(() => expect(screen.getByText("Session list may be out of date.")).toBeVisible());
    expect(screen.getByText("Kept snapshot task")).toBeVisible();
  });

  it("links conversation rows directly when onSelectConversation is not provided", async () => {
    sessionsMock.mockResolvedValue({
      sessions: [makeSession({ kind: "conversation", id: "88", title: "Direct link thread" })],
    });

    render(<SessionRail />);

    const convLink = await screen.findByRole("link", { name: /Direct link thread/i });
    expect(convLink).toHaveAttribute("href", "/chat?c=88");
  });

  it("pauses polling while document.hidden is true and refreshes when the tab becomes visible again", async () => {
    vi.useFakeTimers();
    try {
      const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
      sessionsMock.mockResolvedValue({
        sessions: [makeSession({ kind: "task", id: "77", title: "Visibility test task" })],
      });

      render(<SessionRail />);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(sessionsMock).toHaveBeenCalledTimes(1);

      hidden.mockReturnValue(true);
      fireEvent(document, new Event("visibilitychange"));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(20_000);
      });
      expect(sessionsMock).toHaveBeenCalledTimes(1);

      hidden.mockReturnValue(false);
      fireEvent(document, new Event("visibilitychange"));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(sessionsMock).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("SessionRailSheet", () => {
  it("opens on trigger click and closes after selecting a conversation", async () => {
    const onSelectConversation = vi.fn();
    sessionsMock.mockResolvedValue({
      sessions: [makeSession({ kind: "conversation", id: "21", title: "Mobile drawer chat" })],
    });

    render(<SessionRailSheet onSelectConversation={onSelectConversation} />);

    fireEvent.click(screen.getByRole("button", { name: "Sessions" }));
    const convButton = await screen.findByRole("button", { name: /Mobile drawer chat/i });
    fireEvent.click(convButton);

    expect(onSelectConversation).toHaveBeenCalledWith("21");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });
});
