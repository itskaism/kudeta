// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach, describe, expect, it, vi } from "vitest";

import SystemSettingsPage from "./page";

const { settings, setSettings } = vi.hoisted(() => ({ settings: vi.fn(), setSettings: vi.fn() }));
vi.mock("@/lib/api", () => ({ api: { settings, setSettings } }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("./_components/opsec-card", () => ({ OpsecCard: () => null }));
vi.mock("./_components/two-factor-card", () => ({ TwoFactorCard: () => null }));
vi.mock("./_components/update-card", () => ({ UpdateCard: () => null }));

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

async function renderSwitch(initial: { antislop_responses?: boolean }) {
  settings.mockResolvedValueOnce(initial);
  render(<SystemSettingsPage />);
  return screen.findByRole("switch", { name: "Anti-slop responses" });
}

describe("Anti-slop responses", () => {
  it("defaults to on when the setting is absent", async () => {
    expect(await renderSwitch({})).toBeChecked();
  });

  it("turns off immediately and saves only the response setting", async () => {
    const save = Promise.withResolvers<{ antislop_responses: boolean }>();
    setSettings.mockReturnValueOnce(save.promise);
    const control = await renderSwitch({ antislop_responses: true });
    expect(control).toBeChecked();
    fireEvent.click(control);
    expect(setSettings).toHaveBeenCalledWith({ antislop_responses: false });
    expect(control).not.toBeChecked();
    expect(control).toBeDisabled();

    await act(async () => save.resolve({ antislop_responses: false }));
    expect(control).toBeEnabled();
    expect(control).not.toBeChecked();
    expect(toast.success).toHaveBeenCalledWith(expect.stringContaining("off"));
  });

  it("restores the previous state and reports a failed save", async () => {
    const save = Promise.withResolvers<never>();
    setSettings.mockReturnValueOnce(save.promise);
    const control = await renderSwitch({ antislop_responses: false });
    expect(control).not.toBeChecked();
    fireEvent.click(control);
    expect(setSettings).toHaveBeenCalledWith({ antislop_responses: true });
    expect(control).toBeChecked();

    await act(async () => save.reject(new Error("Save failed")));
    expect(control).not.toBeChecked();
    expect(control).toBeEnabled();
    expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(/could not save/i));
    expect(toast.success).not.toHaveBeenCalled();
  });
});
