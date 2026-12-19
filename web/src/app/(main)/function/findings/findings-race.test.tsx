// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { NextIntlClientProvider } from "next-intl";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

import type { FindingsPage as Page } from "@/lib/types";

import messages from "../../../../../messages/en.json";
import FindingsPage from "./page";

const api = vi.hoisted(() => ({
  findingsPage: vi.fn(),
  findingStats: vi.fn(),
  activeFindingRetests: vi.fn(),
  findingAssetTree: vi.fn(),
}));
vi.mock("@/lib/api", () => ({ api }));

function result(id: string): Page {
  return {
    page: 1,
    page_size: 20,
    total: 1,
    items: [
      {
        id,
        finding_id: id,
        name: `Finding ${id}`,
        severity: "high",
        status: "pending",
        summary: `Summary ${id}`,
        evidence: "",
        vulnclass: "access",
        ts: "2026-01-01T00:00:00Z",
      },
    ],
  };
}

beforeEach(() => {
  localStorage.setItem("kudeta_finding_list_preferences", JSON.stringify({ view: "asset" }));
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
    total: 2,
    pending: 2,
    high: 2,
    critical: 0,
    medium: 0,
    low: 0,
    vulnclasses: [],
    tasks: [],
  });
  api.findingAssetTree.mockResolvedValue({
    nodes: ["A", "B"].map((key) => ({ key, kind: "company", label: `Asset ${key}`, total: 1, high: 1, critical: 0 })),
    finding_total: 2,
    truncated: false,
  });
});

afterEach(() => {
  cleanup();
  localStorage.removeItem("kudeta_finding_list_preferences");
  vi.unstubAllGlobals();
  vi.resetAllMocks();
});

async function switchWhileLoading() {
  const older = Promise.withResolvers<Page>();
  const newer = Promise.withResolvers<Page>();
  api.findingsPage.mockImplementation(({ assetScope }) => {
    if (assetScope === "A") return older.promise;
    if (assetScope === "B") return newer.promise;
    return Promise.resolve(result("unfiltered"));
  });
  render(
    <NextIntlClientProvider locale="en" messages={messages} timeZone="UTC">
      <FindingsPage />
    </NextIntlClientProvider>,
  );
  await screen.findByRole("link", { name: "Finding unfiltered" });
  fireEvent.click(screen.getByRole("button", { name: "Asset A" }));
  expect(api.findingsPage).toHaveBeenCalledWith(expect.objectContaining({ assetScope: "A" }));
  fireEvent.click(screen.getByRole("button", { name: "Asset B" }));
  expect(api.findingsPage).toHaveBeenCalledWith(expect.objectContaining({ assetScope: "B", page: 1 }));
  expect(screen.queryByRole("link", { name: "Finding unfiltered" })).toBeNull();
  expect(screen.queryByRole("button", { name: /Expand Finding/ })).toBeNull();
  return { older, newer };
}

it("keeps B actionable when A finishes last", async () => {
  const { older, newer } = await switchWhileLoading();
  await act(async () => newer.resolve(result("B")));
  await act(async () => older.resolve(result("A")));
  expect(screen.getByRole("link", { name: "Finding B" })).toBeVisible();
  const expander = screen.getByRole("button", { name: "Expand Finding B" });
  expect(expander).toHaveAttribute("aria-expanded", "false");
  expect(expander.closest("tr")).not.toHaveAttribute("role", "button");
  expect(screen.queryByText("Finding A")).toBeNull();
});

it("never offers A's mutations under a failed B breadcrumb and retries B", async () => {
  const { older, newer } = await switchWhileLoading();
  await act(async () => newer.reject(new Error("offline")));
  await act(async () => older.resolve(result("A")));
  expect(screen.getByText("Could not load findings.")).toBeVisible();
  expect(screen.queryByRole("button", { name: /Expand Finding/ })).toBeNull();
  api.findingsPage.mockResolvedValueOnce(result("B"));
  fireEvent.click(screen.getByRole("button", { name: "Retry loading findings" }));
  expect(api.findingsPage).toHaveBeenLastCalledWith(expect.objectContaining({ assetScope: "B" }));
  expect(await screen.findByRole("link", { name: "Finding B" })).toBeVisible();
});
