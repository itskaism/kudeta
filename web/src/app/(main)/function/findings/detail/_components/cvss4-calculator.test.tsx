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

  it("hides Apply severity and Save score when readOnly is true", () => {
    const onApplySeverity = vi.fn();
    const onSaveScoring = vi.fn();
    render(
      <Cvss4Calculator
        currentSeverity="low"
        cvssVector="CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H"
        cvssScore={10.0}
        cweId="CWE-78"
        readOnly
        defaultOpen
        onApplySeverity={onApplySeverity}
        onSaveScoring={onSaveScoring}
      />,
    );

    expect(screen.getAllByText("10.0").length).toBeGreaterThan(0);
    expect(screen.getByText("CWE-78")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Apply severity" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Save score" })).toBeNull();
  });

  it("syncs in-place when persisted vector or report vector reloads without clobbering manual edits", () => {
    const reportVector = "CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N";
    const persistedVector = "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H";

    const { rerender } = render(
      <Cvss4Calculator currentSeverity="medium" sourceTexts={["Initial summary without vector"]} defaultOpen />,
    );
    expect(screen.getAllByText("5.3").length).toBeGreaterThan(0);
    expect(screen.getByText("Estimated from finding severity")).toBeVisible();

    // In-place report reload adds a detected CVSS 4.0 vector -> syncs automatically.
    rerender(<Cvss4Calculator currentSeverity="medium" sourceTexts={[`Report states ${reportVector}`]} defaultOpen />);
    expect(screen.getAllByText("8.7").length).toBeGreaterThan(0);
    expect(screen.getByText("Initialized from finding vector")).toBeVisible();

    // Manual edit must not be clobbered on re-render with the same source text.
    const prGroup = screen.getByRole("group", { name: "Privileges Required (PR)" });
    fireEvent.click(within(prGroup).getByRole("button", { name: "High" }));
    const editedScore = screen.getAllByText("8.6");
    expect(editedScore.length).toBeGreaterThan(0);

    rerender(<Cvss4Calculator currentSeverity="medium" sourceTexts={[`Report states ${reportVector}`]} defaultOpen />);
    expect(screen.getAllByText("8.6").length).toBeGreaterThan(0);

    // Persisted vector and CWE reload updates in-place cleanly.
    rerender(
      <Cvss4Calculator
        currentSeverity="critical"
        cvssVector={persistedVector}
        cvssScore={10.0}
        cweId="CWE-94"
        sourceTexts={[`Report states ${reportVector}`]}
        onSaveScoring={vi.fn()}
        defaultOpen
      />,
    );
    expect(screen.getAllByText("10.0").length).toBeGreaterThan(0);
    expect(screen.getByText("Saved on finding")).toBeVisible();
    expect(screen.getByLabelText("CWE ID")).toHaveValue("CWE-94");
  });

  it("validates CWE ID and persists cvss_vector, cvss_score, and normalized cwe_id via onSaveScoring", async () => {
    const onSaveScoring = vi.fn().mockResolvedValue(undefined);
    render(
      <Cvss4Calculator
        currentSeverity="high"
        cvssVector="CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"
        cvssScore={8.7}
        cweId=""
        onSaveScoring={onSaveScoring}
        defaultOpen
      />,
    );

    const cweField = screen.getByLabelText("CWE ID");
    fireEvent.change(cweField, { target: { value: "invalid-cwe" } });
    fireEvent.click(screen.getByRole("button", { name: "Save score" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Enter a CWE ID like CWE-89, or leave blank.");
    expect(onSaveScoring).not.toHaveBeenCalled();

    fireEvent.change(cweField, { target: { value: "cwe-89" } });
    fireEvent.click(screen.getByRole("button", { name: "Save score" }));

    await waitFor(() => {
      expect(onSaveScoring).toHaveBeenCalledWith({
        cvss_vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
        cvss_score: 8.7,
        cwe_id: "CWE-89",
      });
    });
    expect(cweField).toHaveValue("CWE-89");
  });
});
