// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { NextIntlClientProvider } from "next-intl";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { FindingsPage as Page } from "@/lib/types";

import messages from "../../../../../messages/en.json";
import FindingsPage from "./page";

const api = vi.hoisted(() => ({
  findingsPage: vi.fn(),
  findingStats: vi.fn(),
  activeFindingRetests: vi.fn(),
  findingAssetTree: vi.fn(),
  exportFindings: vi.fn(),
}));

const toast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
}));

vi.mock("@/lib/api", () => ({ api }));
vi.mock("sonner", () => ({ toast }));

const samplePage: Page = {
  page: 1,
  page_size: 20,
  total: 1,
  items: [
    {
      id: "10",
      finding_id: "10",
      name: "SQL injection in login",
      severity: "critical",
      status: "confirmed",
      summary: "Unsanitized username parameter",
      evidence: "",
      vulnclass: "sqli",
      ts: "2026-01-01T00:00:00Z",
    },
  ],
};

beforeEach(() => {
  localStorage.setItem("kudeta_finding_list_preferences", JSON.stringify({ view: "flat" }));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
    },
  );
  api.activeFindingRetests.mockResolvedValue([]);
  api.findingStats.mockResolvedValue({
    total: 1,
    pending: 0,
    high: 0,
    critical: 1,
    medium: 0,
    low: 0,
    vulnclasses: ["sqli"],
    tasks: [],
  });
  api.findingsPage.mockResolvedValue(samplePage);
  api.exportFindings.mockResolvedValue(undefined);
});

afterEach(() => {
  cleanup();
  localStorage.removeItem("kudeta_finding_list_preferences");
  vi.unstubAllGlobals();
  vi.resetAllMocks();
});

describe("FindingsPage exports", () => {
  it("offers SARIF 2.1.0 in the export dialog and calls api.exportFindings with format=sarif", async () => {
    render(
      <NextIntlClientProvider locale="en" messages={messages} timeZone="UTC">
        <FindingsPage />
      </NextIntlClientProvider>,
    );

    await screen.findByRole("link", { name: "SQL injection in login" });

    fireEvent.click(screen.getByRole("button", { name: "Export" }));

    expect(await screen.findByText("Export findings")).toBeVisible();
    expect(
      screen.getByText("Static Analysis Results Interchange Format for GitHub Code Scanning and CI pipelines."),
    ).toBeVisible();

    const sarifRadio = screen.getByRole("radio", { name: /SARIF 2\.1\.0 \(\.sarif\.json\)/ });
    fireEvent.click(sarifRadio);
    expect(sarifRadio).toBeChecked();

    const dialogExportButtons = screen.getAllByRole("button", { name: "Export" });
    fireEvent.click(dialogExportButtons[dialogExportButtons.length - 1]);

    await waitFor(() => {
      expect(api.exportFindings).toHaveBeenCalledWith({
        format: "sarif",
        scope: "filtered",
        filters: expect.objectContaining({ severity: "all", status: "all", vulnclass: "all", task: "all", query: "" }),
        ids: [],
      });
    });
    expect(toast.success).toHaveBeenCalledWith("Export download started");
  });

  it("offers HTML Executive Report in the export dialog and calls api.exportFindings with format=html", async () => {
    render(
      <NextIntlClientProvider locale="en" messages={messages} timeZone="UTC">
        <FindingsPage />
      </NextIntlClientProvider>,
    );

    await screen.findByRole("link", { name: "SQL injection in login" });

    fireEvent.click(screen.getByRole("button", { name: "Export" }));
    expect(await screen.findByText("Export findings")).toBeVisible();

    const htmlRadio = screen.getByRole("radio", { name: /HTML Executive Report \(\.html\)/ });
    fireEvent.click(htmlRadio);
    expect(htmlRadio).toBeChecked();

    const dialogExportButtons = screen.getAllByRole("button", { name: "Export" });
    fireEvent.click(dialogExportButtons[dialogExportButtons.length - 1]);

    await waitFor(() => {
      expect(api.exportFindings).toHaveBeenCalledWith({
        format: "html",
        scope: "filtered",
        filters: expect.objectContaining({ severity: "all", status: "all", vulnclass: "all", task: "all", query: "" }),
        ids: [],
      });
    });
    expect(toast.success).toHaveBeenCalledWith("Export download started");
  });
});
