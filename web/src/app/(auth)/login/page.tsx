// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { useEffect, useRef, useState } from "react";

import { useRouter } from "next/navigation";

import { AlertTriangle, ShieldCheck } from "lucide-react";

import { KudetaMark } from "@/components/kudeta-mark";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { APP_CONFIG } from "@/config/app-config";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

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

export default function LoginPage() {
  const router = useRouter();
  const [username, setUsername] = useState("KUDETA");
  const [password, setPassword] = useState("");
  const [totp, setTotp] = useState("");
  const [needTotp, setNeedTotp] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);
  const [agreed, setAgreed] = useState(false);
  const [termsOpen, setTermsOpen] = useState(false);
  const [readToEnd, setReadToEnd] = useState(false);
  const termsBodyRef = useRef<HTMLElement>(null);

  // The agree button unlocks only after the reader reaches the bottom, with an
  // 8px tolerance for sub-pixel scroll heights.
  function onTermsScroll() {
    const body = termsBodyRef.current;
    if (body && body.scrollTop + body.clientHeight >= body.scrollHeight - 8) setReadToEnd(true);
  }

  useEffect(() => {
    if (!termsOpen) return;
    setReadToEnd(false);
    const body = termsBodyRef.current;
    if (body && body.scrollHeight <= body.clientHeight + 8) setReadToEnd(true);
  }, [termsOpen]);

  useEffect(() => {
    const token = auth.getToken();
    if (token) {
      // The cookie can trail storage after an upgrade; sync it, then hard
      // navigate so a stale guard or route cache cannot bounce back here.
      auth.setToken(token);
      window.location.replace(resolveNextDestination());
      return;
    }
    api
      .authStatus()
      .then(({ initialized }) => {
        if (!initialized) router.replace("/setup");
      })
      .catch(() => setError("Can't reach the backend service"))
      .finally(() => setChecking(false));
  }, [router]);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!agreed) {
      setError("Read and agree to the terms of use first");
      return;
    }
    setLoading(true);
    setError("");
    try {
      const { token } = await api.login(username.trim() || "KUDETA", password, needTotp ? totp : undefined);
      auth.setToken(token);
      window.location.replace(resolveNextDestination());
    } catch (reason) {
      if (reason instanceof Error && (reason as Error & { totpRequired?: boolean }).totpRequired) {
        setNeedTotp(true);
        setError(needTotp ? "Incorrect authentication code" : "Enter the code from your authenticator app");
      } else if (reason instanceof Error && reason.message.trim() !== "") {
        setError(reason.message);
      } else {
        setError("Incorrect username or password");
      }
    } finally {
      setLoading(false);
    }
  }

  if (checking) {
    return (
      <div role="status" className="flex min-h-dvh items-center justify-center text-muted-foreground">
        Checking sign-in state…
      </div>
    );
  }

  return (
    <main className="flex min-h-dvh">
      <div className="hidden items-center justify-center gap-3 bg-primary p-12 text-primary-foreground lg:flex lg:w-1/3">
        <KudetaMark className="size-11 shrink-0" />
        <span className="font-heading font-semibold text-5xl tracking-tight">{APP_CONFIG.name}</span>
      </div>

      <div className="flex w-full items-center justify-center bg-background p-8 lg:w-2/3">
        <div className="w-full max-w-md space-y-10 py-8 lg:py-16">
          <div className="space-y-4 text-center">
            <h1 className="text-2xl font-semibold tracking-tight">Sign in</h1>
            <p className="mx-auto max-w-xl text-muted-foreground">
              Enter your credentials to sign in to {APP_CONFIG.name}.
            </p>
          </div>
          <form onSubmit={submit} className="flex flex-col gap-4">
            <div className="space-y-1.5">
              <Label htmlFor="username">Username</Label>
              <Input
                id="username"
                value={username}
                onChange={(event) => setUsername(event.target.value)}
                autoComplete="username"
                className="bg-background"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="password">Password</Label>
              <Input
                id="password"
                type="password"
                value={password}
                onChange={(event) => setPassword(event.target.value)}
                placeholder="Enter your password"
                autoFocus
                autoComplete="current-password"
              />
            </div>
            {needTotp && (
              <div className="space-y-1.5">
                <Label htmlFor="totp">Authentication code</Label>
                <Input
                  id="totp"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  maxLength={12}
                  value={totp}
                  onChange={(event) => setTotp(event.target.value)}
                  placeholder="6-digit code or recovery code"
                  autoFocus
                />
              </div>
            )}
            <div className="flex items-start gap-2">
              <Checkbox
                id="agree-terms"
                checked={agreed}
                onCheckedChange={(value) => setAgreed(value === true)}
                className="mt-0.5"
              />
              <div className="text-sm font-normal leading-relaxed text-muted-foreground">
                <Label htmlFor="agree-terms" className="font-normal">
                  I have read and agree to
                </Label>{" "}
                <button
                  type="button"
                  onClick={() => setTermsOpen(true)}
                  className="font-medium text-primary underline-offset-4 hover:underline"
                >
                  terms of use
                </button>
              </div>
            </div>
            {error && (
              <p role="alert" className="text-sm text-destructive">
                {error}
              </p>
            )}
            <Button type="submit" className="w-full" disabled={loading || !password || !agreed || (needTotp && !totp)}>
              {loading ? "Signing in…" : "Sign in"}
            </Button>
          </form>
        </div>
      </div>

      <Dialog open={termsOpen} onOpenChange={setTermsOpen}>
        <DialogContent
          className="gap-0 p-0 sm:max-w-2xl"
          onOpenAutoFocus={(event) => {
            event.preventDefault();
            termsBodyRef.current?.focus();
          }}
        >
          <DialogHeader className="flex-row items-center gap-3 border-b px-6 py-4">
            <div className="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">
              <ShieldCheck className="size-5" />
            </div>
            <div className="space-y-0.5">
              <DialogTitle className="text-base">{APP_CONFIG.name} terms of use and disclaimer</DialogTitle>
              <p className="text-xs text-muted-foreground">
                Version v1.1 · Effective 2026-10-11 · Read the terms before signing in
              </p>
            </div>
          </DialogHeader>

          <section
            ref={termsBodyRef}
            onScroll={onTermsScroll}
            tabIndex={-1}
            aria-label="Terms of use"
            className="max-h-[60vh] space-y-5 overflow-y-auto px-6 py-5 text-sm leading-relaxed text-muted-foreground"
          >
            <p className="rounded-lg border bg-muted/40 p-3 text-foreground/80">
              This notice is the agreement between you and the {APP_CONFIG.name} authors and contributors for use of
              this software. Read every article before signing in, especially the marked disclaimer, liability, and
              prohibition clauses.
              <span className="font-medium text-foreground">
                {" "}
                Downloading, installing, accessing, or using the software means you accept all of it.
              </span>
            </p>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  1
                </span>
                Article 1 · License
              </h4>
              <p className="pl-7">
                {APP_CONFIG.name} is licensed under the GNU Affero General Public License v3.0 or later
                (AGPL-3.0-or-later). You may use, copy, modify, and distribute it under that license. If you modify the
                software and let users interact with it over a network, offer those users the corresponding source as
                the license requires. The LICENSE file contains the full terms.
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  2
                </span>
                Article 2 · Permitted use
              </h4>
              <p className="pl-7">
                Use {APP_CONFIG.name} for study, code research, and verification in environments you control. You may
                test third-party systems when their owner authorizes it, and test within a bug bounty or disclosure
                program's written scope under its rules. Keep proof of authorization, stay in scope, and judge the
                safety of each action the software takes for you.
              </p>
            </section>

            <section className="space-y-2">
              <h4 className="flex items-center gap-2 font-medium text-destructive">
                <span className="flex size-5 items-center justify-center rounded-md bg-destructive/10 text-xs font-semibold text-destructive">
                  3
                </span>
                <AlertTriangle className="size-4" />
                Article 3 · Prohibited conduct
              </h4>
              <ul className="ml-7 list-decimal space-y-1.5 rounded-lg border border-destructive/20 bg-destructive/5 p-3 pl-8 text-foreground/80 marker:text-destructive/70">
                <li>
                  Scanning, probing, exploiting, or attacking a system without the owner's explicit authorization, or
                  beyond the granted scope.
                </li>
                <li>
                  Illegal intrusion, data theft, extortion, denial of service (DoS/DDoS), or other destructive or
                  criminal activity.
                </li>
                <li>
                  Removing, altering, or bypassing a copyright, license, or security notice in the software or its
                  output.
                </li>
                <li>Any conduct that breaks the laws, regulations, or regulatory rules that apply to you.</li>
              </ul>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  4
                </span>
                Article 4 · Intellectual property
              </h4>
              <p className="pl-7">
                Copyright and related rights belong to the authors and contributors, who grant you the rights set by
                AGPL-3.0. Beyond that license, this notice grants no express or implied rights.
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  5
                </span>
                Article 5 · Data and privacy
              </h4>
              <p className="pl-7">
                {APP_CONFIG.name} is self-hosted. Configured model providers, notification services, and other
                integrations may receive data when used. Review those services before sending sensitive information. You
                are responsible for the data you process and the services you configure.
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  6
                </span>
                Article 6 · Compliance and liability
              </h4>
              <p className="pl-7">
                Follow the laws and regulations that apply to you on cybersecurity, data protection, privacy, and
                computer crime, including the rules for security researchers and penetration testers in your
                jurisdiction.
                <span className="font-medium text-foreground">
                  {" "}
                  You alone bear the legal consequences of breaking those rules or this notice.
                </span>
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  7
                </span>
                Article 7 · Disclaimer and liability
              </h4>
              <p className="pl-7">
                The software comes "AS IS" and "AS AVAILABLE", with no express or implied warranty, including
                merchantability, fitness for a purpose, accuracy, and non-infringement. To the extent the law allows,
                the authors and contributors are not liable for direct, indirect, incidental, special, or consequential
                loss from using the software or being unable to use it, including data loss, system damage, business
                interruption, lost profit, or legal disputes.
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  8
                </span>
                Article 8 · Changes and interpretation
              </h4>
              <p className="pl-7">
                The authors may update this notice as laws or the project require. The new version ships with the
                project and applies from its publication date. Continued use accepts the revised terms. To the extent
                the law allows, the authors have the final say on interpretation. If one provision is invalid, the rest
                stays in force.
              </p>
            </section>
          </section>

          <DialogFooter className="mx-0 mb-0 flex-col items-stretch gap-2 rounded-b-xl px-6 sm:flex-row sm:items-center sm:justify-between">
            <p role="status" className="text-xs text-muted-foreground">
              {readToEnd ? "Terms read to the end" : "Scroll to the end to accept"}
            </p>
            <DialogClose asChild>
              <Button
                type="button"
                disabled={!readToEnd}
                onClick={() => {
                  setAgreed(true);
                  setError("");
                }}
              >
                I have read and agree to all the terms
              </Button>
            </DialogClose>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </main>
  );
}
