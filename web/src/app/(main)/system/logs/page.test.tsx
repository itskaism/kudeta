// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import LogsPage from "./page";

vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));
const history = vi.fn<typeof fetch>();
let stream: TestSource;
class TestSource {
  static CLOSED = 2;
  readyState = 1;
  onopen?: () => void;
  onerror?: () => void;
  onmessage?: (event: MessageEvent) => void;
  close = vi.fn();
  constructor() {
    stream = this;
  }
}
function line(seq: number) {
  return { seq, db_id: seq + 1000, ts: "2026-07-26T03:55:00Z", level: "info", tag: "engine", text: `Event ${seq}` };
}
function receive(first: number, last = first) {
  act(() => {
    for (let seq = first; seq <= last; seq++)
      stream.onmessage?.(new MessageEvent("message", { data: JSON.stringify(line(seq)) }));
    vi.advanceTimersToNextFrame();
  });
}
function click(name: string) {
  fireEvent.click(screen.getByRole("button", { name }));
}

beforeEach(() => {
  vi.stubGlobal("EventSource", TestSource);
  vi.stubGlobal("fetch", history.mockReset());
  vi.useFakeTimers({ toFake: ["requestAnimationFrame", "cancelAnimationFrame"] });
  render(<LogsPage />);
  act(() => stream.onopen?.());
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("Log tail", () => {
  it("keeps receiving during pause and deduplicates reconnect replay", () => {
    receive(1);
    click("Pause");
    receive(1, 3);
    expect(screen.getByText("2 new lines")).toBeVisible();
    expect(screen.queryByText("Event 3")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Resume" })).toHaveAttribute("aria-pressed", "true");
    act(() => stream.onerror?.());
    expect(screen.getByRole("status")).toHaveTextContent("Reconnecting");
    act(() => stream.onopen?.());
    receive(2, 4);
    click("Resume");
    expect(screen.getByText("Event 2")).toBeVisible();
    expect(screen.getByText("Event 4")).toBeVisible();
    expect(screen.getByText(/4 lines/)).toBeVisible();
    click("error");
    expect(screen.getByRole("button", { name: "error" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("No matching logs.")).toBeVisible();
  });

  it.each([3000, 5000])("retains the requested history at %i live lines", async (count) => {
    receive(1, count);
    const items = Array.from({ length: 200 }, (_, i) => ({ ...line(i - 199), seq: 0 }));
    history.mockResolvedValueOnce(Response.json({ items: [...items, items[0]], has_more: true }));
    click("Load older logs");
    expect(await screen.findByText("Event -199")).toBeInTheDocument();
    receive(count + 1);
    expect(screen.getByText("Event -199")).toBeVisible();
    expect(screen.getByText("1 new line")).toBeVisible();
    click("Resume");
    expect(screen.getByText(`Event ${count + 1}`)).toBeVisible();
    expect(screen.getByText(new RegExp(`${Math.min(5000, count + 201)} lines`))).toBeVisible();
    if (count === 3000) {
      fireEvent.change(screen.getByLabelText("Text or tag"), { target: { value: "Event -199" } });
      expect(screen.getByText("Event -199")).toBeVisible();
    }
  });

  it("allows retrying failed history reads with the same cursor", async () => {
    receive(10);
    history.mockResolvedValueOnce(Response.json({ error: "Unavailable" }, { status: 503 }));
    click("Load older logs");
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older logs");
    history.mockResolvedValueOnce(Response.json({ items: [line(9)], has_more: false }));
    click("Retry");
    await waitFor(() => expect(screen.getByText("Event 9")).toBeVisible());
    expect(history.mock.calls.map(([url]) => url)).toEqual([
      "/api/logs/history?before=1010&limit=200",
      "/api/logs/history?before=1010&limit=200",
    ]);
  });
});
