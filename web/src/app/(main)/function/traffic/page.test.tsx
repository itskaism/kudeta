// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { TooltipProvider } from "@/components/ui/tooltip";

import { CompareDialog } from "./_components/compare-dialog";
import {
  formatHeadersText,
  parseHeadersText,
  parseRawHttpRequest,
  parseRawHttpResponse,
  statusTone,
} from "./_components/http-utils";
import { RepeaterSheet } from "./_components/repeater-sheet";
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

  it("parses HTTP 200 without version, preserves repeated headers, strips @blob footers, and enforces 5xx contrast", () => {
    const parsedResp = parseRawHttpResponse(
      "HTTP 200\nContent-Type: text/plain\n\npartial-body\n…[truncated] @blob sha256:abcdef0123456789 (len=99999)",
      { label: "A" },
    );
    expect(parsedResp.status).toBe(200);
    expect(parsedResp.statusText).toBe("");
    expect(parsedResp.body).toBe("partial-body");
    expect(parsedResp.bodyTruncated).toBe(true);

    const parsedReq = parseRawHttpRequest(
      "POST /submit HTTP/1.1\nHost: app.local:80\nCookie: a=1\ncookie: b=2\n\nhello\n...[truncated] @blob sha256:0123456789abcdef (len=42000)",
    );
    expect(parsedReq.url).toBe("http://app.local:80/submit");
    expect(parsedReq.body).toBe("hello");
    expect(parsedReq.bodyTruncated).toBe(true);

    const headerMap = parseHeadersText("Cookie: a=1\ncookie: b=2\nX-Single: ok\nX-Multi: first\nx-multi: second");
    expect(headerMap).toEqual({
      Cookie: ["a=1", "b=2"],
      "X-Single": "ok",
      "X-Multi": ["first", "second"],
    });
    expect(formatHeadersText(headerMap)).toBe(
      "Cookie: a=1\nCookie: b=2\nX-Single: ok\nX-Multi: first\nX-Multi: second",
    );
    expect(statusTone(503)).toContain("text-red-700");
  });

  it("strips @blob truncation footer in Repeater with an amber warning, sends repeated headers, and discards stale replay responses on seed switch", async () => {
    const firstReplay = Promise.withResolvers<{
      status: number;
      status_text: string;
      headers: Record<string, string[]>;
      body: string;
      duration_ms: number;
      bytes: number;
      exchange_id?: string;
    }>();
    const onRecorded = vi.fn();

    apiMock.trafficReplay.mockReturnValueOnce(firstReplay.promise);

    const seedA = {
      exchange: {
        id: "501",
        ts: "2026-01-01T00:00:00Z",
        host: "api.example.com",
        method: "POST",
        url: "https://api.example.com/upload",
        status: 200,
        content_type: "application/json",
        resp_len: 10,
      },
      rawRequest:
        'POST /upload HTTP/1.1\r\nHost: api.example.com\r\nCookie: a=1\r\ncookie: b=2\r\n\r\n{"part":1}\n…[truncated] @blob sha256:deadbeef0123456789 (len=128000)',
      rawResponse: 'HTTP 200\nContent-Type: application/json\n\n{"ok":true}',
    };

    const seedB = {
      exchange: {
        id: "502",
        ts: "2026-01-01T00:00:05Z",
        host: "api.example.com",
        method: "GET",
        url: "https://api.example.com/other",
        status: 200,
        content_type: "application/json",
        resp_len: 10,
      },
      rawRequest: "GET /other HTTP/1.1\r\nHost: api.example.com\r\n\r\n",
      rawResponse: "HTTP 200\n\nok",
    };

    const { rerender } = render(
      <RepeaterSheet open seed={seedA} onOpenChange={() => undefined} onRecorded={onRecorded} />,
    );
    await advance(0);

    // Stripped @blob footer and displayed amber truncation note.
    expect(screen.getByLabelText("Request body")).toHaveValue('{"part":1}');
    expect(screen.getByRole("note")).toHaveTextContent(/truncated/i);

    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect(apiMock.trafficReplay).toHaveBeenCalledWith({
      task_id: "7",
      method: "POST",
      url: "https://api.example.com/upload",
      headers: { Cookie: ["a=1", "b=2"] },
      body: '{"part":1}',
      record: true,
    });
    expect(screen.getByRole("button", { name: /Sending\.\.\./ })).toBeDisabled();

    // Switch seed while first replay is still in flight.
    rerender(<RepeaterSheet open seed={seedB} onOpenChange={() => undefined} onRecorded={onRecorded} />);
    await advance(0);

    expect(screen.getByRole("button", { name: "Send" })).toBeEnabled();
    expect(screen.getByLabelText("Request URL")).toHaveValue("https://api.example.com/other");

    // Resolving the stale replay must not render its response or invoke onRecorded.
    await act(async () => {
      firstReplay.resolve({
        status: 500,
        status_text: "Internal Server Error",
        headers: {},
        body: "stale-response-body",
        duration_ms: 99,
        bytes: 19,
        exchange_id: "999",
      });
    });
    expect(screen.queryByText("stale-response-body")).toBeNull();
    expect(onRecorded).not.toHaveBeenCalled();
  });

  it("disables Send to Repeater while detail loads and prefers detail.req URI and http scheme for off-page passive findings", async () => {
    const detailDeferred = Promise.withResolvers<{ req: string; resp: string }>();
    apiMock.trafficPassiveScan.mockResolvedValue({
      enabled: true,
      count: 1,
      findings: [
        {
          rule_id: "cleartext-token",
          severity: "high",
          title: "Token in query string",
          host: "legacy.example.com:8080",
          path_template: "/users/{id}",
          exchange_id: "999",
          sample_url: "http://legacy.example.com:8080/users/42?token=***",
          evidence: "token=***",
          count: 1,
        },
      ],
    });
    apiMock.trafficExchange.mockReturnValueOnce(detailDeferred.promise);

    render(
      <TooltipProvider>
        <TrafficPage />
      </TooltipProvider>,
    );
    await advance(0);

    const passiveTab = screen.getByRole("tab", { name: "Passive findings" });
    fireEvent.mouseDown(passiveTab);
    fireEvent.click(passiveTab);
    await advance(0);

    fireEvent.click(screen.getByRole("button", { name: "Inspect exchange #999" }));

    // Disabled while exchange detail is loading.
    const sendToRepeater = screen.getByRole("button", { name: "Send to Repeater" });
    expect(sendToRepeater).toBeDisabled();

    await act(async () => {
      detailDeferred.resolve({
        req: "POST /users/42?token=real-secret HTTP/1.1\r\nHost: legacy.example.com:8080\r\n\r\n",
        resp: "HTTP 200\nContent-Type: text/plain\n\nok",
      });
    });

    expect(sendToRepeater).toBeEnabled();
    fireEvent.click(sendToRepeater);
    await advance(0);

    expect(screen.getByLabelText("Request URL")).toHaveValue(
      "http://legacy.example.com:8080/users/42?token=real-secret",
    );
  });

  it("shows truncated-match copy instead of identical when >400 lines share a prefix, surfaces @blob truncation banner, and clips ultra-long lines", () => {
    const sharedPrefix = Array.from({ length: 400 }, (_, i) => `line-${i + 1}`).join("\n");
    const { rerender } = render(
      <CompareDialog
        open
        onOpenChange={() => undefined}
        left={{
          label: "A (#1)",
          status: 200,
          bytes: 5000,
          headers: {},
          body: `${sharedPrefix}\ndiff-a`,
          bodyTruncated: true,
        }}
        right={{
          label: "B (#2)",
          status: 200,
          bytes: 5000,
          headers: {},
          body: `${sharedPrefix}\ndiff-b`,
          bodyTruncated: false,
        }}
      />,
    );

    expect(screen.getByText("First 400 lines match; remaining lines omitted from diff.")).toBeVisible();
    expect(screen.queryByText("Response bodies are identical.")).toBeNull();
    expect(screen.getByRole("note")).toHaveTextContent(/A \(#1\) response body was truncated/i);

    const longA = `{"a":"${"x".repeat(4500)}"}`;
    const longB = `{"b":"${"y".repeat(4500)}"}`;
    rerender(
      <CompareDialog
        open
        onOpenChange={() => undefined}
        left={{ label: "A (#1)", status: 200, bytes: longA.length, headers: {}, body: longA }}
        right={{ label: "B (#2)", status: 200, bytes: longB.length, headers: {}, body: longB }}
      />,
    );

    expect(screen.getAllByText(/\.\.\. \(line clipped\)$/).length).toBe(2);
  });
});
