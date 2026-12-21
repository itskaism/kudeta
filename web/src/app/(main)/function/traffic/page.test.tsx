// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { TooltipProvider } from "@/components/ui/tooltip";

import TrafficPage from "./page";

const apiMock = vi.hoisted(() => ({
  traffic: vi.fn(),
  trafficHosts: vi.fn(),
  trafficExchange: vi.fn(),
  trafficDeleteHost: vi.fn(),
  trafficDeleteHosts: vi.fn(),
  trafficDeleteAll: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: apiMock,
}));

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

beforeEach(() => {
  vi.useFakeTimers();
  apiMock.traffic.mockReset().mockResolvedValue({
    enabled: true,
    proxy: "http://127.0.0.1:8080",
    count: 1,
    total: 1,
    exchanges: [
      {
        id: "101",
        ts: "2026-01-01T00:00:00Z",
        host: "api.example.com",
        method: "GET",
        url: "https://api.example.com/health",
        status: 200,
        content_type: "application/json",
        resp_len: 128,
      },
    ],
  });
  apiMock.trafficHosts.mockReset().mockResolvedValue({
    hosts: [{ host: "api.example.com", count: 1 }],
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("TrafficPage polling", () => {
  it("uses 15s exchange and 30s host intervals, pauses when hidden, refreshes on visibilitychange, and supports instant manual Refresh", async () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);

    render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);
    expect(apiMock.traffic).toHaveBeenCalledTimes(1);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(1);

    // No redundant polling at the old 5s mark.
    await advance(14_999);
    expect(apiMock.traffic).toHaveBeenCalledTimes(1);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(1);

    // Exchanges refresh at 15s while hosts wait for 30s.
    await advance(1);
    expect(apiMock.traffic).toHaveBeenCalledTimes(2);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(1);

    await advance(15_000);
    expect(apiMock.traffic).toHaveBeenCalledTimes(3);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(2);

    // Hide tab: both background intervals pause completely.
    hidden.mockReturnValue(true);
    fireEvent(document, new Event("visibilitychange"));
    await advance(60_000);
    expect(apiMock.traffic).toHaveBeenCalledTimes(3);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(2);

    // Return to tab: both refresh cleanly right away.
    hidden.mockReturnValue(false);
    fireEvent(document, new Event("visibilitychange"));
    await advance(0);
    expect(apiMock.traffic).toHaveBeenCalledTimes(4);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(3);

    // Manual Refresh triggers both reads immediately.
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await advance(0);
    expect(apiMock.traffic).toHaveBeenCalledTimes(5);
    expect(apiMock.trafficHosts).toHaveBeenCalledTimes(4);
  });
});
