// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { api } from "./api";

vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const request = vi.fn<typeof fetch>();

beforeEach(() => {
  vi.stubGlobal("fetch", request.mockReset());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("first password API", () => {
  it("returns the setup token requirement from the status endpoint", async () => {
    const status = { initialized: false, setup_token_required: true };
    request.mockResolvedValueOnce(Response.json(status));
    expect(await api.authStatus()).toEqual(status);
    expect(request).toHaveBeenCalledWith("/api/auth/status", expect.any(Object));
  });

  it("sends only the unmodified password and trimmed token in the JSON body", async () => {
    request.mockResolvedValueOnce(Response.json({ token: "session.jwt.value" }));
    const password = "  spaced password  ";
    expect(await api.initPassword(password, " \tconsole-token\n")).toEqual({ token: "session.jwt.value" });
    const [[url, init]] = request.mock.calls;
    expect(url).toBe("/api/auth/init");
    expect(init?.method).toBe("POST");
    expect(init?.headers).toMatchObject({ "Content-Type": "application/json" });
    expect(JSON.parse(String(init?.body))).toEqual({ password, setup_token: "console-token" });
    expect(localStorage.length).toBe(0);
  });

  it("preserves status and reason for a rejected init without retrying it", async () => {
    const message = "A password has already been set";
    request.mockResolvedValueOnce(Response.json({ error: message }, { status: 403 }));
    await expect(api.initPassword("password", "setup")).rejects.toMatchObject({ status: 403, message });
    expect(request).toHaveBeenCalledTimes(1);
  });
});

describe("conversation token usage", () => {
  it("distinguishes an empty log from a failed refresh", async () => {
    request.mockResolvedValueOnce(Response.json(null));
    expect(await api.conversationTokens()).toEqual([]);
    request.mockResolvedValueOnce(Response.json({ error: "Unavailable" }, { status: 503 }));
    await expect(api.conversationTokens()).rejects.toMatchObject({ status: 503, message: "Unavailable" });
    request.mockRejectedValueOnce(new TypeError("Offline"));
    await expect(api.conversationTokens()).rejects.toThrow("Offline");
  });
});

describe("OAuth account pool and custom tool APIs", () => {
  it("posts per-account refresh and clear-cooldown requests with encoded ids", async () => {
    request.mockResolvedValueOnce(Response.json({ ok: true })).mockResolvedValueOnce(Response.json({ ok: true }));

    expect(await api.llmOAuthAccountRefresh("5", "pool:12")).toEqual({ ok: true });
    expect(await api.llmOAuthAccountClearCooldown("5", "primary")).toEqual({ ok: true });

    expect(request.mock.calls[0][0]).toBe("/api/llm/oauth/5/accounts/pool%3A12/refresh");
    expect(request.mock.calls[0][1]?.method).toBe("POST");
    expect(request.mock.calls[1][0]).toBe("/api/llm/oauth/5/accounts/primary/clear-cooldown");
    expect(request.mock.calls[1][1]?.method).toBe("POST");
  });

  it("serializes task_id as a string in custom tool test requests", async () => {
    request
      .mockResolvedValueOnce(Response.json({ output: "ok", is_error: false }))
      .mockResolvedValueOnce(Response.json({ output: "ok", is_error: false }));

    await api.testCustomTool({ kind: "command", exec: { command: "echo ok" }, params: {}, task_id: 42 });
    await api.testCustomTool({ kind: "command", exec: { command: "echo ok" }, params: {} });

    expect(JSON.parse(String(request.mock.calls[0][1]?.body))).toEqual({
      kind: "command",
      exec: { command: "echo ok" },
      params: {},
      task_id: "42",
    });
    expect(JSON.parse(String(request.mock.calls[1][1]?.body))).toEqual({
      kind: "command",
      exec: { command: "echo ok" },
      params: {},
    });
  });

  it("forwards web_search_searxng_url in testWebSearch", async () => {
    request.mockResolvedValueOnce(Response.json({ ok: true, count: 3, backend: "searxng" }));

    await api.testWebSearch({
      web_search_backend: "searxng",
      web_search_searxng_url: "http://127.0.0.1:8888",
    });

    expect(JSON.parse(String(request.mock.calls[0][1]?.body))).toEqual({
      web_search_backend: "searxng",
      web_search_searxng_url: "http://127.0.0.1:8888",
    });
  });
});

describe("findings export API", () => {
  it("requests format=sarif with filter params and triggers a .sarif.json download", async () => {
    const sarifBody = JSON.stringify({ version: "2.1.0", runs: [] });
    request.mockResolvedValueOnce(
      new Response(sarifBody, {
        status: 200,
        headers: {
          "Content-Type": "application/sarif+json; charset=utf-8",
          "Content-Disposition": 'attachment; filename="findings-20261221.sarif.json"',
        },
      }),
    );

    const createUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:sarif-1");
    const revokeUrl = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    const downloads: { href: string; download: string }[] = [];
    const appendSpy = vi.spyOn(document.body, "appendChild").mockImplementation((node) => {
      if (node instanceof HTMLAnchorElement) {
        downloads.push({ href: node.href, download: node.download });
      }
      return node;
    });

    try {
      await api.exportFindings({
        format: "sarif",
        scope: "filtered",
        filters: { severity: "high", status: "confirmed" },
      });

      expect(request).toHaveBeenCalledTimes(1);
      const [url] = request.mock.calls[0];
      const parsed = new URL(String(url), "http://localhost");
      expect(parsed.pathname).toBe("/api/exploration/findings/export");
      expect(parsed.searchParams.get("format")).toBe("sarif");
      expect(parsed.searchParams.get("scope")).toBe("filtered");
      expect(parsed.searchParams.get("severity")).toBe("high");
      expect(parsed.searchParams.get("status")).toBe("confirmed");
      expect(createUrl).toHaveBeenCalledTimes(1);
      expect(clickSpy).toHaveBeenCalledTimes(1);
      expect(downloads).toEqual([{ href: "blob:sarif-1", download: "findings-20261221.sarif.json" }]);
      expect(revokeUrl).toHaveBeenCalledWith("blob:sarif-1");
    } finally {
      appendSpy.mockRestore();
      clickSpy.mockRestore();
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });

  it("uses findings-export.sarif.json fallback filename when Content-Disposition is absent", async () => {
    request.mockResolvedValueOnce(new Response('{"version":"2.1.0","runs":[]}', { status: 200 }));
    const createUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:sarif-2");
    const revokeUrl = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    let capturedDownload = "";
    const appendSpy = vi.spyOn(document.body, "appendChild").mockImplementation((node) => {
      if (node instanceof HTMLAnchorElement) capturedDownload = node.download;
      return node;
    });

    try {
      await api.exportFindings({ format: "sarif", scope: "selected", ids: ["11", "12"] });
      const [url] = request.mock.calls[0];
      const parsed = new URL(String(url), "http://localhost");
      expect(parsed.searchParams.get("format")).toBe("sarif");
      expect(parsed.searchParams.get("scope")).toBe("selected");
      expect(parsed.searchParams.get("ids")).toBe("11,12");
      expect(capturedDownload).toBe("findings-export.sarif.json");
      expect(revokeUrl).toHaveBeenCalledWith("blob:sarif-2");
    } finally {
      appendSpy.mockRestore();
      clickSpy.mockRestore();
      createUrl.mockRestore();
      revokeUrl.mockRestore();
    }
  });
});
