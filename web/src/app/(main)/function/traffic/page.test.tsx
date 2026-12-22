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

describe("TrafficPage virtualization", () => {
  function makeExchanges(count: number) {
    return Array.from({ length: count }, (_, index) => ({
      id: String(index + 1),
      ts: "2026-01-01T00:00:00Z",
      host: "api.example.com",
      method: "GET",
      url: `https://api.example.com/item/${index + 1}`,
      status: 200,
      content_type: "application/json",
      resp_len: 256,
    }));
  }

  it("renders all rows directly in JSDOM when the scroll viewport has zero measured height", async () => {
    const exchanges = makeExchanges(80);
    apiMock.traffic.mockResolvedValue({
      enabled: true,
      proxy: "http://127.0.0.1:8080",
      count: exchanges.length,
      total: exchanges.length,
      exchanges,
    });

    const { container } = render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);
    expect(container.querySelector('tbody[data-virtualized="true"]')).toBeNull();
    expect(screen.getByRole("button", { name: /exchange #1$/ })).toBeVisible();
    expect(screen.getByRole("button", { name: /exchange #80$/ })).toBeVisible();
  });

  it("virtualizes 50+ rows inside a sized table viewport while preserving selection and scrolling", async () => {
    const exchanges = makeExchanges(80);
    apiMock.traffic.mockResolvedValue({
      enabled: true,
      proxy: "http://127.0.0.1:8080",
      count: exchanges.length,
      total: exchanges.length,
      exchanges,
    });

    const heightSpy = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function (
      this: HTMLElement,
    ) {
      return this.getAttribute("data-slot") === "traffic-scroll-viewport" ? 360 : 0;
    });

    try {
      const { container } = render(
        <TooltipProvider>
          <TrafficPage />
        </TooltipProvider>,
      );

      await advance(0);

      const virtualBody = container.querySelector('tbody[data-virtualized="true"]');
      expect(virtualBody).not.toBeNull();

      const renderedInitially = screen.getAllByRole("button", { name: /exchange #\d+$/ });
      expect(renderedInitially.length).toBeGreaterThan(0);
      expect(renderedInitially.length).toBeLessThan(80);
      expect(screen.getByRole("button", { name: /exchange #1$/ })).toBeVisible();
      expect(screen.queryByRole("button", { name: /exchange #80$/ })).toBeNull();

      // Row selection continues to work inside virtualized rows.
      fireEvent.click(screen.getByRole("checkbox", { name: "Select traffic 1" }));
      expect(screen.getByText("1 flows selected")).toBeVisible();

      // Scrolling down renders tail rows and unmounts early rows.
      const viewport = container.querySelector('[data-slot="traffic-scroll-viewport"]') as HTMLElement;
      Object.defineProperty(viewport, "scrollTop", { configurable: true, writable: true, value: 2900 });
      fireEvent.scroll(viewport);

      expect(screen.getByRole("button", { name: /exchange #80$/ })).toBeVisible();
      expect(screen.queryByRole("button", { name: /exchange #1$/ })).toBeNull();
    } finally {
      heightSpy.mockRestore();
    }
  });

  it("places the table directly inside the single bounded scroll container so sticky thead is not trapped by overflow-x-auto", async () => {
    const { container } = render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);

    const viewport = container.querySelector('[data-slot="traffic-scroll-viewport"]');
    const table = container.querySelector('table[data-slot="table"]');
    const header = container.querySelector('thead[data-slot="table-header"]');

    expect(viewport).not.toBeNull();
    expect(viewport).toHaveClass("overflow-auto");
    expect(table).not.toBeNull();
    expect(table?.parentElement).toBe(viewport);
    expect(header).not.toBeNull();
    expect(header).toHaveClass("sticky", "top-0");
    expect(header?.parentElement).toBe(table);

    // Ensure no nested overflow-x-auto wrapper sits between the scroll viewport and sticky thead.
    let ancestor = header?.parentElement ?? null;
    while (ancestor && ancestor !== viewport) {
      expect(ancestor).not.toHaveClass("overflow-x-auto");
      expect(ancestor.getAttribute("data-slot")).not.toBe("table-container");
      ancestor = ancestor.parentElement;
    }
    expect(ancestor).toBe(viewport);
  });
});
