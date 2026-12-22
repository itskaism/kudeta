// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ChevronDownIcon,
  KeyRoundIcon,
  Loader2Icon,
  PlugZapIcon,
  PlusIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  SaveIcon,
  SearchIcon,
  StarIcon,
  Trash2Icon,
  UnlinkIcon,
  XIcon,
  ZapIcon,
} from "lucide-react";
import { toast } from "sonner";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import type {
  Agent,
  LLMOAuthPoolAccountStatus,
  LLMPoolMember,
  LLMPoolStatus,
  LLMProfile,
  LLMProviderCatalogEntry,
  LLMRetryOverride,
} from "@/lib/types";
import { cn } from "@/lib/utils";

import { ProviderLoginDialog } from "./_components/provider-login-dialog";
import { ProfileRetryFields, RetryPolicyPanel, ZERO_OVERRIDE } from "./_components/retry";

// thinking.type and reasoning_effort are independent. Empty storage means the
// field is not sent; Radix Select cannot hold "", so "none" is the sentinel.
const NONE = "none";
const fromStore = (value?: string) => (value ? value : NONE);
const toStore = (value: string) => (value === NONE ? "" : value);

const THINKING_TYPES = [
  { value: NONE, label: "Not sent (default)" },
  { value: "disabled", label: "Disabled" },
  { value: "enabled", label: "Enabled" },
];

const MAX_TOKENS_FIELDS = [
  { value: NONE, label: "max_tokens (default)" },
  { value: "max_completion_tokens", label: "max_completion_tokens" },
];

const MAX_TOKENS_FIELD_HINTS: Record<string, string> = {
  openai:
    "Which key carries the cap. max_tokens is the default and the vast majority of compatible gateways only accept it; OpenAI's official reasoning models (the o series / GPT-5) conversely only accept max_completion_tokens and fail outright with unsupported_parameter when they receive max_tokens.",
  anthropic: "Only selectable for the openai format. Anthropic's field name is fixed as max_tokens.",
  "openai-responses":
    "Only selectable for the openai format. The Responses API's field name is fixed as max_output_tokens.",
  ollama: "Only selectable for the openai format. Ollama's field name is fixed as max_tokens.",
};

type ProfileFormat = "anthropic" | "openai" | "openai-responses" | "ollama";
const OLLAMA_DEFAULT_BASE_URL = "http://127.0.0.1:11434/v1";

const EFFORT_LEVELS = [
  { value: NONE, label: "Not sent (default)" },
  { value: "low", label: "low" },
  { value: "medium", label: "medium" },
  { value: "high", label: "high" },
  { value: "xhigh", label: "xhigh" },
  { value: "max", label: "max" },
];

const ROLE_PROFILE_DEFAULT = "__default__";

const CANONICAL_ROLE_ORDER = [
  "planner",
  "worker",
  "mainagent",
  "goals",
  "retester",
  "reporter",
  "compactor",
  "auto",
  "pentest",
] as const;

const DEFAULT_ROLE_EFFORT: Record<string, "high" | "medium" | "low"> = {
  retester: "high",
  pentest: "high",
  planner: "medium",
  worker: "medium",
  mainagent: "medium",
  auto: "medium",
  goals: "low",
  reporter: "low",
  compactor: "low",
};

function roleEffortBadgeClass(effort: "high" | "medium" | "low"): string {
  if (effort === "high") {
    return "border-amber-500/40 bg-amber-500/10 text-amber-800 dark:border-amber-400/40 dark:bg-amber-950/50 dark:text-amber-300";
  }
  if (effort === "medium") {
    return "border-blue-500/40 bg-blue-500/10 text-blue-700 dark:border-blue-400/40 dark:bg-blue-950/50 dark:text-blue-300";
  }
  return "border-border bg-muted text-muted-foreground";
}

function cooldownText(seconds: number) {
  if (seconds <= 0) return "";
  if (seconds < 60) return `${seconds}s`;
  return `${Math.ceil(seconds / 60)}min`;
}

type Health = { label: string; cls: string; hint?: string };

// A profile without a static key or OAuth account cannot send anything (Ollama
// excepted). Other states come from token expiry or the pool breaker.
function healthOf(profile: LLMProfile, member?: LLMPoolMember): Health {
  if (!profile.api_key_hint && !profile.oauth_provider && profile.format !== "ollama") {
    return {
      label: "No Key configured",
      cls: "border-muted-foreground/40 text-muted-foreground",
      hint: "No API Key or OAuth login configured; cannot be called",
    };
  }
  if (
    profile.oauth_provider &&
    profile.oauth_expires_at &&
    !profile.oauth_refreshable &&
    Date.parse(profile.oauth_expires_at) <= Date.now()
  ) {
    return {
      label: "Token expired",
      cls: "border-amber-500/50 bg-amber-500/10 text-amber-800 dark:text-amber-300",
      hint: "OAuth token expired; re-authenticate to continue",
    };
  }
  if (member?.state === "tripped") {
    return {
      label: member.cooldown_secs > 0 ? `Tripped · ${cooldownText(member.cooldown_secs)}` : "Tripped",
      cls: "border-destructive/50 bg-destructive/10 text-destructive",
      hint: member.last_error,
    };
  }
  if (member?.state === "degraded") {
    return {
      label: `Degraded · failed ${member.fails} times`,
      cls: "border-amber-500/50 bg-amber-500/10 text-amber-800 dark:text-amber-300",
      hint: member.last_error,
    };
  }
  if (member?.state !== "ok") return { label: "Health unknown", cls: "text-muted-foreground" };
  return { label: "Healthy", cls: "border-emerald-500/50 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300" };
}

