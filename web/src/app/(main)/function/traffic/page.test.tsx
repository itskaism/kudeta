// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { TooltipProvider } from "@/components/ui/tooltip";

import TrafficPage from "./page";

const apiMock = vi.hoisted(() => ({
  traffic: vi.fn(),
  trafficHosts: vi.fn(),
  trafficExchange: vi.fn(),
  trafficPassiveScan: vi.fn(),
  trafficReplay: vi.fn(),
  trafficDeleteHost: vi.fn(),
  trafficDeleteHosts: vi.fn(),
  trafficDeleteAll: vi.fn(),
  tasks: vi.fn(),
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
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
    },
  );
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
  apiMock.trafficExchange.mockReset().mockResolvedValue({
    req: "GET /health HTTP/1.1\r\nHost: api.example.com\r\nX-Trace: abc\r\n\r\n",
    resp: 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nX-Version: 1\r\n\r\n{"status":"ok"}',
  });
  apiMock.trafficPassiveScan.mockReset().mockResolvedValue({
    enabled: true,
    count: 1,
    findings: [
      {
        rule_id: "missing-hsts",
        severity: "medium",
        title: "Missing Strict-Transport-Security header",
        host: "api.example.com",
        path_template: "/health",
        exchange_id: "101",
        sample_url: "https://api.example.com/health",
        evidence: "Strict-Transport-Security absent on HTTPS response",
        count: 4,
      },
    ],
  });
  apiMock.trafficReplay.mockReset().mockResolvedValue({
    status: 201,
    status_text: "Created",
    headers: {
      "Content-Type": ["application/json"],
      "X-Version": ["2"],
    },
    body: '{"status":"replayed"}',
    duration_ms: 42,
    bytes: 21,
    exchange_id: "202",
  });
  apiMock.tasks.mockReset().mockResolvedValue({
    active: "7",
    tasks: [
      {
        id: "7",
        name: "API Scope",
        description: "Verify API endpoints",
        goal: "Check auth",
        status: "running",
        created_at: "2026-01-01T00:00:00Z",
      },
    ],
  });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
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

describe("TrafficPage passive findings, repeater, and comparer", () => {
  it("switches to Passive findings tab, filters by severity, and inspects the sample exchange in the drawer", async () => {
    render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);
    expect(apiMock.trafficPassiveScan).not.toHaveBeenCalled();

    const passiveTab = screen.getByRole("tab", { name: "Passive findings" });
    fireEvent.mouseDown(passiveTab);
    fireEvent.click(passiveTab);
    await advance(0);

    expect(apiMock.trafficPassiveScan).toHaveBeenCalledWith({
      host: undefined,
      minSeverity: undefined,
      limit: 200,
    });
    expect(screen.getByText("Missing Strict-Transport-Security header")).toBeVisible();
    expect(screen.getByText("missing-hsts")).toBeVisible();
    expect(screen.getByText("Strict-Transport-Security absent on HTTPS response")).toBeVisible();

    const severityGroup = screen.getByRole("group", { name: "Minimum severity" });
    fireEvent.click(within(severityGroup).getByRole("button", { name: "High" }));
    await advance(0);

    expect(apiMock.trafficPassiveScan).toHaveBeenLastCalledWith({
      host: undefined,
      minSeverity: "high",
      limit: 200,
    });

    // Inspect opens the sample exchange directly in the detail drawer.
    fireEvent.click(screen.getByRole("button", { name: "Inspect exchange #101" }));
    await advance(0);

    expect(apiMock.trafficExchange).toHaveBeenCalledWith("101");
    expect(screen.getByRole("button", { name: "Send to Repeater" })).toBeVisible();
  });

  it("opens Repeater from an exchange, submits via api.trafficReplay, and opens Compare with original", async () => {
    render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);

    fireEvent.click(screen.getByRole("button", { name: /exchange #101$/ }));
    await advance(0);

    fireEvent.click(screen.getByRole("button", { name: "Send to Repeater" }));
    await advance(0);

    expect(apiMock.tasks).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText("Request URL")).toHaveValue("https://api.example.com/health");
    expect(screen.getByLabelText("Request headers")).toHaveValue("X-Trace: abc");

    fireEvent.change(screen.getByLabelText("Request headers"), {
      target: { value: "X-Trace: modified\nAuthorization: Bearer tok" },
    });
    fireEvent.change(screen.getByLabelText("Request body"), {
      target: { value: '{"ping":true}' },
    });

    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await advance(0);

    expect(apiMock.trafficReplay).toHaveBeenCalledWith({
      task_id: "7",
      method: "GET",
      url: "https://api.example.com/health",
      headers: {
        "X-Trace": "modified",
        Authorization: "Bearer tok",
      },
      body: '{"ping":true}',
      record: true,
    });

    expect(screen.getByText("201 Created")).toBeVisible();
    expect(screen.getByText("42 ms")).toBeVisible();
    expect(screen.getByText('{"status":"replayed"}')).toBeVisible();

    // Compare replayed response against the original exchange response.
    fireEvent.click(screen.getByRole("button", { name: "Compare with original" }));
    await advance(0);

    expect(screen.getByText("Compare HTTP responses")).toBeVisible();
    expect(screen.getByText("Status changed")).toBeVisible();
    expect(screen.getByText("X-Version")).toBeVisible();
    expect(screen.getByText("+1 added")).toBeVisible();
    expect(screen.getByText("-1 removed")).toBeVisible();
  });

  it("compares any two recorded exchanges selected via checkboxes", async () => {
    apiMock.traffic.mockResolvedValue({
      enabled: true,
      proxy: "http://127.0.0.1:8080",
      count: 2,
      total: 2,
      exchanges: [
        {
          id: "101",
          ts: "2026-01-01T00:00:00Z",
          host: "api.example.com",
          method: "GET",
          url: "https://api.example.com/v1/item?id=1",
          status: 200,
          content_type: "application/json",
          resp_len: 18,
        },
        {
          id: "102",
          ts: "2026-01-01T00:00:05Z",
          host: "api.example.com",
          method: "GET",
          url: "https://api.example.com/v1/item?id=2",
          status: 403,
          content_type: "application/json",
          resp_len: 20,
        },
      ],
    });
    apiMock.trafficExchange.mockImplementation((id: string) => {
      if (id === "101") {
        return Promise.resolve({
          req: "GET /v1/item?id=1 HTTP/1.1\r\nHost: api.example.com\r\n\r\n",
          resp: "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\nline1\nallowed",
        });
      }
      return Promise.resolve({
        req: "GET /v1/item?id=2 HTTP/1.1\r\nHost: api.example.com\r\n\r\n",
        resp: "HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\n\r\nline1\ndenied",
      });
    });

    render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);

    fireEvent.click(screen.getByRole("checkbox", { name: "Select traffic 101" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Select traffic 102" }));

    fireEvent.click(screen.getByRole("button", { name: "Compare selected (2)" }));
    await advance(0);

    expect(apiMock.trafficExchange).toHaveBeenCalledWith("101");
    expect(apiMock.trafficExchange).toHaveBeenCalledWith("102");
    expect(screen.getByText("Compare HTTP responses")).toBeVisible();
    expect(screen.getAllByText("A (#101)").length).toBeGreaterThan(0);
    expect(screen.getAllByText("B (#102)").length).toBeGreaterThan(0);
    expect(screen.getByText("allowed")).toBeVisible();
    expect(screen.getByText("denied")).toBeVisible();
  });

  it("supports Set A, Set B, and Compare from the exchange detail drawer", async () => {
    apiMock.traffic.mockResolvedValue({
      enabled: true,
      proxy: "http://127.0.0.1:8080",
      count: 2,
      total: 2,
      exchanges: [
        {
          id: "101",
          ts: "2026-01-01T00:00:00Z",
          host: "api.example.com",
          method: "GET",
          url: "https://api.example.com/v1/a",
          status: 200,
          content_type: "application/json",
          resp_len: 16,
        },
        {
          id: "102",
          ts: "2026-01-01T00:00:05Z",
          host: "api.example.com",
          method: "GET",
          url: "https://api.example.com/v1/b",
          status: 200,
          content_type: "application/json",
          resp_len: 16,
        },
      ],
    });
    apiMock.trafficExchange.mockImplementation((id: string) =>
      Promise.resolve({
        req: `GET /v1/${id} HTTP/1.1\r\nHost: api.example.com\r\n\r\n`,
        resp: `HTTP/1.1 200 OK\r\nX-Flow: ${id}\r\n\r\nbody-${id}`,
      }),
    );

    render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );

    await advance(0);

    // Open #101 and click Set A.
    fireEvent.click(screen.getByRole("button", { name: /exchange #101$/ }));
    await advance(0);
    fireEvent.click(screen.getByRole("button", { name: "Set A" }));
    fireEvent.keyDown(document, { key: "Escape" });

    // Open #102, click Set B, then Compare.
    fireEvent.click(screen.getByRole("button", { name: /exchange #102$/ }));
    await advance(0);
    fireEvent.click(screen.getByRole("button", { name: "Set B" }));
    fireEvent.click(screen.getByRole("button", { name: "Compare" }));
    await advance(0);

    expect(screen.getByText("Compare HTTP responses")).toBeVisible();
    expect(screen.getByText("X-Flow")).toBeVisible();
    expect(screen.getByText("body-101")).toBeVisible();
    expect(screen.getByText("body-102")).toBeVisible();
  });
});
