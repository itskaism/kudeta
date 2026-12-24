// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { OctagonAlertIcon, ShieldCheckIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

export interface EmergencyStopState {
  active: boolean;
  reason?: string;
  updated_by?: string;
  updated_at?: string;
}

export function useEmergencyStop() {
  const [state, setState] = React.useState<EmergencyStopState>({ active: false });
  const [busy, setBusy] = React.useState(false);

  const refresh = React.useCallback(() => {
    if (typeof api.emergencyStopStatus !== "function") return;
    api
      .emergencyStopStatus()
      .then((res) => {
        if (res && typeof res.active === "boolean") setState(res);
      })
      .catch(() => {
        /* Ignore polling errors while offline or during auth transitions. */
      });
  }, []);

  React.useEffect(() => {
    refresh();
    const timer = window.setInterval(refresh, 20_000);
    return () => window.clearInterval(timer);
  }, [refresh]);

  const activate = React.useCallback(async (reason: string) => {
    setBusy(true);
    try {
      const res = await api.activateEmergencyStop(reason.trim());
      setState(res.freeze);
      toast.warning(
        `Emergency stop active (${res.paused_tasks} tasks paused, ${res.cancelled_chats} chat sessions cancelled)`,
      );
      return true;
    } catch (cause) {
      toast.error(`Emergency stop failed: ${(cause as Error).message}`);
      return false;
    } finally {
      setBusy(false);
    }
  }, []);

  const resume = React.useCallback(async (reason = "") => {
    setBusy(true);
    try {
      const res = await api.resumeEmergencyStop(reason.trim());
      setState(res.freeze);
      toast.success("Emergency stop lifted; paused tasks remain paused until resumed");
      return true;
    } catch (cause) {
      toast.error(`Failed to lift emergency stop: ${(cause as Error).message}`);
      return false;
    } finally {
      setBusy(false);
    }
  }, []);

  return { state, busy, activate, resume, refresh };
}

export type EmergencyStopController = ReturnType<typeof useEmergencyStop>;

export const EmergencyStopContext = React.createContext<EmergencyStopController | null>(null);

export function EmergencyStopContextButton() {
  const emergency = React.useContext(EmergencyStopContext);
  if (!emergency) return null;
  return (
    <EmergencyStopHeaderButton
      state={emergency.state}
      busy={emergency.busy}
      onActivate={emergency.activate}
      onResume={emergency.resume}
    />
  );
}

export function EmergencyStopBanner({
  state,
  busy,
  onResume,
}: {
  state: EmergencyStopState;
  busy: boolean;
  onResume: () => void;
}) {
  if (!state.active) return null;
  const isAdmin = auth.getCurrentUser()?.role === "admin";
  return (
    <div
      role="alert"
      className="flex flex-wrap items-center justify-between gap-2 border-b border-destructive/40 bg-destructive/15 px-4 py-2 text-destructive text-xs lg:px-6 dark:bg-destructive/20 dark:text-red-200"
    >
      <div className="flex items-center gap-2 font-medium">
        <OctagonAlertIcon aria-hidden="true" className="size-4 shrink-0" />
        <span>
          Emergency stop active: all autonomous tool calls and new runs are frozen.
          {state.reason ? ` Reason: ${state.reason}` : ""}
          {state.updated_by ? ` (by ${state.updated_by})` : ""}
        </span>
      </div>
      {isAdmin ? (
        <Button
          type="button"
          size="xs"
          variant="outline"
          disabled={busy}
          className="min-h-9 border-destructive/40 bg-background text-foreground hover:bg-background/90 sm:min-h-7"
          onClick={onResume}
        >
          <ShieldCheckIcon aria-hidden="true" className="size-3.5" />
          Lift freeze
        </Button>
      ) : null}
    </div>
  );
}

export function EmergencyStopHeaderButton({
  state,
  busy,
  onActivate,
  onResume,
}: {
  state: EmergencyStopState;
  busy: boolean;
  onActivate: (reason: string) => Promise<boolean>;
  onResume: () => Promise<boolean>;
}) {
  const [open, setOpen] = React.useState(false);
  const [reason, setReason] = React.useState("");
  const isAdmin = auth.getCurrentUser()?.role === "admin";
  if (!isAdmin) return null;

  return (
    <>
      <Button
        type="button"
        variant={state.active ? "destructive" : "outline"}
        size="sm"
        className="min-h-9 gap-1.5 text-xs sm:min-h-8"
        disabled={busy}
        onClick={() => {
          setReason("");
          setOpen(true);
        }}
        title={state.active ? "Emergency stop is active" : "Freeze all tool execution and pause active tasks"}
      >
        <OctagonAlertIcon aria-hidden="true" className="size-3.5" />
        <span className="hidden sm:inline">{state.active ? "Frozen" : "Emergency stop"}</span>
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{state.active ? "Lift emergency stop?" : "Activate emergency stop?"}</DialogTitle>
            <DialogDescription>
              {state.active
                ? "Lifting the freeze allows tool execution and new task launches again. Tasks paused during the freeze remain paused until explicitly resumed."
                : "Immediately blocks every tool call across all agents, durably pauses all running tasks, cancels active chat turns, and persists across server restarts."}
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-2 py-2">
            <Label htmlFor="emergency-stop-reason">Reason (recorded in security audit trail)</Label>
            <Input
              id="emergency-stop-reason"
              placeholder={state.active ? "e.g. Incident resolved" : "e.g. Scope drift investigation"}
              value={reason}
              onChange={(event) => setReason(event.target.value)}
            />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={busy} onClick={() => setOpen(false)}>
              Cancel
            </Button>
            {state.active ? (
              <Button
                type="button"
                disabled={busy}
                onClick={() => {
                  void onResume().then((ok) => {
                    if (ok) setOpen(false);
                  });
                }}
              >
                Lift emergency stop
              </Button>
            ) : (
              <Button
                type="button"
                variant="destructive"
                disabled={busy}
                onClick={() => {
                  void onActivate(reason).then((ok) => {
                    if (ok) setOpen(false);
                  });
                }}
              >
                Activate emergency stop
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
