// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { RefreshCwIcon, RotateCcwIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import { statusMeta, toneClasses } from "@/lib/status";
import type { NotificationChannel, NotificationDelivery } from "@/lib/types";

const PAGE_SIZE = 50;
const DELIVERY_STATES = ["pending", "sending", "sent", "failed", "skipped"];

export function DeliveryList({ channels }: { channels: NotificationChannel[] }) {
  const [rows, setRows] = React.useState<NotificationDelivery[]>([]);
  const [total, setTotal] = React.useState(0);
  const [page, setPage] = React.useState(1);
  const [channelID, setChannelID] = React.useState<number | undefined>(undefined);
  const [state, setState] = React.useState<string | undefined>(undefined);
  const [loading, setLoading] = React.useState(true);
  const [failed, setFailed] = React.useState(false);
  const request = React.useRef(0);

  const load = React.useCallback(() => {
    const id = ++request.current;
    setFailed(false);
    setLoading(true);
    api
      .notifyDeliveries({ channelId: channelID, state, page, pageSize: PAGE_SIZE })
      .then((result) => {
        if (id !== request.current) return;
        setRows(result.deliveries);
        setTotal(result.total);
      })
      .catch(() => {
        if (id === request.current) setFailed(true);
      })
      .finally(() => {
        if (id === request.current) setLoading(false);
      });
  }, [channelID, state, page]);

  React.useEffect(() => {
    load();
    return () => {
      request.current++;
    };
  }, [load]);

  async function retry(id: number) {
    const attempt = request.current;
    try {
      await api.notifyRetryDelivery(id);
      toast.success("Re-queued");
      if (attempt === request.current) load();
    } catch (error) {
      toast.error(`Retry failed: ${(error as Error).message}`);
    }
  }

  const maxPage = Math.max(1, Math.ceil(total / PAGE_SIZE));

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <label htmlFor="delivery-channel" className="text-sm">
          Channel
        </label>
        <Select
          value={channelID ? String(channelID) : "all"}
          onValueChange={(value) => {
            setPage(1);
            setChannelID(value === "all" ? undefined : Number(value));
          }}
        >
          <SelectTrigger id="delivery-channel" size="sm" className="w-44">
            <SelectValue placeholder="All channels" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All channels</SelectItem>
            {channels.map((channel) => (
              <SelectItem key={channel.id} value={String(channel.id)}>
                {channel.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <label htmlFor="delivery-state" className="text-sm">
          Status
        </label>
        <Select
          value={state ?? "all"}
          onValueChange={(value) => {
            setPage(1);
            setState(value === "all" ? undefined : value);
          }}
        >
          <SelectTrigger id="delivery-state" size="sm" className="w-32">
            <SelectValue placeholder="All statuses" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All statuses</SelectItem>
            {DELIVERY_STATES.map((entry) => (
              <SelectItem key={entry} value={entry}>
                {statusMeta("delivery", entry).label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button size="sm" variant="outline" onClick={load} disabled={loading}>
          <RefreshCwIcon className={loading ? "animate-spin" : ""} /> Refresh
        </Button>
        {!failed && !loading && <span className="text-muted-foreground ml-auto text-xs">{total} in total</span>}
      </div>

      {failed ? (
        <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
          Could not load deliveries.{" "}
          <Button type="button" variant="outline" size="sm" onClick={load}>
            Retry
          </Button>
        </div>
      ) : loading ? (
        <p>Loading deliveries…</p>
      ) : (
        <Card className="py-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-40">Time</TableHead>
                <TableHead>Vulnerability</TableHead>
                <TableHead className="w-40">Channel</TableHead>
                <TableHead className="w-24">Status</TableHead>
                <TableHead className="w-16">Attempts</TableHead>
                <TableHead>Error</TableHead>
                <TableHead className="w-20" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={7} className="text-muted-foreground py-8 text-center">
                    No delivery records
                  </TableCell>
                </TableRow>
              ) : (
                rows.map((delivery) => (
                  <TableRow key={delivery.id}>
                    <TableCell className="text-muted-foreground text-xs whitespace-nowrap">
                      {new Date(delivery.created_at).toLocaleString("en-US", { hour12: false })}
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <Badge
                          variant="outline"
                          className={toneClasses[statusMeta("severity", delivery.severity).tone]}
                        >
                          {statusMeta("severity", delivery.severity).label}
                        </Badge>
                        <span className="truncate text-sm">{delivery.title || "(untitled)"}</span>
                        {delivery.event_kind === "finding_status_changed" && (
                          <Badge variant="outline" className="shrink-0">
                            Status change
                          </Badge>
                        )}
                      </div>
                    </TableCell>
                    <TableCell className="text-sm">{delivery.channel_name}</TableCell>
                    <TableCell>
                      <Badge variant="outline" className={toneClasses[statusMeta("delivery", delivery.state).tone]}>
                        {statusMeta("delivery", delivery.state).label}
                      </Badge>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-sm">{delivery.attempts}</TableCell>
                    <TableCell className="text-muted-foreground max-w-md text-xs break-all">
                      {delivery.last_error}
                    </TableCell>
                    <TableCell>
                      {/* A sent push is not retried; only failed/skipped rows offer it. */}
                      {(delivery.state === "failed" || delivery.state === "skipped") && (
                        <Button size="sm" variant="outline" onClick={() => retry(delivery.id)}>
                          <RotateCcwIcon /> Retry
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </Card>
      )}

      {!failed && !loading && maxPage > 1 && (
        <div className="flex items-center justify-end gap-2">
          <Button size="sm" variant="outline" disabled={page <= 1} onClick={() => setPage((current) => current - 1)}>
            Previous
          </Button>
          <span className="text-muted-foreground text-sm">
            {page} / {maxPage}
          </span>
          <Button
            size="sm"
            variant="outline"
            disabled={page >= maxPage}
            onClick={() => setPage((current) => current + 1)}
          >
            Next
          </Button>
        </div>
      )}
    </div>
  );
}
