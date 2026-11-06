// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { BellIcon, PlusIcon, SendIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { NotificationChannel, NotificationFilter, NotificationMeta } from "@/lib/types";

import {
  CHANNEL_FIELDS,
  type ChannelForm,
  emptyForm,
  KIND_LABEL,
  parseIDs,
  parseKeywords,
  parseKV,
  SEVERITY_OPTIONS,
} from "./_components/channel-fields";
import { ConfigField, FilterSummary } from "./_components/channel-form";
import { DeliveryList } from "./_components/delivery-list";
import { formatBacklog, StatTile } from "./_components/stat-tile";

// Orchestration only: state, loading and API calls. Field definitions live in
// channel-fields.ts, controls in channel-form.tsx, deliveries in delivery-list.tsx.
export default function NotifyPage() {
  const [meta, setMeta] = React.useState<NotificationMeta | null>(null);
  const [channels, setChannels] = React.useState<NotificationChannel[]>([]);
  const [tab, setTab] = React.useState<"channels" | "deliveries">("channels");
  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<NotificationChannel | null>(null);
  const [form, setForm] = React.useState<ChannelForm>(emptyForm("dingtalk"));
  const [saving, setSaving] = React.useState(false);
  const [testing, setTesting] = React.useState(false);
  const [globalSaving, setGlobalSaving] = React.useState(false);
  const [baseURL, setBaseURL] = React.useState("");
  const [digestMin, setDigestMin] = React.useState("");

  const load = React.useCallback(() => {
    api
      .notifyMeta()
      .then((value) => {
        setMeta(value);
        setBaseURL(value.public_base_url);
        setDigestMin(value.digest_interval_min);
      })
      .catch((error) => toast.error(`Failed to load notification settings: ${(error as Error).message}`));
    // Silence here would look like "all channels vanished".
    api
      .notifyChannels()
      .then(setChannels)
      .catch((error) => toast.error(`Failed to load channels: ${(error as Error).message}`));
  }, []);

  React.useEffect(() => {
    load();
  }, [load]);

  function setField(patch: Partial<ChannelForm>) {
    setForm((current) => ({ ...current, ...patch }));
  }

  function setConfig(key: string, value: unknown) {
    setForm((current) => ({ ...current, config: { ...current.config, [key]: value } }));
  }

  function openAdd() {
    setEditing(null);
    setForm(emptyForm(meta?.kinds[0]?.kind ?? "dingtalk"));
    setOpen(true);
  }

  function openEdit(channel: NotificationChannel) {
    setEditing(channel);
    const filter = channel.filter;
    setForm({
      name: channel.name,
      kind: channel.kind,
      mode: channel.mode,
      enabled: channel.enabled,
      ratePerMin: String(channel.rate_per_min),
      config: { ...channel.config },
      minSeverity: filter.min_severity ?? "",
      includeText: (filter.vulnclass_include ?? []).join("\n"),
      excludeText: (filter.vulnclass_exclude ?? []).join("\n"),
      taskIDsText: (filter.task_ids ?? []).join(","),
      assetIDsText: (filter.asset_ids ?? []).join(","),
      onStatusChange: filter.on_status_change ?? false,
    });
    setOpen(true);
  }

  // Masked values post back verbatim (backend keeps them); everything else is
  // user input, where empty means clear. Secrets get no "skip empty" rule, so a
  // mis-set value can always be removed.
  function buildConfig(): Record<string, unknown> {
    const result: Record<string, unknown> = {};
    for (const field of CHANNEL_FIELDS[form.kind] ?? []) {
      const value = form.config[field.key];
      if (field.kind === "switch") {
        result[field.key] = value === true;
        continue;
      }
      if (typeof value === "string" && value.startsWith("__masked__")) {
        result[field.key] = value;
        continue;
      }
      if (field.kind === "number") {
        const parsed = Number(value);
        result[field.key] = Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
        continue;
      }
      if (field.kind === "kv") {
        result[field.key] = parseKV(String(value ?? ""));
        continue;
      }
      if (field.kind === "list") {
        result[field.key] = String(value ?? "")
          .split(/[\s,]+/)
          .map((entry) => entry.trim())
          .filter(Boolean);
        continue;
      }
      result[field.key] = String(value ?? "").trim();
    }
    return result;
  }

  function buildFilter(): NotificationFilter {
    return {
      min_severity: form.minSeverity || undefined,
      vulnclass_include: parseKeywords(form.includeText),
      vulnclass_exclude: parseKeywords(form.excludeText),
      task_ids: parseIDs(form.taskIDsText),
      asset_ids: parseIDs(form.assetIDsText),
      on_status_change: form.onStatusChange,
    };
  }

  async function saveForm() {
    if (!form.name.trim()) {
      toast.error("Please fill in a channel name");
      return;
    }
    setSaving(true);
    const payload = {
      name: form.name.trim(),
      kind: form.kind,
      mode: form.mode,
      enabled: form.enabled,
      config: buildConfig(),
      filter: buildFilter(),
      rate_per_min: form.ratePerMin.trim() === "" ? undefined : Number(form.ratePerMin),
    };
    try {
      if (editing) {
        await api.notifyUpdateChannel(editing.id, payload);
        toast.success("Saved");
      } else {
        await api.notifyCreateChannel(payload);
        toast.success("Channel added");
      }
      setOpen(false);
      load();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function testChannel() {
    if (!editing) return;
    setTesting(true);
    try {
      const result = await api.notifyTestChannel(editing.id);
      toast.success(`Test message sent (${result.latency_ms} ms); check the group to confirm`);
    } catch (error) {
      // The backend forwards the channel's raw error; it is the only debugging clue.
      toast.error(`Test failed: ${(error as Error).message}`, { duration: 12000 });
    } finally {
      setTesting(false);
    }
  }

  async function removeChannel(channel: NotificationChannel) {
    try {
      await api.notifyDeleteChannel(channel.id);
      toast.success(`Deleted: ${channel.name}`);
      setOpen(false);
      load();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  async function toggleEnabled(channel: NotificationChannel) {
    try {
      await api.notifyUpdateChannel(channel.id, { enabled: !channel.enabled });
      load();
    } catch (error) {
      toast.error(`Operation failed: ${(error as Error).message}`);
    }
  }

  async function toggleGlobal(value: boolean) {
    setGlobalSaving(true);
    try {
      await api.setSettings({ notify_enabled: value });
      setMeta((current) => (current ? { ...current, enabled: value } : current));
      toast.success(value ? "Push enabled" : "Push paused");
    } catch (error) {
      toast.error(`Operation failed: ${(error as Error).message}`);
    } finally {
      setGlobalSaving(false);
    }
  }

  async function saveGlobal() {
    setGlobalSaving(true);
    try {
      const patch: Record<string, unknown> = { notify_public_base_url: baseURL.trim() };
      const minutes = Number(digestMin);
      if (Number.isFinite(minutes) && minutes > 0) patch.notify_digest_interval_min = minutes;
      await api.setSettings(patch);
      toast.success("Saved");
      load();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setGlobalSaving(false);
    }
  }

  const fields = CHANNEL_FIELDS[form.kind] ?? [];
  const secretKeys = new Set(meta?.kinds.find((entry) => entry.kind === form.kind)?.secret_keys ?? []);
  const defaultRate = meta?.kinds.find((entry) => entry.kind === form.kind)?.default_rate_per_min ?? 0;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">Notifications</h1>
          <p className="text-muted-foreground text-sm">
            Push findings to DingTalk / Feishu / WeCom and other channels · each channel has its own delivery timing and
            filter rules
          </p>
        </div>
        {meta && (
          // A div, not a label: the Switch is its own labelled control.
          <div className="flex shrink-0 items-center gap-2 text-sm">
            <span className="text-muted-foreground">Master switch</span>
            <Switch
              checked={meta.enabled}
              disabled={globalSaving}
              onCheckedChange={toggleGlobal}
              aria-label="Push master switch"
            />
          </div>
        )}
      </div>

      {meta && (
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
          <StatTile label="Channels" value={`${meta.stats.channels_on} / ${meta.stats.channels}`} hint="On / total" />
          <StatTile label="Sent today" value={String(meta.stats.sent_today)} />
          <StatTile label="Pending" value={String(meta.stats.pending)} />
          <StatTile label="Failed" value={String(meta.stats.failed)} tone={meta.stats.failed > 0 ? "red" : undefined} />
          <StatTile
            label="Oldest backlog"
            value={formatBacklog(meta.stats.backlog_age_ms)}
            hint={meta.stats.backlog_age_ms > 5 * 60_000 ? "Push may be stuck" : undefined}
            tone={meta.stats.backlog_age_ms > 5 * 60_000 ? "red" : undefined}
          />
        </div>
      )}

      <Card className="gap-3">
        <CardHeader>
          <CardTitle className="text-base">Global settings</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-4 sm:grid-cols-2">
          <div className="grid gap-2">
            <Label htmlFor="n-base">Link-back URL</Label>
            <Input
              id="n-base"
              placeholder="https://kudeta.example.com"
              value={baseURL}
              onChange={(event) => setBaseURL(event.target.value)}
            />
            <p className="text-muted-foreground text-xs">
              The address the &quot;View details&quot; button in messages points to. Leave empty to omit the button.
            </p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="n-digest">Digest interval (minutes)</Label>
            <Input
              id="n-digest"
              type="number"
              min={1}
              max={1440}
              placeholder="30"
              value={digestMin}
              onChange={(event) => setDigestMin(event.target.value)}
            />
            <p className="text-muted-foreground text-xs">Only applies to channels in &quot;digest&quot; mode.</p>
          </div>
          <div className="sm:col-span-2">
            <Button onClick={saveGlobal} disabled={globalSaving}>
              Save global settings
            </Button>
          </div>
        </CardContent>
      </Card>

      <Tabs
        value={tab}
        onValueChange={(value) => setTab(value as "channels" | "deliveries")}
        className="flex flex-col gap-4"
      >
        <TabsList>
          <TabsTrigger value="channels">Channels</TabsTrigger>
          <TabsTrigger value="deliveries">Delivery log</TabsTrigger>
        </TabsList>

        <TabsContent value="channels">
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
            <button
              type="button"
              onClick={openAdd}
              className="text-foreground/70 border-foreground/70 hover:bg-muted/60 hover:shadow-sm flex min-h-[130px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed transition"
            >
              <PlusIcon className="size-6" />
              <span className="text-sm">Add channel</span>
            </button>

            {channels.map((channel) => (
              <Card
                key={channel.id}
                onClick={() => openEdit(channel)}
                className="hover:border-primary/60 cursor-pointer gap-3 transition hover:shadow-sm"
              >
                <CardHeader>
                  <div className="flex items-center gap-2">
                    <BellIcon className="text-muted-foreground size-4 shrink-0" />
                    <CardTitle className="truncate text-base">{channel.name}</CardTitle>
                    <div className="ml-auto flex items-center gap-2">
                      <Switch
                        checked={channel.enabled}
                        onCheckedChange={() => toggleEnabled(channel)}
                        onClick={(event) => event.stopPropagation()}
                        aria-label="Enable"
                      />
                      <Button
                        size="icon"
                        variant="outline"
                        aria-label="Delete"
                        onClick={(event) => {
                          event.stopPropagation();
                          void removeChannel(channel);
                        }}
                      >
                        <Trash2Icon className="text-destructive" />
                      </Button>
                    </div>
                  </div>
                </CardHeader>
                <CardContent className="grid gap-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge variant="outline">{KIND_LABEL[channel.kind] ?? channel.kind}</Badge>
                    <Badge variant="outline">{channel.mode === "digest" ? "Digest" : "Realtime"}</Badge>
                    {!channel.enabled && <Badge variant="outline">Disabled</Badge>}
                  </div>
                  <FilterSummary filter={channel.filter} />
                </CardContent>
              </Card>
            ))}
          </div>
        </TabsContent>

        <TabsContent value="deliveries">
          <DeliveryList channels={channels} />
        </TabsContent>
      </Tabs>

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{editing ? editing.name : "Add notification channel"}</SheetTitle>
            <SheetDescription>
              {KIND_LABEL[form.kind] ?? form.kind}
              {defaultRate > 0 ? ` · default rate limit ${defaultRate}/min` : " · no rate limit"}
            </SheetDescription>
          </SheetHeader>

          <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4">
            <div className="grid gap-4 py-4">
              <div className="grid gap-2">
                <Label>Channel type</Label>
                <Select
                  value={form.kind}
                  onValueChange={(value) => {
                    // A different type has a different credential set; nothing merges.
                    setField({ kind: value, config: {} });
                  }}
                  disabled={!!editing}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(meta?.kinds ?? []).map((entry) => (
                      <SelectItem key={entry.kind} value={entry.kind}>
                        {KIND_LABEL[entry.kind] ?? entry.kind}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {editing && (
                  <p className="text-muted-foreground text-xs">
                    The channel type cannot be changed: a different type means a different set of credentials; create a
                    new channel instead.
                  </p>
                )}
              </div>

              <div className="grid gap-2">
                <Label htmlFor="n-name">Channel name</Label>
                <Input
                  id="n-name"
                  placeholder="Incident response group / Daily broadcast group"
                  value={form.name}
                  onChange={(event) => setField({ name: event.target.value })}
                />
              </div>

              {fields.length === 0 ? (
                <p className="text-muted-foreground text-sm">
                  The form for this channel type is not defined yet (the frontend is missing a CHANNEL_FIELDS entry);
                  add it and retry.
                </p>
              ) : (
                fields.map((field) => (
                  <ConfigField
                    key={field.key}
                    def={field}
                    value={form.config[field.key]}
                    isSecret={secretKeys.has(field.key)}
                    onChange={(value) => setConfig(field.key, value)}
                  />
                ))
              )}

              <div className="grid gap-2">
                <Label>Delivery timing</Label>
                <Select value={form.mode} onValueChange={(value) => setField({ mode: value as "realtime" | "digest" })}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="realtime">Realtime · one message per finding</SelectItem>
                    <SelectItem value="digest">Digest · merged into one message per interval</SelectItem>
                  </SelectContent>
                </Select>
                <p className="text-muted-foreground text-xs">
                  For &quot;realtime for High, digest for the rest&quot;, create two channels: one realtime with a High
                  threshold, one digest with no severity limit.
                </p>
              </div>

              <div className="grid gap-2">
                <Label htmlFor="n-rate">Rate limit (messages/min)</Label>
                <Input
                  id="n-rate"
                  type="number"
                  min={0}
                  placeholder={defaultRate > 0 ? String(defaultRate) : "0 = unlimited"}
                  value={form.ratePerMin}
                  onChange={(event) => setField({ ratePerMin: event.target.value })}
                />
                <p className="text-muted-foreground text-xs">
                  Leave empty to use the channel default; 0 means no limit. Going over the limit never drops messages,
                  only delays them.
                </p>
              </div>

              <div className="border-t pt-4">
                <p className="mb-3 text-sm font-medium">Filter rules (empty = no filtering)</p>
                <div className="grid gap-4">
                  <div className="grid gap-2">
                    <Label>Minimum severity</Label>
                    <Select
                      value={form.minSeverity || "all"}
                      onValueChange={(value) => setField({ minSeverity: value === "all" ? "" : value })}
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {SEVERITY_OPTIONS.map((option) => (
                          <SelectItem key={option.value || "all"} value={option.value || "all"}>
                            {option.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="n-inc">Only these vulnerability types</Label>
                    <Textarea
                      id="n-inc"
                      placeholder={"SQL injection\ncommand execution"}
                      value={form.includeText}
                      onChange={(event) => setField({ includeText: event.target.value })}
                    />
                    <p className="text-muted-foreground text-xs">
                      One keyword per line, matched case-insensitively as a substring. Leave empty for all types.
                    </p>
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="n-exc">Exclude these vulnerability types</Label>
                    <Textarea
                      id="n-exc"
                      placeholder={"Information disclosure"}
                      value={form.excludeText}
                      onChange={(event) => setField({ excludeText: event.target.value })}
                    />
                    <p className="text-muted-foreground text-xs">
                      Exclusion beats inclusion: an item matching both is excluded.
                    </p>
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="n-tasks">Restrict to task IDs</Label>
                    <Input
                      id="n-tasks"
                      placeholder="1, 2, 3"
                      value={form.taskIDsText}
                      onChange={(event) => setField({ taskIDsText: event.target.value })}
                    />
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="n-assets">Restrict to asset IDs</Label>
                    <Input
                      id="n-assets"
                      placeholder="10, 11"
                      value={form.assetIDsText}
                      onChange={(event) => setField({ assetIDsText: event.target.value })}
                    />
                    <p className="text-muted-foreground text-xs">
                      Empty task/asset = no restriction; when filled, the finding must intersect them.
                    </p>
                  </div>
                  <div className="flex items-center gap-2 text-sm">
                    <Switch
                      checked={form.onStatusChange}
                      onCheckedChange={(value) => setField({ onStatusChange: value })}
                      aria-label="Include status changes"
                    />
                    Also push when a finding&apos;s status changes (realtime mode only)
                  </div>
                </div>
              </div>

              <div className="flex items-center gap-2 text-sm">
                <Switch
                  checked={form.enabled}
                  onCheckedChange={(value) => setField({ enabled: value })}
                  aria-label="Enable"
                />
                Enable this channel
              </div>
            </div>

            <div className="flex gap-2 pt-2 pb-6">
              <Button onClick={saveForm} disabled={saving}>
                {editing ? "Save" : "Add"}
              </Button>
              {editing && (
                <Button variant="outline" onClick={testChannel} disabled={testing}>
                  <SendIcon /> Send test message
                </Button>
              )}
            </div>
          </div>
        </SheetContent>
      </Sheet>
    </div>
  );
}
