// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import { cn } from "@/lib/utils";

import {
  type ComparableHttpResponse,
  computeHeaderDiff,
  computeSideBySideDiff,
  fmtByteDelta,
  fmtBytes,
  MAX_DIFF_LINES,
  statusTone,
} from "./http-utils";

export interface CompareIdentityDiff {
  exchange_a: { id: string; method: string; url: string; status: number; resp_len: number; auth_headers: string[] };
  exchange_b: { id: string; method: string; url: string; status: number; resp_len: number; auth_headers: string[] };
  status_same: boolean;
  body_exact_same: boolean;
  body_len_delta: number;
  similarity: number;
  json_keys: { compared: boolean; shared?: string[]; only_a?: string[]; only_b?: string[] };
  verdict: string;
}

export interface CompareDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  left: ComparableHttpResponse | null;
  right: ComparableHttpResponse | null;
  identityDiff?: CompareIdentityDiff | null;
  loading?: boolean;
  error?: string | null;
  onRetry?: () => void;
}

const MAX_DISPLAY_LINE_CHARS = 4000;

function formatDiffLine(text: string): string {
  if (text.length <= MAX_DISPLAY_LINE_CHARS) return text;
  return `${text.slice(0, MAX_DISPLAY_LINE_CHARS)}... (line clipped)`;
}

function headerKindBadge(kind: "added" | "removed" | "changed") {
  if (kind === "added") {
    return "bg-emerald-100 text-emerald-950 border-emerald-300 dark:bg-emerald-950/70 dark:text-emerald-100 dark:border-emerald-800";
  }
  if (kind === "removed") {
    return "bg-red-100 text-red-950 border-red-300 dark:bg-red-950/70 dark:text-red-100 dark:border-red-800";
  }
  return "bg-amber-100 text-amber-950 border-amber-300 dark:bg-amber-950/70 dark:text-amber-100 dark:border-amber-800";
}

function diffCellSurface(kind: "equal" | "removed" | "added" | undefined, isEmpty: boolean): string {
  if (kind === "removed") return "bg-red-100/80 text-red-950 dark:bg-red-950/60 dark:text-red-100";
  if (kind === "added") return "bg-emerald-100/80 text-emerald-950 dark:bg-emerald-950/60 dark:text-emerald-100";
  if (isEmpty) return "bg-muted/20";
  return "bg-background text-foreground";
}

