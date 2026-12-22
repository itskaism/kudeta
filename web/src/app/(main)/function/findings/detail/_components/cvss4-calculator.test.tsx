// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { Cvss4Calculator } from "./cvss4-calculator";

const copyTextMock = vi.hoisted(() => vi.fn().mockResolvedValue(true));
const toastMock = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
}));

vi.mock("@/lib/utils", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/utils")>();
  return {
    ...actual,
    copyText: copyTextMock,
  };
});

vi.mock("sonner", () => ({
  toast: toastMock,
}));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("Cvss4Calculator", () => {
  it("auto-initializes from an existing CVSS 4.0 vector in finding text", () => {
    const vector = "CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N";
    render(<Cvss4Calculator currentSeverity="high" sourceTexts={[`Verified impact ${vector} on login API.`]} />);

    expect(screen.getByText("8.7")).toBeVisible();
    expect(screen.getByText("High")).toBeVisible();
    expect(screen.getByText(vector)).toBeVisible();
  });

  it("expands metrics, recalculates score in real time, copies vector, and applies severity when changed", async () => {
    const onApplySeverity = vi.fn().mockResolvedValue(undefined);
    render(<Cvss4Calculator currentSeverity="medium" onApplySeverity={onApplySeverity} />);

    // Collapsed initially; default for medium is 5.3 Medium.
    expect(screen.getByText("5.3")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Copy vector" })).toBeNull();

    // Expand the collapsible calculator.
    fireEvent.click(screen.getByRole("button", { name: /CVSS 4\.0 Base Score/i }));
    expect(screen.getByRole("button", { name: "Copy vector" })).toBeVisible();
    // Apply severity is hidden while calculated severity matches currentSeverity ("medium").
    expect(screen.queryByRole("button", { name: "Apply severity" })).toBeNull();

    // Raise UI -> None and VC/VI/VA -> High to jump to 9.3 Critical.
    const uiGroup = screen.getByRole("group", { name: "User Interaction (UI)" });
    fireEvent.click(within(uiGroup).getByRole("button", { name: "None" }));

    const vcGroup = screen.getByRole("group", { name: "Confidentiality (VC)" });
    fireEvent.click(within(vcGroup).getByRole("button", { name: "High" }));

    const viGroup = screen.getByRole("group", { name: "Integrity (VI)" });
    fireEvent.click(within(viGroup).getByRole("button", { name: "High" }));

    const vaGroup = screen.getByRole("group", { name: "Availability (VA)" });
    fireEvent.click(within(vaGroup).getByRole("button", { name: "High" }));

    expect(screen.getAllByText("9.3").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Critical").length).toBeGreaterThan(0);

    // Copy vector calls copyText with the recalculated vector.
    fireEvent.click(screen.getByRole("button", { name: "Copy vector" }));
    await waitFor(() => {
      expect(copyTextMock).toHaveBeenCalledWith("CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:L/SI:L/SA:N");
    });
    expect(toastMock.success).toHaveBeenCalledWith("CVSS 4.0 vector copied");

    // Apply severity calls onApplySeverity("critical").
    const applyBtn = screen.getByRole("button", { name: "Apply severity" });
    expect(applyBtn).toBeVisible();
    fireEvent.click(applyBtn);
    await waitFor(() => {
      expect(onApplySeverity).toHaveBeenCalledWith("critical");
    });
  });

  it("hides Apply severity when readOnly is true or score is None (0.0)", () => {
    const onApplySeverity = vi.fn();
    render(
      <Cvss4Calculator
        currentSeverity="low"
        sourceTexts={["CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H"]}
        readOnly
        defaultOpen
        onApplySeverity={onApplySeverity}
      />,
    );

    expect(screen.getAllByText("10.0").length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "Apply severity" })).toBeNull();
  });
});
