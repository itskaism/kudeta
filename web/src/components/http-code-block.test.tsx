// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";

import { TooltipProvider } from "@/components/ui/tooltip";

import { HIGHLIGHT_MAX_BYTES, HIGHLIGHT_MAX_LINES, HttpCodeBlock } from "./http-code-block";

function renderBlock(raw: string) {
  return render(
    <TooltipProvider>
      <HttpCodeBlock raw={raw} />
    </TooltipProvider>,
  );
}

afterEach(() => {
  cleanup();
});

describe("HttpCodeBlock", () => {
  it("highlights small HTTP payloads line-by-line by default", () => {
    const raw = ["HTTP/1.1 200 OK", "Content-Type: application/json", "", '{"ok":true,"count":42}'].join("\r\n");

    const { container } = renderBlock(raw);

    expect(screen.queryByRole("button", { name: "Highlight syntax" })).toBeNull();
    expect(container.querySelector("pre")).toBeNull();
    expect(container.querySelectorAll("[data-line]")).toHaveLength(4);
    expect(screen.getByText("200")).toHaveClass("text-emerald-500");
    expect(screen.getByText("Content-Type")).toHaveClass("text-primary");
    expect(screen.getByText('"ok":')).toHaveClass("text-primary");
    expect(screen.getByText("true")).toHaveClass("text-chart-3");
  });

  it("falls back to a plain pre view when byte size exceeds the threshold and toggles highlighting on and off", () => {
    const body = `{"blob":"${"a".repeat(HIGHLIGHT_MAX_BYTES + 1024)}"}`;
    const raw = `HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n${body}`;
    const expectedBytes = new TextEncoder().encode(raw).length.toLocaleString("en-US");

    const { container } = renderBlock(raw);

    expect(container.querySelector("pre")).toBeInTheDocument();
    expect(container.querySelectorAll("[data-line]")).toHaveLength(0);
    expect(screen.getByText(`Plain view for large message (${expectedBytes} bytes, 4 lines)`)).toBeVisible();

    const highlightButton = screen.getByRole("button", { name: "Highlight syntax" });
    expect(highlightButton).toHaveAttribute("aria-pressed", "false");

    fireEvent.click(highlightButton);

    expect(container.querySelector("pre")).toBeNull();
    expect(container.querySelectorAll("[data-line]")).toHaveLength(4);
    expect(screen.getByText(`Syntax highlighting enabled (${expectedBytes} bytes, 4 lines)`)).toBeVisible();

    const plainButton = screen.getByRole("button", { name: "Use plain view" });
    expect(plainButton).toHaveAttribute("aria-pressed", "true");

    fireEvent.click(plainButton);

    expect(container.querySelector("pre")).toBeInTheDocument();
    expect(container.querySelectorAll("[data-line]")).toHaveLength(0);
    expect(screen.getByRole("button", { name: "Highlight syntax" })).toHaveAttribute("aria-pressed", "false");
  });

  it("falls back to plain view when line count exceeds the threshold and resets when switching messages", () => {
    const lineBody = Array.from({ length: HIGHLIGHT_MAX_LINES + 10 }, (_, idx) => `line-${idx}`).join("\n");
    const firstRaw = `HTTP/1.1 200 OK\nContent-Type: text/plain\n\n${lineBody}`;
    const secondRaw = `HTTP/1.1 200 OK\nContent-Type: text/plain\n\n${lineBody}\nextra`;

    const { container, rerender } = renderBlock(firstRaw);

    expect(container.querySelector("pre")).toBeInTheDocument();
    expect(screen.getByText(/413 lines/)).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Highlight syntax" }));
    expect(container.querySelectorAll("[data-line]")).toHaveLength(HIGHLIGHT_MAX_LINES + 13);

    rerender(
      <TooltipProvider>
        <HttpCodeBlock raw={secondRaw} />
      </TooltipProvider>,
    );

    expect(container.querySelector("pre")).toBeInTheDocument();
    expect(container.querySelectorAll("[data-line]")).toHaveLength(0);
    expect(screen.getByRole("button", { name: "Highlight syntax" })).toBeVisible();
  });
});
