// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ArrowLeftIcon,
  CheckIcon,
  CopyIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  Loader2Icon,
  SearchIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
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
import type { LLMOAuthStartResponse, LLMProfile, LLMProviderCatalogEntry, LLMProviderCategory } from "@/lib/types";
import { cn } from "@/lib/utils";

type CategoryFilter = "all" | LLMProviderCategory;

const CATEGORIES: { value: CategoryFilter; label: string }[] = [
  { value: "all", label: "All" },
  { value: "oauth", label: "Browser sign-in" },
  { value: "device", label: "Device code" },
  { value: "api_key", label: "API key" },
  { value: "local", label: "Local" },
  { value: "bridge", label: "Bridge" },
];

const MAX_POLL_RETRIES = 3;

function authModeLabel(mode: LLMProviderCatalogEntry["auth_mode"]) {
  switch (mode) {
    case "oauth_pkce":
      return "Browser sign-in";
    case "device_code":
      return "Device code";
    case "api_key":
      return "API key";
    case "local":
      return "Local";
    case "gateway_bridge":
      return "Gateway";
  }
}

function isLoopbackHostname(hostname: string): boolean {
  const normalized = hostname
    .trim()
    .toLowerCase()
    .replace(/^\[|\]$/g, "");
  return normalized === "localhost" || normalized === "127.0.0.1" || normalized === "::1";
}

function providerGuidance(item: LLMProviderCatalogEntry): string | null {
  const description = item.description?.trim();
  if (description) return description;
  if (item.base_url && /<[^>]+>/.test(item.base_url)) {
    return "Replace the angle-bracket placeholders in Base URL with your own account or resource details.";
  }
  return null;
}

function basePollDelay(started: LLMOAuthStartResponse): number {
  return started.auth_mode === "device_code" ? Math.max(2, started.interval_seconds ?? 5) : 1.5;
}

function defaultPollStatus(started: LLMOAuthStartResponse): string {
  return started.auth_mode === "device_code"
    ? "Waiting for browser authorization…"
    : "2. Waiting for automatic sign-in confirmation...";
}

function formatSessionCountdown(seconds: number): string {
  if (seconds < 60) return `${seconds}s`;
  if (seconds < 3600) {
    const mins = Math.floor(seconds / 60);
    const secs = String(seconds % 60).padStart(2, "0");
    return `${mins}m ${secs}s`;
  }
  const hours = Math.floor(seconds / 3600);
  const mins = String(Math.floor((seconds % 3600) / 60)).padStart(2, "0");
  return `${hours}h ${mins}m`;
}

