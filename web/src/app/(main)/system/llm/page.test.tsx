// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Agent, LLMOAuthPoolAccountStatus, LLMProfile } from "@/lib/types";

import LLMPage from "./page";

const {
  llmProfiles,
  llmPool,
  llmOAuthAccounts,
  llmOAuthAccountRefresh,
  llmOAuthAccountClearCooldown,
  agents,
  saveAgentConfig,
} = vi.hoisted(() => ({
  llmProfiles: vi.fn(),
  llmPool: vi.fn(),
  llmOAuthAccounts: vi.fn(),
  llmOAuthAccountRefresh: vi.fn(),
  llmOAuthAccountClearCooldown: vi.fn(),
  agents: vi.fn(),
  saveAgentConfig: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: {
    llmProfiles,
    llmPool,
    llmOAuthAccounts,
    llmOAuthAccountRefresh,
    llmOAuthAccountClearCooldown,
    agents,
    saveAgentConfig,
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

describe("Role model routing matrix", () => {
  it("renders built-in and canonical roles (including non-builtin reporter and retester) with backend effort tiers and persists profile changes", async () => {
    if (!Element.prototype.hasPointerCapture) {
      Element.prototype.hasPointerCapture = () => false;
    }
    if (!Element.prototype.releasePointerCapture) {
      Element.prototype.releasePointerCapture = () => undefined;
    }
    if (!Element.prototype.scrollIntoView) {
      Element.prototype.scrollIntoView = () => undefined;
    }

    const fastProfile: LLMProfile = {
      id: "9",
      name: "Haiku Fast",
      format: "anthropic",
      model: "claude-haiku-4-5",
      rate_per_second: 10,
      rate_per_minute: 120,
      is_default: false,
      api_key_hint: "sk-ant-...99",
    };

    const sampleAgents: Agent[] = [
      {
        id: "a-compactor",
        key: "compactor",
        name: "Context Compactor",
        role: "compactor",
        builtin: true,
        enabled: true,
        llm_profile_id: null,
      },
      {
        id: "a-reporter",
        key: "reporter",
        name: "Report Writer",
        role: "reporter",
        builtin: false,
        enabled: true,
        llm_profile_id: null,
      },
      {
        id: "a-retester",
        key: "retester",
        name: "Finding Retester",
        role: "retester",
        builtin: false,
        enabled: true,
        llm_profile_id: null,
      },
      {
        id: "a-pentest",
        key: "pentest",
        name: "Pentest Agent",
        role: "pentest",
        builtin: true,
        enabled: true,
        llm_profile_id: null,
      },
      {
        id: "a-planner",
        key: "planner",
        name: "Coordinator",
        role: "planner",
        builtin: true,
        enabled: true,
        llm_profile_id: 7,
      },
      {
        id: "a-worker",
        key: "worker",
        name: "Worker",
        role: "worker",
        builtin: true,
        enabled: true,
        llm_profile_id: null,
      },
      {
        id: "a-custom",
        key: "custom_recon",
        name: "Custom Recon",
        role: "custom",
        builtin: false,
        enabled: true,
        llm_profile_id: null,
      },
    ];

    const saveDeferred = Promise.withResolvers<{ ok: boolean }>();
    llmProfiles.mockResolvedValueOnce([oauthProfile, fastProfile]);
    llmPool.mockResolvedValueOnce({ enabled: false, bind_fallback: false, chain: [] });
    agents.mockResolvedValueOnce(sampleAgents);
    saveAgentConfig.mockReturnValueOnce(saveDeferred.promise);

    render(<LLMPage />);

    expect(await screen.findByText("Role model routing")).toBeVisible();
    expect(await screen.findByText("compactor")).toBeVisible();
    expect(screen.getByText("reporter")).toBeVisible();
    expect(screen.getByText("retester")).toBeVisible();
    expect(screen.getByText("pentest")).toBeVisible();
    expect(screen.getByText("planner")).toBeVisible();
    expect(screen.getByText("worker")).toBeVisible();
    expect(screen.queryByText("custom_recon")).toBeNull();

    // Canonical order places planner, worker, retester, reporter, compactor, pentest.
    const roleCodes = screen
      .getAllByText(/^(planner|worker|retester|reporter|compactor|pentest)$/)
      .map((element) => element.textContent);
    expect(roleCodes).toEqual(["planner", "worker", "retester", "reporter", "compactor", "pentest"]);

    // Verify default reasoning effort badges match backend agent/effort.go.
    const rowFor = (key: string) => {
      const row = screen.getByText(key).closest("li");
      expect(row).not.toBeNull();
      return row as HTMLElement;
    };
    expect(within(rowFor("planner")).getByText("medium")).toBeVisible();
    expect(within(rowFor("worker")).getByText("medium")).toBeVisible();
    expect(within(rowFor("retester")).getByText("high")).toBeVisible();
    expect(within(rowFor("pentest")).getByText("high")).toBeVisible();
    expect(within(rowFor("reporter")).getByText("low")).toBeVisible();
    expect(within(rowFor("compactor")).getByText("low")).toBeVisible();

    const compactorTrigger = screen.getByRole("combobox", {
      name: "Model profile for Context Compactor (compactor)",
    });
    expect(compactorTrigger).toHaveTextContent("Default / Task chain");

    fireEvent.keyDown(compactorTrigger, { key: "ArrowDown" });
    const fastOption = await screen.findByRole("option", { name: "Haiku Fast (claude-haiku-4-5)" });
    fireEvent.click(fastOption);

    expect(saveAgentConfig).toHaveBeenCalledWith("compactor", { llm_profile_id: 9 });
    expect(compactorTrigger).toBeDisabled();

    await act(async () => {
      saveDeferred.resolve({ ok: true });
    });

    expect(compactorTrigger).toBeEnabled();
    expect(compactorTrigger).toHaveTextContent("Haiku Fast (claude-haiku-4-5)");
    expect(toast.success).toHaveBeenCalledWith("Context Compactor routed to Haiku Fast");
  });
});
