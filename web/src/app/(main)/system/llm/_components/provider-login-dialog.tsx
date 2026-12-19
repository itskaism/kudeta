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
  { value: "oauth", label: "OAuth" },
  { value: "device", label: "Device code" },
  { value: "api_key", label: "API key" },
  { value: "local", label: "Local" },
  { value: "bridge", label: "Bridge" },
];

function authModeLabel(mode: LLMProviderCatalogEntry["auth_mode"]) {
  switch (mode) {
    case "oauth_pkce":
      return "OAuth PKCE";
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

export function ProviderLoginDialog({
  open,
  onOpenChange,
  initialProviderId,
  targetProfile,
  onConnected,
  onSelectPreset,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  initialProviderId?: string;
  targetProfile?: LLMProfile | null;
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
  const [flowError, setFlowError] = React.useState("");
  const [copiedKey, setCopiedKey] = React.useState("");

  const pollTimerRef = React.useRef<number | null>(null);
  const activePollSessionRef = React.useRef("");

  const stopPolling = React.useCallback(() => {
    activePollSessionRef.current = "";
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current);
      pollTimerRef.current = null;
    }
  }, []);

  React.useEffect(() => {
    return () => {
      stopPolling();
    };
  }, [stopPolling]);

  const loadProviders = React.useCallback(async () => {
    setLoadingList(true);
    setListError("");
    try {
      const list = await api.llmProviders();
      setProviders(list);
      if (initialProviderId) {
        const match = list.find((item) => item.id === initialProviderId) ?? null;
        if (match) {
          setSelected(match);
          setProfileName(targetProfile?.name ?? "");
          setModel(targetProfile?.model ?? match.default_model);
        }
      }
    } catch (reason) {
      setListError(reason instanceof Error ? reason.message : "Failed to load providers");
    } finally {
      setLoadingList(false);
    }
  }, [initialProviderId, targetProfile]);

  React.useEffect(() => {
    if (!open) {
      stopPolling();
      setSession(null);
      setCodeInput("");
      setFlowError("");
      setPollStatus("");
      setCopiedKey("");
      return;
    }
    setQuery("");
    setCategory("all");
    setSelected(null);
    setProfileName(targetProfile?.name ?? "");
    setModel(targetProfile?.model ?? "");
    setDomain("");
    setSession(null);
    setCodeInput("");
    setFlowError("");
    setPollStatus("");
    void loadProviders();
  }, [open, loadProviders, stopPolling, targetProfile]);

  const filtered = React.useMemo(() => {
    const q = query.trim().toLowerCase();
    return providers.filter((item) => {
      if (category !== "all" && item.category !== category) return false;
      if (!q) return true;
      return (
        item.name.toLowerCase().includes(q) ||
        item.id.toLowerCase().includes(q) ||
        item.format.toLowerCase().includes(q) ||
        item.default_model.toLowerCase().includes(q)
      );
    });
  }, [providers, category, query]);

  const schedulePoll = React.useCallback(
    (sessionId: string, delaySec: number) => {
      stopPolling();
      activePollSessionRef.current = sessionId;
      pollTimerRef.current = window.setTimeout(async () => {
        if (activePollSessionRef.current !== sessionId) return;
        try {
          const res = await api.pollLLMOAuth(sessionId);
          if (activePollSessionRef.current !== sessionId) return;
          if (res.status === "completed" && res.profile) {
            stopPolling();
            toast.success(`Connected: ${res.profile.name}`);
            onConnected(res.profile);
            onOpenChange(false);
            return;
          }
          if (res.status === "expired" || res.status === "denied") {
            stopPolling();
            setPollStatus("");
            setFlowError(res.message || `Sign-in ${res.status}.`);
            return;
          }
          const nextDelay = Math.max(2, res.interval_seconds ?? delaySec);
          setPollStatus(
            res.status === "slow_down"
              ? `Waiting for authorization (polling every ${nextDelay}s)…`
              : "Waiting for browser authorization…",
          );
          schedulePoll(sessionId, nextDelay);
        } catch (reason) {
          if (activePollSessionRef.current !== sessionId) return;
          stopPolling();
          setPollStatus("");
          setFlowError(reason instanceof Error ? reason.message : "Device-code poll failed");
        }
      }, delaySec * 1000);
    },
    [onConnected, onOpenChange, stopPolling],
  );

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
      return;
    }
    onSelectPreset(provider);
    onOpenChange(false);
  }

  async function startFlow(event: React.FormEvent) {
    event.preventDefault();
    if (!selected || starting) return;
    setStarting(true);
    setFlowError("");
    setPollStatus("");
    try {
      const started = await api.startLLMOAuth({
        provider_id: selected.id,
        ...(targetProfile ? { profile_id: targetProfile.id } : {}),
        ...(profileName.trim() ? { profile_name: profileName.trim() } : {}),
        ...(model.trim() ? { model: model.trim() } : {}),
        ...(domain.trim() ? { domain: domain.trim() } : {}),
      });
      setSession(started);
      if (started.auth_mode === "device_code") {
        setPollStatus("Waiting for browser authorization…");
        schedulePoll(started.session_id, Math.max(2, started.interval_seconds ?? 5));
      }
    } catch (reason) {
      setFlowError(reason instanceof Error ? reason.message : "Failed to start sign-in");
    } finally {
      setStarting(false);
    }
  }

  async function completePKCE(event: React.FormEvent) {
    event.preventDefault();
    if (!session || completing) return;
    if (!codeInput.trim()) {
      setFlowError("Paste the authorization code or callback URL");
      return;
    }
    setCompleting(true);
    setFlowError("");
    try {
      const res = await api.completeLLMOAuth(session.session_id, codeInput.trim());
      toast.success(`Connected: ${res.profile.name}`);
      onConnected(res.profile);
      onOpenChange(false);
    } catch (reason) {
      setFlowError(reason instanceof Error ? reason.message : "Authorization exchange failed");
    } finally {
      setCompleting(false);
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
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[88dvh] flex-col gap-0 p-0 sm:max-w-2xl">
        <DialogHeader className="border-b px-5 py-4">
          <DialogTitle className="flex items-center gap-2 text-base font-semibold">
            {selected && !initialProviderId && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="size-7"
                aria-label="Back to provider list"
                onClick={() => {
                  stopPolling();
                  setSelected(null);
                  setSession(null);
                  setFlowError("");
                  setPollStatus("");
                }}
              >
                <ArrowLeftIcon className="size-4" />
              </Button>
            )}
            <KeyRoundIcon className="size-4 shrink-0" />
            {selected ? selected.name : "Connect LLM provider"}
          </DialogTitle>
          <DialogDescription>
            {selected
              ? selected.description || "Authenticate with this provider; tokens are encrypted at rest in PostgreSQL."
              : "Sign in via OAuth PKCE or Device Code, or pick a preset to pre-fill an API-key or local profile."}
          </DialogDescription>
        </DialogHeader>

        {!isInteractive ? (
          <div className="flex min-h-0 flex-1 flex-col gap-3 p-5">
            <div className="grid gap-1.5">
              <Label htmlFor="provider-search">Search providers</Label>
              <div className="relative">
                <SearchIcon className="text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2" />
                <Input
                  id="provider-search"
                  value={query}
                  onChange={(event) => setQuery(event.target.value)}
                  placeholder="Search Anthropic, Codex, Copilot, Kimi, DeepSeek, Ollama…"
                  className="pl-9"
                />
              </div>
            </div>

            <fieldset className="flex flex-wrap gap-1.5 border-0 p-0">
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

            <div className="min-h-0 flex-1 overflow-y-auto rounded-md border">
              {loadingList ? (
                <div role="status" className="text-muted-foreground flex items-center justify-center gap-2 p-8 text-sm">
                  <Loader2Icon className="size-4 animate-spin" />
                  Loading provider catalog…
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
                  {filtered.map((item) => (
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
                                className="border-amber-500/50 text-xs text-amber-600 dark:text-amber-400"
                              >
                                Needs {item.env_required[0]}
                              </Badge>
                            )}
                          </div>
                          {item.default_model && (
                            <p className="text-muted-foreground mt-0.5 truncate font-mono text-xs">
                              {item.default_model}
                              {item.base_url ? ` · ${item.base_url}` : ""}
                            </p>
                          )}
                        </div>
                        <span className="text-muted-foreground shrink-0 self-center text-xs">
                          {item.auth_mode === "oauth_pkce" || item.auth_mode === "device_code"
                            ? "Sign in"
                            : "Use preset"}
                        </span>
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </div>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-5">
            {!session ? (
              <form onSubmit={startFlow} className="grid gap-4">
                {selected.env_required && selected.env_required.length > 0 && !selected.env_configured && (
                  <p
                    role="alert"
                    className="rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-700 dark:text-amber-300"
                  >
                    Set {selected.env_required.join(", ")} in the server environment before starting sign-in.
                  </p>
                )}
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
                <Button type="submit" disabled={starting} className="min-h-11">
                  {starting && <Loader2Icon className="size-4 animate-spin" />}
                  {selected.auth_mode === "device_code" ? "Generate device code" : "Start sign-in"}
                </Button>
              </form>
            ) : session.auth_mode === "oauth_pkce" ? (
              <form onSubmit={completePKCE} className="grid gap-4">
                <p className="text-muted-foreground text-sm">{session.instructions}</p>
                {session.authorize_url && (
                  <div className="flex flex-wrap items-center gap-2 rounded-md border p-3">
                    <a
                      href={session.authorize_url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="text-primary inline-flex items-center gap-1.5 text-sm font-medium underline-offset-4 hover:underline"
                    >
                      Open authorization page
                      <ExternalLinkIcon className="size-3.5" />
                    </a>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="ml-auto"
                      onClick={() => void copyText("auth-url", session.authorize_url ?? "")}
                    >
                      {copiedKey === "auth-url" ? (
                        <CheckIcon className="size-3.5" />
                      ) : (
                        <CopyIcon className="size-3.5" />
                      )}
                      {copiedKey === "auth-url" ? "Copied" : "Copy URL"}
                    </Button>
                  </div>
                )}
                <div className="grid gap-1.5">
                  <Label htmlFor="oauth-code-input">Authorization code or callback URL</Label>
                  <Input
                    id="oauth-code-input"
                    value={codeInput}
                    onChange={(event) => setCodeInput(event.target.value)}
                    placeholder="Paste code or full callback URL"
                    autoComplete="off"
                    spellCheck={false}
                    autoFocus
                  />
                </div>
                {flowError && (
                  <p role="alert" className="text-destructive text-sm">
                    {flowError}
                  </p>
                )}
                <div className="flex gap-2">
                  <Button type="submit" disabled={completing || !codeInput.trim()} className="min-h-11 flex-1">
                    {completing && <Loader2Icon className="size-4 animate-spin" />}
                    Complete sign-in
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => {
                      setSession(null);
                      setCodeInput("");
                      setFlowError("");
                    }}
                  >
                    Restart
                  </Button>
                </div>
              </form>
            ) : (
              <div className="grid gap-4">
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
                    onClick={() => void copyText("user-code", session.user_code ?? "")}
                  >
                    {copiedKey === "user-code" ? <CheckIcon className="size-3.5" /> : <CopyIcon className="size-3.5" />}
                    {copiedKey === "user-code" ? "Copied" : "Copy code"}
                  </Button>
                </div>
                {(session.verification_uri_complete || session.verification_uri) && (
                  <a
                    href={session.verification_uri_complete || session.verification_uri}
                    target="_blank"
                    rel="noopener noreferrer"
                    className={cn(
                      "border-input bg-background hover:bg-accent inline-flex min-h-11 items-center justify-center gap-2 rounded-md border px-4 py-2 text-sm font-medium transition-colors",
                    )}
                  >
                    Open verification page
                    <ExternalLinkIcon className="size-4" />
                  </a>
                )}
                {pollStatus && (
                  <p role="status" className="text-muted-foreground flex items-center gap-2 text-sm">
                    <Loader2Icon className="size-4 animate-spin" />
                    {pollStatus}
                  </p>
                )}
                {flowError && (
                  <p role="alert" className="text-destructive text-sm">
                    {flowError}
                  </p>
                )}
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => {
                    stopPolling();
                    setSession(null);
                    setPollStatus("");
                    setFlowError("");
                  }}
                >
                  Cancel device sign-in
                </Button>
              </div>
            )}
          </div>
        )}

        <DialogFooter className="border-t px-5 py-3">
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            Close
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
