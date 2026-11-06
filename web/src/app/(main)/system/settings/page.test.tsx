// SPDX-License-Identifier: AGPL-3.0-or-later
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import SettingsPage from "./page";

vi.mock("@/lib/api", () => ({
  api: {
    settings: () =>
      Promise.resolve({
        traffic_capture: false,
        agent_traffic_binding: false,
        web_search_enabled: false,
        web_search_backend: "ddgs",
        brave_key_set: false,
        tavily_key_set: false,
        workers: 3,
        opsec_mode: true,
        opsec_strict: true,
        opsec_vpn: true,
        opsec_proxy_pool: "",
      }),
    setSettings: vi.fn(() => Promise.resolve({})),
    testWebSearch: vi.fn(),
    detectPython: vi.fn(),
    totpStatus: () => Promise.resolve({ enabled: false }),
    totpSetup: vi.fn(),
    totpEnable: vi.fn(),
    totpDisable: vi.fn(),
  },
}));

describe("SystemSettingsPage", () => {
  it("keeps the OPSEC, 2FA, traffic capture and web search cards", async () => {
    render(<SettingsPage />);

    expect(await screen.findByText("OPSEC mode")).toBeTruthy();
    expect(screen.getByText("Two-factor authentication")).toBeTruthy();
    expect(screen.getByText("Traffic capture")).toBeTruthy();
    expect(screen.getByText("Web search")).toBeTruthy();
    expect(screen.getByText("Operation constraint injection")).toBeTruthy();
  });
});
