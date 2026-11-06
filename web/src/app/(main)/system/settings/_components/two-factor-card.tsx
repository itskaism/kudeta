// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { KeyRoundIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";

// Enrolment shows the secret and one-time recovery codes once; disabling the
// factor needs the account password.
export function TwoFactorCard() {
  const [enabled, setEnabled] = React.useState<boolean | null>(null);
  const [secret, setSecret] = React.useState("");
  const [otpauth, setOtpauth] = React.useState("");
  const [code, setCode] = React.useState("");
  const [password, setPassword] = React.useState("");
  const [recovery, setRecovery] = React.useState<string[]>([]);
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => {
    api
      .totpStatus()
      .then((status) => setEnabled(status.enabled))
      .catch(() => setEnabled(null));
  }, []);

  async function begin() {
    setBusy(true);
    try {
      const setup = await api.totpSetup();
      setSecret(setup.secret);
      setOtpauth(setup.otpauth_url);
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Couldn't start setup");
    } finally {
      setBusy(false);
    }
  }

  async function confirm() {
    setBusy(true);
    try {
      const result = await api.totpEnable(code.trim());
      setRecovery(result.recovery_codes);
      setEnabled(true);
      setSecret("");
      setOtpauth("");
      setCode("");
      toast.success("Two-factor authentication is on");
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Code rejected");
    } finally {
      setBusy(false);
    }
  }

  async function disable() {
    setBusy(true);
    try {
      await api.totpDisable(password);
      setEnabled(false);
      setPassword("");
      setRecovery([]);
      toast.success("Two-factor authentication is off");
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Wrong password");
    } finally {
      setBusy(false);
    }
  }

  const state = enabled === null ? "unknown" : enabled ? "on" : "off";

  return (
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <KeyRoundIcon className="size-4" />
          Two-factor authentication
          <span className="text-muted-foreground text-xs font-normal">{state}</span>
        </CardTitle>
        <CardDescription>
          Adds a time-based code from an authenticator app on top of the password. Recovery codes are single-use;
          disabling needs the password.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {enabled === false && !secret && (
          <Button size="sm" className="self-start" disabled={busy} onClick={() => void begin()}>
            Set up
          </Button>
        )}

        {enabled === false && secret && (
          <>
            <p className="text-muted-foreground text-xs">
              Add this secret to your authenticator (or open the URI), then confirm with a code.
            </p>
            <code className="bg-muted select-all rounded p-2 font-mono text-xs break-all">{secret}</code>
            <a className="text-primary text-xs underline underline-offset-4" href={otpauth}>
              otpauth URI
            </a>
            <div className="flex items-end gap-2">
              <div className="space-y-1.5">
                <Label htmlFor="totp-code">Code</Label>
                <Input
                  id="totp-code"
                  inputMode="numeric"
                  value={code}
                  onChange={(event) => setCode(event.target.value)}
                  className="h-8 w-36"
                />
              </div>
              <Button size="sm" disabled={busy || code.trim().length < 6} onClick={() => void confirm()}>
                Enable
              </Button>
            </div>
          </>
        )}

        {recovery.length > 0 && (
          <div className="rounded border p-2">
            <p className="mb-1 text-xs font-medium">Recovery codes, shown once. Store them now.</p>
            <div className="grid grid-cols-2 gap-1 font-mono text-xs">
              {recovery.map((entry) => (
                <span key={entry}>{entry}</span>
              ))}
            </div>
          </div>
        )}

        {enabled === true && (
          <div className="flex items-end gap-2">
            <div className="space-y-1.5">
              <Label htmlFor="totp-password">Password</Label>
              <Input
                id="totp-password"
                type="password"
                value={password}
                onChange={(event) => setPassword(event.target.value)}
                className="h-8 w-52"
              />
            </div>
            <Button size="sm" variant="outline" disabled={busy || !password} onClick={() => void disable()}>
              Disable
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  );
}