export function ProviderLoginDialog({
  open,
  onOpenChange,
  initialProviderId,
  targetProfile,
  addToPool = false,
  onConnected,
  onSelectPreset,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  initialProviderId?: string;
  targetProfile?: LLMProfile | null;
  addToPool?: boolean;
  onConnected: (profile: LLMProfile) => void;
  onSelectPreset: (provider: LLMProviderCatalogEntry) => void;
}) {
  const [providers, setProviders] = React.useState<LLMProviderCatalogEntry[]>([]);
  const [loadingList, setLoadingList] = React.useState(false);
  const [listError, setListError] = React.useState("");
  const [query, setQuery] = React.useState("");
  const [category, setCategory] = React.useState<CategoryFilter>("all");
  const [selected, setSelected] = React.useState<LLMProviderCatalogEntry | null>(null);

  const [profileName, setProfileName] = React.useState("");
  const [model, setModel] = React.useState("");
  const [domain, setDomain] = React.useState("");
  const [starting, setStarting] = React.useState(false);
  const [session, setSession] = React.useState<LLMOAuthStartResponse | null>(null);
  const [codeInput, setCodeInput] = React.useState("");
  const [completing, setCompleting] = React.useState(false);
  const [pollStatus, setPollStatus] = React.useState("");
  const [pollPaused, setPollPaused] = React.useState(false);
  const [pollError, setPollError] = React.useState("");
  const [flowError, setFlowError] = React.useState("");
  const [copiedKey, setCopiedKey] = React.useState("");
  const [nowMs, setNowMs] = React.useState(() => Date.now());
  const [sessionCompleted, setSessionCompleted] = React.useState(false);

  const pollTimerRef = React.useRef<number | null>(null);
  const flowRef = React.useRef(0);
  const triggerRef = React.useRef<HTMLElement | null>(null);
  const authorizeRef = React.useRef<HTMLAnchorElement>(null);

  const clearPollTimer = React.useCallback(() => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current);
      pollTimerRef.current = null;
    }
  }, []);

  const stopFlow = React.useCallback(() => {
    flowRef.current++;
    clearPollTimer();
  }, [clearPollTimer]);

  function close() {
    stopFlow();
    onOpenChange(false);
  }

  const restart = React.useCallback(() => {
    stopFlow();
    setStarting(false);
    setCompleting(false);
    setSession(null);
    setSessionCompleted(false);
    setCodeInput("");
    setFlowError("");
    setPollStatus("");
    setPollPaused(false);
    setPollError("");
    setCopiedKey("");
  }, [stopFlow]);

  const loadProviders = React.useCallback(async () => {
    const flow = flowRef.current;
    setLoadingList(true);
    setListError("");
    try {
      const list = await api.llmProviders();
      if (flow !== flowRef.current) return;
      setProviders(list);
      if (initialProviderId) {
        const match = list.find((item) => item.id === initialProviderId);
        if (!match || (match.auth_mode !== "oauth_pkce" && match.auth_mode !== "device_code")) {
          setListError("This provider is not available for sign-in. Check the provider settings and try again.");
          return;
        }
        setSelected(match);
        setModel(targetProfile?.model ?? match.default_model);
      }
    } catch (reason) {
      if (flow === flowRef.current)
        setListError(reason instanceof Error ? reason.message : "Could not load providers.");
    } finally {
      if (flow === flowRef.current) setLoadingList(false);
    }
  }, [initialProviderId, targetProfile]);

  React.useEffect(() => {
    restart();
    setSelected(null);
    if (!open) return;
    setQuery("");
    setCategory("all");
    setProfileName(targetProfile?.name ?? "");
    setModel(targetProfile?.model ?? "");
    setDomain("");
    void loadProviders();
    return stopFlow;
  }, [open, loadProviders, stopFlow, restart, targetProfile]);

  React.useEffect(() => {
    if (session) authorizeRef.current?.focus();
  }, [session]);

  const expiresAtMs = session?.expires_at ? Date.parse(session.expires_at) : Number.NaN;
  const hasExpiry = Boolean(session && Number.isFinite(expiresAtMs));
  const sessionExpired = hasExpiry && nowMs >= expiresAtMs;
  const remainingSec = hasExpiry ? Math.max(0, Math.ceil((expiresAtMs - nowMs) / 1000)) : null;

  React.useEffect(() => {
    if (!session || !hasExpiry || sessionCompleted) return;
    const expireNow = () => {
      clearPollTimer();
      setPollStatus("");
      setPollPaused(false);
      setPollError("");
    };
    const initialNow = Date.now();
    setNowMs(initialNow);
    if (initialNow >= expiresAtMs) {
      expireNow();
      return;
    }
    const timer = window.setInterval(() => {
      const current = Date.now();
      setNowMs(current);
      if (current >= expiresAtMs) {
        window.clearInterval(timer);
        expireNow();
      }
    }, 1000);
    return () => window.clearInterval(timer);
  }, [session, hasExpiry, expiresAtMs, sessionCompleted, clearPollTimer]);

  const filtered = React.useMemo(() => {
    const q = query.trim().toLowerCase();
    return providers.filter((item) => {
      if (category !== "all" && item.category !== category) return false;
      if (!q) return true;
      return (
        item.name.toLowerCase().includes(q) ||
        item.id.toLowerCase().includes(q) ||
        item.format.toLowerCase().includes(q) ||
        item.default_model.toLowerCase().includes(q) ||
        (item.sample_models?.some((sample) => sample.toLowerCase().includes(q)) ?? false) ||
        (item.description?.toLowerCase().includes(q) ?? false)
      );
    });
  }, [providers, category, query]);

  function connected(profile: LLMProfile) {
    stopFlow();
    setSessionCompleted(true);
    setPollStatus("");
    toast.success(addToPool ? `Backup account added to ${profile.name}` : `Signed in to ${profile.name}`);
    onConnected(profile);
    onOpenChange(false);
  }

  function schedulePoll(started: LLMOAuthStartResponse, flow: number, delay: number, consecutiveErrors = 0) {
    const timer = window.setTimeout(() => {
      void (async () => {
        if (flow !== flowRef.current) return;
        try {
          const res = await api.pollLLMOAuth(started.session_id);
          if (flow !== flowRef.current) return;
          if (res.status === "completed" && res.profile) {
            connected(res.profile);
            return;
          }
          if (pollTimerRef.current !== timer) return;
          if (res.status !== "pending" && res.status !== "slow_down") {
            restart();
            setFlowError(
              res.message ||
                (res.status === "expired"
                  ? "Sign-in expired. Start again to get a new link."
                  : res.status === "denied"
                    ? "The provider denied access. Start again to try another account."
                    : "Sign-in failed. Start again to retry."),
            );
            return;
          }
          if (consecutiveErrors > 0) {
            setPollError("");
            setPollStatus(defaultPollStatus(started));
          }
          const baseDelay = basePollDelay(started);
          const nextDelay =
            started.auth_mode === "device_code" ? Math.max(2, res.interval_seconds ?? baseDelay) : baseDelay;
          schedulePoll(started, flow, nextDelay, 0);
        } catch (reason) {
          if (flow !== flowRef.current || pollTimerRef.current !== timer) return;
          const nextErrors = consecutiveErrors + 1;
          if (nextErrors < MAX_POLL_RETRIES) {
            const retryDelay = Math.min(15, basePollDelay(started) * 2 ** nextErrors);
            setPollStatus(`Connection interrupted. Retrying sign-in check (${nextErrors}/${MAX_POLL_RETRIES})...`);
            schedulePoll(started, flow, retryDelay, nextErrors);
            return;
          }
          pollTimerRef.current = null;
          setPollStatus("");
          setPollPaused(true);
          setPollError(
            reason instanceof Error ? reason.message : "Could not check sign-in status. Try checking again.",
          );
        }
      })();
    }, delay * 1000);
    pollTimerRef.current = timer;
  }

  function resumePoll() {
    if (!session || completing || sessionExpired) return;
    const flow = flowRef.current;
    clearPollTimer();
    setPollPaused(false);
    setPollError("");
    setPollStatus(defaultPollStatus(session));
    schedulePoll(session, flow, 0, 0);
  }

  function pickProvider(provider: LLMProviderCatalogEntry) {
    if (provider.auth_mode === "oauth_pkce" || provider.auth_mode === "device_code") {
      setSelected(provider);
      setProfileName(targetProfile?.name ?? "");
      setModel(targetProfile?.model ?? provider.default_model);
      setDomain("");
      setSession(null);
      setCodeInput("");
      setFlowError("");
      setPollStatus("");
      setPollPaused(false);
      setPollError("");
      return;
    }
    onSelectPreset(provider);
    close();
  }

  const missingEnv = Boolean(selected?.env_required && selected.env_required.length > 0 && !selected.env_configured);

  const alternativeProvider = React.useMemo(() => {
    const altId = session?.recommended_alternative || selected?.recommended_alternative;
    if (!altId) return null;
    return providers.find((item) => item.id === altId) ?? null;
  }, [providers, selected, session]);

  function switchToAlternative() {
    if (!alternativeProvider) return;
    restart();
    setSelected(alternativeProvider);
    setModel(targetProfile?.model ?? alternativeProvider.default_model);
    setDomain("");
  }

  async function startFlow(event: React.FormEvent) {
    event.preventDefault();
    if (!selected || starting || missingEnv) return;
    const flow = ++flowRef.current;
    setStarting(true);
    setFlowError("");
    setPollStatus("");
    setPollPaused(false);
    setPollError("");
    const canAutoCallback = typeof window !== "undefined" && isLoopbackHostname(window.location.hostname);
    try {
      const started = await api.startLLMOAuth({
        provider_id: selected.id,
        auto_callback: canAutoCallback,
        ...(targetProfile ? { profile_id: targetProfile.id } : {}),
        ...(addToPool ? { add_to_pool: true } : {}),
        ...(!addToPool && profileName.trim() ? { profile_name: profileName.trim() } : {}),
        ...(!addToPool && model.trim() ? { model: model.trim() } : {}),
        ...(domain.trim() ? { domain: domain.trim() } : {}),
      });
      if (flow !== flowRef.current) return;
      setSessionCompleted(false);
      setNowMs(Date.now());
      setSession(started);
      const startedExpiry = started.expires_at ? Date.parse(started.expires_at) : Number.NaN;
      const alreadyExpired = Number.isFinite(startedExpiry) && Date.now() >= startedExpiry;
      if (!alreadyExpired && (started.auth_mode === "device_code" || started.auto_callback)) {
        setPollStatus(defaultPollStatus(started));
        schedulePoll(started, flow, basePollDelay(started), 0);
      }
    } catch (reason) {
      if (flow === flowRef.current) setFlowError(reason instanceof Error ? reason.message : "Failed to start sign-in");
    } finally {
      if (flow === flowRef.current) setStarting(false);
    }
  }

  async function completePKCE(event: React.FormEvent) {
    event.preventDefault();
    const expired = sessionExpired || (hasExpiry && Date.now() >= expiresAtMs);
    if (!session || completing || expired) return;
    if (!codeInput.trim()) {
      setFlowError("Paste the authorization code or callback URL");
      return;
    }
    const flow = flowRef.current;
    clearPollTimer();
    setCompleting(true);
    setFlowError("");
    setPollError("");
    setPollPaused(false);
    try {
      const res = await api.completeLLMOAuth(session.session_id, codeInput.trim());
      if (flow === flowRef.current) connected(res.profile);
    } catch (reason) {
      if (flow !== flowRef.current) return;
      setCompleting(false);
      setFlowError(reason instanceof Error ? reason.message : "Could not verify the code.");
      if (session.auto_callback && !(hasExpiry && Date.now() >= expiresAtMs)) {
        setPollPaused(false);
        setPollError("");
        setPollStatus(defaultPollStatus(session));
        schedulePoll(session, flow, basePollDelay(session), 0);
      }
    }
  }

  async function copyText(key: string, value: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedKey(key);
      setTimeout(() => setCopiedKey((cur) => (cur === key ? "" : cur)), 1500);
    } catch {
      toast.error("Copy failed; select the text manually");
    }
  }

  const isInteractive = selected && (selected.auth_mode === "oauth_pkce" || selected.auth_mode === "device_code");

  return (
    <Dialog open={open} onOpenChange={(next) => (next ? onOpenChange(true) : close())}>
      <DialogContent
        className="flex max-h-[88dvh] flex-col gap-0 p-0 [overflow-wrap:anywhere] sm:max-w-2xl"
        onOpenAutoFocus={() => {
          triggerRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        }}
        onCloseAutoFocus={(event) => {
          if (triggerRef.current?.isConnected) {
            event.preventDefault();
            triggerRef.current.focus();
          }
        }}
      >
        <DialogHeader className="border-b px-4 py-4 sm:px-5">
          <DialogTitle className="flex items-center gap-2 pr-8 text-base leading-snug font-semibold">
            {selected && !initialProviderId && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="size-11 sm:size-8"
                aria-label="Back to provider list"
                onClick={() => {
                  restart();
                  setSelected(null);
                }}
              >
                <ArrowLeftIcon className="size-4" />
              </Button>
            )}
            <KeyRoundIcon className="size-4 shrink-0" />
            {addToPool && targetProfile
              ? `Add backup account to ${targetProfile.name}`
              : selected?.name || "Connect a provider"}
          </DialogTitle>
          <DialogDescription>
            {addToPool && targetProfile
              ? `Sign in with a different ${selected?.name ?? initialProviderId} account. Your primary account stays connected.`
              : selected
                ? session
                  ? "Keep this dialog open while you sign in."
                  : "Check the model and give this profile a name you’ll recognize."
                : "Choose a provider to sign in, enter an API key or connect a local model."}
          </DialogDescription>
        </DialogHeader>

        {!isInteractive ? (
          <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4 sm:p-5">
            <div className="grid gap-1.5" hidden={!!initialProviderId}>
              <Label htmlFor="provider-search">Search providers</Label>
              <div className="relative">
                <SearchIcon className="text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2" />
                <Input
                  id="provider-search"
                  value={query}
                  onChange={(event) => setQuery(event.target.value)}
                  placeholder="Search Anthropic, Codex, Antigravity, Copilot, Kimi, Ollama…"
                  className="pl-9"
                />
              </div>
            </div>

            <fieldset className="flex min-w-0 flex-wrap gap-1.5 border-0 p-0" hidden={!!initialProviderId}>
              <legend className="sr-only">Provider category</legend>
              {CATEGORIES.map((item) => {
                const active = category === item.value;
                return (
                  <Button
                    key={item.value}
                    type="button"
                    size="sm"
                    variant={active ? "default" : "outline"}
                    aria-pressed={active}
                    onClick={() => setCategory(item.value)}
                  >
                    {item.label}
                  </Button>
                );
              })}
            </fieldset>

            <div className="min-h-32 flex-1 overflow-y-auto rounded-md border">
              {loadingList ? (
                <div role="status" className="text-muted-foreground flex items-center justify-center gap-2 p-8 text-sm">
                  <Loader2Icon className="size-4 motion-safe:animate-spin" />
                  Loading providers…
                </div>
              ) : listError ? (
                <div className="flex flex-col items-center gap-3 p-8 text-center">
                  <p role="alert" className="text-destructive text-sm">
                    {listError}
                  </p>
                  <Button type="button" size="sm" variant="outline" onClick={() => void loadProviders()}>
                    Retry
                  </Button>
                </div>
              ) : filtered.length === 0 ? (
                <div className="text-muted-foreground p-8 text-center text-sm">No matching providers.</div>
              ) : (
                <ul className="divide-y">
                  {filtered.map((item) => {
                    const guidance = providerGuidance(item);
                    return (
                      <li key={item.id}>
                        <button
                          type="button"
                          onClick={() => pickProvider(item)}
                          className="hover:bg-muted/50 focus-visible:ring-ring flex w-full items-start justify-between gap-3 px-4 py-3 text-left transition-colors focus-visible:ring-2 focus-visible:outline-none"
                        >
                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="text-sm font-medium">{item.name}</span>
                              <Badge variant="outline" className="text-xs">
                                {authModeLabel(item.auth_mode)}
                              </Badge>
                              <Badge variant="secondary" className="font-mono text-xs">
                                {item.format}
                              </Badge>
                              {item.env_required && item.env_required.length > 0 && !item.env_configured && (
                                <Badge
                                  variant="outline"
                                  className="h-auto max-w-full whitespace-normal border-amber-500/50 text-xs text-amber-800 dark:text-amber-300"
                                >
                                  Needs {item.env_required.join(", ")}
                                </Badge>
                              )}
                            </div>
                            {(item.default_model || item.base_url) && (
                              <p className="text-muted-foreground mt-0.5 truncate font-mono text-xs">
                                {item.default_model}
                                {item.default_model && item.base_url ? " · " : ""}
                                {item.base_url}
                              </p>
                            )}
                            {guidance && (
                              <p className="text-muted-foreground mt-1 text-xs leading-relaxed">{guidance}</p>
                            )}
                          </div>
                          <span className="text-muted-foreground shrink-0 self-center text-xs">
                            {item.auth_mode === "oauth_pkce" || item.auth_mode === "device_code"
                              ? "Sign in"
                              : "Use preset"}
                          </span>
                        </button>
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          </div>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-5">
            {!session ? (
              <form onSubmit={startFlow} className="grid grid-cols-1 gap-4">
                {selected.description?.trim() && (
                  <p className="text-muted-foreground text-sm leading-relaxed">{selected.description.trim()}</p>
                )}
                {selected.loopback_blocked && alternativeProvider && (
                  <div className="bg-muted/40 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2.5 text-xs leading-relaxed">
                    <span className="text-muted-foreground">
                      Docker cannot receive the local browser callback automatically. Switch to{" "}
                      <span className="text-foreground font-medium">{alternativeProvider.name}</span> to sign in without
                      copying a redirect URL.
                    </span>
                    <Button type="button" size="sm" variant="outline" onClick={switchToAlternative}>
                      Use Device Code
                    </Button>
                  </div>
                )}
                {missingEnv && selected.env_required && (
                  <div
                    role="alert"
                    className="rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-xs leading-relaxed text-amber-900 dark:text-amber-200"
                  >
                    <p className="font-medium">Required server environment variables are not configured.</p>
                    <p className="mt-1">
                      Set{" "}
                      {selected.env_required.map((envName, idx) => (
                        <React.Fragment key={envName}>
                          {idx > 0 && ", "}
                          <code className="rounded bg-amber-500/15 px-1 py-0.5 font-mono text-[11px]">{envName}</code>
                        </React.Fragment>
                      ))}{" "}
                      in the server environment before starting sign-in.
                    </p>
                  </div>
                )}
                {!addToPool && (
                  <>
                    <div className="grid gap-1.5">
                      <Label htmlFor="oauth-profile-name">Profile name (optional)</Label>
                      <Input
                        id="oauth-profile-name"
                        value={profileName}
                        onChange={(event) => setProfileName(event.target.value)}
                        placeholder={selected.name}
                      />
                    </div>
                    <div className="grid gap-1.5">
                      <Label htmlFor="oauth-model">Model</Label>
                      <Input
                        id="oauth-model"
                        value={model}
                        onChange={(event) => setModel(event.target.value)}
                        placeholder={selected.default_model}
                      />
                    </div>
                  </>
                )}
                {selected.supports_domain && (
                  <div className="grid gap-1.5">
                    <Label htmlFor="oauth-domain">Enterprise / self-hosted domain (optional)</Label>
                    <Input
                      id="oauth-domain"
                      value={domain}
                      onChange={(event) => setDomain(event.target.value)}
                      placeholder="Leave empty for public cloud, or e.g. github.company.com"
                    />
                  </div>
                )}
                {flowError && (
                  <p role="alert" className="text-destructive text-sm">
                    {flowError}
                  </p>
                )}
                <Button type="submit" disabled={starting || missingEnv} className="min-h-11">
                  {starting && <Loader2Icon className="size-4 motion-safe:animate-spin" />}
                  {selected.auth_mode === "device_code" ? "Generate device code" : "Start sign-in"}
                </Button>
              </form>
            ) : session.auth_mode === "oauth_pkce" ? (
              (() => {
                const manualPasteForm = (
                  <form onSubmit={completePKCE} className="grid grid-cols-1 gap-3">
                    {session.auto_callback === false && (
                      <div className="bg-muted/40 text-muted-foreground flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-xs leading-relaxed">
                        <span>
                          Docker or remote hosts cannot catch the local redirect automatically, so paste the redirect
                          URL or authorization code below to complete sign-in.
                        </span>
                        {alternativeProvider && (
                          <Button type="button" size="sm" variant="outline" onClick={switchToAlternative}>
                            Use Device Code instead
                          </Button>
                        )}
                      </div>
                    )}
                    <p className="text-muted-foreground text-sm">
                      {session.instructions || "Paste the code or the full address from the redirected tab."}
                    </p>
                    <div className="grid gap-2">
                      <Label htmlFor="oauth-code-input">Authorization code or callback URL</Label>
                      <Input
                        id="oauth-code-input"
                        value={codeInput}
                        disabled={completing || sessionExpired}
                        onChange={(event) => setCodeInput(event.target.value)}
                        autoComplete="off"
                        spellCheck={false}
                      />
                    </div>
                    <Button
                      type="submit"
                      disabled={completing || sessionExpired || !codeInput.trim()}
                      className="min-h-11"
                    >
                      {completing && <Loader2Icon className="size-4 motion-safe:animate-spin" />}
                      {completing ? "Verifying code…" : "Complete sign-in"}
                    </Button>
                  </form>
                );

                return (
                  <div className="grid grid-cols-1 gap-4">
                    <div className="grid gap-2">
                      <h3 className="font-semibold">1. Sign in in your browser</h3>
                      {session.authorize_url && (
                        <div className="flex flex-wrap items-center gap-2">
                          {sessionExpired ? (
                            <Button type="button" disabled className="min-h-11">
                              Open sign-in page
                              <ExternalLinkIcon aria-hidden="true" />
                            </Button>
                          ) : (
                            <Button asChild className="min-h-11">
                              <a
                                ref={authorizeRef}
                                href={session.authorize_url}
                                target="_blank"
                                rel="noopener noreferrer"
                              >
                                Open sign-in page
                                <ExternalLinkIcon aria-hidden="true" />
                              </a>
                            </Button>
                          )}
                          <Button
                            type="button"
                            variant="outline"
                            className="min-h-11"
                            disabled={sessionExpired}
                            onClick={() => void copyText("auth-url", session.authorize_url ?? "")}
                          >
                            {copiedKey === "auth-url" ? <CheckIcon /> : <CopyIcon />}
                            {copiedKey === "auth-url" ? "Copied" : "Copy link"}
                          </Button>
                        </div>
                      )}
                      {!sessionExpired && remainingSec !== null && (
                        <p
                          className={cn(
                            "text-xs tabular-nums",
                            remainingSec <= 60
                              ? "font-medium text-amber-800 dark:text-amber-300"
                              : "text-muted-foreground",
                          )}
                        >
                          Sign-in link expires in {formatSessionCountdown(remainingSec)}
                        </p>
                      )}
                    </div>
                    {sessionExpired && (
                      <div
                        role="alert"
                        className="border-destructive/40 bg-destructive/5 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2.5 text-sm"
                      >
                        <span className="text-destructive">
                          This sign-in session has expired. Start over to get a new link.
                        </span>
                        <Button type="button" size="sm" variant="outline" onClick={restart}>
                          Start over
                        </Button>
                      </div>
                    )}
                    {!sessionExpired && pollStatus && !completing && (
                      <p role="status" className="flex items-center gap-2 font-medium">
                        <Loader2Icon aria-hidden="true" className="size-4 shrink-0 motion-safe:animate-spin" />
                        {pollStatus}
                      </p>
                    )}
                    {!sessionExpired && pollPaused && !completing && (
                      <div
                        role="alert"
                        className="border-destructive/40 bg-destructive/5 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm"
                      >
                        <span className="text-destructive">{pollError || "Could not check sign-in status."}</span>
                        <Button type="button" size="sm" variant="outline" onClick={resumePoll}>
                          Retry check
                        </Button>
                      </div>
                    )}
                    {session.auto_callback ? (
                      <details className="border-t pt-2">
                        <summary className="focus-visible:outline-ring cursor-pointer rounded py-3 font-medium focus-visible:outline-2">
                          Having trouble with the redirect? Paste code or callback URL manually
                        </summary>
                        {manualPasteForm}
                      </details>
                    ) : (
                      <div className="grid grid-cols-1 gap-3 border-t pt-3">
                        <h3 className="font-semibold">2. Paste your code or callback URL</h3>
                        {manualPasteForm}
                      </div>
                    )}
                    {!sessionExpired && flowError && (
                      <p role="alert" className="text-destructive text-sm">
                        {flowError}
                      </p>
                    )}
                  </div>
                );
              })()
            ) : (
              <div className="grid grid-cols-1 gap-4">
                <p className="text-muted-foreground text-sm">{session.instructions}</p>
                <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border p-4">
                  <div>
                    <p className="text-muted-foreground text-xs">One-time verification code</p>
                    <p className="mt-1 select-all font-mono text-2xl font-semibold tracking-wider">
                      {session.user_code}
                    </p>
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={sessionExpired}
                    onClick={() => void copyText("user-code", session.user_code ?? "")}
                  >
                    {copiedKey === "user-code" ? <CheckIcon className="size-3.5" /> : <CopyIcon className="size-3.5" />}
                    {copiedKey === "user-code" ? "Copied" : "Copy code"}
                  </Button>
                </div>
                {!sessionExpired && remainingSec !== null && (
                  <p
                    className={cn(
                      "text-xs tabular-nums",
                      remainingSec <= 60 ? "font-medium text-amber-800 dark:text-amber-300" : "text-muted-foreground",
                    )}
                  >
                    Verification code expires in {formatSessionCountdown(remainingSec)}
                  </p>
                )}
                {(session.verification_uri_complete || session.verification_uri) &&
                  (sessionExpired ? (
                    <Button type="button" variant="outline" disabled className="min-h-11">
                      Open verification page
                      <ExternalLinkIcon className="size-4" aria-hidden="true" />
                    </Button>
                  ) : (
                    <a
                      ref={authorizeRef}
                      href={session.verification_uri_complete || session.verification_uri}
                      target="_blank"
                      rel="noopener noreferrer"
                      className={cn(
                        "border-input bg-background hover:bg-accent inline-flex min-h-11 items-center justify-center gap-2 rounded-md border px-4 py-2 text-sm font-medium transition-colors",
                      )}
                    >
                      Open verification page
                      <ExternalLinkIcon className="size-4" aria-hidden="true" />
                    </a>
                  ))}
                {sessionExpired && (
                  <div
                    role="alert"
                    className="border-destructive/40 bg-destructive/5 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2.5 text-sm"
                  >
                    <span className="text-destructive">
                      This device code has expired. Start over to generate a new code.
                    </span>
                    <Button type="button" size="sm" variant="outline" onClick={restart}>
                      Start over
                    </Button>
                  </div>
                )}
                {!sessionExpired && pollStatus && (
                  <p role="status" className="text-muted-foreground flex items-center gap-2 text-sm">
                    <Loader2Icon className="size-4 motion-safe:animate-spin" />
                    {pollStatus}
                  </p>
                )}
                {!sessionExpired && pollPaused && (
                  <div
                    role="alert"
                    className="border-destructive/40 bg-destructive/5 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm"
                  >
                    <span className="text-destructive">{pollError || "Could not check sign-in status."}</span>
                    <Button type="button" size="sm" variant="outline" onClick={resumePoll}>
                      Retry check
                    </Button>
                  </div>
                )}
                {!sessionExpired && flowError && (
                  <p role="alert" className="text-destructive text-sm">
                    {flowError}
                  </p>
                )}
              </div>
            )}
          </div>
        )}

        <DialogFooter className="m-0 flex-row flex-wrap justify-end border-t px-4 py-3 sm:px-5">
          {session && (
            <Button type="button" variant="ghost" className="min-h-11" onClick={restart}>
              Restart
            </Button>
          )}
          <Button type="button" variant="outline" className="min-h-11" onClick={close}>
            Close
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
