// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { LLMProfile, LLMProviderCatalogEntry } from "@/lib/types";

import { ProviderLoginDialog } from "./provider-login-dialog";

vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const request = vi.fn<typeof fetch>();

const sampleProviders: LLMProviderCatalogEntry[] = [
  {
    id: "anthropic",
    name: "Anthropic (Claude Pro/Max)",
    category: "oauth",
    auth_mode: "oauth_pkce",
    format: "anthropic",
    base_url: "https://api.anthropic.com",
    default_model: "claude-sonnet-4-5",
    env_configured: true,
    refreshable: true,
  },
  {
    id: "github-copilot",
    name: "GitHub Copilot",
    category: "device",
    auth_mode: "device_code",
    format: "openai",
    base_url: "https://api.githubcopilot.com",
    default_model: "gpt-4o",
    supports_domain: true,
    env_configured: true,
    refreshable: true,
  },
  {
    id: "deepseek",
    name: "DeepSeek",
    category: "api_key",
    auth_mode: "api_key",
    format: "openai",
    base_url: "https://api.deepseek.com",
    default_model: "deepseek-chat",
    sample_models: ["deepseek-chat", "deepseek-reasoner"],
    env_configured: true,
    refreshable: false,
  },
  {
    id: "antigravity-cli",
    name: "Antigravity CLI (via Local Gateway)",
    category: "bridge",
    auth_mode: "gateway_bridge",
    format: "openai",
    base_url: "http://127.0.0.1:4000/v1",
    default_model: "claude-opus-4-6",
    description:
      "Uses the local agy ACP subprocess protocol. Expose it via a local OpenAI-compatible gateway (e.g. LiteLLM / QRouter) and point Base URL here.",
    env_configured: true,
    refreshable: false,
  },
  {
    id: "cloudflare-ai-gateway",
    name: "Cloudflare AI Gateway",
    category: "api_key",
    auth_mode: "api_key",
    format: "anthropic",
    base_url: "https://gateway.ai.cloudflare.com/v1/<account>/<gateway>/anthropic",
    default_model: "claude-sonnet-4-5",
    env_configured: true,
    refreshable: false,
  },
  {
    id: "google-oauth",
    name: "Google Gemini (BYO OAuth)",
    category: "oauth",
    auth_mode: "oauth_pkce",
    format: "openai",
    base_url: "https://generativelanguage.googleapis.com/v1beta/openai",
    default_model: "gemini-2.5-pro",
    env_required: ["KUDETA_GOOGLE_OAUTH_CLIENT_ID", "KUDETA_GOOGLE_OAUTH_CLIENT_SECRET"],
    env_configured: false,
    refreshable: true,
  },
];

const connectedProfile: LLMProfile = {
  id: "42",
  name: "Anthropic (Claude Pro/Max)",
  format: "anthropic",
  base_url: "https://api.anthropic.com",
  model: "claude-sonnet-4-5",
  rate_per_second: 0,
  rate_per_minute: 0,
  is_default: true,
  oauth_provider: "anthropic",
  oauth_auth_mode: "oauth_pkce",
  oauth_email: "op@example.com",
  oauth_refreshable: true,
};

const pkceSession = {
  session_id: "sess_pkce_1",
  provider_id: "anthropic",
  provider_name: "Anthropic (Claude Pro/Max)",
  auth_mode: "oauth_pkce",
  authorize_url: "https://claude.ai/oauth/authorize?code_challenge=abc",
  instructions: "Paste the code below.",
  expires_at: "2099-01-01T00:00:00Z",
};

async function startPKCE(autoCallback?: boolean, addToPool = false, extraSession?: Record<string, unknown>) {
  request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }));
  const onConnected = vi.fn();
  const onOpenChange = vi.fn();
  const view = render(
    <ProviderLoginDialog
      open
      onOpenChange={onOpenChange}
      onConnected={onConnected}
      onSelectPreset={vi.fn()}
      initialProviderId={addToPool ? connectedProfile.oauth_provider : undefined}
      targetProfile={addToPool ? connectedProfile : null}
      addToPool={addToPool}
    />,
  );
  if (!addToPool) fireEvent.click(await screen.findByRole("button", { name: /Anthropic \(Claude Pro\/Max\)/i }));
  const start = await screen.findByRole("button", { name: "Start sign-in" });
  vi.useFakeTimers();
  request.mockResolvedValueOnce(Response.json({ ...pkceSession, auto_callback: autoCallback, ...extraSession }));
  await act(async () => {
    fireEvent.click(start);
  });
  return { ...view, onConnected, onOpenChange };
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

