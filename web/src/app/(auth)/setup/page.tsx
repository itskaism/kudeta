// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { useEffect, useRef, useState } from "react";

import { useRouter } from "next/navigation";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { APP_CONFIG } from "@/config/app-config";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

type Phase = "checking" | "unavailable" | "ready" | "saving" | "redirecting";
type Field = "setup-token" | "password" | "confirm";
type SetupError = { field?: Field; message: string };

const passwordEmpty = "Enter a password";
const passwordShort = "The password must be at least 8 characters";
const passwordLong = "The password must not exceed 72 bytes";
const alreadySet = "A password has already been set";
const controlClass =
  "min-h-11 w-full focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2";

function validate(setupToken: string, password: string, confirm: string): SetupError | null {
  if (!setupToken.trim()) return { field: "setup-token", message: "Enter the setup token" };
  if (!password) return { field: "password", message: passwordEmpty };
  if (Array.from(password).length < 8) return { field: "password", message: passwordShort };
  if (new TextEncoder().encode(password).byteLength > 72) return { field: "password", message: passwordLong };
  if (password !== confirm) return { field: "confirm", message: "Passwords don't match" };
  return null;
}

function setupFailure(status: number | undefined, message: string): SetupError {
  switch (status) {
    case 400:
      return [passwordEmpty, passwordShort, passwordLong].includes(message)
        ? { field: "password", message }
        : { message: "Check the setup token and password and try again." };
    case 403:
      if (message === alreadySet) return { message: alreadySet };
      return {
        field: "setup-token",
        message: "The setup token is incorrect. Check the [auth] line in the server console or KUDETA_SETUP_TOKEN.",
      };
    case 429:
      return { message: "Too many failed attempts. Try again later" };
    case 503:
      return { message: "The data source is temporarily unavailable. Try again shortly" };
    default:
      return { message: "Could not confirm that the password was saved. Try again." };
  }
}

function resolveNextDestination(): string {
  if (typeof window === "undefined") return "/chat";
  const next = new URLSearchParams(window.location.search).get("next");
  if (
    !next ||
    !next.startsWith("/") ||
    next.startsWith("//") ||
    next.startsWith("/login") ||
    next.startsWith("/setup")
  ) {
    return "/chat";
  }
  return next;
}

