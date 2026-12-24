// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { EmergencyStopBanner, EmergencyStopHeaderButton } from "./emergency-stop-control";

const roleState = vi.hoisted(() => ({ role: "admin" as "admin" | "operator" }));

vi.mock("@/lib/auth", () => ({
  auth: {
    getCurrentUser: () => ({ username: "admin", name: "Admin", role: roleState.role, avatar: "", email: "" }),
  },
}));

afterEach(() => {
  cleanup();
  roleState.role = "admin";
});

describe("EmergencyStop controls", () => {
  it("renders banner with reason and allows admin to lift freeze", () => {
    const onResume = vi.fn();
    render(
      <EmergencyStopBanner
        state={{ active: true, reason: "Scope review", updated_by: "alice" }}
        busy={false}
        onResume={onResume}
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent("Scope review");
    expect(screen.getByRole("alert")).toHaveTextContent("alice");
    fireEvent.click(screen.getByRole("button", { name: /lift freeze/i }));
    expect(onResume).toHaveBeenCalledTimes(1);
  });

  it("shows banner without lift control for non-admin operators", () => {
    roleState.role = "operator";
    render(<EmergencyStopBanner state={{ active: true, reason: "Containment" }} busy={false} onResume={vi.fn()} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Containment");
    expect(screen.queryByRole("button", { name: /lift freeze/i })).not.toBeInTheDocument();
  });

  it("opens confirmation dialog and submits incident reason on activation", async () => {
    const onActivate = vi.fn().mockResolvedValue(true);
    const onResume = vi.fn().mockResolvedValue(true);
    render(
      <EmergencyStopHeaderButton state={{ active: false }} busy={false} onActivate={onActivate} onResume={onResume} />,
    );
    fireEvent.click(screen.getByRole("button", { name: /emergency stop/i }));
    const input = await screen.findByLabelText(/reason/i);
    fireEvent.change(input, { target: { value: "Incident drill" } });
    fireEvent.click(screen.getByRole("button", { name: /activate emergency stop/i }));
    await waitFor(() => expect(onActivate).toHaveBeenCalledWith("Incident drill"));
  });

  it("hides header trigger button for non-admin operators", () => {
    roleState.role = "operator";
    render(
      <EmergencyStopHeaderButton state={{ active: false }} busy={false} onActivate={vi.fn()} onResume={vi.fn()} />,
    );
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });
});
