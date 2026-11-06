// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { api } from "@/lib/api";
import type { Activity, InterceptExecution } from "@/lib/types";

// Resolve a persisted approval back to its exact tool call, independent of the
// transcript's pagination.
export interface ApprovalFocus {
  state: {
    id: number;
    source?: InterceptExecution;
    error?: string;
    loading: boolean;
  } | null;
  close: () => void;
  retry: () => void;
}

export interface ApprovalHistory {
  ready: boolean;
  error?: string;
}

export function useApprovalFocus({
  taskId,
  conversationId,
}: {
  taskId?: string;
  conversationId?: number;
}): ApprovalFocus {
  const [state, setState] = React.useState<ApprovalFocus["state"]>(null);
  const [revision, setRevision] = React.useState(0);

  // biome-ignore lint/correctness/useExhaustiveDependencies: revision is the retry trigger.
  React.useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    const id = Number(params.get("approval"));
    const anchored = conversationId ? params.get("c") === String(conversationId) : params.get("id") === taskId;
    if (!anchored || !Number.isSafeInteger(id) || id <= 0) {
      setState(null);
      return;
    }

    let cancelled = false;
    setState({ id, loading: true });
    api
      .interceptExecution(id, conversationId)
      .then((source) => {
        if (cancelled) return;
        const mismatched = conversationId
          ? source.conversation_id !== conversationId
          : source.task_id !== taskId || source.conversation_id != null;
        if (mismatched) throw new Error("Approval source does not match the current conversation");
        setState({ id, source, loading: false });
      })
      .catch((cause: Error) => {
        if (!cancelled) {
          setState({ id, error: cause.message || "Unable to locate the original execution", loading: false });
        }
      });
    return () => {
      cancelled = true;
    };
  }, [taskId, conversationId, revision]);

  const close = React.useCallback(() => {
    const url = new URL(window.location.href);
    url.searchParams.delete("approval");
    window.history.replaceState(null, "", url);
    setState(null);
  }, []);

  return { state, close, retry: () => setRevision((value) => value + 1) };
}

type HistoryPage = { items: Activity[]; hasMore: boolean };

// Walk the transcript backwards until the call is present. Pages are merged as
// they arrive, so the focused row sits in continuous history rather than being
// spliced into an unrelated slice.
export function useApprovalHistory(
  source: InterceptExecution | undefined,
  loaded: boolean,
  items: Activity[],
  loadPage: (before: number) => Promise<HistoryPage>,
  mergePage: (page: HistoryPage) => void,
): ApprovalHistory {
  const itemsRef = React.useRef(items);
  itemsRef.current = items;
  const [result, setResult] = React.useState<{ source: InterceptExecution; error?: string }>();

  React.useEffect(() => {
    if (!source || !loaded) return;
    let cancelled = false;
    void (async () => {
      let current = itemsRef.current;
      let before = current[0]?.seq ?? 0;
      while (!current.some((activity) => activity.seq === source.seq && activity.kind === "tool_use")) {
        const page = await loadPage(before);
        if (cancelled) return;
        if (page.items.length === 0 || (before > 0 && page.items[0].seq >= before)) {
          throw new Error("Matching tool call not found in the conversation; the record may have been deleted");
        }
        mergePage(page);
        current = page.items;
        before = current[0].seq;
        if (!page.hasMore && !current.some((activity) => activity.seq === source.seq)) {
          throw new Error("Matching tool call not found in the conversation");
        }
      }
      if (!cancelled) setResult({ source });
    })().catch((cause: Error) => {
      if (!cancelled) setResult({ source, error: cause.message });
    });
    return () => {
      cancelled = true;
    };
  }, [source, loaded, loadPage, mergePage]);

  return {
    ready: Boolean(source) && result?.source === source && !result?.error,
    error: result && result.source === source ? result.error : undefined,
  };
}

export function ApprovalExecutionFocus({ focus, history }: { focus: ApprovalFocus; history: ApprovalHistory }) {
  const { state } = focus;
  if (!state) return null;
  const error = state.error ?? history.error;

  let message = `Loading the conversation position of approval #${state.id}…`;
  if (history.ready) message = `Expanded the tool call for approval #${state.id}`;

  return (
    <div
      role="status"
      className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b px-4 py-2 text-xs"
    >
      <span className={error ? "text-destructive" : "text-muted-foreground"}>
        {error ? `Unable to locate: ${error}` : message}
      </span>
      <div className="flex gap-2">
        {error ? (
          <Button size="sm" variant="outline" onClick={focus.retry}>
            Retry locate
          </Button>
        ) : null}
        <Button size="sm" variant="ghost" onClick={focus.close}>
          Cancel locate
        </Button>
      </div>
    </div>
  );
}