export default function SetupPage() {
  const router = useRouter();
  const [phase, setPhase] = useState<Phase>("checking");
  const [setupToken, setSetupToken] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState<SetupError | null>(null);
  const submitting = useRef(false);
  const tokenInput = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (phase !== "checking") return;
    let active = true;
    void api.authStatus().then(
      (status) => {
        if (!active) return;
        if (status?.initialized === true && status.setup_token_required === false) {
          setPhase("redirecting");
          router.replace("/login");
        } else if (status?.initialized === false && status.setup_token_required === true) {
          setPhase("ready");
        } else {
          setPhase("unavailable");
        }
      },
      () => {
        if (active) setPhase("unavailable");
      },
    );
    return () => {
      active = false;
    };
  }, [phase, router]);

  useEffect(() => {
    return () => {
      submitting.current = false;
    };
  }, []);

  useEffect(() => {
    if (phase === "ready") tokenInput.current?.focus();
  }, [phase]);

  useEffect(() => {
    if (phase === "ready" && error?.field) document.getElementById(error.field)?.focus();
  }, [phase, error]);

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (submitting.current || phase !== "ready") return;
    const invalid = validate(setupToken, password, confirm);
    setError(invalid);
    if (invalid) return;

    submitting.current = true;
    setPhase("saving");
    try {
      const result = await api.initPassword(password, setupToken);
      if (!submitting.current) return;
      if (typeof result?.token !== "string" || !result.token.trim()) {
        setError({ message: "No sign-in token was returned. Try again." });
        setPhase("checking");
        return;
      }
      auth.setToken(result.token.trim());
      setPhase("redirecting");
      router.replace(resolveNextDestination());
    } catch (reason) {
      if (!submitting.current) return;
      const status = (reason as { status?: number } | null)?.status;
      setError(setupFailure(status, reason instanceof Error ? reason.message : ""));
      setPhase(status === 400 || status === 429 || status === 503 ? "ready" : "checking");
    } finally {
      submitting.current = false;
    }
  }

  if (phase === "checking" || phase === "redirecting") {
    return (
      <div role="status" className="flex min-h-dvh items-center justify-center text-muted-foreground">
        {phase === "checking" ? "Checking setup state…" : "Redirecting…"}
      </div>
    );
  }

  const unavailable = phase === "unavailable";
  const saving = phase === "saving";
  function fieldProps(id: Field, hint?: string) {
    const invalid = error?.field === id;
    return {
      id,
      type: "password",
      required: true,
      readOnly: saving,
      className: controlClass,
      "aria-invalid": invalid,
      "aria-describedby": invalid ? [hint, "setup-error"].filter(Boolean).join(" ") : hint,
    };
  }

  return (
    <main className="flex min-h-dvh">
      <div className="hidden flex-col items-center justify-center bg-primary p-12 text-center lg:flex lg:w-1/3">
        <span className="font-heading text-6xl font-semibold text-primary-foreground tracking-tight">
          {APP_CONFIG.name}
        </span>
      </div>
      <div className="flex w-full min-w-0 items-center justify-center bg-background p-4 sm:p-8 lg:w-2/3">
        <div className="w-full max-w-md space-y-6 py-8 lg:py-16">
          <h1 className="text-2xl font-semibold tracking-tight">
            {unavailable ? "Can't confirm setup state" : "Set the first password"}
          </h1>
          {unavailable ? (
            <div className="flex flex-col gap-4">
              <p role="alert" className="text-sm text-muted-foreground">
                Setup is unavailable until the server can confirm whether a password has already been set.
              </p>
              <Button type="button" className={controlClass} onClick={() => setPhase("checking")}>
                Retry
              </Button>
            </div>
          ) : (
            <form
              noValidate
              onSubmit={(event) => void submit(event)}
              onChange={() => setError(null)}
              className="flex flex-col gap-4"
            >
              <div className="space-y-2">
                <Label htmlFor="setup-token">Setup token</Label>
                <Input
                  {...fieldProps("setup-token", "token-hint")}
                  ref={tokenInput}
                  value={setupToken}
                  onChange={(event) => setSetupToken(event.target.value)}
                  autoComplete="off"
                  spellCheck={false}
                />
                <p id="token-hint" className="text-sm text-muted-foreground [overflow-wrap:anywhere]">
                  Use the token on the <code>[auth]</code> line in the server console, or the configured{" "}
                  <code>KUDETA_SETUP_TOKEN</code>.
                </p>
              </div>
              <div className="space-y-2">
                <Label htmlFor="password">New password</Label>
                <Input
                  {...fieldProps("password", "password-hint")}
                  value={password}
                  onChange={(event) => setPassword(event.target.value)}
                  autoComplete="new-password"
                />
                <p id="password-hint" className="text-sm text-muted-foreground">
                  At least 8 characters, up to 72 UTF-8 bytes.
                </p>
              </div>
              <div className="space-y-2">
                <Label htmlFor="confirm">Confirm password</Label>
                <Input
                  {...fieldProps("confirm")}
                  value={confirm}
                  onChange={(event) => setConfirm(event.target.value)}
                  autoComplete="new-password"
                />
              </div>
              {error && (
                <p id="setup-error" role="alert" className="text-sm text-destructive">
                  {error.message}
                </p>
              )}
              <Button type="submit" className={controlClass} disabled={saving}>
                {saving ? "Saving…" : "Set password and sign in"}
              </Button>
            </form>
          )}
        </div>
      </div>
    </main>
  );
}
