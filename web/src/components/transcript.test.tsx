// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { api } from "@/lib/api";
import type { Activity, SpilledArtifactSlice } from "@/lib/types";

import { Transcript } from "./transcript";

vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const call: Activity = {
  seq: 1,
  worker: "main",
  ts: "2026-01-01T00:00:00Z",
  kind: "tool_use",
  tool: "Bash",
  tool_use_id: "call-1",
  summary: "Bash pwd",
};
const result: Activity = { ...call, seq: 2, kind: "tool_result", summary: "Output" };

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("transcript details", () => {
  it("retries only the failed part of an expanded call and reuses successful details after reopening", async () => {
    const load = vi
      .fn<(seq: number) => Promise<string>>()
      .mockResolvedValueOnce('{"command":"pwd -P"}')
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce("/workspace");
    const { rerender } = render(<Transcript activity={[call]} fetchDetail={load} live />);
    const toggle = screen.getByRole("button", { name: /Bash/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(load).not.toHaveBeenCalled();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByText(/pwd -P/)).toBeVisible();
    rerender(<Transcript activity={[call, result]} fetchDetail={load} />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load details");
    expect(screen.getByText(/pwd -P/)).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/\/workspace/)).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    fireEvent.click(toggle);
    expect(screen.queryByText(/\/workspace/)).toBeNull();
    fireEvent.click(toggle);
    expect(await screen.findByText(/\/workspace/)).toBeVisible();
    expect(load.mock.calls).toEqual([[1], [2], [2]]);
  });

  it("never shares a cached or late detail across task and conversation owners with the same sequence", async () => {
    const late = Promise.withResolvers<string>();
    const load = vi
      .fn<(seq: number) => Promise<string>>()
      .mockResolvedValueOnce("task detail")
      .mockReturnValueOnce(late.promise)
      .mockResolvedValueOnce("current conversation");
    const { rerender } = render(<Transcript taskId="1" activity={[call]} fetchDetail={load} />);
    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    expect(await screen.findByText(/task detail/)).toBeVisible();
    rerender(<Transcript conversationId={1} activity={[call]} fetchDetail={load} />);
    expect(screen.queryByText(/task detail/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    rerender(<Transcript conversationId={2} activity={[call]} fetchDetail={load} />);
    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    expect(await screen.findByText(/current conversation/)).toBeVisible();
    await act(async () => late.resolve("previous conversation"));
    expect(screen.queryByText(/previous conversation/)).toBeNull();
    expect(screen.getByText(/current conversation/)).toBeVisible();
  });

  it("does not cache a failed note as its summary or retry it on unrelated activity", async () => {
    const note: Activity = { ...call, kind: "thinking", summary: "Short note" };
    const load = vi.fn().mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce("Complete note");
    const { rerender } = render(<Transcript activity={[note]} fetchDetail={load} />);
    const toggle = screen.getByRole("button", { name: /Short note/ });
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByRole("alert")).toBeVisible();
    rerender(<Transcript activity={[note, { ...call, seq: 3 }]} fetchDetail={load} />);
    expect(load).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/Complete note/)).toBeVisible();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps a visible answer summary while its full text is unavailable", async () => {
    const answer: Activity = { ...call, kind: "result", summary: "Short answer" };
    const load = vi.fn().mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce("Complete answer");
    render(<Transcript activity={[answer]} fetchDetail={load} />);
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(screen.getByText("Short answer")).toBeVisible();
    fireEvent.click(retry);
    expect(await screen.findByText("Complete answer")).toBeVisible();
    expect(screen.queryByText("Short answer")).toBeNull();
  });
});

