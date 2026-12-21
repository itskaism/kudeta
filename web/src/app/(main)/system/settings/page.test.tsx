// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach, describe, expect, it, vi } from "vitest";

import SystemSettingsPage from "./page";

const { settings, setSettings, testWebSearch } = vi.hoisted(() => ({
  settings: vi.fn(),
  setSettings: vi.fn(),
  testWebSearch: vi.fn(),
}));
vi.mock("@/lib/api", () => ({ api: { settings, setSettings, testWebSearch } }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("./_components/opsec-card", () => ({ OpsecCard: () => null }));
vi.mock("./_components/two-factor-card", () => ({ TwoFactorCard: () => null }));
vi.mock("./_components/update-card", () => ({ UpdateCard: () => null }));

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

describe("SystemSettingsPage Wave 4 controls", () => {
  it("displays fail-closed egress policy copy for an empty global proxy", async () => {
    settings.mockResolvedValueOnce({ global_proxy: "" });
    render(<SystemSettingsPage />);

    const matches = await screen.findAllByText(
      /Leave empty to follow the deployment egress policy \(fail-closed unless/i,
    );
    expect(matches.length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByText(/Empty means direct/i)).toBeNull();
    expect(screen.queryByText(/Traffic goes out directly/i)).toBeNull();
  });

  it("renders SearXNG URL input and forwards web_search_searxng_url on save and test", async () => {
    settings.mockResolvedValueOnce({
      web_search_enabled: true,
      web_search_backend: "searxng",
      web_search_searxng_url: "http://127.0.0.1:8888",
      web_search_proxy: "",
    });
    setSettings.mockResolvedValueOnce({ web_search_searxng_url: "http://10.0.0.5:8888" });
    testWebSearch.mockResolvedValueOnce({ ok: true, count: 4, backend: "searxng" });

    render(<SystemSettingsPage />);

    const urlInput = await screen.findByLabelText("SearXNG URL");
    expect(urlInput).toHaveAttribute("placeholder", "http://127.0.0.1:8888");
    expect(urlInput).toHaveValue("http://127.0.0.1:8888");

    fireEvent.change(urlInput, { target: { value: " http://10.0.0.5:8888 " } });
    const saveButton = urlInput.parentElement?.querySelector("button");
    expect(saveButton).not.toBeNull();
    await act(async () => {
      fireEvent.click(saveButton as HTMLButtonElement);
    });
    expect(setSettings).toHaveBeenCalledWith({ web_search_searxng_url: "http://10.0.0.5:8888" });

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Test search" }));
    });
    expect(testWebSearch).toHaveBeenCalledWith(
      expect.objectContaining({
        web_search_backend: "searxng",
        web_search_searxng_url: "http://10.0.0.5:8888",
      }),
    );
    expect(toast.success).toHaveBeenCalledWith("Search works: searxng returned 4 results");
  });

  it("saves target rate limiting, finding auto-retest, and retention settings", async () => {
    settings.mockResolvedValueOnce({
      target_rps: 2.5,
      target_burst: 5,
      finding_retest_auto: true,
      retention_days: 14,
      retention_tasks: false,
    });
    setSettings
      .mockResolvedValueOnce({ target_rps: 4, target_burst: 8 })
      .mockResolvedValueOnce({ finding_retest_auto: false })
      .mockResolvedValueOnce({ retention_days: 30 })
      .mockResolvedValueOnce({ retention_tasks: true });

    render(<SystemSettingsPage />);

    const rpsInput = await screen.findByLabelText("Requests/sec per host (0 disables)");
    const burstInput = screen.getByLabelText("Burst size (0 disables)");
    expect(rpsInput).toHaveValue(2.5);
    expect(burstInput).toHaveValue(5);

    fireEvent.change(rpsInput, { target: { value: "4" } });
    fireEvent.change(burstInput, { target: { value: "8" } });
    const rateSave = burstInput.closest(".flex")?.querySelector("button");
    expect(rateSave).not.toBeNull();
    await act(async () => {
      fireEvent.click(rateSave as HTMLButtonElement);
    });
    expect(setSettings).toHaveBeenCalledWith({ target_rps: 4, target_burst: 8 });

    const retestSwitch = screen.getByRole("switch", { name: "Auto-retest reported findings" });
    expect(retestSwitch).toBeChecked();
    await act(async () => {
      fireEvent.click(retestSwitch);
    });
    expect(setSettings).toHaveBeenCalledWith({ finding_retest_auto: false });

    const retentionInput = screen.getByLabelText("Days (0 disables)");
    expect(retentionInput).toHaveValue(14);
    fireEvent.change(retentionInput, { target: { value: "30" } });
    const retentionSave = retentionInput.parentElement?.querySelector("button");
    expect(retentionSave).not.toBeNull();
    await act(async () => {
      fireEvent.click(retentionSave as HTMLButtonElement);
    });
    expect(setSettings).toHaveBeenCalledWith({ retention_days: 30 });

    const retentionTasksSwitch = screen.getByRole("switch", { name: "Delete expired task records" });
    expect(retentionTasksSwitch).not.toBeChecked();
    await act(async () => {
      fireEvent.click(retentionTasksSwitch);
    });
    expect(setSettings).toHaveBeenCalledWith({ retention_tasks: true });
  });
});
