// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { TablePagination } from "./table-pagination";

afterEach(cleanup);

describe("TablePagination", () => {
  it("omits page controls when all rows fit on a single page", () => {
    render(<TablePagination page={1} pageSize={20} total={12} onPageChange={vi.fn()} onPageSizeChange={vi.fn()} />);
    expect(screen.getByText("1-12 / 12 total")).toBeVisible();
    expect(screen.queryByRole("navigation", { name: "pagination" })).not.toBeInTheDocument();
  });

  it("renders zero total cleanly when empty", () => {
    render(<TablePagination page={1} pageSize={20} total={0} onPageChange={vi.fn()} onPageSizeChange={vi.fn()} />);
    expect(screen.getByText("0 total")).toBeVisible();
    expect(screen.queryByRole("navigation", { name: "pagination" })).not.toBeInTheDocument();
  });

  it("renders compact mobile controls with 44px touch targets and sm+ numbered page buttons", () => {
    const onPageChange = vi.fn();
    render(
      <TablePagination page={3} pageSize={10} total={120} onPageChange={onPageChange} onPageSizeChange={vi.fn()} />,
    );

    expect(screen.getByText("21-30 / 120 total")).toBeVisible();

    const prevButton = screen.getByRole("button", { name: "Previous page" });
    const nextButton = screen.getByRole("button", { name: "Next page" });
    expect(prevButton).toHaveClass("min-h-11", "min-w-11");
    expect(nextButton).toHaveClass("min-h-11", "min-w-11");
    expect(prevButton).toHaveTextContent("Previous");
    expect(nextButton).toHaveTextContent("Next");

    const compactIndicator = screen.getByText("Page 3 of 12");
    expect(compactIndicator.closest("li")).toHaveClass("sm:hidden");

    const currentNumber = screen.getByRole("button", { name: "3" });
    expect(currentNumber).toHaveAttribute("aria-current", "page");
    expect(currentNumber.closest("li")).toHaveClass("hidden", "sm:list-item");

    fireEvent.click(prevButton);
    expect(onPageChange).toHaveBeenLastCalledWith(2);

    fireEvent.click(nextButton);
    expect(onPageChange).toHaveBeenLastCalledWith(4);

    fireEvent.click(screen.getByRole("button", { name: "12" }));
    expect(onPageChange).toHaveBeenLastCalledWith(12);
  });

  it("disables boundary buttons and clamps out-of-range page numbers", () => {
    const onPageChange = vi.fn();
    const { rerender } = render(
      <TablePagination page={1} pageSize={10} total={30} onPageChange={onPageChange} onPageSizeChange={vi.fn()} />,
    );
    expect(screen.getByRole("button", { name: "Previous page" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Next page" })).toBeEnabled();

    rerender(
      <TablePagination page={5} pageSize={10} total={30} onPageChange={onPageChange} onPageSizeChange={vi.fn()} />,
    );
    expect(onPageChange).toHaveBeenCalledWith(3);
    expect(screen.getByText("Page 3 of 3")).toBeVisible();
    expect(screen.getByRole("button", { name: "Next page" })).toBeDisabled();
  });
});