describe("tool receipts", () => {
  it("shows the workspace artifact and original size without changing a failed receipt", async () => {
    const path = ".kudeta-artifacts/0001-bash-12345678.log";
    const output = [
      "preview",
      `…[truncated: shaped preview of 63000000 bytes / 98765 lines; full output saved to ${path} (sha256:1234567890abcdef, artifact capped at 50 MiB) — inspect slices via Read(offset/limit) or Grep]`,
      "[END UNTRUSTED EXTERNAL CONTENT]",
    ].join("\n");
    render(
      <Transcript
        activity={[call, { ...result, is_error: true }]}
        fetchDetail={async (seq) => (seq === call.seq ? "pwd" : output)}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /Bash pwd Failed/ }));
    expect(await screen.findByText("Spilled artifact")).toBeVisible();
    expect(screen.getByText(path)).toBeVisible();
    expect(screen.getByText("63000000 bytes / 98765 lines")).toBeVisible();
    expect(screen.getByText("sha256:1234567890abcdef")).toBeVisible();
    expect(screen.getByText("Artifact capped at 50 MiB")).toBeVisible();
    expect(screen.getByRole("button", { name: /Bash pwd Failed/ })).toHaveAttribute("aria-expanded", "true");
  });

  it("shows an inline artifact without inventing a missing digest", async () => {
    const detail =
      "…[truncated: shaped preview of 32000 bytes / 98 lines; full output saved to .kudeta-artifacts/output.log — inspect slices via Read(offset/limit) or Grep]";
    render(<Transcript activity={[call, { ...result, detail }]} fetchDetail={async () => "pwd"} />);
    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    expect(await screen.findByText("Spilled artifact")).toBeVisible();
    expect(screen.getByText(".kudeta-artifacts/output.log")).toBeVisible();
    expect(screen.queryByText(/sha256:/)).toBeNull();
  });

  it.each([
    "/workspace",
    "…[truncated: shaped preview of 42500 bytes / 86 lines; full output saved to .kudeta-artifacts/../other.log (sha256:1234567890abcdef) — inspect slices via Read(offset/limit) or Grep]",
  ])("keeps ordinary output or an invalid artifact path as plain text: %s", async (output) => {
    render(<Transcript activity={[call, result]} fetchDetail={async (seq) => (seq === call.seq ? "pwd" : output)} />);
    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    expect(await screen.findByText(`[Output] ${output}`)).toBeVisible();
    expect(screen.queryByText("Spilled artifact")).toBeNull();
  });

  it("distinguishes active, stopped, received and failed calls without claiming verification", () => {
    const { rerender } = render(<Transcript activity={[call]} live />);
    expect(screen.getByRole("button", { name: /Bash/ })).toHaveTextContent("Running…");
    rerender(<Transcript activity={[call]} live={false} />);
    expect(screen.getByRole("button", { name: /Bash/ })).toHaveTextContent("No result recorded");
    rerender(<Transcript activity={[call, result]} />);
    expect(screen.getByRole("button", { name: /Bash/ })).toHaveAccessibleName("Bash pwd Result received");
    rerender(<Transcript activity={[call, { ...result, is_error: true }]} />);
    expect(screen.getByRole("button", { name: /Bash/ })).toHaveTextContent("Failed");
  });

  it("does not revive an interrupted call when another round starts", () => {
    const round: Activity = { ...call, seq: 2, kind: "round", summary: "Next round" };
    const next = { ...call, seq: 3, tool_use_id: "call-2", summary: "Bash date" };
    render(<Transcript activity={[call, round, next]} live />);
    expect(screen.getByRole("button", { name: /pwd/ })).toHaveTextContent("No result recorded");
    expect(screen.getByRole("button", { name: /date/ })).toHaveTextContent("Running…");
  });
});

