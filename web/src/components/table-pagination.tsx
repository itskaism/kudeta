"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useId, useRef } from "react";

import { ChevronLeftIcon, ChevronRightIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Pagination, PaginationContent, PaginationEllipsis, PaginationItem } from "@/components/ui/pagination";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";

interface TablePaginationProps {
  page: number; // 1-based
  pageSize: number;
  total: number; // total after filtering
  onPageChange: (page: number) => void;
  onPageSizeChange: (size: number) => void;
  pageSizeOptions?: number[];
}

type PageWindow = number | "…";

// pageWindows returns visible page numbers and separators around the cursor.
function pageWindows(page: number, totalPages: number): PageWindow[] {
  if (totalPages <= 7) return Array.from({ length: totalPages }, (_, index) => index + 1);
  const pages: PageWindow[] = [1];
  if (page > 3) pages.push("…");
  for (let current = Math.max(2, page - 1); current <= Math.min(totalPages - 1, page + 1); current += 1) {
    pages.push(current);
  }
  if (page < totalPages - 2) pages.push("…");
  pages.push(totalPages);
  return pages;
}

export function TablePagination({
  page,
  pageSize,
  total,
  onPageChange,
  onPageSizeChange,
  pageSizeOptions = [10, 20, 50],
}: TablePaginationProps) {
  const pageSizeLabelId = useId();
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(Math.max(1, page), totalPages);
  const firstRow = total === 0 ? 0 : (safePage - 1) * pageSize + 1;
  const lastRow = Math.min(safePage * pageSize, total);
  const pageChangeRef = useRef(onPageChange);
  pageChangeRef.current = onPageChange;

  useEffect(() => {
    if (page !== safePage) pageChangeRef.current(safePage);
  }, [page, safePage]);

  return (
    <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 border-t px-4 py-2 lg:px-6">
      <div className="flex min-w-0 flex-wrap items-center gap-2 text-muted-foreground text-xs">
        <span id={pageSizeLabelId}>Rows per page</span>
        <Select value={String(pageSize)} onValueChange={(value) => onPageSizeChange(Number(value))}>
          <SelectTrigger aria-labelledby={pageSizeLabelId} size="sm" className="min-h-11 w-16 sm:h-7 sm:min-h-0">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {pageSizeOptions.map((size) => (
              <SelectItem key={size} value={String(size)}>
                {size}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        {total > 0 ? (
          <span className="tabular-nums">
            {firstRow}-{lastRow} / {total} total
          </span>
        ) : (
          <span>0 total</span>
        )}
      </div>

      {totalPages > 1 && (
        <Pagination className="mx-0 w-full justify-between sm:w-auto sm:justify-end">
          <PaginationContent className="w-full justify-between sm:w-auto sm:justify-end">
            <PaginationItem>
              <Button
                variant="ghost"
                size="sm"
                className="min-h-11 min-w-11 gap-1 px-2.5 sm:size-7 sm:min-h-0 sm:min-w-0 sm:px-0"
                disabled={safePage === 1}
                onClick={() => onPageChange(safePage - 1)}
                aria-label="Previous page"
              >
                <ChevronLeftIcon className="size-4" aria-hidden="true" />
                <span className="sm:hidden">Previous</span>
              </Button>
            </PaginationItem>
            <PaginationItem className="sm:hidden">
              <span className="px-2 text-xs text-muted-foreground tabular-nums">
                Page {safePage} of {totalPages}
              </span>
            </PaginationItem>
            {pageWindows(safePage, totalPages).map((entry, index) =>
              entry === "…" ? (
                <PaginationItem key={`ellipsis-${index}`} className="hidden sm:list-item">
                  <PaginationEllipsis />
                </PaginationItem>
              ) : (
                <PaginationItem key={entry} className="hidden sm:list-item">
                  <Button
                    variant={entry === safePage ? "outline" : "ghost"}
                    size="icon-sm"
                    onClick={() => onPageChange(entry)}
                    aria-current={entry === safePage ? "page" : undefined}
                  >
                    {entry}
                  </Button>
                </PaginationItem>
              ),
            )}
            <PaginationItem>
              <Button
                variant="ghost"
                size="sm"
                className="min-h-11 min-w-11 gap-1 px-2.5 sm:size-7 sm:min-h-0 sm:min-w-0 sm:px-0"
                disabled={safePage === totalPages}
                onClick={() => onPageChange(safePage + 1)}
                aria-label="Next page"
              >
                <span className="sm:hidden">Next</span>
                <ChevronRightIcon className="size-4" aria-hidden="true" />
              </Button>
            </PaginationItem>
          </PaginationContent>
        </Pagination>
      )}
    </div>
  );
}
