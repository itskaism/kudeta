// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  CheckCircle2Icon,
  DownloadIcon,
  ExternalLinkIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { api, sseUrl } from "@/lib/api";
import type { UpdateCheck, UpdateProgress } from "@/lib/types";

/** A run spans three process starts (stage → swap → new version), each taking
 *  seconds; three minutes covers slow disks and container re-creation. */
const RESTART_TIMEOUT_MS = 180_000;

function humanSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return "";
  const units = ["B", "KB", "MB", "GB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return `${value.toFixed(unit === 0 ? 0 : 1)} ${units[unit]}`;
}

export function UpdateCard() {
  const t = useTranslations("settingsPage");
  const richTags = {
    code: (chunks: React.ReactNode) => <span className="font-mono">{chunks}</span>,
  };
  const [info, setInfo] = React.useState<UpdateCheck | null>(null);
  const [checking, setChecking] = React.useState(true);
  const [progress, setProgress] = React.useState<UpdateProgress | null>(null);
  // Kept apart from progress: the process is gone once staged and SSE drops, so
  // the wait switches to polling /api/health.
  const [restartFrom, setRestartFrom] = React.useState<string | null>(null);
  const restarting = restartFrom !== null;
  const [busy, setBusy] = React.useState(false);
  const stream = React.useRef<EventSource | null>(null);
  const mounted = React.useRef(false);
  const checkSeq = React.useRef(0);

  React.useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      checkSeq.current++;
      stream.current?.close();
      stream.current = null;
    };
  }, []);

  // quiet also bypasses the backend cache; the entry check may use it, a manual
  // click must go to the origin or a fresh release stays invisible.
  const check = React.useCallback(
    (quiet = false) => {
      const seq = ++checkSeq.current;
      setChecking(true);
      api
        .checkUpdate(!quiet)
        .then((result) => {
          if (seq !== checkSeq.current) return;
          setInfo(result);
          if (!quiet) {
            if (result.error) toast.error(t("update.toast.checkFailed", { error: result.error }));
            else if (result.has_update) toast.success(t("update.toast.found", { latest: result.latest ?? "" }));
            else if (result.comparable) toast.success(t("update.toast.upToDate"));
          }
        })
        .catch((error) => {
          if (seq === checkSeq.current && !quiet)
            toast.error(t("update.toast.checkFailed", { error: (error as Error).message }));
        })
        .finally(() => {
          if (seq === checkSeq.current) setChecking(false);
        });
    },
    [t],
  );

  React.useEffect(() => {
    check(true);
  }, [check]);

  // The verdict must be a changed version, not reachability: the old process
  // briefly comes back during the swap and then exits again.
  React.useEffect(() => {
    if (restartFrom === null) return;
    const controller = new AbortController();
    const { signal } = controller;
    const deadline = window.setTimeout(() => {
      controller.abort();
      setRestartFrom(null);
      setBusy(false);
      setProgress(null);
      toast.error(t("update.toast.restartTimeout"));
      check(true);
    }, RESTART_TIMEOUT_MS);
    let timer: number;
    async function pollVersion() {
      try {
        const response = await fetch("/api/health", { cache: "no-store", signal });
        if (response.ok) {
          const body = (await response.json()) as { version?: string };
          if (signal.aborted) return;
          if (body.version && body.version !== restartFrom) {
            window.clearTimeout(deadline);
            toast.success(t("update.toast.updated", { version: body.version }));
            timer = window.setTimeout(() => window.location.reload(), 800);
            return;
          }
        }
      } catch {
        // Disconnected during restart is expected; keep polling.
      }
      if (!signal.aborted) timer = window.setTimeout(pollVersion, 2000);
    }
    timer = window.setTimeout(pollVersion, 2000);
    return () => {
      controller.abort();
      window.clearTimeout(timer);
      window.clearTimeout(deadline);
    };
  }, [restartFrom, check, t]);

  function reconcileStreamError() {
    setBusy(false);
    setProgress(null);
    toast.warning("Update progress disconnected. Check the installed version before trying again.");
    check(true);
  }

  function openStream(fromVersion: string) {
    let source: EventSource;
    try {
      source = new EventSource(sseUrl("/api/update/stream"));
    } catch {
      reconcileStreamError();
      return;
    }
    stream.current = source;
    source.onmessage = (event) => {
      if (stream.current !== source) return;
      let update: UpdateProgress;
      try {
        update = JSON.parse(event.data) as UpdateProgress;
      } catch {
        return;
      }
      setProgress(update);
      if (update.phase !== "failed" && update.phase !== "staged") return;
      source.close();
      stream.current = null;
      if (update.phase === "staged") {
        setRestartFrom(fromVersion);
      } else {
        setBusy(false);
        toast.error(t("update.toast.updateFailed", { error: update.error || update.message }));
      }
    };
    source.onerror = () => {
      if (stream.current !== source) return;
      source.close();
      stream.current = null;
      reconcileStreamError();
    };
  }

  async function doUpdate() {
    if (!info || checking || busy) return;
    const from = info.current;
    const confirmed = window.confirm(
      `${t("update.confirm.title", { latest: info.latest ?? "" })}\n\n` +
        t("update.confirm.restart") +
        (info.mode === "docker" ? `\n\n${t("update.confirm.docker")}` : ""),
    );
    if (!confirmed) return;
    setBusy(true);
    setProgress({ phase: "downloading", percent: 0, message: t("update.toast.preparing") });
    try {
      await api.applyUpdate();
    } catch (error) {
      if (!mounted.current) return;
      setBusy(false);
      setProgress(null);
      toast.error(t("update.toast.startFailed", { error: (error as Error).message }));
      return;
    }
    if (mounted.current) openStream(from);
  }

  function doRollback() {
    if (!info || checking || busy) return;
    if (!window.confirm(t("update.confirm.rollback"))) return;
    const from = info.current;
    setBusy(true);
    api
      .rollbackUpdate()
      .then(() => {
        if (!mounted.current) return;
        toast.success(t("update.toast.rollbackSwitched"));
        setRestartFrom(from);
      })
      .catch((error) => {
        if (!mounted.current) return;
        setBusy(false);
        toast.error(t("update.toast.rollbackFailed", { error: (error as Error).message }));
      });
  }

  const downloading = !restarting && progress?.phase === "downloading";
  const percent = downloading ? Math.max(progress?.percent ?? 0, 0) : 100;
  const showProgress = busy || restarting;

  return (
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <DownloadIcon className="size-4" />
          {t("update.title")}
        </CardTitle>
        <CardDescription>{t("update.desc")}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span className="text-muted-foreground">{t("update.currentVersion")}</span>
          <Badge variant="secondary" className="font-mono">
            {info?.current ?? "…"}
          </Badge>
          {info && (
            <>
              <Badge variant="outline" className="font-mono">
                {info.os}/{info.arch}
              </Badge>
              <Badge variant="outline">
                {info.mode === "docker" ? t("update.modeDocker") : t("update.modeStandalone")}
              </Badge>
            </>
          )}
          {info?.latest && (
            <>
              <span className="text-muted-foreground">{t("update.latestVersion")}</span>
              <Badge variant={info.has_update ? "default" : "secondary"} className="font-mono">
                {info.latest}
              </Badge>
            </>
          )}
          {info?.html_url && (
            <a
              href={info.html_url}
              target="_blank"
              rel="noreferrer"
              className="text-muted-foreground inline-flex items-center gap-1 text-xs underline-offset-4 hover:underline"
            >
              {t("update.changelog")} <ExternalLinkIcon className="size-3" />
            </a>
          )}
        </div>

        {info?.boot_notice && (
          <p className="flex items-start gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-2 text-xs text-amber-700 dark:text-amber-400">
            <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" />
            {info.boot_notice}
          </p>
        )}

        {info?.error && (
          <p className="border-destructive/40 bg-destructive/10 text-destructive flex items-start gap-2 rounded-md border p-2 text-xs">
            <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" />
            {t("update.connectError", { error: info.error })}
          </p>
        )}

        {info && !info.comparable && info.reason && <p className="text-muted-foreground text-xs">{info.reason}</p>}

        {info?.has_update && info.asset_available === false && (
          <p className="border-destructive/40 bg-destructive/10 text-destructive flex items-start gap-2 rounded-md border p-2 text-xs">
            <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" />
            {t("update.noAsset", {
              latest: info.latest ?? "",
              os: info.os,
              arch: info.arch,
              asset: info.asset ?? "",
            })}
          </p>
        )}

        {info?.has_update && info.asset_available !== false && (
          <p className="text-muted-foreground text-xs">
            {t("update.willDownloadPrefix")}
            <span className="font-mono">{info.asset}</span>
            {info.size ? t("update.willDownloadSize", { size: humanSize(info.size) }) : ""}
            {t("update.willDownloadSuffix")}
          </p>
        )}

        {info && !info.has_update && info.comparable && !info.error && (
          <p className="text-muted-foreground flex items-center gap-2 text-xs">
            <CheckCircle2Icon className="size-3.5 text-emerald-600" />
            {t("update.upToDate")}
          </p>
        )}

        {info?.mode === "docker" && info.has_update && (
          <p className="text-muted-foreground text-xs">{t.rich("update.dockerNote", richTags)}</p>
        )}

        {showProgress && (
          <div className="space-y-1.5">
            <Progress value={percent} className={downloading ? undefined : "animate-pulse"} />
            <p className="text-muted-foreground text-xs">{restarting ? t("update.restarting") : progress?.message}</p>
          </div>
        )}

        <div className="flex flex-wrap gap-2">
          <Button variant="outline" size="sm" onClick={() => check(false)} disabled={checking || busy || restarting}>
            <RefreshCwIcon className={checking ? "size-4 animate-spin" : "size-4"} />
            {t("update.check")}
          </Button>
          <Button
            size="sm"
            onClick={() => void doUpdate()}
            disabled={checking || busy || restarting || !info?.has_update || info?.asset_available === false}
          >
            <DownloadIcon className="size-4" />
            {info?.has_update ? t("update.updateToVersion", { latest: info.latest ?? "" }) : t("update.updateNow")}
          </Button>
          {info?.has_backup && (
            <Button variant="ghost" size="sm" onClick={doRollback} disabled={checking || busy || restarting}>
              <RotateCcwIcon className="size-4" />
              {t("update.rollback")}
            </Button>
          )}
        </div>

        <p className="text-muted-foreground text-xs">{t.rich("update.footer", richTags)}</p>
      </CardContent>
    </Card>
  );
}