describe("spilled artifact inspection and image attachments", () => {
  it("opens ArtifactViewerSheet when Inspect output is clicked for a valid spilled artifact", async () => {
    const slice: SpilledArtifactSlice = {
      name: "0001-bash-12345678.log",
      path: ".kudeta-artifacts/0001-bash-12345678.log",
      size_bytes: 32768,
      sha256: "1234567890abcdef1111111111111111",
      offset: 0,
      next_offset: 16384,
      has_more: true,
      content: "full spilled log payload",
    };
    const readSpy = vi.spyOn(api, "readTaskArtifact").mockResolvedValueOnce(slice);

    const output = [
      "preview",
      "…[truncated: shaped preview of 32768 bytes / 420 lines; full output saved to .kudeta-artifacts/0001-bash-12345678.log (sha256:1234567890abcdef) — inspect slices via Read(offset/limit) or Grep]",
    ].join("\n");

    render(
      <Transcript
        taskId="55"
        activity={[call, result]}
        fetchDetail={async (seq) => (seq === call.seq ? "pwd" : output)}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    const inspectButton = await screen.findByRole("button", { name: /Inspect output/i });
    fireEvent.click(inspectButton);

    expect(await screen.findByText("full spilled log payload")).toBeVisible();
    expect(readSpy).toHaveBeenCalledWith("55", "0001-bash-12345678.log", 0, 16384, expect.any(AbortSignal));
  });

  it("keeps invalid artifact paths as plain text without an Inspect output button even when taskId is set", async () => {
    const output =
      "…[truncated: shaped preview of 42500 bytes / 86 lines; full output saved to .kudeta-artifacts/../other.log (sha256:1234567890abcdef) — inspect slices via Read(offset/limit) or Grep]";
    render(
      <Transcript
        taskId="55"
        activity={[call, result]}
        fetchDetail={async (seq) => (seq === call.seq ? "pwd" : output)}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /Bash/ }));
    expect(await screen.findByText(`[Output] ${output}`)).toBeVisible();
    expect(screen.queryByRole("button", { name: /Inspect output/i })).toBeNull();
  });

  it("loads raster image thumbnails via fetchChatAttachment, opens lightbox, revokes URL on unmount, and falls back on error", async () => {
    const createUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:thumb-1");
    const revokeUrl = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
    const fetchSpy = vi
      .spyOn(api, "fetchChatAttachment")
      .mockResolvedValueOnce(new Blob(["png-bytes"], { type: "image/png" }))
      .mockRejectedValueOnce(new Error("not found"));

    const userStep: Activity = {
      seq: 10,
      worker: "main",
      ts: "2026-01-01T00:00:00Z",
      kind: "user",
      summary: "Uploaded evidence",
      detail: JSON.stringify({
        text: "Check screenshots",
        attachments: [
          { name: "ok.png", path: "uploads/ok.png", size: 2048 },
          { name: "broken.jpg", path: "uploads/broken.jpg", size: 1024 },
          { name: "vector.svg", path: "uploads/vector.svg", size: 512 },
        ],
      }),
    };

    const { unmount } = render(
      <Transcript
        taskId="55"
        attachmentScope={{ scope: "task", id: "55" }}
        activity={[userStep]}
        fetchDetail={async () => userStep.detail ?? ""}
      />,
    );

    const thumbImg = await screen.findByAltText("Uploaded image attachment ok.png");
    expect(thumbImg).toHaveAttribute("src", "blob:thumb-1");
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(fetchSpy).toHaveBeenNthCalledWith(1, "task", "55", "uploads/ok.png", expect.any(AbortSignal));
    expect(fetchSpy).toHaveBeenNthCalledWith(2, "task", "55", "uploads/broken.jpg", expect.any(AbortSignal));
    expect(screen.getByText("vector.svg")).toBeVisible();
    expect(await screen.findByText("broken.jpg")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Open full preview of ok.png" }));
    expect(await screen.findByAltText("Full preview of ok.png")).toBeVisible();

    unmount();
    expect(createUrl).toHaveBeenCalledTimes(1);
    expect(revokeUrl).toHaveBeenCalledWith("blob:thumb-1");
  });
});

