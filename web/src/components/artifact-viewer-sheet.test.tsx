// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { SpilledArtifactSlice } from "@/lib/types";

import { ArtifactViewerSheet } from "./artifact-viewer-sheet";

const mockApi = vi.hoisted(() => ({
  readTaskArtifact:
    vi.fn<
      (
        taskId: string,
        name: string,
        offset?: number,
        limit?: number,
        signal?: AbortSignal,
      ) => Promise<SpilledArtifactSlice>
    >(),
}));

const mockToast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
}));

vi.mock("@/lib/api", () => ({ api: mockApi }));
vi.mock("sonner", () => ({ toast: mockToast }));

const firstSlice: SpilledArtifactSlice = {
  name: "0001-bash-12345678.log",
  path: ".kudeta-artifacts/0001-bash-12345678.log",
  size_bytes: 65536,
  sha256: "1234567890abcdef9999999999999999",
  offset: 0,
  next_offset: 16384,
  has_more: true,
  content: "first slice line 1\nfirst slice line 2\n",
};

const secondSlice: SpilledArtifactSlice = {
  ...firstSlice,
  offset: 16384,
  next_offset: 65536,
  has_more: false,
  content: "second slice final line\n",
};

beforeEach(() => {
  mockApi.readTaskArtifact.mockReset();
  mockToast.success.mockReset();
  mockToast.error.mockReset();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("ArtifactViewerSheet", () => {
  it("loads the initial slice, paginates with Load more, and copies loaded text", async () => {
    const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    mockApi.readTaskArtifact.mockResolvedValueOnce(firstSlice).mockResolvedValueOnce(secondSlice);

    render(<ArtifactViewerSheet open onOpenChange={vi.fn()} taskId="77" artifactName="0001-bash-12345678.log" />);

    expect(await screen.findByText(/first slice line 1/)).toBeVisible();
    expect(screen.getByText("0001-bash-12345678.log")).toBeVisible();
    expect(screen.getByText("Size: 64 KB")).toBeVisible();
    expect(screen.getByText("sha256:1234567890abcdef")).toBeVisible();
    expect(screen.getByText("Showing 0 to 16 KB of 64 KB")).toBeVisible();
    expect(mockApi.readTaskArtifact).toHaveBeenCalledWith(
      "77",
      "0001-bash-12345678.log",
      0,
      16384,
      expect.any(AbortSignal),
    );

    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(await screen.findByText(/second slice final line/)).toBeVisible();
    expect(screen.getByText(/first slice line 1/)).toBeVisible();
    expect(screen.getByText("Showing 0 to 64 KB of 64 KB")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    expect(mockApi.readTaskArtifact).toHaveBeenNthCalledWith(
      2,
      "77",
      "0001-bash-12345678.log",
      16384,
      16384,
      expect.any(AbortSignal),
    );

    fireEvent.click(screen.getByRole("button", { name: "Copy text" }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith("first slice line 1\nfirst slice line 2\nsecond slice final line\n");
    });
    expect(mockToast.success).toHaveBeenCalledWith("Artifact text copied");
  });

  it("shows an error state and retries loading the artifact", async () => {
    mockApi.readTaskArtifact
      .mockRejectedValueOnce(new Error("Artifact file was removed"))
      .mockResolvedValueOnce(firstSlice);

    render(<ArtifactViewerSheet open onOpenChange={vi.fn()} taskId="77" artifactName="0001-bash-12345678.log" />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Artifact file was removed");
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/first slice line 1/)).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(mockApi.readTaskArtifact).toHaveBeenCalledTimes(2);
  });
});
