// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { DownloadIcon, HistoryIcon, RefreshCwIcon, UploadIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";

interface AuditEventRow {
  id: number;
  created_at: string;
  actor: string;
  action: string;
  resource_type?: string;
  resource_id?: string;
  detail?: Record<string, unknown>;
}

function formatAuditTime(ts: string): string {
  const date = new Date(ts);
  if (Number.isNaN(date.getTime())) return ts;
  return date.toLocaleString("en-US", {
    month: "short",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

export function AuditSnapshotCard() {
  const [events, setEvents] = React.useState<AuditEventRow[]>([]);
  const [total, setTotal] = React.useState(0);
  const [filter, setFilter] = React.useState("");
  const [loading, setLoading] = React.useState(false);
  const [exporting, setExporting] = React.useState(false);
  const importRef = React.useRef<HTMLInputElement | null>(null);

  const loadEvents = React.useCallback(async (actionFilter: string) => {
    if (typeof api.auditEvents !== "function") return;
    setLoading(true);
    try {
      const res = await api.auditEvents({ action: actionFilter.trim() || undefined, limit: 25 });
      setEvents(Array.isArray(res.items) ? res.items : []);
      setTotal(res.total ?? 0);
    } catch {
      /* Ignore transient errors on initial load. */
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void loadEvents("");
  }, [loadEvents]);

  async function handleExport() {
    if (exporting) return;
    setExporting(true);
    try {
      const blob = await api.exportConfigSnapshot();
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = "kudeta-config-snapshot.json";
      link.click();
      URL.revokeObjectURL(url);
      toast.success("Exported non-secret configuration snapshot");
      void loadEvents(filter);
    } catch (cause) {
      toast.error(`Snapshot export failed: ${(cause as Error).message}`);
    } finally {
      setExporting(false);
    }
  }

  return (
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <HistoryIcon className="size-4" />
          Audit trail &amp; config snapshot
        </CardTitle>
        <CardDescription>
          Durable log of administrative security events (emergency stop, profile changes, HAR and snapshot transfers).
          Snapshots exclude passwords, API keys, and signing keys.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="flex flex-wrap items-center gap-2">
          <input
            ref={importRef}
            type="file"
            accept=".json,application/json"
            className="hidden"
            aria-label="Import configuration snapshot"
            onChange={(event) => {
              const file = event.target.files?.[0];
              event.target.value = "";
              if (!file) return;
              void (async () => {
                try {
                  const text = await file.text();
                  const res = await api.importConfigSnapshot(text);
                  toast.success(
                    `Restored ${res.applied_settings} settings and ${res.created_categories} categories (${res.skipped_settings} skipped)`,
                  );
                  void loadEvents(filter);
                } catch (cause) {
                  toast.error(`Snapshot import failed: ${(cause as Error).message}`);
                }
              })();
            }}
          />
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="min-h-11 sm:min-h-9"
            disabled={exporting}
            onClick={() => void handleExport()}
          >
            <DownloadIcon aria-hidden="true" className="size-3.5" />
            Export snapshot
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="min-h-11 sm:min-h-9"
            onClick={() => importRef.current?.click()}
          >
            <UploadIcon aria-hidden="true" className="size-3.5" />
            Import snapshot
          </Button>
        </div>

        <div className="flex flex-col gap-2 border-t pt-4">
          <div className="flex flex-wrap items-center gap-2">
            <Input
              aria-label="Filter audit events by action"
              placeholder="Filter action (e.g. emergency_stop, llm_profile, traffic)"
              className="h-9 max-w-xs text-xs"
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") void loadEvents(filter);
              }}
            />
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={loading}
              onClick={() => void loadEvents(filter)}
            >
              <RefreshCwIcon aria-hidden="true" className={loading ? "size-3.5 animate-spin" : "size-3.5"} />
              Refresh
            </Button>
            <span className="text-muted-foreground ml-auto text-xs tabular-nums">{total} total</span>
          </div>

          {events.length === 0 ? (
            <p className="text-muted-foreground rounded-md border px-3 py-4 text-center text-xs">
              No administrative audit events recorded yet.
            </p>
          ) : (
            <div className="max-h-64 overflow-auto rounded-md border">
              <table className="w-full text-left text-xs">
                <thead className="bg-muted/40 sticky top-0 border-b">
                  <tr>
                    <th className="px-2.5 py-1.5 font-medium">Time</th>
                    <th className="px-2.5 py-1.5 font-medium">Actor</th>
                    <th className="px-2.5 py-1.5 font-medium">Action</th>
                    <th className="px-2.5 py-1.5 font-medium">Resource</th>
                  </tr>
                </thead>
                <tbody className="divide-y">
                  {events.map((ev) => (
                    <tr key={ev.id}>
                      <td className="text-muted-foreground whitespace-nowrap px-2.5 py-1.5 font-mono tabular-nums">
                        {formatAuditTime(ev.created_at)}
                      </td>
                      <td className="px-2.5 py-1.5 font-medium">{ev.actor || "system"}</td>
                      <td className="px-2.5 py-1.5">
                        <Badge variant="outline" className="font-mono text-[11px]">
                          {ev.action}
                        </Badge>
                      </td>
                      <td className="text-muted-foreground px-2.5 py-1.5 font-mono">
                        {ev.resource_type}
                        {ev.resource_id ? `:${ev.resource_id}` : ""}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </CardContent>
    </Card>
  );
}