beforeEach(() => {
  vi.stubGlobal("fetch", request.mockReset());
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ProviderLoginDialog", () => {
  it("filters catalog and prefills API-key preset on selection", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }, { status: 200 }));
    const onSelectPreset = vi.fn();
    const onOpenChange = vi.fn();

    render(
      <ProviderLoginDialog open onOpenChange={onOpenChange} onConnected={vi.fn()} onSelectPreset={onSelectPreset} />,
    );

    expect(await screen.findByText("Anthropic (Claude Pro/Max)")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Search providers"), { target: { value: "deepseek" } });
    expect(screen.queryByText("Anthropic (Claude Pro/Max)")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /DeepSeek/i }));
    expect(onSelectPreset).toHaveBeenCalledWith(expect.objectContaining({ id: "deepseek" }));
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("polls automatic browser sign-in every 1.5 seconds until the profile connects", async () => {
    const { onConnected, onOpenChange } = await startPKCE(true);
    expect(JSON.parse(String(request.mock.calls[1][1]?.body))).toMatchObject({
      provider_id: "anthropic",
      auto_callback: true,
    });
    expect(screen.getByRole("link", { name: "Open sign-in page" })).toHaveAttribute("href", pkceSession.authorize_url);
    expect(screen.getByRole("status")).toHaveTextContent("Waiting for automatic sign-in confirmation");
    expect(screen.getByText(/Having trouble with the redirect/).closest("details")).not.toHaveAttribute("open");

    request.mockResolvedValueOnce(Response.json({ status: "pending" }));
    await advance(1499);
    expect(request).toHaveBeenCalledTimes(2);
    await advance(1);
    expect(request).toHaveBeenLastCalledWith(
      "/api/llm/oauth/poll",
      expect.objectContaining({ body: JSON.stringify({ session_id: pkceSession.session_id }) }),
    );
    expect(onConnected).not.toHaveBeenCalled();

    request.mockResolvedValueOnce(Response.json({ status: "completed", profile: connectedProfile }));
    await advance(1500);
    expect(onConnected).toHaveBeenCalledWith(connectedProfile);
    expect(onOpenChange).toHaveBeenCalledWith(false);
    await advance(5000);
    expect(onConnected).toHaveBeenCalledTimes(1);
    expect(request).toHaveBeenCalledTimes(4);
  });

  it.each([false, undefined, true])("accepts manual sign-in when auto_callback is %s", async (autoCallback) => {
    const { onConnected, onOpenChange } = await startPKCE(autoCallback);
    if (autoCallback) fireEvent.click(screen.getByText(/Having trouble with the redirect/));
    const codeInput = screen.getByLabelText("Authorization code or callback URL");
    if (autoCallback) expect(codeInput.closest("details")).toHaveAttribute("open");
    else expect(codeInput.closest("details")).toBeNull();
    expect(codeInput).toBeVisible();
    const code = autoCallback ? "http://localhost:1234/callback?code=abc&state=xyz" : "code_123#state_1";
    fireEvent.change(codeInput, { target: { value: ` ${code} ` } });
    request.mockResolvedValueOnce(Response.json({ status: "completed", profile: connectedProfile }));
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Complete sign-in" }));
    });
    expect(request).toHaveBeenLastCalledWith(
      "/api/llm/oauth/complete",
      expect.objectContaining({ body: JSON.stringify({ session_id: pkceSession.session_id, code }) }),
    );
    expect(onConnected).toHaveBeenCalledWith(connectedProfile);
    expect(onOpenChange).toHaveBeenCalledWith(false);
    await advance(3000);
    expect(request).toHaveBeenCalledTimes(3);
  });

  it("accepts a manual exchange even if an in-flight poll sees its session was consumed", async () => {
    const { onConnected } = await startPKCE(true);
    const poll = Promise.withResolvers<Response>();
    const exchange = Promise.withResolvers<Response>();
    request.mockReturnValueOnce(poll.promise).mockReturnValueOnce(exchange.promise);
    await advance(1500);
    fireEvent.click(screen.getByText(/Having trouble with the redirect/));
    fireEvent.change(screen.getByLabelText("Authorization code or callback URL"), { target: { value: "code" } });
    fireEvent.click(screen.getByRole("button", { name: "Complete sign-in" }));
    await act(async () => {
      poll.resolve(Response.json({ status: "expired" }));
    });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await act(async () => {
      exchange.resolve(Response.json({ status: "completed", profile: connectedProfile }));
    });
    expect(onConnected).toHaveBeenCalledWith(connectedProfile);
    expect(onConnected).toHaveBeenCalledTimes(1);
  });

  it("adds a backup to the linked provider without changing the existing model or profile name", async () => {
    await startPKCE(true, true);
    expect(screen.getByRole("dialog")).toHaveAccessibleName(`Add backup account to ${connectedProfile.name}`);
    const [url, options] = request.mock.calls[1];
    expect(url).toBe("/api/llm/oauth/start");
    expect(JSON.parse(String(options?.body))).toEqual({
      provider_id: "anthropic",
      profile_id: connectedProfile.id,
      add_to_pool: true,
      auto_callback: true,
    });
  });

  it.each(["expired", "denied", "error"])("stops polling and offers a fresh sign-in after %s", async (status) => {
    const { onConnected } = await startPKCE(true);
    request.mockResolvedValueOnce(Response.json({ status, message: `Provider response: ${status}` }));
    await advance(1500);
    expect(screen.getByRole("alert")).toHaveTextContent(`Provider response: ${status}`);
    expect(screen.getByRole("button", { name: "Start sign-in" })).toBeEnabled();
    await advance(3000);
    expect(request).toHaveBeenCalledTimes(3);
    expect(onConnected).not.toHaveBeenCalled();
  });

  it.each(["back", "close", "restart", "unmount"])("ignores a late browser confirmation after %s", async (action) => {
    const { onConnected, unmount } = await startPKCE(true);
    const { promise, resolve } = Promise.withResolvers<Response>();
    request.mockReturnValueOnce(promise);
    await advance(1500);
    if (action === "unmount") unmount();
    else if (action === "back") fireEvent.click(screen.getByRole("button", { name: "Back to provider list" }));
    else if (action === "restart") fireEvent.click(screen.getByRole("button", { name: "Restart" }));
    else fireEvent.click(screen.getByText("Close", { selector: "button" }));
    await act(async () => {
      resolve(Response.json({ status: "completed", profile: connectedProfile }));
    });
    await advance(3000);
    expect(onConnected).not.toHaveBeenCalled();
    expect(request).toHaveBeenCalledTimes(3);
  });

  it("does not begin polling if a start request finishes after going back", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);
    fireEvent.click(await screen.findByRole("button", { name: /Anthropic \(Claude Pro\/Max\)/i }));
    vi.useFakeTimers();
    request.mockResolvedValueOnce(Response.json({ ...pkceSession, auto_callback: true }));
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Start sign-in" }));
      fireEvent.click(screen.getByRole("button", { name: "Back to provider list" }));
    });
    await advance(3000);
    expect(request).toHaveBeenCalledTimes(2);
    expect(screen.getByLabelText("Search providers")).toBeInTheDocument();
  });

  it("polls Device Code pending then completed and stops cleanly on unmount", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }, { status: 200 }));
    const onConnected = vi.fn();

    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={onConnected} onSelectPreset={vi.fn()} />);

    fireEvent.click(await screen.findByRole("button", { name: /GitHub Copilot/i }));
    vi.useFakeTimers();
    request.mockResolvedValueOnce(
      Response.json(
        {
          session_id: "sess_dev_1",
          provider_id: "github-copilot",
          provider_name: "GitHub Copilot",
          auth_mode: "device_code",
          user_code: "COPILOT-99",
          verification_uri: "https://github.com/login/device",
          interval_seconds: 2,
          instructions: "Enter code.",
          expires_at: "2099-01-01T00:00:00Z",
        },
        { status: 200 },
      ),
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Generate device code" }));
      await Promise.resolve();
    });
    expect(screen.getByText("COPILOT-99")).toBeInTheDocument();

    // Poll 1 -> pending
    request.mockResolvedValueOnce(Response.json({ status: "pending", interval_seconds: 2 }, { status: 200 }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(onConnected).not.toHaveBeenCalled();

    // Poll 2 -> completed
    request.mockResolvedValueOnce(
      Response.json(
        { status: "completed", profile: { ...connectedProfile, id: "43", oauth_provider: "github-copilot" } },
        { status: 200 },
      ),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(onConnected).toHaveBeenCalledWith(expect.objectContaining({ id: "43", oauth_provider: "github-copilot" }));
  });

  it("renders gateway_bridge descriptions and placeholder-URL guidance on provider cards", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }, { status: 200 }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);

    expect(
      await screen.findByText(/Expose it via a local OpenAI-compatible gateway \(e\.g\. LiteLLM \/ QRouter\)/i),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/Replace the angle-bracket placeholders in Base URL with your own account or resource details/i),
    ).toBeInTheDocument();
  });

  it("expands manual redirect paste box immediately when auto_callback is false for docker_loopback_unreachable", async () => {
    await startPKCE(false, false, { auto_callback_reason: "docker_loopback_unreachable" });

    const codeInput = screen.getByLabelText("Authorization code or callback URL");
    expect(codeInput).toBeVisible();
    expect(codeInput.closest("details")).toBeNull();
    expect(screen.getByText(/Docker or remote hosts cannot catch the local redirect automatically/i)).toBeVisible();
  });

  it("sends auto_callback false when accessed from a non-loopback hostname", async () => {
    const originalLocation = window.location;
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { ...originalLocation, hostname: "kudeta.example.com" },
    });
    try {
      await startPKCE(false);
      expect(JSON.parse(String(request.mock.calls[1][1]?.body))).toMatchObject({
        provider_id: "anthropic",
        auto_callback: false,
      });
    } finally {
      Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
    }
  });

  it("disables Start sign-in and shows required env var names when env_required is missing", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }, { status: 200 }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);

    fireEvent.click(await screen.findByRole("button", { name: /Google Gemini \(BYO OAuth\)/i }));

    const startButton = await screen.findByRole("button", { name: "Start sign-in" });
    expect(startButton).toBeDisabled();
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("KUDETA_GOOGLE_OAUTH_CLIENT_ID");
    expect(alert).toHaveTextContent("KUDETA_GOOGLE_OAUTH_CLIENT_SECRET");
  });

  it("retries transient poll errors with backoff and resumes the same session via Retry check", async () => {
    const { onConnected } = await startPKCE(true);

    // 3 consecutive transient network errors: initial poll (1.5s), retry 1 (+3s), retry 2 (+6s)
    request
      .mockRejectedValueOnce(new Error("Temporary network error"))
      .mockRejectedValueOnce(new Error("Temporary network error"))
      .mockRejectedValueOnce(new Error("Temporary network error"));

    await advance(1500);
    expect(screen.getByRole("status")).toHaveTextContent(/Retrying sign-in check \(1\/3\)/i);
    expect(screen.queryByRole("button", { name: "Retry check" })).not.toBeInTheDocument();

    await advance(3000);
    expect(screen.getByRole("status")).toHaveTextContent(/Retrying sign-in check \(2\/3\)/i);

    await advance(6000);
    expect(screen.getByRole("alert")).toHaveTextContent("Temporary network error");
    const retryButton = screen.getByRole("button", { name: "Retry check" });
    expect(retryButton).toBeEnabled();
    // Same active session stays visible (not discarded via Restart)
    expect(screen.getByRole("link", { name: "Open sign-in page" })).toHaveAttribute("href", pkceSession.authorize_url);

    // Clicking Retry check resumes polling on the same session_id and completes sign-in
    request.mockResolvedValueOnce(Response.json({ status: "completed", profile: connectedProfile }));
    fireEvent.click(retryButton);
    await advance(0);

    expect(request).toHaveBeenLastCalledWith(
      "/api/llm/oauth/poll",
      expect.objectContaining({ body: JSON.stringify({ session_id: pkceSession.session_id }) }),
    );
    expect(onConnected).toHaveBeenCalledWith(connectedProfile);
  });

  it("resumes automatic polling cleanly after a manual paste validation error", async () => {
    const { onConnected } = await startPKCE(true);

    fireEvent.click(screen.getByText(/Having trouble with the redirect/));
    fireEvent.change(screen.getByLabelText("Authorization code or callback URL"), { target: { value: "bad_code" } });
    request.mockResolvedValueOnce(Response.json({ error: "Invalid authorization code" }, { status: 400 }));
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Complete sign-in" }));
    });

    expect(screen.getByRole("alert")).toHaveTextContent("Invalid authorization code");
    expect(screen.getByRole("status")).toHaveTextContent("Waiting for automatic sign-in confirmation");

    request.mockResolvedValueOnce(Response.json({ status: "completed", profile: connectedProfile }));
    await advance(1500);
    expect(onConnected).toHaveBeenCalledWith(connectedProfile);
  });

  it("matches catalog entries by sample_models during search", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }, { status: 200 }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);

    expect(await screen.findByText("Anthropic (Claude Pro/Max)")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Search providers"), { target: { value: "deepseek-reasoner" } });

    expect(screen.getByText("DeepSeek")).toBeInTheDocument();
    expect(screen.queryByText("Anthropic (Claude Pro/Max)")).not.toBeInTheDocument();
  });

  it("shows live PKCE expiry countdown, disables completion on expiry, and lets the user start over", async () => {
    const startTime = Date.parse("2026-12-21T12:00:00Z");
    vi.useFakeTimers();
    vi.setSystemTime(startTime);

    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);
    await act(async () => {
      await Promise.resolve();
    });

    fireEvent.click(screen.getByRole("button", { name: /Anthropic \(Claude Pro\/Max\)/i }));
    request.mockResolvedValueOnce(
      Response.json({
        ...pkceSession,
        auto_callback: false,
        expires_at: new Date(startTime + 5000).toISOString(),
      }),
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Start sign-in" }));
    });

    expect(screen.getByText("Sign-in link expires in 5s")).toBeVisible();
    const codeInput = screen.getByLabelText("Authorization code or callback URL");
    fireEvent.change(codeInput, { target: { value: "code_abc" } });
    expect(screen.getByRole("button", { name: "Complete sign-in" })).toBeEnabled();

    await advance(2000);
    expect(screen.getByText("Sign-in link expires in 3s")).toBeVisible();

    await advance(3000);
    expect(screen.getByRole("alert")).toHaveTextContent("This sign-in session has expired");
    expect(screen.getByRole("button", { name: "Complete sign-in" })).toBeDisabled();
    expect(codeInput).toBeDisabled();
    expect(screen.getByRole("button", { name: "Copy link" })).toBeDisabled();

    fireEvent.click(screen.getByRole("button", { name: "Start over" }));
    expect(screen.getByRole("button", { name: "Start sign-in" })).toBeEnabled();
  });

  it("shows live Device Code expiry countdown, stops polling on expiry, and offers Start over", async () => {
    const startTime = Date.parse("2026-12-21T12:00:00Z");
    vi.useFakeTimers();
    vi.setSystemTime(startTime);

    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);
    await act(async () => {
      await Promise.resolve();
    });

    fireEvent.click(screen.getByRole("button", { name: /GitHub Copilot/i }));
    request.mockResolvedValueOnce(
      Response.json({
        session_id: "sess_dev_exp",
        provider_id: "github-copilot",
        provider_name: "GitHub Copilot",
        auth_mode: "device_code",
        user_code: "EXP-1234",
        verification_uri: "https://github.com/login/device",
        interval_seconds: 5,
        instructions: "Enter code.",
        expires_at: new Date(startTime + 4000).toISOString(),
      }),
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Generate device code" }));
    });

    expect(screen.getByText("Verification code expires in 4s")).toBeVisible();
    await advance(4000);

    expect(screen.getByRole("alert")).toHaveTextContent("This device code has expired");
    expect(screen.getByRole("button", { name: "Copy code" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Open verification page" })).toBeDisabled();

    // No poll requests fire after expiration.
    await advance(10_000);
    expect(request).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByRole("button", { name: "Start over" }));
    expect(screen.getByRole("button", { name: "Generate device code" })).toBeEnabled();
  });

  it("offers a one-click switch from Codex browser sign-in to Device Code in Docker mode", async () => {
    const dockerProviders: LLMProviderCatalogEntry[] = [
      ...sampleProviders,
      {
        id: "openai-codex",
        name: "ChatGPT Plus/Pro (Codex Subscription)",
        category: "oauth",
        auth_mode: "oauth_pkce",
        format: "openai-responses",
        base_url: "https://chatgpt.com/backend-api/codex",
        default_model: "gpt-5.4",
        recommended_alternative: "openai-codex-device",
        loopback_blocked: true,
        env_configured: true,
        refreshable: true,
      },
      {
        id: "openai-codex-device",
        name: "ChatGPT Plus/Pro (Codex · Device Code)",
        category: "device",
        auth_mode: "device_code",
        format: "openai-responses",
        base_url: "https://chatgpt.com/backend-api/codex",
        default_model: "gpt-5.4",
        env_configured: true,
        refreshable: true,
      },
    ];
    request.mockResolvedValueOnce(Response.json({ providers: dockerProviders }));
    render(<ProviderLoginDialog open onOpenChange={vi.fn()} onConnected={vi.fn()} onSelectPreset={vi.fn()} />);

    fireEvent.click(await screen.findByRole("button", { name: /ChatGPT Plus\/Pro \(Codex Subscription\)/i }));
    const switchBtn = await screen.findByRole("button", { name: "Use Device Code" });
    fireEvent.click(switchBtn);

    expect(await screen.findByRole("button", { name: "Generate device code" })).toBeVisible();
  });
});