describe("shared intersection observer", () => {
  it("shares a single IntersectionObserver across many rows in one scroll viewport and cleans up on unmount", async () => {
    const created: {
      callback: IntersectionObserverCallback;
      root: Element | Document | null | undefined;
      rootMargin: string | undefined;
      observed: Set<Element>;
      unobserve: ReturnType<typeof vi.fn<(el: Element) => void>>;
      disconnect: ReturnType<typeof vi.fn<() => void>>;
    }[] = [];

    class MockIntersectionObserver implements IntersectionObserver {
      readonly root: Element | Document | null;
      readonly rootMargin: string;
      readonly thresholds: readonly number[] = [0];
      private readonly record: (typeof created)[number];

      constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        this.root = options?.root ?? null;
        this.rootMargin = options?.rootMargin ?? "0px";
        this.record = {
          callback,
          root: this.root,
          rootMargin: this.rootMargin,
          observed: new Set(),
          unobserve: vi.fn((el: Element) => {
            this.record.observed.delete(el);
          }),
          disconnect: vi.fn(() => {
            this.record.observed.clear();
          }),
        };
        created.push(this.record);
      }

      observe(target: Element) {
        this.record.observed.add(target);
      }

      unobserve(target: Element) {
        this.record.unobserve(target);
      }

      disconnect() {
        this.record.disconnect();
      }

      takeRecords(): IntersectionObserverEntry[] {
        return [];
      }
    }

    vi.stubGlobal("IntersectionObserver", MockIntersectionObserver);

    try {
      const steps: Activity[] = Array.from({ length: 12 }, (_, index) => ({
        seq: index + 1,
        worker: "main",
        ts: "2026-01-01T00:00:00Z",
        kind: index % 2 === 0 ? "user" : "result",
        summary: `Summary ${index + 1}`,
      }));
      const load = vi.fn(async (seq: number) => `Full detail ${seq}`);

      const { unmount } = render(
        <div data-slot="scroll-area-viewport">
          <Transcript activity={steps} fetchDetail={load} />
        </div>,
      );

      expect(created).toHaveLength(1);
      expect(created[0].observed.size).toBe(12);
      expect(load).not.toHaveBeenCalled();

      const targets = [...created[0].observed];
      const secondRow = targets[1];
      await act(async () => {
        created[0].callback(
          [{ isIntersecting: true, target: secondRow } as IntersectionObserverEntry],
          {} as IntersectionObserver,
        );
      });

      expect(await screen.findByText("Full detail 2")).toBeVisible();
      expect(load).toHaveBeenCalledTimes(1);
      expect(load).toHaveBeenCalledWith(2);
      expect(created[0].unobserve).toHaveBeenCalledWith(secondRow);
      expect(created[0].disconnect).not.toHaveBeenCalled();

      unmount();
      expect(created[0].disconnect).toHaveBeenCalledTimes(1);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

describe("transcript list virtualization", () => {
  function makeLongActivity(count: number): Activity[] {
    return Array.from({ length: count }, (_, index) => ({
      seq: index + 1,
      worker: "main",
      ts: "2026-01-01T00:00:00Z",
      kind: "tool_use" as const,
      tool: "Bash",
      tool_use_id: `call-${index + 1}`,
      summary: `Bash step-${index + 1}`,
    }));
  }

  it("falls back to direct rendering for 80+ blocks when the scroll viewport has zero measured height", () => {
    const steps = makeLongActivity(85);
    const { container } = render(
      <div data-slot="scroll-area-viewport">
        <Transcript activity={steps} fetchDetail={async (seq) => `detail-${seq}`} />
      </div>,
    );

    expect(container.querySelector('[data-virtualized="true"]')).toBeNull();
    expect(screen.getAllByRole("button", { name: /Bash step-/ })).toHaveLength(85);
    expect(screen.getByRole("button", { name: /Bash step-85/ })).toBeVisible();
  });

  it("virtualizes 80+ blocks inside a sized scroll viewport, updates on scroll, and preserves tool expansion", async () => {
    const steps = makeLongActivity(90);
    const load = vi.fn(async (seq: number) => `{"command":"echo step-${seq}"}`);
    const scrollToSpy = vi.fn();

    const viewport = document.createElement("div");
    viewport.setAttribute("data-slot", "scroll-area-viewport");
    Object.defineProperty(viewport, "clientHeight", { configurable: true, value: 360 });
    Object.defineProperty(viewport, "clientWidth", { configurable: true, value: 800 });
    viewport.scrollTo = scrollToSpy;
    document.body.appendChild(viewport);

    try {
      const { container } = render(<Transcript activity={steps} fetchDetail={load} />, { container: viewport });

      const virtualRoot = container.querySelector('[data-virtualized="true"]');
      expect(virtualRoot).not.toBeNull();

      const renderedInitially = screen.getAllByRole("button", { name: /Bash step-/ });
      expect(renderedInitially.length).toBeGreaterThan(0);
      expect(renderedInitially.length).toBeLessThan(90);
      expect(screen.getByRole("button", { name: /Bash step-1 / })).toBeVisible();
      expect(screen.queryByRole("button", { name: /Bash step-90 / })).toBeNull();

      // Expanding a virtualized tool row still loads its detail cleanly.
      fireEvent.click(screen.getByRole("button", { name: /Bash step-1 / }));
      expect(await screen.findByText(/echo step-1/)).toBeVisible();

      // Scrolling down mounts later rows and unmounts early ones.
      Object.defineProperty(viewport, "scrollTop", { configurable: true, writable: true, value: 2800 });
      fireEvent.scroll(viewport);

      expect(await screen.findByRole("button", { name: /Bash step-90 / })).toBeVisible();
      expect(screen.queryByRole("button", { name: /Bash step-1 / })).toBeNull();
    } finally {
      viewport.remove();
    }
  });

  it("persists expanded tool and message block state when scrolled out of the virtualizer window and back", async () => {
    const steps: Activity[] = [
      {
        seq: 1,
        worker: "main",
        ts: "2026-01-01T00:00:00Z",
        kind: "tool_use",
        tool: "Bash",
        tool_use_id: "call-1",
        summary: "Bash step-1",
      },
      {
        seq: 2,
        worker: "main",
        ts: "2026-01-01T00:00:00Z",
        kind: "thinking",
        summary: "Note step-2",
      },
      ...Array.from({ length: 88 }, (_, index) => ({
        seq: index + 3,
        worker: "main",
        ts: "2026-01-01T00:00:00Z",
        kind: "tool_use" as const,
        tool: "Bash",
        tool_use_id: `call-${index + 3}`,
        summary: `Bash step-${index + 3}`,
      })),
    ];
    const load = vi.fn(async (seq: number) =>
      seq === 2 ? "Expanded note detail 2" : `{"command":"echo step-${seq}"}`,
    );

    const viewport = document.createElement("div");
    viewport.setAttribute("data-slot", "scroll-area-viewport");
    Object.defineProperty(viewport, "clientHeight", { configurable: true, value: 360 });
    Object.defineProperty(viewport, "clientWidth", { configurable: true, value: 800 });
    viewport.scrollTo = vi.fn();
    document.body.appendChild(viewport);

    try {
      const { rerender } = render(<Transcript activity={steps} fetchDetail={load} />, { container: viewport });

      const toolToggle = screen.getByRole("button", { name: /Bash step-1 / });
      const msgToggle = screen.getByRole("button", { name: /Note step-2/ });
      fireEvent.click(toolToggle);
      fireEvent.click(msgToggle);

      expect(toolToggle).toHaveAttribute("aria-expanded", "true");
      expect(msgToggle).toHaveAttribute("aria-expanded", "true");
      expect(await screen.findByText(/echo step-1/)).toBeVisible();
      expect(await screen.findByText(/Expanded note detail 2/)).toBeVisible();

      // Scroll past overscan so both expanded blocks unmount from the DOM.
      Object.defineProperty(viewport, "scrollTop", { configurable: true, writable: true, value: 2800 });
      fireEvent.scroll(viewport);

      expect(await screen.findByRole("button", { name: /Bash step-90 / })).toBeVisible();
      expect(screen.queryByRole("button", { name: /Bash step-1 / })).toBeNull();
      expect(screen.queryByRole("button", { name: /Note step-2/ })).toBeNull();

      // Scroll back to the top: both blocks remount expanded without re-fetching cached details.
      Object.defineProperty(viewport, "scrollTop", { configurable: true, writable: true, value: 0 });
      fireEvent.scroll(viewport);

      const remountedTool = await screen.findByRole("button", { name: /Bash step-1 / });
      const remountedMsg = await screen.findByRole("button", { name: /Note step-2/ });
      expect(remountedTool).toHaveAttribute("aria-expanded", "true");
      expect(remountedMsg).toHaveAttribute("aria-expanded", "true");
      expect(await screen.findByText(/echo step-1/)).toBeVisible();
      expect(await screen.findByText(/Expanded note detail 2/)).toBeVisible();
      expect(load).toHaveBeenCalledTimes(2);

      // Shrinking the list while virtualized remains safe (guarded getItemKey).
      rerender(<Transcript activity={steps.slice(0, 65)} fetchDetail={load} />);
      expect(screen.getByRole("button", { name: /Bash step-1 / })).toHaveAttribute("aria-expanded", "true");
    } finally {
      viewport.remove();
    }
  });
});

describe("live tool progress streaming", () => {
  it("renders live stdout tail for an in-flight tool_use, updates on new progress, ignores orphans, and hides once tool_result arrives", async () => {
    const progressFirst: Activity = {
      seq: 0,
      worker: "main",
      ts: "2026-01-01T00:00:01Z",
      kind: "progress",
      tool: "Bash",
      tool_use_id: "call-1",
      summary: "scanning ports",
      detail: "PORT   STATE SERVICE\n80/tcp open  http",
    };
    const orphanProgress: Activity = {
      seq: 0,
      worker: "main",
      ts: "2026-01-01T00:00:01Z",
      kind: "progress",
      tool: "Bash",
      tool_use_id: "unknown-call",
      summary: "orphan line",
      detail: "should never appear",
    };
    const progressUpdated: Activity = {
      ...progressFirst,
      detail: "PORT    STATE SERVICE\n80/tcp  open  http\n443/tcp open  https",
    };

    const load = vi.fn(async (seq: number) =>
      seq === call.seq ? '{"command":"nmap target"}' : "final durable output",
    );
    const { rerender } = render(
      <Transcript activity={[call, progressFirst, orphanProgress]} fetchDetail={load} live />,
    );

    const liveRegion = screen.getByRole("region", { name: "Live output for Bash" });
    expect(liveRegion).toBeVisible();
    expect(liveRegion).toHaveTextContent("Live output");
    expect(liveRegion).toHaveTextContent("80/tcp open http");
    expect(screen.queryByText("should never appear")).toBeNull();
    expect(screen.queryByText("orphan line")).toBeNull();

    const pre = liveRegion.querySelector("pre");
    expect(pre).not.toBeNull();
    let simulatedScrollHeight = 480;
    Object.defineProperty(pre as HTMLPreElement, "scrollHeight", {
      configurable: true,
      get: () => simulatedScrollHeight,
    });
    (pre as HTMLPreElement).scrollTop = 0;

    rerender(<Transcript activity={[call, progressUpdated]} fetchDetail={load} live />);
    expect(screen.getByRole("region", { name: "Live output for Bash" })).toHaveTextContent("443/tcp open https");
    expect((pre as HTMLPreElement).scrollTop).toBe(480);

    simulatedScrollHeight = 720;
    rerender(
      <Transcript
        activity={[call, { ...progressUpdated, detail: `${progressUpdated.detail}\n8080/tcp open http-proxy` }]}
        fetchDetail={load}
        live
      />,
    );
    expect((pre as HTMLPreElement).scrollTop).toBe(720);

    rerender(<Transcript activity={[call, progressUpdated, result]} fetchDetail={load} live />);
    expect(screen.queryByRole("region", { name: "Live output for Bash" })).toBeNull();
    expect(screen.queryByText("Live output")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /Bash pwd Result received/ }));
    expect(await screen.findByText(/final durable output/)).toBeVisible();
  });
});
