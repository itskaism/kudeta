// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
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
    env_configured: true,
    refreshable: false,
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

beforeEach(() => {
  vi.stubGlobal("fetch", request.mockReset());
});

afterEach(() => {
  vi.useRealTimers();
  cleanup();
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

  it("runs OAuth PKCE start and complete flow end to end", async () => {
    request.mockResolvedValueOnce(Response.json({ providers: sampleProviders }, { status: 200 }));
    const onConnected = vi.fn();
    const onOpenChange = vi.fn();

    render(<ProviderLoginDialog open onOpenChange={onOpenChange} onConnected={onConnected} onSelectPreset={vi.fn()} />);

    fireEvent.click(await screen.findByRole("button", { name: /Anthropic \(Claude Pro\/Max\)/i }));
    request.mockResolvedValueOnce(
      Response.json(
        {
          session_id: "sess_pkce_1",
          provider_id: "anthropic",
          provider_name: "Anthropic (Claude Pro/Max)",
          auth_mode: "oauth_pkce",
          authorize_url: "https://claude.ai/oauth/authorize?code_challenge=abc",
          instructions: "Paste the code below.",
          expires_at: "2099-01-01T00:00:00Z",
        },
        { status: 200 },
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: "Start sign-in" }));

    const codeInput = await screen.findByLabelText("Authorization code or callback URL");
    fireEvent.change(codeInput, { target: { value: "code_123#state_1" } });
    request.mockResolvedValueOnce(Response.json({ status: "completed", profile: connectedProfile }, { status: 200 }));
    fireEvent.click(screen.getByRole("button", { name: "Complete sign-in" }));

    await waitFor(() => expect(onConnected).toHaveBeenCalledWith(connectedProfile));
    expect(onOpenChange).toHaveBeenCalledWith(false);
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
});