export function CompareDialog({
  open,
  onOpenChange,
  left,
  right,
  identityDiff = null,
  loading = false,
  error = null,
  onRetry,
}: CompareDialogProps) {
  const [changesOnly, setChangesOnly] = React.useState(false);

  React.useEffect(() => {
    if (!open) setChangesOnly(false);
  }, [open]);

  const headerDiffs = React.useMemo(
    () => (left && right ? computeHeaderDiff(left.headers, right.headers) : []),
    [left, right],
  );

  const bodyDiff = React.useMemo(
    () => (left && right ? computeSideBySideDiff(left.body, right.body, MAX_DIFF_LINES) : null),
    [left, right],
  );

  const visibleRows = React.useMemo(() => {
    if (!bodyDiff) return [];
    if (!changesOnly) return bodyDiff.rows;
    return bodyDiff.rows.filter((row) => row.left?.kind !== "equal" || row.right?.kind !== "equal");
  }, [bodyDiff, changesOnly]);

  const sizeDelta = left && right ? right.bytes - left.bytes : 0;
  const statusChanged = left && right ? left.status !== right.status : false;

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-5xl!">
        <DialogHeader>
          <DialogTitle>Compare HTTP responses</DialogTitle>
          <DialogDescription>
            {left && right
              ? `Comparing ${left.label} against ${right.label}.`
              : "Side-by-side status, header, and body diff."}
          </DialogDescription>
        </DialogHeader>

        {loading ? (
          <div role="status" className="flex items-center justify-center gap-2 py-12 text-muted-foreground text-sm">
            <Spinner />
            Loading HTTP responses...
          </div>
        ) : null}

        {!loading && error ? (
          <div role="alert" className="flex flex-wrap items-center justify-between gap-3 rounded-md border p-4 text-sm">
            <span className="text-destructive">{error}</span>
            {onRetry ? (
              <Button type="button" variant="outline" size="sm" className="min-h-11 sm:min-h-9" onClick={onRetry}>
                Retry
              </Button>
            ) : null}
          </div>
        ) : null}

        {!loading && !error && left && right && bodyDiff ? (
          <div className="flex flex-col gap-4">
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5 rounded-md border bg-muted/20 p-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-semibold text-foreground text-xs">{left.label}</span>
                  <div className="flex items-center gap-2">
                    <Badge variant="secondary" className={cn("font-mono tabular-nums", statusTone(left.status))}>
                      {left.status}
                      {left.statusText ? ` ${left.statusText}` : ""}
                    </Badge>
                    <span className="font-mono text-muted-foreground text-xs tabular-nums">{fmtBytes(left.bytes)}</span>
                    {left.durationMs !== undefined ? (
                      <span className="font-mono text-muted-foreground text-xs tabular-nums">{left.durationMs} ms</span>
                    ) : null}
                  </div>
                </div>
                {left.sublabel ? (
                  <p className="truncate font-mono text-muted-foreground text-xs" title={left.sublabel}>
                    {left.sublabel}
                  </p>
                ) : null}
              </div>

              <div className="flex flex-col gap-1.5 rounded-md border bg-muted/20 p-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-semibold text-foreground text-xs">{right.label}</span>
                  <div className="flex items-center gap-2">
                    <Badge variant="secondary" className={cn("font-mono tabular-nums", statusTone(right.status))}>
                      {right.status}
                      {right.statusText ? ` ${right.statusText}` : ""}
                    </Badge>
                    {statusChanged ? (
                      <Badge variant="outline" className="text-[11px]">
                        Status changed
                      </Badge>
                    ) : null}
                    <span className="font-mono text-muted-foreground text-xs tabular-nums">
                      {fmtBytes(right.bytes)}
                    </span>
                    <span className="font-medium font-mono text-foreground text-xs tabular-nums">
                      ({fmtByteDelta(sizeDelta)})
                    </span>
                    {right.durationMs !== undefined ? (
                      <span className="font-mono text-muted-foreground text-xs tabular-nums">
                        {right.durationMs} ms
                      </span>
                    ) : null}
                  </div>
                </div>
                {right.sublabel ? (
                  <p className="truncate font-mono text-muted-foreground text-xs" title={right.sublabel}>
                    {right.sublabel}
                  </p>
                ) : null}
              </div>
            </div>

            {identityDiff ? (
              <section
                aria-label="Identity differential summary"
                className="flex flex-col gap-2 rounded-md border bg-muted/20 p-3 text-xs"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-semibold text-foreground">Identity differential</span>
                    <Badge variant="outline" className="font-mono text-[11px]">
                      {identityDiff.verdict.replaceAll("_", " ")}
                    </Badge>
                    <span className="font-mono text-muted-foreground tabular-nums">
                      Similarity {Math.round(identityDiff.similarity * 100)}%
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-muted-foreground">
                    <span>
                      Auth A:{" "}
                      <strong className="font-mono text-foreground">
                        {identityDiff.exchange_a.auth_headers?.length
                          ? identityDiff.exchange_a.auth_headers.join(", ")
                          : "none"}
                      </strong>
                    </span>
                    <span>
                      Auth B:{" "}
                      <strong className="font-mono text-foreground">
                        {identityDiff.exchange_b.auth_headers?.length
                          ? identityDiff.exchange_b.auth_headers.join(", ")
                          : "none"}
                      </strong>
                    </span>
                  </div>
                </div>
                {identityDiff.json_keys?.compared ? (
                  <div className="flex flex-wrap gap-x-4 gap-y-1 font-mono text-[11px] text-muted-foreground">
                    <span>shared keys: {identityDiff.json_keys.shared?.length ?? 0}</span>
                    {identityDiff.json_keys.only_a?.length ? (
                      <span className="text-red-700 dark:text-red-300">
                        only A: {identityDiff.json_keys.only_a.join(", ")}
                      </span>
                    ) : null}
                    {identityDiff.json_keys.only_b?.length ? (
                      <span className="text-emerald-800 dark:text-emerald-300">
                        only B: {identityDiff.json_keys.only_b.join(", ")}
                      </span>
                    ) : null}
                  </div>
                ) : null}
              </section>
            ) : null}

            <section aria-label="Changed headers" className="flex flex-col gap-2">
              <h3 className="font-semibold text-foreground text-xs">
                Changed headers (<span className="tabular-nums">{headerDiffs.length}</span>)
              </h3>
              {headerDiffs.length === 0 ? (
                <p className="rounded-md border px-3 py-2 text-muted-foreground text-xs">No header differences.</p>
              ) : (
                <div className="max-h-44 overflow-auto rounded-md border">
                  <table className="w-full text-left text-xs">
                    <thead className="sticky top-0 border-b bg-muted/40">
                      <tr>
                        <th className="w-44 px-3 py-1.5 font-medium">Header</th>
                        <th className="w-24 px-3 py-1.5 font-medium">Change</th>
                        <th className="px-3 py-1.5 font-medium">{left.label}</th>
                        <th className="px-3 py-1.5 font-medium">{right.label}</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y font-mono">
                      {headerDiffs.map((diff) => (
                        <tr key={diff.name}>
                          <td className="break-all px-3 py-1.5 align-top font-semibold">{diff.name}</td>
                          <td className="px-3 py-1.5 align-top">
                            <span
                              className={cn(
                                "inline-flex rounded border px-1.5 py-0.5 font-medium font-sans text-[11px] capitalize",
                                headerKindBadge(diff.kind),
                              )}
                            >
                              {diff.kind}
                            </span>
                          </td>
                          <td className="whitespace-pre-wrap break-all px-3 py-1.5 align-top text-muted-foreground">
                            {diff.before ?? "-"}
                          </td>
                          <td className="whitespace-pre-wrap break-all px-3 py-1.5 align-top text-foreground">
                            {diff.after ?? "-"}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>

            <section aria-label="Response body diff" className="flex flex-col gap-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-3 text-xs">
                  <h3 className="font-semibold text-foreground">Body diff</h3>
                  <span className="font-medium font-mono text-emerald-800 tabular-nums dark:text-emerald-300">
                    +{bodyDiff.addedCount} added
                  </span>
                  <span className="font-medium font-mono text-red-700 tabular-nums dark:text-red-300">
                    -{bodyDiff.removedCount} removed
                  </span>
                </div>
                {bodyDiff.addedCount > 0 || bodyDiff.removedCount > 0 ? (
                  <Button
                    type="button"
                    variant={changesOnly ? "default" : "outline"}
                    size="xs"
                    className="min-h-11 sm:min-h-9"
                    aria-pressed={changesOnly}
                    onClick={() => setChangesOnly((current) => !current)}
                  >
                    Changes only
                  </Button>
                ) : null}
              </div>

              {left.bodyTruncated || right.bodyTruncated ? (
                <p
                  role="note"
                  className="rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-amber-900 text-xs dark:border-amber-400/40 dark:bg-amber-950/40 dark:text-amber-200"
                >
                  {left.bodyTruncated && right.bodyTruncated
                    ? "Both captured response bodies were truncated at the storage preview limit; diff reflects the available prefixes."
                    : `${left.bodyTruncated ? left.label : right.label} response body was truncated at the storage preview limit; diff reflects the available prefix.`}
                </p>
              ) : null}

              {bodyDiff.truncated ? (
                <p className="rounded-md border bg-muted/30 px-3 py-1.5 text-muted-foreground text-xs tabular-nums">
                  Diff bounded to the first {bodyDiff.maxLines} lines per side (A:{" "}
                  {bodyDiff.leftTotalLines.toLocaleString("en-US")} lines, B:{" "}
                  {bodyDiff.rightTotalLines.toLocaleString("en-US")} lines).
                </p>
              ) : null}

              {bodyDiff.addedCount === 0 && bodyDiff.removedCount === 0 ? (
                <p className="rounded-md border px-3 py-4 text-center text-muted-foreground text-xs">
                  {bodyDiff.truncated
                    ? `First ${bodyDiff.maxLines} lines match; remaining lines omitted from diff.`
                    : "Response bodies are identical."}
                </p>
              ) : (
                <div className="max-h-[42vh] overflow-auto rounded-md border font-mono text-xs">
                  <div className="sticky top-0 z-10 grid grid-cols-1 border-b bg-muted/60 font-medium font-sans text-xs md:grid-cols-2">
                    <div className="truncate border-b px-3 py-1.5 md:border-r md:border-b-0">{left.label}</div>
                    <div className="truncate px-3 py-1.5">{right.label}</div>
                  </div>
                  <div className="divide-y divide-border/50">
                    {visibleRows.map((row, index) => (
                      <div
                        // biome-ignore lint/suspicious/noArrayIndexKey: diff rows are positional snapshots.
                        key={index}
                        className="grid grid-cols-1 md:grid-cols-2"
                      >
                        <div
                          data-diff-side="left"
                          data-diff-kind={row.left?.kind ?? "empty"}
                          className={cn(
                            "grid min-w-0 grid-cols-[2.5rem_1.25rem_minmax(0,1fr)] border-b leading-relaxed md:border-r md:border-b-0",
                            diffCellSurface(row.left?.kind, row.left === null),
                          )}
                        >
                          <span className="select-none border-r px-1.5 py-0.5 text-right text-muted-foreground tabular-nums">
                            {row.left ? row.left.lineNumber : ""}
                          </span>
                          <span
                            aria-hidden="true"
                            className={cn(
                              "select-none py-0.5 text-center font-semibold",
                              row.left?.kind === "removed" && "text-red-800 dark:text-red-300",
                            )}
                          >
                            {row.left?.kind === "removed" ? "-" : ""}
                          </span>
                          <span className="min-w-0 whitespace-pre-wrap break-all px-1.5 py-0.5">
                            {row.left ? formatDiffLine(row.left.text) : ""}
                          </span>
                        </div>

                        <div
                          data-diff-side="right"
                          data-diff-kind={row.right?.kind ?? "empty"}
                          className={cn(
                            "grid min-w-0 grid-cols-[2.5rem_1.25rem_minmax(0,1fr)] leading-relaxed",
                            diffCellSurface(row.right?.kind, row.right === null),
                          )}
                        >
                          <span className="select-none border-r px-1.5 py-0.5 text-right text-muted-foreground tabular-nums">
                            {row.right ? row.right.lineNumber : ""}
                          </span>
                          <span
                            aria-hidden="true"
                            className={cn(
                              "select-none py-0.5 text-center font-semibold",
                              row.right?.kind === "added" && "text-emerald-800 dark:text-emerald-300",
                            )}
                          >
                            {row.right?.kind === "added" ? "+" : ""}
                          </span>
                          <span className="min-w-0 whitespace-pre-wrap break-all px-1.5 py-0.5">
                            {row.right ? formatDiffLine(row.right.text) : ""}
                          </span>
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </section>
          </div>
        ) : null}

        <DialogFooter>
          <Button type="button" variant="outline" className="min-h-11 sm:min-h-9" onClick={() => onOpenChange(false)}>
            Close
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
