// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";

export type Snapshot<T> = {
  data?: T;
  updatedAt?: number;
  error?: { missing: boolean; message: string };
};

export function failed<T>(previous: Snapshot<T>, cause: unknown): Snapshot<T> {
  const missing = (cause as { status?: number } | null)?.status === 404;
  return {
    ...(missing ? {} : previous),
    error: { missing, message: cause instanceof Error ? cause.message : "" },
  };
}

// A key change invalidates the old reader. Refreshes of the same key coalesce
// behind the in-flight request, including a return to the tab.
export function usePoll(key: string | null, run: (signal: AbortSignal) => Promise<boolean>, interval = 0, delay = 0) {
  const reader = React.useRef(run);
  const refresh = React.useRef<() => void>(null);
  React.useLayoutEffect(() => {
    reader.current = run;
  });
  React.useEffect(() => {
    if (key === null) return;
    const controller = new AbortController();
    let timer: number | undefined;
    let busy = false;
    let queued = false;
    let failures = 0;
    const tick = async () => {
      clearTimeout(timer);
      if (controller.signal.aborted) return;
      if (document.hidden) {
        if (!interval) document.addEventListener("visibilitychange", tick, { once: true });
        return;
      }
      if (busy) {
        queued = true;
        return;
      }
      busy = true;
      queued = false;
      const success = await reader.current(controller.signal);
      if (controller.signal.aborted) return;
      busy = false;
      failures = success ? 0 : Math.min(5, failures + 1);
      if (queued) void tick();
      else if (interval && !document.hidden)
        timer = window.setTimeout(tick, Math.min(60_000, interval * 2 ** failures));
    };
    refresh.current = tick;
    if (interval) document.addEventListener("visibilitychange", tick);
    if (delay) timer = window.setTimeout(tick, delay);
    else void tick();
    return () => {
      controller.abort();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", tick);
      refresh.current = null;
    };
  }, [key, interval, delay]);
  return React.useCallback(() => refresh.current?.(), []);
}

export function useResource<T>(key: string | null, read: () => Promise<T>, interval = 0, delay = 0) {
  const [result, setResult] = React.useState<Snapshot<T> & { key: string | null }>({ key: null });
  const retry = usePoll(
    key,
    async (signal) => {
      try {
        const data = await read();
        if (!signal.aborted) setResult({ key, data, updatedAt: Date.now() });
        return true;
      } catch (cause) {
        if (!signal.aborted) setResult((old) => ({ key, ...failed<T>(old.key === key ? old : {}, cause) }));
        return false;
      }
    },
    interval,
    delay,
  );
  const update = React.useCallback(
    (change: React.SetStateAction<T>) => {
      setResult((old) => {
        if (old.key !== key || old.data === undefined) return old;
        const data = typeof change === "function" ? (change as (value: T) => T)(old.data) : change;
        return { ...old, data };
      });
    },
    [key],
  );
  const current: Snapshot<T> = result.key === key && key !== null ? result : {};
  return { ...current, loading: key !== null && current.updatedAt == null && !current.error, retry, update };
}

export function ReadStatus({
  resource,
  label,
}: {
  resource: Snapshot<unknown> & { retry: () => void; loading?: boolean };
  label: string;
}) {
  if (!resource.error)
    return resource.loading ? (
      <p role="status" className="py-2 text-sm text-muted-foreground">
        Loading {label}…
      </p>
    ) : null;
  return (
    <div role="status" className="flex flex-wrap items-center gap-2 py-2 text-sm">
      <span>
        {resource.error.missing ? `${label} not found (404).` : `Could not load ${label}.`}
        {resource.updatedAt != null && (
          <>
            {" "}
            Last updated{" "}
            <time dateTime={new Date(resource.updatedAt).toISOString()}>
              {new Date(resource.updatedAt).toLocaleString("en-US")}
            </time>
            .
          </>
        )}
      </span>
      <Button variant="outline" size="sm" onClick={resource.retry} aria-label={`Retry loading ${label}`}>
        Retry
      </Button>
    </div>
  );
}
