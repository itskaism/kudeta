// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { EyeOffIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";

// Offensive-first defaults. The proxy pool decides egress; strict mode with an
// empty pool warns and dials direct, so a real address can leak.
export function OpsecCard({
  enabled,
  pool,
  strict,
  vpn,
  onVpn,
  onEnabled,
  onPool,
  onStrict,
}: {
  enabled: boolean;
  pool: string;
  strict: boolean;
  vpn: boolean;
  onVpn: (v: boolean) => void;
  onEnabled: (v: boolean) => void;
  onPool: (v: string) => void;
  onStrict: (v: boolean) => void;
}) {
  const [draft, setDraft] = React.useState(pool);
  const [saving, setSaving] = React.useState(false);

  React.useEffect(() => {
    setDraft(pool);
  }, [pool]);

  async function savePool() {
    setSaving(true);
    try {
      await api.setSettings({ opsec_proxy_pool: draft });
      onPool(draft);
      toast.success("Proxy pool saved");
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Couldn't save");
    } finally {
      setSaving(false);
    }
  }

  return (
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <EyeOffIcon className="size-4" />
          OPSEC mode
          <span className="text-muted-foreground text-xs font-normal">{enabled ? "on" : "off"}</span>
        </CardTitle>
        <CardDescription>
          Rotating browser identity, jittered cadence, shuffled wordlists, and the noise doctrine in every prompt. Off
          returns every call to a plain curl.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="flex items-center gap-2">
          <Switch checked={enabled} onCheckedChange={onEnabled} aria-label="Stealth defaults" />
          <Label className="text-sm font-normal">Stealth defaults</Label>
        </div>
        <div className="flex items-center gap-2">
          <Switch checked={strict} onCheckedChange={onStrict} aria-label="Fail closed when the pool is empty" />
          <Label className="text-sm font-normal">Fail closed when the pool is empty</Label>
        </div>
        <div className="flex items-center gap-2">
          <Switch checked={vpn} onCheckedChange={onVpn} aria-label="Free WARP hop" />
          <Label className="text-sm font-normal">Free WARP hop (no account, Cloudflare exit)</Label>
        </div>
        <div className="space-y-1.5">
          <Label htmlFor="opsec-pool" className="text-xs">
            Proxy pool (one per line, socks5:// preferred, sticky per host)
          </Label>
          <textarea
            id="opsec-pool"
            className="border-input bg-background min-h-24 w-full rounded-md border px-3 py-2 font-mono text-xs"
            value={draft}
            placeholder={"socks5://user:pass@203.0.113.10:1080\nhttp://198.51.100.7:3128"}
            onChange={(event) => setDraft(event.target.value)}
            spellCheck={false}
          />
          <Button size="sm" disabled={saving} onClick={() => void savePool()}>
            Save pool
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}
