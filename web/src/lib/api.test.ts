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