function PoolSheet({
  open,
  onOpenChange,
  pool,
  state,
  onReload,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  pool: LLMPoolStatus | null;
  state: "loading" | "ready" | "unavailable";
  onReload: () => Promise<void>;
}) {
  const [busy, setBusy] = React.useState(false);

  // Tick cooldowns only while open and something is unhealthy.
  React.useEffect(() => {
    if (state !== "ready" || !open || !pool?.enabled || !pool.chain.some((member) => member.state !== "ok")) return;
    const timer = setTimeout(() => void onReload(), 10_000);
    return () => clearTimeout(timer);
  }, [state, open, pool, onReload]);

  async function toggle(patch: { llm_pool_enabled?: boolean; llm_pool_bind_fallback?: boolean }) {
    if (busy || state !== "ready" || !pool) return;
    setBusy(true);
    try {
      await api.setSettings(patch);
      await onReload();
      toast.success(
        patch.llm_pool_enabled !== undefined
          ? patch.llm_pool_enabled
            ? "LLM pool enabled"
            : "LLM pool disabled"
          : "Fallback settings updated",
      );
    } catch (error) {
      toast.error(`Failed to apply settings: ${(error as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  async function recover(id?: string) {
    if (busy || state !== "ready" || !pool) return;
    setBusy(true);
    try {
      await api.resetLLMPool(id);
      await onReload();
      toast.success(id ? "Profile recovered" : "All profiles recovered");
    } catch (error) {
      toast.error(`Recovery failed: ${(error as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  const enabled = pool?.enabled ?? false;
  const chain = pool?.chain ?? [];
  const inChain = chain.filter((member) => member.active || !member.excluded);
  const tripped = chain.filter((member) => member.state === "tripped");

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="w-full! flex flex-col gap-0 p-0 data-[side=right]:sm:max-w-lg">
        <SheetHeader className="px-4">
          <SheetTitle className="flex items-center gap-2">
            <ZapIcon className="size-4" /> LLM Pool · Failover
          </SheetTitle>
          <SheetDescription>
            When enabled, an Agent <b>without a pinned model</b> automatically fails over to the next config when the
            current one is unusable (insufficient balance / dead Key / rate limiting / service error).
          </SheetDescription>
        </SheetHeader>

        {state === "unavailable" ? (
          <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
            Could not load pool settings.{" "}
            <Button type="button" variant="outline" size="sm" onClick={onReload}>
              Retry
            </Button>
          </div>
        ) : state === "loading" && !pool ? (
          <p role="status" className="text-muted-foreground px-4 py-6 text-sm">
            Loading pool settings…
          </p>
        ) : (
          <div
            inert={state !== "ready" || busy}
            className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-6"
          >
            <div className="flex items-center justify-between gap-4 rounded-lg border p-3">
              <div className="grid gap-0.5">
                <Label className="text-sm">Enable pool</Label>
                <p className="text-muted-foreground text-xs">
                  Off by default. When off, only the active profile is ever used and a failure stays a failure.
                </p>
              </div>
              <Switch
                checked={enabled}
                disabled={busy}
                onCheckedChange={(value) => void toggle({ llm_pool_enabled: value })}
                aria-label="LLM pool toggle"
              />
            </div>

            {enabled && (
              <>
                <div className="flex items-center justify-between gap-4 rounded-lg border p-3">
                  <div className="grid gap-0.5">
                    <Label className="text-sm">Also fall back when a pinned config fails</Label>
                    <p className="text-muted-foreground text-xs">
                      Off by default: when an Agent or task pins a config, only that config is used and a failure stays
                      a failure (no silent switch to another model). When enabled, a failing pinned config also falls
                      back to the pool chain below.
                    </p>
                  </div>
                  <Switch
                    checked={pool?.bind_fallback ?? false}
                    disabled={busy}
                    onCheckedChange={(value) => void toggle({ llm_pool_bind_fallback: value })}
                    aria-label="Bound-config failure fallback toggle"
                  />
                </div>

                <Separator />

                <div className="grid gap-2">
                  <div className="flex items-center justify-between">
                    <Label className="text-sm">Pool order</Label>
                    {tripped.length > 0 && (
                      <Button size="sm" variant="ghost" onClick={() => void recover()}>
                        <RotateCcwIcon /> Recover all
                      </Button>
                    )}
                  </div>
                  {inChain.length < 2 && (
                    <p className="text-muted-foreground text-xs">
                      Only {inChain.length} usable profile(s) right now, so the pool has no effect; at least 2 usable
                      profiles (API Key set, or Ollama) with pool participation are required.
                    </p>
                  )}
                  {chain.map((member) => {
                    const excluded = member.excluded && !member.active;
                    const order = excluded
                      ? null
                      : inChain.findIndex((entry) => entry.profile_id === member.profile_id) + 1;
                    return (
                      <div
                        key={member.profile_id}
                        className={cn(
                          "grid gap-1 rounded-lg border p-2.5 text-sm",
                          excluded && "opacity-55",
                          member.state === "tripped" && "border-destructive/40",
                        )}
                      >
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                          <span className="text-muted-foreground w-5 shrink-0 text-center font-mono text-xs">
                            {order ?? "-"}
                          </span>
                          <span className="font-medium">{member.name}</span>
                          {member.active && (
                            <Badge
                              variant="outline"
                              className="border-amber-500/50 bg-amber-500/10 text-amber-800 dark:text-amber-300"
                            >
                              Active
                            </Badge>
                          )}
                          {excluded && <Badge variant="outline">Excluded from pool</Badge>}
                          <div className="ml-auto flex items-center gap-2">
                            {member.state === "tripped" && member.cooldown_secs > 0 && (
                              <span className="text-muted-foreground text-xs">
                                Cooldown {cooldownText(member.cooldown_secs)}
                              </span>
                            )}
                            {member.state === "degraded" && (
                              <span className="text-muted-foreground text-xs">{member.fails} consecutive failures</span>
                            )}
                            {member.state !== "ok" && (
                              <Button
                                size="icon"
                                variant="ghost"
                                className="size-7"
                                aria-label="Recover now"
                                title="Recover now: clears the breaker so the next call retries this profile"
                                onClick={() => void recover(member.profile_id)}
                              >
                                <RotateCcwIcon className="size-3.5" />
                              </Button>
                            )}
                          </div>
                        </div>
                        <div className="text-muted-foreground flex flex-wrap items-center gap-x-3 pl-7 text-xs">
                          <code className="truncate font-mono">{member.model}</code>
                          {!member.active && <span>Priority {member.priority}</span>}
                        </div>
                        {member.last_error && (
                          <p
                            className="text-muted-foreground truncate pl-7 font-mono text-xs"
                            title={member.last_error}
                          >
                            {member.last_error}
                          </p>
                        )}
                      </div>
                    );
                  })}
                  {chain.length === 0 && (
                    <div className="text-muted-foreground rounded-lg border border-dashed p-4 text-center text-sm">
                      No profiles yet
                    </div>
                  )}
                </div>

                <div className="text-muted-foreground rounded-lg border border-dashed p-3 text-xs leading-relaxed">
                  The active profile is always first; the rest follow priority from high to low (set per profile). After
                  a failure a profile enters a cooldown (60s → 5min → 30min), is skipped while cooling down, and
                  switches back automatically once recovered. Profiles whose context window cannot fit the current
                  request are skipped. Agents and tasks with a pinned model do not join the pool by default.
                </div>
              </>
            )}
          </div>
        )}
      </SheetContent>
    </Sheet>
  );
}

function ProfileSheet({
  profile,
  preset,
  open,
  onOpenChange,
  onSaved,
}: {
  profile: LLMProfile | null;
  preset: LLMProviderCatalogEntry | null;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSaved: (id: string) => void;
}) {
  const isNew = !profile;
  const [name, setName] = React.useState("");
  const [format, setFormat] = React.useState<ProfileFormat>("anthropic");
  const [model, setModel] = React.useState("");
  const [baseUrl, setBaseUrl] = React.useState("");
  const [proxy, setProxy] = React.useState("");
  const [apiKey, setApiKey] = React.useState("");
  const [keyHint, setKeyHint] = React.useState("");
  const [rps, setRps] = React.useState("0");
  const [rpm, setRpm] = React.useState("0");
  const [maxConcurrency, setMaxConcurrency] = React.useState("0");
  const [detectingLocal, setDetectingLocal] = React.useState(false);
  const [localGateways, setLocalGateways] = React.useState<
    Array<{ name: string; format: string; base_url: string; models: string[] }>
  >([]);
  const [contextWindow, setContextWindow] = React.useState("0");
  const [thinkingType, setThinkingType] = React.useState(NONE);
  const [effort, setEffort] = React.useState(NONE);
  const [priority, setPriority] = React.useState("0");
  const [poolExclude, setPoolExclude] = React.useState(false);
  const [streaming, setStreaming] = React.useState(true);
  const [maxTokens, setMaxTokens] = React.useState("0");
  const [maxTokensField, setMaxTokensField] = React.useState(NONE);
  const [sessionHeaderKey, setSessionHeaderKey] = React.useState("");
  const [retry, setRetry] = React.useState<LLMRetryOverride>(ZERO_OVERRIDE);
  const [testing, setTesting] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [models, setModels] = React.useState<string[]>([]);
  const [loadingModels, setLoadingModels] = React.useState(false);
  const [modelsOpen, setModelsOpen] = React.useState(false);

  // Opening is always a clean fill; closing leaves nothing behind.
  React.useEffect(() => {
    if (!open) return;
    const fmt = profile?.format ?? preset?.format;
    setName(profile?.name ?? preset?.name ?? "");
    setFormat(fmt === "openai" || fmt === "openai-responses" || fmt === "ollama" ? fmt : "anthropic");
    setModel(profile?.model ?? preset?.default_model ?? "");
    setBaseUrl(profile?.base_url ?? preset?.base_url ?? "");
    setProxy(profile?.proxy ?? "");
    setRps(String(profile?.rate_per_second ?? 0));
    setRpm(String(profile?.rate_per_minute ?? 0));
    setMaxConcurrency(String(profile?.max_concurrency ?? 0));
    setLocalGateways([]);
    setContextWindow(String(profile?.context_window_k ?? 0));
    setThinkingType(fromStore(profile?.thinking_type));
    setEffort(fromStore(profile?.reasoning_effort));
    setPriority(String(profile?.priority ?? 0));
    setPoolExclude(profile?.pool_exclude ?? false);
    setStreaming(profile?.streaming ?? true);
    setMaxTokens(String(profile?.max_tokens ?? 0));
    setMaxTokensField(fromStore(profile?.max_tokens_field));
    setSessionHeaderKey(profile?.session_header_key ?? "");
    setRetry(profile?.retry ?? ZERO_OVERRIDE);
    setApiKey("");
    setKeyHint(profile?.api_key_hint ?? "");
    setModels([]);
    setModelsOpen(false);
  }, [open, profile, preset]);

  const profileId = profile ? Number(profile.id) : undefined;

  async function loadModels() {
    if (loadingModels) return;
    setLoadingModels(true);
    setModels([]);
    try {
      const result = await api.fetchLLMModels(format, baseUrl, apiKey, proxy, profileId);
      if (result.ok && result.models && result.models.length > 0) {
        setModels(result.models);
        setModelsOpen(true);
        toast.success(`Loaded ${result.models.length} models`);
      } else {
        toast.error(`Failed to load models: ${result.error ?? "no models returned"}`);
      }
    } catch (error) {
      toast.error(`Error loading models: ${(error as Error).message}`);
    } finally {
      setLoadingModels(false);
    }
  }

  async function testConnection() {
    if (testing) return;
    setTesting(true);
    try {
      // Send the thinking parameters the profile would actually use, and pass
      // the id so an empty key falls back to the stored one.
      const result = await api.testLLM(
        format,
        model,
        baseUrl,
        apiKey,
        proxy,
        toStore(thinkingType),
        toStore(effort),
        profileId,
        streaming,
        sessionHeaderKey.trim(),
      );
      if (result.ok) {
        toast.success(`Connected · ${result.latency_ms ?? "?"}ms · ${result.model ?? model}`, {
          description: result.reply ? `Reply: ${result.reply}` : undefined,
        });
      } else {
        toast.error(`Connection failed: ${result.error ?? "unknown"}`);
      }
    } catch (error) {
      toast.error(`Test error: ${(error as Error).message}`);
    } finally {
      setTesting(false);
    }
  }

  async function detectLocalGateways() {
    if (detectingLocal) return;
    setDetectingLocal(true);
    try {
      const found = await api.discoverLocalLLMs();
      setLocalGateways(found);
      if (found.length === 0) {
        toast.info("No reachable local LLM gateways detected on standard localhost ports");
      } else {
        toast.success(`Detected ${found.length} local LLM gateway${found.length === 1 ? "" : "s"}`);
      }
    } catch (error) {
      toast.error(`Local scan failed: ${(error as Error).message}`);
    } finally {
      setDetectingLocal(false);
    }
  }

  async function save() {
    if (!name.trim() || !model.trim()) {
      toast.error("Please fill in a name and a model");
      return;
    }
    if (saving) return;
    setSaving(true);
    try {
      const result = await api.saveLLMProfile({
        ...(profile ? { id: Number(profile.id) } : {}),
        name: name.trim(),
        format,
        model: model.trim(),
        base_url: baseUrl.trim(),
        proxy: proxy.trim(),
        api_key: apiKey,
        rate_per_second: Number(rps) || 0,
        rate_per_minute: Number(rpm) || 0,
        max_concurrency: Math.max(0, Math.floor(Number(maxConcurrency) || 0)),
        context_window_k: Number(contextWindow) || 0,
        thinking_type: toStore(thinkingType),
        reasoning_effort: toStore(effort),
        priority: Number(priority) || 0,
        pool_exclude: poolExclude,
        streaming,
        max_tokens: Math.max(0, Number(maxTokens) || 0),
        // The field-name switch only matters for openai; the backend normalizes too.
        max_tokens_field: format === "openai" ? toStore(maxTokensField) : "",
        session_header_key: sessionHeaderKey.trim(),
        retry,
      });
      if (isNew) toast.success(`Created: ${name.trim()} (use "Set as active" on its card to enable it)`);
      else
        toast.success(
          profile?.is_default ? "Saved; the active profile takes effect immediately, no restart needed" : "Saved",
        );
      onSaved(String(result.id));
      onOpenChange(false);
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  let keyPlaceholder = preset?.key_hint || "sk-…";
  if (format === "ollama") keyPlaceholder = "optional; a local Ollama server runs keyless";
  else if (profile?.oauth_provider && !keyHint)
    keyPlaceholder = `Managed via OAuth (${profile.oauth_provider}); leave empty`;
  else if (keyHint) keyPlaceholder = `Set (${keyHint}); leave empty to keep it`;

  const presetHasPlaceholderUrl = Boolean(preset?.base_url && /<[^>]+>/.test(preset.base_url));
  const presetGuidance =
    isNew && preset
      ? preset.description?.trim() ||
        (presetHasPlaceholderUrl
          ? "Replace the angle-bracket placeholders in Base URL with your own account or resource details."
          : "")
      : "";

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex flex-col gap-0 p-0 w-full! sm:max-w-xl!">
        <SheetHeader className="px-4">
          <SheetTitle className="flex flex-wrap break-all items-center gap-2">
            {isNew ? "New model profile" : `Edit: ${profile?.name}`}
            {profile?.is_default && (
              <Badge
                variant="outline"
                className="border-amber-500/50 bg-amber-500/10 text-amber-800 dark:text-amber-300"
              >
                Active
              </Badge>
            )}
          </SheetTitle>
          <SheetDescription>
            {isNew
              ? "New profiles are not activated automatically; use 'Set as active' on its card to enable it."
              : "Click save after editing; saving the active profile takes effect immediately for all agents."}
          </SheetDescription>
        </SheetHeader>

        <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="grid gap-2">
              <Label htmlFor="p-name">Name</Label>
              <Input
                id="p-name"
                placeholder="e.g. OpenAI production"
                value={name}
                onChange={(event) => setName(event.target.value)}
              />
            </div>
            <div className="grid gap-2">
              <div className="flex items-center justify-between gap-2">
                <Label>Format</Label>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  className="h-6 px-2 text-xs"
                  disabled={detectingLocal}
                  onClick={() => void detectLocalGateways()}
                >
                  {detectingLocal ? "Scanning..." : "Detect local"}
                </Button>
              </div>
              <Select value={format} onValueChange={(value) => setFormat(value as ProfileFormat)}>
                <SelectTrigger>
                  <SelectValue placeholder="Select a format" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="anthropic">Anthropic</SelectItem>
                  <SelectItem value="openai">OpenAI (Chat Completions)</SelectItem>
                  <SelectItem value="openai-responses">OpenAI (Responses API)</SelectItem>
                  <SelectItem value="ollama">Ollama (local, no key needed)</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          {localGateways.length > 0 && (
            <div className="bg-muted/30 flex flex-col gap-2 rounded-md border p-2.5 text-xs">
              <span className="font-medium text-foreground">Detected local gateways (click to fill):</span>
              <div className="flex flex-wrap gap-1.5">
                {localGateways.map((gw) => (
                  <Button
                    key={`${gw.name}-${gw.base_url}`}
                    type="button"
                    size="xs"
                    variant="outline"
                    className="h-auto py-1 text-left font-mono text-[11px]"
                    onClick={() => {
                      if (!name.trim()) setName(gw.name);
                      if (
                        gw.format === "ollama" ||
                        gw.format === "openai" ||
                        gw.format === "anthropic" ||
                        gw.format === "openai-responses"
                      ) {
                        setFormat(gw.format);
                      }
                      setBaseUrl(gw.base_url);
                      if (gw.models.length > 0) {
                        setModel(gw.models[0]);
                        setModels(gw.models);
                      }
                    }}
                  >
                    {gw.name} ({gw.models.length} models)
                  </Button>
                ))}
              </div>
            </div>
          )}

          <div className="grid gap-2">
            <Label htmlFor="p-model">Model</Label>
            <div className="flex gap-2">
              <Input
                id="p-model"
                className="font-mono"
                placeholder={format === "ollama" ? "llama3.2" : "claude-opus-4-8"}
                value={model}
                onChange={(event) => setModel(event.target.value)}
              />
              {/* modal: the popover portals outside the Sheet scroll lock and must own it. */}
              <Popover open={modelsOpen} onOpenChange={setModelsOpen} modal>
                <PopoverTrigger asChild>
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    className="shrink-0"
                    disabled={loadingModels}
                    onClick={loadModels}
                    title="Load available models from the API"
                  >
                    {loadingModels ? <Loader2Icon className="animate-spin" /> : <RefreshCwIcon />}
                  </Button>
                </PopoverTrigger>
                {models.length > 0 && (
                  <PopoverContent className="max-h-72 w-72 gap-0 overflow-y-auto overscroll-contain p-1" align="end">
                    {models.map((entry) => (
                      <button
                        key={entry}
                        type="button"
                        className="hover:bg-accent hover:text-accent-foreground w-full shrink-0 rounded-md px-2 py-1.5 text-left font-mono text-xs"
                        onClick={() => {
                          setModel(entry);
                          setModelsOpen(false);
                        }}
                      >
                        {entry}
                      </button>
                    ))}
                  </PopoverContent>
                )}
              </Popover>
            </div>
          </div>

          {presetGuidance && (
            <div className="bg-muted/40 text-muted-foreground rounded-md border px-3 py-2 text-xs leading-relaxed">
              <p className="text-foreground font-medium">{preset?.name}</p>
              <p className="mt-0.5">{presetGuidance}</p>
            </div>
          )}

          <div className="grid gap-2">
            <Label htmlFor="p-base-url">Base URL (optional)</Label>
            <Input
              id="p-base-url"
              className="font-mono"
              placeholder={format === "ollama" ? OLLAMA_DEFAULT_BASE_URL : "https://api.openai.com/v1"}
              value={baseUrl}
              onChange={(event) => setBaseUrl(event.target.value)}
            />
          </div>

          <div className="grid gap-2">
            <Label htmlFor="p-proxy">Proxy (optional)</Label>
            <Input
              id="p-proxy"
              className="font-mono"
              placeholder="socks5://user:pass@127.0.0.1:1080 · http://127.0.0.1:8080"
              value={proxy}
              onChange={(event) => setProxy(event.target.value)}
            />
            <p className="text-muted-foreground text-xs">
              Only outbound LLM requests go through this proxy; http/https/socks5 are supported, optionally with
              credentials (e.g. socks5://user:pass@host:port; URL-encode the password if it contains special
              characters). Leave empty for no proxy (direct connection).
            </p>
          </div>

          <div className="grid gap-2">
            <Label htmlFor="p-session-header">Custom session header (optional)</Label>
            <Input
              id="p-session-header"
              className="font-mono"
              placeholder="e.g. x-session-id (empty = not sent)"
              value={sessionHeaderKey}
              onChange={(event) => setSessionHeaderKey(event.target.value)}
            />
            <p className="text-muted-foreground text-xs">
              Once a header name is set, every request carries this HTTP header, with the value filled in automatically
              as the <b>current session&apos;s session id</b> (chat sessions like conv-12, workers like
              exp3-worker-i87). Meant for gateways that do prompt caching / sticky routing on a session-id header;
              stable across turns of one session, distinct across sessions. Leave empty to not send it.
            </p>
          </div>

          <div className="grid gap-2">
            <Label htmlFor="p-api-key">{format === "ollama" ? "API Key (optional for Ollama)" : "API Key"}</Label>
            <Input
              id="p-api-key"
              type="password"
              placeholder={keyPlaceholder}
              value={apiKey}
              onChange={(event) => setApiKey(event.target.value)}
            />
          </div>

          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <div className="grid gap-2">
              <Label htmlFor="p-rps">Rate limit per second</Label>
              <Input id="p-rps" type="number" min={0} value={rps} onChange={(event) => setRps(event.target.value)} />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="p-rpm">Rate limit per minute</Label>
              <Input id="p-rpm" type="number" min={0} value={rpm} onChange={(event) => setRpm(event.target.value)} />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="p-max-conc">Max concurrency</Label>
              <Input
                id="p-max-conc"
                type="number"
                min={0}
                value={maxConcurrency}
                onChange={(event) => setMaxConcurrency(event.target.value)}
                placeholder="0"
              />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="p-cw">Context window (K)</Label>
              <Input
                id="p-cw"
                type="number"
                min={0}
                max={1000}
                value={contextWindow}
                onChange={(event) => setContextWindow(event.target.value)}
                placeholder="200"
              />
            </div>
          </div>
          <p className="text-muted-foreground -mt-2 text-xs">
            Rate limits and max concurrency of 0 mean unlimited, shared across all agents. The context window is in K
            (thousand tokens); 0 = the 200K default, capped at 1000 (i.e. 1M). Setting it too high keeps compression
            from ever triggering.
          </p>

          <div className="grid gap-3 rounded-lg border p-3">
            <div className="flex items-center justify-between gap-4">
              <div className="grid gap-0.5">
                <Label htmlFor="p-priority" className="text-sm">
                  Pool priority
                </Label>
                <p className="text-muted-foreground text-xs">
                  Higher numbers are picked first; the active profile is always first regardless of this value. Profiles
                  with equal priority take turns leading, spreading quota naturally.
                </p>
              </div>
              <Input
                id="p-priority"
                type="number"
                className="w-24 shrink-0"
                value={priority}
                onChange={(event) => setPriority(event.target.value)}
              />
            </div>
            <div className="flex items-center justify-between gap-4 border-t pt-3">
              <div className="grid gap-0.5">
                <Label className="text-sm">Excluded from pool</Label>
                <p className="text-muted-foreground text-xs">
                  When enabled, this profile is never used as a failover target (Agents / tasks can still pin it
                  explicitly). Suited to expensive profiles reserved for one specific Agent that should not be burned
                  through by other agents&apos; failures.
                </p>
              </div>
              <Switch checked={poolExclude} onCheckedChange={setPoolExclude} aria-label="Excluded from pool" />
            </div>
            <div className="flex items-center justify-between gap-4 border-t pt-3">
              <div className="grid gap-0.5">
                <Label className="text-sm">Streaming output</Label>
                <p className="text-muted-foreground text-xs">
                  On (default) streams over SSE, with live in-flight progress and real-time token counting. Off uses
                  true non-streaming (stream:false, returning the full response in one shot), a way around gateways with
                  broken SSE implementations (empty frames / dropped thinking-field frames), at the cost of losing live
                  in-flight progress.
                </p>
              </div>
              <Switch checked={streaming} onCheckedChange={setStreaming} aria-label="Streaming output" />
            </div>
          </div>

          <div className="grid gap-3 rounded-lg border p-3">
            <div className="flex items-center justify-between gap-4">
              <div className="grid gap-0.5">
                <Label htmlFor="p-max-tokens" className="text-sm">
                  Output cap · max tokens
                </Label>
                <p className="text-muted-foreground text-xs">
                  How many tokens a single reply may generate at most; sent with every request. 0 (default) = the field
                  is not sent, leaving it to the server default. This is not the same thing as the &quot;context
                  window&quot; above: that is the model&apos;s total capacity, used only locally to compute the
                  compression threshold. Set it too low and a reasoning model gets truncated mid-thinking, unable to
                  emit even a one-word answer.
                </p>
              </div>
              <Input
                id="p-max-tokens"
                type="number"
                min={0}
                className="w-28 shrink-0"
                value={maxTokens}
                onChange={(event) => setMaxTokens(event.target.value)}
                placeholder="0"
              />
            </div>
            <div className="flex items-center justify-between gap-4 border-t pt-3">
              <div className="grid gap-0.5">
                <Label className="text-sm">Cap field name</Label>
                <p className="text-muted-foreground text-xs">{MAX_TOKENS_FIELD_HINTS[format]}</p>
              </div>
              <Select
                value={format === "openai" ? maxTokensField : NONE}
                onValueChange={setMaxTokensField}
                disabled={format !== "openai"}
              >
                <SelectTrigger className="w-56 shrink-0">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {MAX_TOKENS_FIELDS.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {option.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>

          <div className="grid gap-3 rounded-lg border p-3">
            <div className="flex items-center justify-between gap-4">
              <div className="grid gap-0.5">
                <Label className="text-sm">Thinking switch · thinking.type</Label>
                <p className="text-muted-foreground text-xs">
                  Controls whether the thinking field is sent. Not sent = the field is omitted (compatible with models
                  like MiniMax that lack support); Disabled = send disabled; Enabled = send enabled. Independent of the
                  effort below.
                </p>
              </div>
              <Select value={thinkingType} onValueChange={setThinkingType}>
                <SelectTrigger className="w-32 shrink-0">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {THINKING_TYPES.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {option.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="flex items-center justify-between gap-4 border-t pt-3">
              <div className="grid gap-0.5">
                <Label className="text-sm">Thinking effort · reasoning_effort</Label>
                <p className="text-muted-foreground text-xs">
                  A separate effort knob (OpenAI reasoning_effort / Anthropic output_config.effort). Some APIs have no
                  thinking field and activate thinking via effort alone, so it can be set on its own without sending the
                  thinking switch.
                </p>
              </div>
              <Select value={effort} onValueChange={setEffort}>
                <SelectTrigger className="w-32 shrink-0">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {EFFORT_LEVELS.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {option.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>

          <ProfileRetryFields value={retry} onChange={setRetry} />
        </div>

        <div className="flex gap-2 border-t px-4 py-3">
          <Button variant="outline" onClick={testConnection} disabled={testing}>
            {testing ? <Loader2Icon className="animate-spin" /> : <PlugZapIcon />}
            {testing ? "Testing…" : "Test connection"}
          </Button>
          <Button onClick={save} disabled={saving} className="flex-1">
            {saving && <Loader2Icon className="animate-spin" />}
            {!saving && (isNew ? <PlusIcon /> : <SaveIcon />)}
            {isNew ? "Create" : "Save"}
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  );
}

type ProviderLogin = {
  profile: LLMProfile | null;
  refreshAccounts?: () => void;
};

type AccountBusyAction = "refresh" | "clear-cooldown" | "remove";

function AccountList({ profile, onLogin }: { profile: LLMProfile; onLogin: (login: ProviderLogin) => void }) {
  const [accounts, setAccounts] = React.useState<LLMOAuthPoolAccountStatus[] | null>(null);
  const [loadError, setLoadError] = React.useState("");
  const [loading, setLoading] = React.useState(true);
  const [busyAction, setBusyAction] = React.useState<Record<string, AccountBusyAction>>({});
  const [now, setNow] = React.useState(Date.now);
  const requestId = React.useRef(0);
  const addRef = React.useRef<HTMLButtonElement>(null);
  const hasAnyBusy = Object.keys(busyAction).length > 0;

  const setRowBusy = React.useCallback((accountId: string, action: AccountBusyAction) => {
    setBusyAction((current) => ({ ...current, [accountId]: action }));
  }, []);

  const clearRowBusy = React.useCallback((accountId: string) => {
    setBusyAction((current) => {
      if (!(accountId in current)) return current;
      const next = { ...current };
      delete next[accountId];
      return next;
    });
  }, []);

  const reload = React.useCallback(
    async (silent = false) => {
      const id = ++requestId.current;
      if (!silent) setLoading(true);
      setLoadError("");
      try {
        const result = await api.llmOAuthAccounts(profile.id);
        if (id !== requestId.current) return;
        setAccounts(result);
        setNow(Date.now());
      } catch (error) {
        if (id === requestId.current) setLoadError(error instanceof Error ? error.message : "Please try again.");
      } finally {
        if (id === requestId.current) setLoading(false);
      }
    },
    [profile.id],
  );

  React.useEffect(() => {
    void reload();
    return () => {
      requestId.current++;
    };
  }, [reload]);

  React.useEffect(() => {
    if (!accounts || loading || loadError || hasAnyBusy) return;
    let nextChange = Infinity;
    let nextTick = Infinity;
    for (const account of accounts) {
      const until = account.on_cooldown && account.cooldown_until ? Date.parse(account.cooldown_until) : 0;
      const expiry = account.expires_at ? Date.parse(account.expires_at) : 0;
      if (until > now) {
        nextChange = Math.min(nextChange, until);
        const unit = until - now <= 60_000 ? 1000 : 60_000;
        nextTick = Math.min(nextTick, now + ((until - now) % unit || unit));
      }
      if (expiry > now) nextChange = Math.min(nextChange, expiry);
    }
    if (!Number.isFinite(nextChange)) return;
    const delay = Math.min(2_147_483_647, Math.min(nextChange, nextTick) - Date.now());
    const timer = window.setTimeout(() => {
      const time = Date.now();
      if (time >= nextChange) void reload(true);
      else setNow(time);
    }, delay);
    return () => window.clearTimeout(timer);
  }, [accounts, now, loading, loadError, hasAnyBusy, reload]);

  async function refreshAccount(account: LLMOAuthPoolAccountStatus, label: string) {
    if (busyAction[account.id]) return;
    setRowBusy(account.id, "refresh");
    try {
      const result = await api.llmOAuthAccountRefresh(profile.id, account.id);
      if (result.accounts) {
        setAccounts(result.accounts);
        setNow(Date.now());
      }
      toast.success(`Refreshed token for ${label}`);
      await reload(true);
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Could not refresh the OAuth token.");
    } finally {
      clearRowBusy(account.id);
    }
  }

  async function clearAccountCooldown(account: LLMOAuthPoolAccountStatus, label: string) {
    if (busyAction[account.id]) return;
    setRowBusy(account.id, "clear-cooldown");
    try {
      const result = await api.llmOAuthAccountClearCooldown(profile.id, account.id);
      if (result.accounts) {
        setAccounts(result.accounts);
        setNow(Date.now());
      }
      toast.success(`Cleared cooldown for ${label}`);
      await reload(true);
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Could not clear cooldown.");
    } finally {
      clearRowBusy(account.id);
    }
  }

  async function removeAccount(accountId: string) {
    if (busyAction[accountId]) return;
    setRowBusy(accountId, "remove");
    try {
      await api.deleteLLMOAuthPoolAccount(profile.id, accountId);
      setAccounts((list) => list?.filter((entry) => entry.id !== accountId) ?? null);
      toast.success("Backup account removed");
      void reload(true);
      addRef.current?.focus();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Could not remove the backup account.");
    } finally {
      clearRowBusy(accountId);
    }
  }

  return (
    <div className="grid min-w-0 grid-cols-1 gap-3 border-t pt-3 [overflow-wrap:anywhere]">
      <p className="text-muted-foreground text-sm">
        If an account reaches its rate limit or runs out of quota, this profile automatically tries another account.
      </p>
      {loading && <p role="status">{accounts ? "Refreshing accounts…" : "Loading accounts…"}</p>}
      {loadError && (
        <div className="flex flex-wrap items-center gap-2">
          <p role="alert">
            {accounts ? "Account details may be out of date. " : "Could not load accounts. "}
            {loadError}
          </p>
          <Button type="button" variant="outline" size="sm" onClick={() => void reload(false)}>
            Retry
          </Button>
        </div>
      )}
      {accounts?.length === 0 && <p>No accounts linked. Sign in again to connect the primary account.</p>}
      {accounts && accounts.length > 0 && (
        <ul className="divide-y">
          {accounts.map((account) => {
            const label = account.email || account.account_id || (account.is_primary ? "Primary account" : account.id);
            const remaining = account.cooldown_until ? Math.ceil((Date.parse(account.cooldown_until) - now) / 1000) : 0;
            const expired = account.expires_at && Date.parse(account.expires_at) <= now;
            const rowBusy = busyAction[account.id];
            const rowDisabled = Boolean(rowBusy) || loading || Boolean(loadError);
            return (
              <li key={account.id} className="grid grid-cols-1 gap-1.5 py-3 first:pt-0 last:pb-0">
                <span className="select-text text-sm font-medium">{label}</span>
                <div className="flex flex-wrap items-center gap-1.5">
                  {account.is_primary && <Badge variant="outline">Primary</Badge>}
                  {account.active && <Badge variant="secondary">Active</Badge>}
                  {account.on_cooldown && (
                    <Badge
                      variant="outline"
                      className="border-amber-500/50 bg-amber-500/10 text-amber-800 tabular-nums dark:text-amber-300"
                    >
                      Cooldown{remaining > 0 ? ` · ${cooldownText(remaining)}` : ""}
                    </Badge>
                  )}
                  {expired && <Badge variant="outline">Token expired</Badge>}
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="min-h-11 sm:min-h-8"
                    disabled={rowDisabled}
                    aria-label={`Refresh token for ${label}`}
                    onClick={() => void refreshAccount(account, label)}
                  >
                    <RefreshCwIcon
                      aria-hidden="true"
                      className={cn("size-3.5", rowBusy === "refresh" && "motion-safe:animate-spin")}
                    />
                    {rowBusy === "refresh" ? "Refreshing…" : "Refresh token"}
                  </Button>
                  {account.on_cooldown && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="min-h-11 sm:min-h-8"
                      disabled={rowDisabled}
                      aria-label={`Clear cooldown for ${label}`}
                      onClick={() => void clearAccountCooldown(account, label)}
                    >
                      <RotateCcwIcon aria-hidden="true" className="size-3.5" />
                      {rowBusy === "clear-cooldown" ? "Clearing…" : "Clear cooldown"}
                    </Button>
                  )}
                  {!account.is_primary && (
                    <AlertDialog>
                      <AlertDialogTrigger asChild>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="ml-auto min-h-11 sm:min-h-8"
                          disabled={rowDisabled}
                          aria-label={`Remove ${label}`}
                        >
                          {rowBusy === "remove" ? "Removing…" : "Remove"}
                        </Button>
                      </AlertDialogTrigger>
                      <AlertDialogContent className="[overflow-wrap:anywhere]">
                        <AlertDialogHeader>
                          <AlertDialogTitle>Remove backup account?</AlertDialogTitle>
                          <AlertDialogDescription>
                            {profile.name} will no longer use {label}. You can sign in again to add it back.
                          </AlertDialogDescription>
                        </AlertDialogHeader>
                        <AlertDialogFooter>
                          <AlertDialogCancel>Cancel</AlertDialogCancel>
                          <AlertDialogAction
                            variant="destructive"
                            disabled={rowBusy === "remove"}
                            onClick={() => void removeAccount(account.id)}
                          >
                            {rowBusy === "remove" ? "Removing…" : "Remove account"}
                          </AlertDialogAction>
                        </AlertDialogFooter>
                      </AlertDialogContent>
                    </AlertDialog>
                  )}
                </div>
                {account.expires_at && (
                  <p className="text-muted-foreground tabular-nums">
                    {expired ? "Expired " : "Token expires "}
                    <time dateTime={account.expires_at}>{new Date(account.expires_at).toLocaleString()}</time>
                    {account.refreshable && " · Can refresh automatically"}
                  </p>
                )}
                {account.last_error && <p className="text-muted-foreground">Last error: {account.last_error}</p>}
              </li>
            );
          })}
        </ul>
      )}
      <Button
        ref={addRef}
        type="button"
        variant="outline"
        className="h-auto min-h-11 whitespace-normal"
        disabled={Object.values(busyAction).includes("remove")}
        onClick={() => onLogin({ profile, refreshAccounts: () => void reload(true) })}
      >
        <PlusIcon aria-hidden="true" /> Add backup account
      </Button>
    </div>
  );
}

function ProfileAccounts({
  profile,
  onLogin,
  children,
}: {
  profile: LLMProfile;
  onLogin: (login: ProviderLogin) => void;
  children: React.ReactNode;
}) {
  const [expanded, setExpanded] = React.useState(false);
  const panelId = React.useId();
  const primaryAccount = profile.oauth_email ?? profile.oauth_account_id;

  return (
    <div className="grid min-w-0 grid-cols-1 gap-2 border-y py-2 text-xs">
      <div className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]">
        <KeyRoundIcon className="text-muted-foreground size-3.5" />
        <span className="font-medium">{profile.oauth_provider}</span>
        {!expanded && primaryAccount && <span className="text-muted-foreground">{primaryAccount}</span>}
      </div>
      <div className="flex flex-wrap items-center gap-1">
        <Button
          variant="outline"
          type="button"
          size="sm"
          className="mr-auto min-h-11 sm:min-h-8"
          aria-expanded={expanded}
          aria-controls={panelId}
          onClick={() => setExpanded(!expanded)}
        >
          Accounts
          <ChevronDownIcon aria-hidden="true" className={expanded ? "rotate-180" : undefined} />
        </Button>
        {children}
      </div>
      <div id={panelId} hidden={!expanded}>
        {expanded && <AccountList profile={profile} onLogin={onLogin} />}
      </div>
    </div>
  );
}

type RoleRoutingState = "loading" | "ready" | "unavailable" | "unsupported";

function RoleRoutingCard({
  agents,
  state,
  profiles,
  savingKeys,
  onAssign,
  onRetry,
}: {
  agents: Agent[];
  state: RoleRoutingState;
  profiles: LLMProfile[];
  savingKeys: ReadonlySet<string>;
  onAssign: (agent: Agent, llmProfileId: number | null) => void;
  onRetry: () => void;
}) {
  const orderedRoles = React.useMemo(() => {
    const rank = new Map<string, number>(CANONICAL_ROLE_ORDER.map((key, index) => [key, index]));
    return agents
      .filter((agent) => agent.builtin || rank.has(agent.key))
      .sort((left, right) => {
        const leftRank = rank.get(left.key) ?? Number.MAX_SAFE_INTEGER;
        const rightRank = rank.get(right.key) ?? Number.MAX_SAFE_INTEGER;
        if (leftRank !== rightRank) return leftRank - rightRank;
        return left.key.localeCompare(right.key);
      });
  }, [agents]);

  if (state === "unsupported") return null;

  return (
    <Card className="shadow-none">
      <CardHeader>
        <CardTitle className="text-base">Role model routing</CardTitle>
        <CardDescription>
          Bind any built-in role to a dedicated LLM profile, or leave it on Default / Task chain to inherit the active
          profile and task failover chain.
        </CardDescription>
      </CardHeader>
      <CardContent>
        {state === "unavailable" ? (
          <div role="alert" className="flex flex-wrap items-center gap-2 text-sm">
            <span>Could not load built-in agent roles.</span>
            <Button type="button" variant="outline" size="sm" onClick={onRetry}>
              Retry
            </Button>
          </div>
        ) : state === "loading" ? (
          <p role="status" className="text-muted-foreground text-sm">
            Loading built-in roles...
          </p>
        ) : orderedRoles.length === 0 ? (
          <p className="text-muted-foreground text-sm">No built-in agent roles available.</p>
        ) : (
          <ul className="divide-y rounded-md border">
            {orderedRoles.map((agent) => {
              const effort = DEFAULT_ROLE_EFFORT[agent.key];
              const isSaving = savingKeys.has(agent.key);
              const selectedValue =
                agent.llm_profile_id != null && agent.llm_profile_id > 0
                  ? String(agent.llm_profile_id)
                  : ROLE_PROFILE_DEFAULT;
              const hasOrphanBinding =
                selectedValue !== ROLE_PROFILE_DEFAULT && !profiles.some((profile) => profile.id === selectedValue);

              return (
                <li
                  key={agent.key}
                  className="flex flex-col gap-2.5 px-3 py-3 sm:flex-row sm:items-center sm:justify-between sm:gap-4"
                >
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span className="text-sm font-medium">{agent.name}</span>
                    <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground">
                      {agent.key}
                    </code>
                    {effort && (
                      <Badge
                        variant="outline"
                        aria-label={`Default reasoning effort: ${effort}`}
                        title="Default reasoning effort"
                        className={roleEffortBadgeClass(effort)}
                      >
                        {effort}
                      </Badge>
                    )}
                  </div>

                  <div className="flex min-w-0 items-center gap-2 sm:shrink-0">
                    {isSaving && (
                      <Loader2Icon
                        aria-label={`Saving model profile for ${agent.name}`}
                        className="text-muted-foreground size-4 shrink-0 motion-safe:animate-spin"
                      />
                    )}
                    <Select
                      value={selectedValue}
                      disabled={isSaving}
                      onValueChange={(value) => {
                        const nextId = value === ROLE_PROFILE_DEFAULT ? null : Number(value);
                        onAssign(agent, nextId);
                      }}
                    >
                      <SelectTrigger
                        aria-label={`Model profile for ${agent.name} (${agent.key})`}
                        className="min-h-11 w-full sm:min-h-9 sm:w-64"
                      >
                        <SelectValue placeholder="Default / Task chain" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value={ROLE_PROFILE_DEFAULT}>Default / Task chain</SelectItem>
                        {profiles.map((profile) => (
                          <SelectItem key={profile.id} value={profile.id}>
                            {profile.name} ({profile.model})
                          </SelectItem>
                        ))}
                        {hasOrphanBinding && (
                          <SelectItem value={selectedValue}>Profile #{agent.llm_profile_id}</SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}

export default function LLMPage() {
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [pool, setPool] = React.useState<LLMPoolStatus | null>(null);
  const [poolOpen, setPoolOpen] = React.useState(false);
  // Open flag and content are separate so the closing animation keeps the title.
  const [editOpen, setEditOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<LLMProfile | null>(null);
  const [presetDraft, setPresetDraft] = React.useState<LLMProviderCatalogEntry | null>(null);
  const [loginOpen, setLoginOpen] = React.useState(false);
  const [login, setLogin] = React.useState<ProviderLogin>({ profile: null });
  const [refreshingIds, setRefreshingIds] = React.useState<Set<string>>(() => new Set());
  const refreshingIdsRef = React.useRef<Set<string>>(new Set());
  const [profileQuery, setProfileQuery] = React.useState("");
  const [deleting, setDeleting] = React.useState<LLMProfile | null>(null);
  const [removing, setRemoving] = React.useState(false);
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [agentsState, setAgentsState] = React.useState<RoleRoutingState>("loading");
  const [savingRoleKeys, setSavingRoleKeys] = React.useState<Set<string>>(() => new Set());
  const savingRoleKeysRef = React.useRef<Set<string>>(new Set());
  const agentsRequest = React.useRef(0);
  const hasLoadedAgents = React.useRef(false);

  const openEditor = React.useCallback((profile: LLMProfile | null, preset: LLMProviderCatalogEntry | null = null) => {
    setEditing(profile);
    setPresetDraft(preset);
    setEditOpen(true);
  }, []);

  const openProviderLogin = React.useCallback((options: ProviderLogin = { profile: null }) => {
    setLogin(options);
    setLoginOpen(true);
  }, []);

  const [poolState, setPoolState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const poolRequest = React.useRef(0);
  const hasLoadedPool = React.useRef(false);
  const loadPool = React.useCallback(async (silent = false) => {
    const id = ++poolRequest.current;
    if (!silent || !hasLoadedPool.current) setPoolState("loading");
    try {
      const result = await api.llmPool();
      if (id !== poolRequest.current) return;
      hasLoadedPool.current = true;
      setPool(result);
      setPoolState("ready");
    } catch {
      if (id === poolRequest.current && !hasLoadedPool.current) setPoolState("unavailable");
    }
  }, []);
  const [profilesState, setProfilesState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const profilesRequest = React.useRef(0);
  const hasLoadedProfiles = React.useRef(false);
  const loadProfiles = React.useCallback(async (silent = false) => {
    const id = ++profilesRequest.current;
    if (!silent || !hasLoadedProfiles.current) setProfilesState("loading");
    try {
      const result = await api.llmProfiles();
      if (id !== profilesRequest.current) return;
      hasLoadedProfiles.current = true;
      setProfiles(result);
      setProfilesState("ready");
    } catch {
      if (id === profilesRequest.current && !hasLoadedProfiles.current) setProfilesState("unavailable");
    }
  }, []);
  const loadAgents = React.useCallback(async (silent = false) => {
    if (typeof api.agents !== "function") {
      setAgentsState("unsupported");
      return;
    }
    const id = ++agentsRequest.current;
    if (!silent || !hasLoadedAgents.current) setAgentsState("loading");
    try {
      const result = await Promise.resolve(api.agents());
      if (id !== agentsRequest.current) return;
      if (!Array.isArray(result)) {
        if (!hasLoadedAgents.current) setAgentsState("unsupported");
        return;
      }
      hasLoadedAgents.current = true;
      setAgents(result);
      setAgentsState("ready");
    } catch {
      if (id === agentsRequest.current && !hasLoadedAgents.current) setAgentsState("unavailable");
    }
  }, []);
  const load = React.useCallback(
    async (silent = false) => {
      await Promise.all([loadProfiles(silent), loadPool(silent), loadAgents(silent)]);
    },
    [loadAgents, loadProfiles, loadPool],
  );

  React.useEffect(() => {
    void load();
  }, [load]);

  const showProfileSearch = profiles.length >= 4;
  React.useEffect(() => {
    if (!showProfileSearch && profileQuery) setProfileQuery("");
  }, [showProfileSearch, profileQuery]);

  const filteredProfiles = React.useMemo(() => {
    if (!showProfileSearch) return profiles;
    const needle = profileQuery.trim().toLowerCase();
    if (!needle) return profiles;
    return profiles.filter(
      (profile) =>
        profile.name.toLowerCase().includes(needle) ||
        profile.model.toLowerCase().includes(needle) ||
        (profile.oauth_provider ?? "").toLowerCase().includes(needle) ||
        profile.format.toLowerCase().includes(needle),
    );
  }, [profiles, profileQuery, showProfileSearch]);

  const health = React.useMemo(() => {
    const map = new Map<string, LLMPoolMember>();
    for (const member of poolState === "ready" ? (pool?.chain ?? []) : []) map.set(member.profile_id, member);
    return map;
  }, [pool, poolState]);

  async function activate(id: string, name: string) {
    try {
      await api.activateLLMProfile(id);
      toast.success(`Activated: ${name}`);
      await load(true);
    } catch (error) {
      toast.error(`Activation failed: ${(error as Error).message}`);
    }
  }

  async function remove(profile: LLMProfile) {
    if (profile.is_default) {
      toast.error("Cannot delete the active profile");
      return;
    }
    if (removing) return;
    setRemoving(true);
    try {
      await api.deleteLLMProfile(profile.id);
      toast.success(`Deleted: ${profile.name}`);
      await load(true);
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    } finally {
      setRemoving(false);
    }
  }

  async function refreshOAuth(profile: LLMProfile) {
    if (refreshingIdsRef.current.has(profile.id)) return;
    refreshingIdsRef.current.add(profile.id);
    setRefreshingIds(new Set(refreshingIdsRef.current));
    try {
      await api.refreshLLMOAuth(profile.id);
      toast.success(`Refreshed OAuth token: ${profile.name}`);
      await load(true);
    } catch (error) {
      toast.error(`Token refresh failed: ${(error as Error).message}`);
    } finally {
      refreshingIdsRef.current.delete(profile.id);
      setRefreshingIds(new Set(refreshingIdsRef.current));
    }
  }

  async function disconnectOAuth(profile: LLMProfile) {
    try {
      await api.disconnectLLMOAuth(profile.id);
      toast.success(`Disconnected OAuth: ${profile.name}`);
      await load(true);
    } catch (error) {
      toast.error(`Disconnect failed: ${(error as Error).message}`);
    }
  }

  async function assignRoleProfile(agent: Agent, llmProfileId: number | null) {
    if (typeof api.saveAgentConfig !== "function") return;
    if (savingRoleKeysRef.current.has(agent.key)) return;
    const currentId = agent.llm_profile_id != null && agent.llm_profile_id > 0 ? agent.llm_profile_id : null;
    if (currentId === llmProfileId) return;

    savingRoleKeysRef.current.add(agent.key);
    setSavingRoleKeys(new Set(savingRoleKeysRef.current));
    try {
      await api.saveAgentConfig(agent.key, { llm_profile_id: llmProfileId });
      setAgents((current) =>
        current.map((row) => (row.key === agent.key ? { ...row, llm_profile_id: llmProfileId } : row)),
      );
      if (llmProfileId === null) {
        toast.success(`${agent.name} set to Default / Task chain`);
      } else {
        const matched = profiles.find((profile) => Number(profile.id) === llmProfileId);
        toast.success(`${agent.name} routed to ${matched?.name ?? `profile #${llmProfileId}`}`);
      }
    } catch (error) {
      toast.error(`Failed to update ${agent.name}: ${(error as Error).message}`);
    } finally {
      savingRoleKeysRef.current.delete(agent.key);
      setSavingRoleKeys(new Set(savingRoleKeysRef.current));
    }
  }

  const poolOn = poolState === "ready" && pool?.enabled;
  const firstProfile = profilesState === "ready" && profiles.length === 0;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">LLM profiles</h1>
          {profiles.length > 0 && (
            <p className="text-muted-foreground text-sm">
              Select a profile name to edit its model, format or rate limits. The star marks the active profile.
            </p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="outline" disabled={poolState !== "ready"} onClick={() => setPoolOpen(true)}>
            <ZapIcon /> Pool settings
            {poolOn && (
              <Badge
                variant="outline"
                className="ml-1 border-emerald-500/50 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300"
              >
                On
              </Badge>
            )}
          </Button>
          {!firstProfile && (
            <>
              <Button
                className="min-h-11"
                size="sm"
                disabled={profilesState !== "ready"}
                onClick={() => openProviderLogin()}
              >
                <KeyRoundIcon /> Sign in with provider
              </Button>
              <Button size="sm" variant="outline" disabled={profilesState !== "ready"} onClick={() => openEditor(null)}>
                <PlusIcon /> Create
              </Button>
            </>
          )}
        </div>
      </div>

      {poolState === "unavailable" && (
        <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
          Could not load pool settings.{" "}
          <Button type="button" variant="outline" size="sm" onClick={() => void loadPool(false)}>
            Retry
          </Button>
        </div>
      )}
      {poolState === "loading" && !pool && <p>Loading pool settings…</p>}
      <Tabs defaultValue="profiles" className="flex-1">
        <TabsList className="h-auto max-w-full flex-wrap">
          <TabsTrigger value="profiles">Model profiles</TabsTrigger>
          <TabsTrigger value="retry">Retry &amp; backoff</TabsTrigger>
        </TabsList>

        <TabsContent value="profiles" className="mt-4 flex flex-col gap-6">
          {profilesState === "unavailable" ? (
            <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
              Could not load model profiles.{" "}
              <Button type="button" variant="outline" size="sm" onClick={() => void loadProfiles(false)}>
                Retry
              </Button>
            </div>
          ) : profilesState === "loading" ? (
            <p role="status">Loading profiles…</p>
          ) : firstProfile ? (
            <Card className="max-w-2xl gap-0 py-4 shadow-none">
              <CardContent className="grid grid-cols-1 gap-4 px-4 text-sm">
                <h2 className="font-semibold">Connect your first AI model</h2>
                <ol className="grid list-decimal gap-4 pl-5 marker:font-medium">
                  <li className="pl-1">
                    <p>Sign in with an existing provider subscription or paste an API key.</p>
                    <div className="mt-3 flex flex-wrap gap-2">
                      <Button className="h-auto min-h-11 whitespace-normal" onClick={() => openProviderLogin()}>
                        <KeyRoundIcon aria-hidden="true" /> Sign in with provider
                      </Button>
                      <Button
                        className="h-auto min-h-11 whitespace-normal"
                        variant="outline"
                        onClick={() => openEditor(null)}
                      >
                        Add API key manually
                      </Button>
                    </div>
                  </li>
                  <li className="pl-1">
                    Select <strong className="font-medium">Set as active</strong> on the saved profile to use it for
                    your agents.
                  </li>
                </ol>
              </CardContent>
            </Card>
          ) : (
            <div className="grid gap-4">
              {showProfileSearch && (
                <div className="flex flex-wrap items-end gap-3">
                  <div className="w-full space-y-1.5 sm:max-w-sm">
                    <Label htmlFor="llm-profile-search" className="text-xs font-medium">
                      Filter profiles
                    </Label>
                    <div className="relative">
                      <SearchIcon
                        aria-hidden="true"
                        className="text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2"
                      />
                      <Input
                        id="llm-profile-search"
                        value={profileQuery}
                        onChange={(event) => setProfileQuery(event.target.value)}
                        placeholder="Search by name, model, provider, or format"
                        className="pr-10 pl-8"
                      />
                      {profileQuery && (
                        <button
                          type="button"
                          onClick={() => setProfileQuery("")}
                          aria-label="Clear profile search"
                          className="text-muted-foreground hover:text-foreground absolute top-1/2 right-0 flex size-8 -translate-y-1/2 items-center justify-center rounded-md max-sm:size-11"
                        >
                          <XIcon aria-hidden="true" className="size-4" />
                        </button>
                      )}
                    </div>
                  </div>
                  {profileQuery.trim() && (
                    <span className="text-muted-foreground pb-2 text-xs tabular-nums">
                      Showing {filteredProfiles.length} of {profiles.length} profiles
                    </span>
                  )}
                </div>
              )}

              {filteredProfiles.length === 0 ? (
                <div className="text-muted-foreground flex flex-col items-center gap-3 rounded-lg border border-dashed p-10 text-center text-sm">
                  <p>No profiles match &quot;{profileQuery.trim()}&quot;.</p>
                  <Button type="button" size="sm" variant="outline" onClick={() => setProfileQuery("")}>
                    Clear filter
                  </Button>
                </div>
              ) : (
                <div className="grid grid-cols-1 items-start gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {filteredProfiles.map((profile) => {
                    const currentHealth = healthOf(profile, health.get(profile.id));
                    const isRefreshing = refreshingIds.has(profile.id);
                    return (
                      <Card
                        key={profile.id}
                        className={cn("gap-0 py-4", profile.is_default && "border-amber-500/50 bg-amber-500/5")}
                      >
                        <CardContent className="grid min-w-0 grid-cols-1 gap-2 px-4">
                          <div className="flex items-start gap-2">
                            <StarIcon
                              className={cn(
                                "mt-0.5 size-4 shrink-0",
                                profile.is_default
                                  ? "fill-amber-500 text-amber-600 dark:fill-amber-400 dark:text-amber-400"
                                  : "text-muted-foreground",
                              )}
                            />
                            <div className="min-w-0 flex-1">
                              <div className="flex flex-wrap items-center gap-2">
                                <button
                                  type="button"
                                  onClick={() => openEditor(profile)}
                                  aria-label={`Edit profile ${profile.name}`}
                                  className="max-w-full truncate rounded text-left text-sm font-medium underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-ring"
                                >
                                  {profile.name}
                                </button>
                                <Badge variant="outline" className="uppercase">
                                  {profile.format}
                                </Badge>
                                <Badge
                                  variant="outline"
                                  className={cn("ml-auto", currentHealth.cls)}
                                  title={currentHealth.hint}
                                >
                                  {currentHealth.label}
                                </Badge>
                              </div>
                              <code className="text-muted-foreground mt-1 block truncate font-mono text-xs">
                                {profile.model}
                              </code>
                            </div>
                          </div>

                          {profile.oauth_provider && (
                            <ProfileAccounts profile={profile} onLogin={openProviderLogin}>
                              {profile.oauth_refreshable && (
                                <Button
                                  type="button"
                                  size="icon"
                                  variant="ghost"
                                  className="size-11 sm:size-8"
                                  aria-label={`Refresh OAuth token for ${profile.name}`}
                                  title="Refresh OAuth token"
                                  disabled={isRefreshing}
                                  onClick={() => refreshOAuth(profile)}
                                >
                                  <RefreshCwIcon className={cn(isRefreshing && "motion-safe:animate-spin")} />
                                </Button>
                              )}
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                className="min-h-11 sm:min-h-8"
                                onClick={() => openProviderLogin({ profile })}
                              >
                                Sign in again
                              </Button>
                              <Button
                                type="button"
                                size="icon"
                                variant="ghost"
                                className="size-11 sm:size-8"
                                aria-label={`Disconnect OAuth for ${profile.name}`}
                                title="Disconnect OAuth"
                                onClick={() => disconnectOAuth(profile)}
                              >
                                <UnlinkIcon className="text-destructive" />
                              </Button>
                            </ProfileAccounts>
                          )}

                          <div className="text-muted-foreground flex flex-wrap gap-x-3 gap-y-0.5 pl-6 text-xs">
                            {profile.api_key_hint && <span>{profile.api_key_hint}</span>}
                            <span>
                              {profile.rate_per_second}/s · {profile.rate_per_minute}/min
                              {(profile.max_concurrency ?? 0) > 0 ? ` · ${profile.max_concurrency} conc` : ""}
                            </span>
                            {profile.proxy && <span className="truncate">Proxy {profile.proxy}</span>}
                            {profile.reasoning_effort && (
                              <span>
                                Thinking {profile.reasoning_effort === "off" ? "off" : profile.reasoning_effort}
                              </span>
                            )}
                            {poolOn &&
                              !profile.is_default &&
                              (profile.pool_exclude ? (
                                <span>Excluded from pool</span>
                              ) : (
                                <span>Priority {profile.priority ?? 0}</span>
                              ))}
                          </div>

                          <div className="mt-1 flex flex-wrap gap-2">
                            <Button
                              size="sm"
                              variant="outline"
                              className="flex-1"
                              disabled={profile.is_default}
                              onClick={() => activate(profile.id, profile.name)}
                            >
                              {profile.is_default ? "Active" : "Set as active"}
                            </Button>
                            <Button
                              size="icon"
                              variant="outline"
                              aria-label={`Delete profile ${profile.name}`}
                              disabled={profile.is_default || removing}
                              onClick={() => setDeleting(profile)}
                            >
                              <Trash2Icon className="text-destructive" />
                            </Button>
                          </div>
                        </CardContent>
                      </Card>
                    );
                  })}
                </div>
              )}
            </div>
          )}

          <RoleRoutingCard
            agents={agents}
            state={agentsState}
            profiles={profiles}
            savingKeys={savingRoleKeys}
            onAssign={(agent, llmProfileId) => void assignRoleProfile(agent, llmProfileId)}
            onRetry={() => void loadAgents(false)}
          />
        </TabsContent>

        <TabsContent value="retry" className="mt-4">
          <RetryPolicyPanel />
        </TabsContent>
      </Tabs>

      <AlertDialog
        open={deleting !== null}
        onOpenChange={(open) => {
          if (!open) setDeleting(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete profile “{deleting?.name}”?</AlertDialogTitle>
            <AlertDialogDescription>This removes its saved credentials and model settings.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction disabled={removing} onClick={() => deleting && void remove(deleting)}>
              {removing ? "Deleting…" : "Delete"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      <ProfileSheet
        profile={editing}
        preset={presetDraft}
        open={editOpen}
        onOpenChange={setEditOpen}
        onSaved={() => void load(true)}
      />
      <PoolSheet
        state={poolState}
        open={poolOpen}
        onOpenChange={setPoolOpen}
        pool={pool}
        onReload={() => loadPool(true)}
      />
      <ProviderLoginDialog
        open={loginOpen}
        onOpenChange={setLoginOpen}
        initialProviderId={login.profile?.oauth_provider}
        targetProfile={login.profile}
        addToPool={!!login.refreshAccounts}
        onConnected={() => {
          login.refreshAccounts?.();
          void load(true);
        }}
        onSelectPreset={(provider) => openEditor(null, provider)}
      />
    </div>
  );
}
