// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { LLMRetryPolicy } from "@/lib/types";

import { RetryPolicyPanel } from "./retry";

const apiMock = vi.hoisted(() => ({
  llmRetryPolicy: vi.fn<() => Promise<LLMRetryPolicy>>(),
  saveLLMRetryPolicy: vi.fn<(policy: LLMRetryPolicy) => Promise<LLMRetryPolicy>>(),
}));

vi.mock("@/lib/api", () => ({ api: apiMock }));
vi.mock("sonner", () => ({
  toast: {
    error: vi.fn(),
    success: vi.fn(),
  },
}));

const customPolicy: LLMRetryPolicy = {
  connect: { attempts: 5, interval_ms: 1500 },
  empty: { attempts: 1, interval_ms: 0 },
  stream: { attempts: -1, interval_ms: 0 },
  breaker: { attempts: 4, interval_ms: 60_000 },
  intent: { attempts: 3, interval_ms: 5000 },
};

beforeEach(() => {
  apiMock.llmRetryPolicy.mockReset();
  apiMock.saveLLMRetryPolicy.mockReset();
});

afterEach(() => {
  cleanup();
});

describe("RetryPolicyPanel", () => {
  it("fails closed when loading retry policy fails, disabling Save and offering Retry", async () => {
    apiMock.llmRetryPolicy.mockRejectedValueOnce(new Error("Gateway timeout"));

    render(<RetryPolicyPanel />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load global retry policy");
    expect(alert).toHaveTextContent("Gateway timeout");

    const saveButton = screen.getByRole("button", { name: "Save" });
    expect(saveButton).toBeDisabled();
    expect(screen.getByRole("button", { name: "Reset all to defaults" })).toBeDisabled();
    expect(screen.queryByLabelText("Interval ms")).not.toBeInTheDocument();

    fireEvent.click(saveButton);
    expect(apiMock.saveLLMRetryPolicy).not.toHaveBeenCalled();

    // Retrying recovers into ready state with the loaded settings intact.
    apiMock.llmRetryPolicy.mockResolvedValueOnce(customPolicy);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    const connectAttempts = await screen.findByDisplayValue("5");
    expect(connectAttempts).toHaveAttribute("id", "gl-connect-n");
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled();
  });

  it("loads and saves updated global retry policy when ready", async () => {
    apiMock.llmRetryPolicy.mockResolvedValueOnce(customPolicy);
    apiMock.saveLLMRetryPolicy.mockImplementationOnce(async (next) => next);

    render(<RetryPolicyPanel />);

    const connectAttempts = await screen.findByDisplayValue("5");
    fireEvent.change(connectAttempts, { target: { value: "6" } });

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Save" }));
    });

    expect(apiMock.saveLLMRetryPolicy).toHaveBeenCalledTimes(1);
    expect(apiMock.saveLLMRetryPolicy).toHaveBeenCalledWith({
      ...customPolicy,
      connect: { attempts: 6, interval_ms: 1500 },
    });
  });
});
