// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AuditSnapshotCard } from "./audit-snapshot-card";

const { auditEvents, exportConfigSnapshot, importConfigSnapshot } = vi.hoisted(() => ({
  auditEvents: vi.fn(),
  exportConfigSnapshot: vi.fn(),
  importConfigSnapshot: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: { auditEvents, exportConfigSnapshot, importConfigSnapshot },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

describe("AuditSnapshotCard", () => {
  it("loads and renders administrative audit events and supports action filter", async () => {
    auditEvents.mockResolvedValueOnce({
      total: 1,
      items: [
        {
          id: 7,
          created_at: "2026-12-23T01:00:00Z",
          actor: "admin",
          action: "emergency_stop.activated",
          resource_type: "system",
          resource_id: "global",
        },
      ],
    });
    render(<AuditSnapshotCard />);

    expect(await screen.findByText("emergency_stop.activated")).toBeVisible();
    expect(screen.getByText("system:global")).toBeVisible();

    auditEvents.mockResolvedValueOnce({ total: 0, items: [] });
    const filter = screen.getByLabelText(/filter audit events/i);
    fireEvent.change(filter, { target: { value: "llm_profile" } });
    fireEvent.click(screen.getByRole("button", { name: /refresh/i }));
    await waitFor(() => expect(auditEvents).toHaveBeenLastCalledWith({ action: "llm_profile", limit: 25 }));
  });
});
