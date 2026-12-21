// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { LLMOAuthPoolAccountStatus, LLMProfile } from "@/lib/types";

import LLMPage from "./page";

const { llmProfiles, llmPool, llmOAuthAccounts, llmOAuthAccountRefresh, llmOAuthAccountClearCooldown } = vi.hoisted(
  () => ({
    llmProfiles: vi.fn(),
    llmPool: vi.fn(),
    llmOAuthAccounts: vi.fn(),
    llmOAuthAccountRefresh: vi.fn(),
    llmOAuthAccountClearCooldown: vi.fn(),
  }),
);

vi.mock("@/lib/api", () => ({
  api: {
    llmProfiles,
    llmPool,
    llmOAuthAccounts,
    llmOAuthAccountRefresh,
    llmOAuthAccountClearCooldown,
  },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("./_components/provider-login-dialog", () => ({ ProviderLoginDialog: () => null }));
vi.mock("./_components/retry", () => ({
  ProfileRetryFields: () => null,
  RetryPolicyPanel: () => null,
  ZERO_OVERRIDE: {
    connect: { attempts: 0, interval_ms: 0 },
    empty: { attempts: 0, interval_ms: 0 },
    stream: { attempts: 0, interval_ms: 0 },
  },
}));

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

const oauthProfile: LLMProfile = {
  id: "7",
  name: "Codex OAuth",
  format: "openai",
  model: "gpt-5",
  rate_per_second: 5,
  rate_per_minute: 60,
  is_default: true,
  oauth_provider: "openai-codex",
  oauth_email: "primary@example.com",
  oauth_refreshable: true,
};

const initialAccounts: LLMOAuthPoolAccountStatus[] = [
  {
    id: "primary",
    provider_id: "openai-codex",
    auth_mode: "oauth_pkce",
    email: "primary@example.com",
    is_primary: true,
    active: true,
    on_cooldown: false,
    refreshable: true,
  },
  {
    id: "pool:2",
    provider_id: "openai-codex",
    auth_mode: "oauth_pkce",
    email: "backup@example.com",
    is_primary: false,
    active: false,
    on_cooldown: true,
    cooldown_until: new Date(Date.now() + 120_000).toISOString(),
    refreshable: true,
    last_error: "HTTP 429",
  },
];

describe("OAuth pool per-account actions", () => {
  it("tracks per-row busy state, refreshes tokens, and clears cooldowns cleanly", async () => {
    const refreshDeferred = Promise.withResolvers<{ ok: boolean; accounts: LLMOAuthPoolAccountStatus[] }>();
    llmProfiles.mockResolvedValueOnce([oauthProfile]);
    llmPool.mockResolvedValueOnce({ enabled: false, bind_fallback: false, chain: [] });
    llmOAuthAccounts
      .mockResolvedValueOnce(initialAccounts)
      .mockResolvedValueOnce(initialAccounts)
      .mockResolvedValueOnce([
        initialAccounts[0],
        { ...initialAccounts[1], on_cooldown: false, cooldown_until: undefined, last_error: "" },
      ]);
    llmOAuthAccountRefresh.mockReturnValueOnce(refreshDeferred.promise);
    llmOAuthAccountClearCooldown.mockResolvedValueOnce({
      ok: true,
      accounts: [
        initialAccounts[0],
        { ...initialAccounts[1], on_cooldown: false, cooldown_until: undefined, last_error: "" },
      ],
    });

    render(<LLMPage />);

    const accountsToggle = await screen.findByRole("button", { name: "Accounts" });
    fireEvent.click(accountsToggle);

    const primaryRefresh = await screen.findByRole("button", { name: "Refresh token for primary@example.com" });
    const backupRefresh = screen.getByRole("button", { name: "Refresh token for backup@example.com" });
    const clearCooldown = screen.getByRole("button", { name: "Clear cooldown for backup@example.com" });
    expect(screen.queryByRole("button", { name: "Clear cooldown for primary@example.com" })).toBeNull();

    // Clicking Refresh on the primary row disables only the primary row.
    fireEvent.click(primaryRefresh);
    expect(primaryRefresh).toBeDisabled();
    expect(backupRefresh).toBeEnabled();
    expect(clearCooldown).toBeEnabled();
    expect(llmOAuthAccountRefresh).toHaveBeenCalledWith("7", "primary");

    await act(async () => {
      refreshDeferred.resolve({ ok: true, accounts: initialAccounts });
    });
    expect(toast.success).toHaveBeenCalledWith("Refreshed token for primary@example.com");
    expect(primaryRefresh).toBeEnabled();

    await act(async () => {
      fireEvent.click(clearCooldown);
    });
    expect(llmOAuthAccountClearCooldown).toHaveBeenCalledWith("7", "pool:2");
    expect(toast.success).toHaveBeenCalledWith("Cleared cooldown for backup@example.com");
    expect(screen.queryByRole("button", { name: "Clear cooldown for backup@example.com" })).toBeNull();
  });
});
