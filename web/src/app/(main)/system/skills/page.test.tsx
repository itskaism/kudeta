// SPDX-License-Identifier: AGPL-3.0-or-later
import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import SkillsPage from "./page";

const { read, write, visibility } = vi.hoisted(() => ({ read: vi.fn(), write: vi.fn(), visibility: vi.fn() }));
vi.mock("@/lib/api", () => ({
  api: {
    skills: async () =>
      ["first", "second"].map((name) => ({ name, files: ["a.txt", "b.txt"], calls: 0, tasks: 0, usage_agents: [] })),
    mcpServers: async () => [],
    agents: async () => [],
    missingSkills: async () => [],
    skillUsage: async () => [],
    skillVisibility: visibility,
    readSkillFile: read,
    writeSkillFile: write,
  },
}));

class TestObserver {
  observe = vi.fn();
  unobserve = vi.fn();
  disconnect = vi.fn();
}

function click(name: string) {
  fireEvent.click(screen.getByRole("button", { name }));
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

beforeEach(async () => {
  vi.stubGlobal("ResizeObserver", TestObserver);
  read.mockReset();
  write.mockReset();
  visibility.mockReset().mockResolvedValue([]);
  render(<SkillsPage />);
  const first = await screen.findByRole("button", { name: "first", expanded: false });
  expect(visibility).not.toHaveBeenCalled();
  fireEvent.click(first);
  await waitFor(() => expect(visibility).toHaveBeenCalledWith("first"));
});

describe("Skill file identity", () => {
  it("never replaces B with the late response for A", async () => {
    const late = Promise.withResolvers<string>();
    read.mockReturnValueOnce(late.promise).mockResolvedValueOnce("B");
    click("a.txt");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    click("b.txt");
    const file = await screen.findByLabelText("b.txt");
    await act(async () => late.resolve("A"));
    expect(file).toHaveValue("B");
    fireEvent.change(file, { target: { value: "Updated B" } });
    click("Save");
    await waitFor(() => expect(write).toHaveBeenCalledWith("first", "b.txt", "Updated B"));
  });

  it("preserves edits during save and isolates failed reads after discard", async () => {
    const saving = Promise.withResolvers<void>();
    read.mockResolvedValueOnce("A").mockRejectedValueOnce(new Error("Read failed")).mockResolvedValueOnce("B");
    write.mockReturnValueOnce(saving.promise);
    click("a.txt");
    const file = await screen.findByLabelText("a.txt");
    fireEvent.change(file, { target: { value: "v1" } });
    click("Save");
    fireEvent.change(file, { target: { value: "v2" } });
    await act(async () => saving.resolve());
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled();
    click("b.txt");
    click("Cancel");
    expect(file).toHaveValue("v2");
    click("b.txt");
    click("Discard");
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not read this file");
    expect(screen.queryByDisplayValue("v2")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    click("Retry");
    expect(await screen.findByLabelText("b.txt")).toHaveValue("B");
    expect(write).toHaveBeenCalledTimes(1);
  });
});
