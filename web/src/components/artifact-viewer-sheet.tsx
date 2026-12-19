// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CheckIcon, CopyIcon, FileTextIcon, RefreshCwIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { api } from "@/lib/api";

const SLICE_LIMIT = 16384;

function formatArtifactBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
  if (bytes >= 1 << 20) {
    const megabytes = bytes / (1 << 20);
    return `${Number.isInteger(megabytes) ? megabytes : megabytes.toFixed(1)} MB`;
  }
  if (bytes >= 1 << 10) {
    const kilobytes = bytes / (1 << 10);
    return `${Number.isInteger(kilobytes) ? kilobytes : kilobytes.toFixed(1)} KB`;
  }
  return `${Math.round(bytes)} B`;
}

export interface ArtifactViewerSheetProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  taskId: string;
  artifactName: string;
  initialBytes?: number;
  initialSha256?: string;
}

export function ArtifactViewerSheet({
  open,
  onOpenChange,
  taskId,
  artifactName,
  initialBytes,
  initialSha256,
}: ArtifactViewerSheetProps) {
  const [content, setContent] = React.useState("");
  const [loadedBytes, setLoadedBytes] = React.useState(0);
  const [totalBytes, setTotalBytes] = React.useState<number | undefined>(initialBytes);
  const [sha256, setSha256] = React.useState(initialSha256 ?? "");
  const [hasMore, setHasMore] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [loadingMore, setLoadingMore] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const [loadMoreError, setLoadMoreError] = React.useState<string | null>(null);
  const [copiedTarget, setCopiedTarget] = React.useState<"text" | "sha" | null>(null);

  const requestIdRef = React.useRef(0);
  const controllerRef = React.useRef<AbortController | null>(null);
  const copyTimerRef = React.useRef<number | undefined>(undefined);

  const abortActive = React.useCallback(() => {
    controllerRef.current?.abort();
    controllerRef.current = null;
  }, []);

  const loadSlice = React.useCallback(
    async (offset: number, append: boolean) => {
      if (!taskId || !artifactName) return;
      abortActive();
      const controller = new AbortController();
      controllerRef.current = controller;
      const requestId = ++requestIdRef.current;

      if (append) {
        setLoadingMore(true);
        setLoadMoreError(null);
      } else {
        setLoading(true);
        setError(null);
        setLoadMoreError(null);
      }

      try {
        const slice = await api.readTaskArtifact(taskId, artifactName, offset, SLICE_LIMIT, controller.signal);
        if (controller.signal.aborted || requestId !== requestIdRef.current) return;

        setContent((current) => (append ? current + slice.content : slice.content));
        setLoadedBytes(slice.next_offset);
        setTotalBytes(slice.size_bytes);
        setSha256((current) => slice.sha256 || current);
        setHasMore(slice.has_more);
      } catch (reason) {
        if (controller.signal.aborted || requestId !== requestIdRef.current) return;
        const message = reason instanceof Error && reason.message ? reason.message : "Could not read artifact output.";
        if (append) {
          setLoadMoreError(message);
        } else {
          setError(message);
        }
      } finally {
        if (requestId === requestIdRef.current) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [abortActive, artifactName, taskId],
  );

  React.useEffect(() => {
    window.clearTimeout(copyTimerRef.current);
    setCopiedTarget(null);

    if (!open || !taskId || !artifactName) {
      abortActive();
      requestIdRef.current += 1;
      setLoading(false);
      setLoadingMore(false);
      return;
    }

    setContent("");
    setLoadedBytes(0);
    setTotalBytes(initialBytes);
    setSha256(initialSha256 ?? "");
    setHasMore(false);
    setError(null);
    setLoadMoreError(null);
    void loadSlice(0, false);

    return () => {
      abortActive();
      requestIdRef.current += 1;
      window.clearTimeout(copyTimerRef.current);
    };
  }, [abortActive, artifactName, initialBytes, initialSha256, loadSlice, open, taskId]);

  async function copyValue(value: string, target: "text" | "sha", successMessage: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedTarget(target);
      toast.success(successMessage);
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedTarget((current) => (current === target ? null : current));
      }, 2000);
    } catch {
      toast.error("Could not copy to clipboard.");
    }
  }

  const shaPrefix = sha256 ? sha256.slice(0, 16) : "";
  const effectiveTotalBytes = totalBytes ?? loadedBytes;
  const hasLoadedContent = !loading && !error;

  let rangeIndicator = `Showing 0 to ${formatArtifactBytes(loadedBytes)} of ${formatArtifactBytes(effectiveTotalBytes)}`;
  if (loading) rangeIndicator = "Loading output slice...";
  else if (error) rangeIndicator = "Output unavailable";

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 sm:max-w-2xl">
        <SheetHeader className="border-b pr-12">
          <SheetTitle className="flex items-center gap-2 text-base">
            <FileTextIcon className="size-4 shrink-0 text-primary" />
            Spilled artifact output
          </SheetTitle>
          <SheetDescription className="flex flex-col gap-1.5 pt-1">
            <code className="select-text font-mono text-foreground text-xs [overflow-wrap:anywhere]">
              {artifactName || "Artifact"}
            </code>
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
              {totalBytes !== undefined && (
                <span className="tabular-nums">Size: {formatArtifactBytes(totalBytes)}</span>
              )}
              {shaPrefix && (
                <span className="inline-flex items-center gap-1.5">
                  <code className="select-text font-mono">sha256:{shaPrefix}</code>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="h-6 px-1.5 text-xs"
                    aria-label="Copy SHA-256 digest"
                    onClick={() => void copyValue(sha256, "sha", "SHA-256 digest copied")}
                  >
                    {copiedTarget === "sha" ? <CheckIcon className="size-3" /> : <CopyIcon className="size-3" />}
                    {copiedTarget === "sha" ? "Copied" : "Copy SHA-256"}
                  </Button>
                </span>
              )}
            </span>
          </SheetDescription>
        </SheetHeader>

        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-4 py-2 text-xs">
          <span className="text-muted-foreground tabular-nums">{rangeIndicator}</span>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="min-h-11 sm:min-h-8"
            disabled={!hasLoadedContent || content.length === 0}
            onClick={() => void copyValue(content, "text", "Artifact text copied")}
          >
            {copiedTarget === "text" ? <CheckIcon className="size-3.5" /> : <CopyIcon className="size-3.5" />}
            {copiedTarget === "text" ? "Copied text" : "Copy text"}
          </Button>
        </div>

        <div className="flex min-h-0 flex-1 flex-col p-4">
          {loading && (
            <p role="status" className="text-muted-foreground text-sm">
              Loading artifact output...
            </p>
          )}

          {!loading && error && (
            <div role="alert" className="flex flex-col items-start gap-3 rounded-md border p-4 text-sm">
              <p className="font-medium text-destructive">Could not load artifact output.</p>
              <p className="break-words text-muted-foreground text-xs">{error}</p>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-11 sm:min-h-9"
                onClick={() => void loadSlice(0, false)}
              >
                <RefreshCwIcon className="size-3.5" />
                Retry
              </Button>
            </div>
          )}

          {hasLoadedContent && (
            <pre className="min-h-0 flex-1 select-text overflow-auto whitespace-pre-wrap break-words rounded-md border bg-muted/40 p-3 font-mono text-xs leading-relaxed">
              {content || "(empty artifact)"}
            </pre>
          )}

          {loadMoreError && (
            <div role="alert" className="mt-3 flex flex-wrap items-center gap-2 rounded-md border px-3 py-2 text-xs">
              <span className="min-w-0 break-words text-destructive">Could not load next slice: {loadMoreError}</span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-11 sm:min-h-8"
                onClick={() => void loadSlice(loadedBytes, true)}
              >
                Retry
              </Button>
            </div>
          )}
        </div>

        {hasMore && !error && (
          <SheetFooter className="border-t">
            <Button
              type="button"
              variant="outline"
              className="min-h-11 w-full sm:w-auto"
              disabled={loadingMore}
              onClick={() => void loadSlice(loadedBytes, true)}
            >
              {loadingMore ? "Loading more..." : "Load more"}
            </Button>
          </SheetFooter>
        )}
      </SheetContent>
    </Sheet>
  );
}
