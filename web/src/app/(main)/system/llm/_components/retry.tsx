// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

// Shared controls for the five retry layers, innermost to outermost:
// connect → empty response → same-provider safe window → pool breaker → intent rerun.
// The first three travel with the endpoint and are overridable per profile; the
// last two are process-wide. Every input uses the backend's db.RetryRule meaning:
// attempts empty/0 = default, -1 = layer disabled, >0 = count; interval empty/0
// = the original exponential backoff, >0 = fixed milliseconds.

import * as React from "react";

import { Loader2Icon, SaveIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import type { LLMRetryOverride, LLMRetryPolicy, LLMRetryRule } from "@/lib/types";

export const ZERO_RULE: LLMRetryRule = { attempts: 0, interval_ms: 0 };
export const ZERO_OVERRIDE: LLMRetryOverride = {
  connect: ZERO_RULE,
  empty: ZERO_RULE,
  stream: ZERO_RULE,
};
const ZERO_POLICY: LLMRetryPolicy = { ...ZERO_OVERRIDE, breaker: ZERO_RULE, intent: ZERO_RULE };

type LayerMeta = {
  title: string;
  where: string;
  trigger: string;
  skips?: string;
  desc: string;
  attemptsLabel: string;
  defAttempts: number;
  defInterval: string;
  offHint: string;
};

export const RETRY_LAYERS = {
  connect: {
    title: "Connect retry",
    where: "SDK · before a 200 arrives",
    trigger:
      "Cannot connect or no 200 yet: network-layer errors such as connection reset / read-write timeout / DNS failure, plus HTTP 408, 429, 500, 502, 503, 504.",
    skips:
      "The remaining status codes (400 / 401 / 403 / 404 / 413 / 422 etc.) are deterministic rejections: resending fails the same way, so they bubble up directly.",
    desc: "Resends the same request verbatim. Once the stream has started (a 200 was received), a mid-stream drop is no longer this layer's business.",
    attemptsLabel: "Retry attempts",
    defAttempts: 3,
    defInterval: "0.5s→1s→2s exponential (capped at 8s)",
    offHint: "-1 = no retries at all; the failure bubbles up immediately",
  },
  empty: {
    title: "Empty-response retry",
    where: "SDK · openai format only",
    trigger:
      "HTTP 200 with a normal stop finish_reason, yet not a single content block in the response: gateway empty frames, dropped thinking-field frames and sampling hiccups all look like this.",
    skips:
      "Empty because of max_tokens truncation does not count (fix that by raising the output cap; resending just hits it again).",
    desc: "Resends the entire prompt, so it is relatively expensive on long contexts; keep the count small.",
    attemptsLabel: "Retry attempts",
    defAttempts: 2,
    defInterval: "0.5s→1s→2s exponential (capped at 8s)",
    offHint: "-1 = hand the empty response through as-is",
  },
  stream: {
    title: "Same-provider safe-window retry",
    where: "This project · before any output is delivered",
    trigger:
      "Trouble only after the stream is established (a 200 received): mid-stream disconnects, provider overloaded, in-stream 429 / 5xx error events, while not a single token has been handed to the caller yet.",
    skips:
      "Quota exhausted (402 / insufficient_quota, handed to the pool to switch configs), context too long (413 / context length, handed to compression), and deterministic rejections (400 / 401 / 403 / 404 / 422) are never retried.",
    desc: "Replays the same request on the same config. Since no output has been delivered yet, the replay cannot duplicate model output or tool executions.",
    attemptsLabel: "Retry attempts",
    defAttempts: 2,
    defInterval: "0.5s→1s exponential (capped at 4s)",
    offHint: "-1 = a broken stream goes straight to the outer intent rerun",
  },
  breaker: {
    title: "Pool breaker",
    where: "This project · process-level, one global copy",
    trigger:
      "Trips when transient failures (429, 5xx, network errors) accumulate consecutively to the threshold; deterministic failures: insufficient balance (402), dead key (401 / 403), and missing model (404) ignore the threshold and trip on the first occurrence.",
    skips: "One success resets the counter, so an occasionally flaky config is not slowly ground into tripping.",
    desc: "After tripping it enters cooldown, and while cooling the pool skips the config outright. State is persisted, surviving restarts.",
    attemptsLabel: "Consecutive failures to trip",
    defAttempts: 3,
    defInterval: "1min→5min→30min gradient",
    offHint: "-1 = transient failures never trip (deterministic failures still do)",
  },
  intent: {
    title: "Intent rerun",
    where: "This project · process-level, one global copy",
    trigger:
      "The earlier layers could not save it: the worker ends with model_error: inner retries all exhausted, or the stream broke only after output delivery had started (when replay is unsafe and only a full rerun works).",
    skips:
      "Quota exhaustion is already handled by the pool switching configs and is not rerun here; when the task is paused / aborted / wrapping up it yields immediately, spending no backoff time.",
    desc: "Reruns the whole intent from scratch. It is the outermost layer, so one rerun multiplies the inner layers' attempt counts once more.",
    attemptsLabel: "Rerun attempts",
    defAttempts: 2,
    defInterval: "Fixed 3s",
    offHint: "-1 = no rerun; the intent is marked blocked outright",
  },
} satisfies Record<string, LayerMeta>;

type LayerKey = keyof typeof RETRY_LAYERS;

// Echo the interval in human terms so nobody counts zeros.
function humanMs(ms: number) {
  if (!Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${Number((ms / 1000).toFixed(2))}s`;
  return `${Number((ms / 60_000).toFixed(2))}min`;
}

// Intermediate text ("-", "1e") stays local so the parent only sees numbers.
function NumField({
  id,
  value,
  onChange,
  placeholder,
  min,
}: {
  id: string;
  value: number;
  onChange: (n: number) => void;
  placeholder: string;
  min: number;
}) {
  const [text, setText] = React.useState(value === 0 ? "" : String(value));

  React.useEffect(() => {
    const incoming = value === 0 ? "" : String(value);
    setText((current) => (Number(current || 0) === value ? current : incoming));
  }, [value]);

  return (
    <Input
      id={id}
      type="number"
      min={min}
      className="w-28 shrink-0"
      value={text}
      placeholder={placeholder}
      onChange={(event) => {
        setText(event.target.value);
        const parsed = Number(event.target.value);
        onChange(event.target.value.trim() === "" || !Number.isFinite(parsed) ? 0 : Math.trunc(parsed));
      }}
    />
  );
}

export function RetryRuleFields({
  layer,
  idPrefix,
  value,
  onChange,
  compact,
}: {
  layer: LayerKey;
  idPrefix: string;
  value: LLMRetryRule;
  onChange: (rule: LLMRetryRule) => void;
  compact?: boolean;
}) {
  const meta = RETRY_LAYERS[layer];
  const human = humanMs(value.interval_ms);

  return (
    <div className={compact ? "grid gap-2" : "grid gap-3 rounded-lg border p-3"}>
      <div className="grid gap-0.5">
        <div className="flex flex-wrap items-baseline gap-2">
          <Label className="text-sm">{meta.title}</Label>
          <span className="text-muted-foreground text-xs">{meta.where}</span>
        </div>
        <p className="text-muted-foreground text-xs">
          <span className="text-foreground font-medium">Triggers</span>: {meta.trigger}
        </p>
        {!compact && meta.skips && (
          <p className="text-muted-foreground text-xs">
            <span className="text-foreground font-medium">Skipped here</span>: {meta.skips}
          </p>
        )}
        {!compact && <p className="text-muted-foreground text-xs">{meta.desc}</p>}
      </div>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <div className="flex items-center gap-2">
          <Label htmlFor={`${idPrefix}-${layer}-n`} className="text-muted-foreground text-xs">
            {meta.attemptsLabel}
          </Label>
          <NumField
            id={`${idPrefix}-${layer}-n`}
            min={-1}
            value={value.attempts}
            placeholder={`Default ${meta.defAttempts}`}
            onChange={(attempts) => onChange({ ...value, attempts })}
          />
        </div>
        <div className="flex items-center gap-2">
          <Label htmlFor={`${idPrefix}-${layer}-ms`} className="text-muted-foreground text-xs">
            Interval ms
          </Label>
          <NumField
            id={`${idPrefix}-${layer}-ms`}
            min={0}
            value={value.interval_ms}
            placeholder="Default backoff"
            onChange={(interval_ms) => onChange({ ...value, interval_ms })}
          />
          <span className="text-muted-foreground text-xs">{human ? `Fixed ${human}` : meta.defInterval}</span>
        </div>
      </div>
      {!compact && <p className="text-muted-foreground text-xs">Empty = use the default; {meta.offHint}.</p>}
    </div>
  );
}

export function ProfileRetryFields({
  value,
  onChange,
}: {
  value: LLMRetryOverride;
  onChange: (override: LLMRetryOverride) => void;
}) {
  return (
    <div className="grid gap-3 rounded-lg border p-3">
      <div className="grid gap-0.5">
        <Label className="text-sm">Retry overrides</Label>
        <p className="text-muted-foreground text-xs">
          Applies only to this profile, overriding the global defaults from &quot;Retry &amp; backoff&quot;. Each field
          left empty = follow the global; attempts -1 = disable this layer; a filled interval replaces the exponential
          backoff with a fixed one. The breaker and intent rerun are process-level and can only be tuned on the global
          page.
        </p>
      </div>
      {(["connect", "empty", "stream"] as const).map((layer) => (
        <div key={layer} className="border-t pt-3 first:border-t-0 first:pt-0">
          <RetryRuleFields
            compact
            layer={layer}
            idPrefix="pf"
            value={value[layer]}
            onChange={(rule) => onChange({ ...value, [layer]: rule })}
          />
        </div>
      ))}
    </div>
  );
}

export function RetryPolicyPanel() {
  const [policy, setPolicy] = React.useState<LLMRetryPolicy>(ZERO_POLICY);
  const [status, setStatus] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const [loadError, setLoadError] = React.useState("");
  const [saving, setSaving] = React.useState(false);
  const requestId = React.useRef(0);

  const load = React.useCallback(async () => {
    const id = ++requestId.current;
    setStatus("loading");
    setLoadError("");
    try {
      const loaded = await api.llmRetryPolicy();
      if (id !== requestId.current) return;
      setPolicy({ ...ZERO_POLICY, ...loaded });
      setStatus("ready");
    } catch (error) {
      if (id !== requestId.current) return;
      const message = error instanceof Error && error.message ? error.message : "Could not load retry policy.";
      setLoadError(message);
      setStatus("unavailable");
      toast.error(`Failed to load retry policy: ${message}`);
    }
  }, []);

  React.useEffect(() => {
    void load();
    return () => {
      requestId.current++;
    };
  }, [load]);

  async function save() {
    if (saving || status !== "ready") return;
    setSaving(true);
    try {
      // Backend clamps out-of-range values and returns them; show what was stored.
      const saved = await api.saveLLMRetryPolicy(policy);
      setPolicy({ ...ZERO_POLICY, ...saved });
      toast.success("Saved; takes effect immediately (calls already in flight still use the old parameters)");
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  const set = (layer: LayerKey) => (rule: LLMRetryRule) => setPolicy((current) => ({ ...current, [layer]: rule }));

  if (status === "loading") {
    return (
      <div
        role="status"
        className="text-muted-foreground flex items-center gap-2 rounded-lg border border-dashed p-10 text-sm"
      >
        <Loader2Icon className="size-4 motion-safe:animate-spin" /> Loading retry policy…
      </div>
    );
  }

  if (status === "unavailable") {
    return (
      <div className="grid gap-4">
        <div
          role="alert"
          className="border-destructive/40 bg-card flex flex-wrap items-center justify-between gap-3 rounded-lg border px-4 py-3 text-sm"
        >
          <div className="grid gap-0.5">
            <p className="font-medium">Could not load global retry policy. Saving is disabled until settings load.</p>
            {loadError && <p className="text-muted-foreground text-xs">{loadError}</p>}
          </div>
          <Button type="button" variant="outline" size="sm" onClick={() => void load()}>
            Retry
          </Button>
        </div>

        <div className="flex gap-2">
          <Button type="button" disabled>
            <SaveIcon />
            Save
          </Button>
          <Button type="button" variant="outline" disabled>
            Reset all to defaults
          </Button>
        </div>
      </div>
    );
  }

  return (
    <div className="grid gap-4">
      <div className="bg-muted/30 text-muted-foreground rounded-lg border p-3 text-xs leading-relaxed">
        A failed model call passes through five retry layers in turn, innermost to outermost:
        <span className="text-foreground">
          {" "}
          connect → empty response → same-provider safe window → pool breaker → intent rerun
        </span>
        . An outer layer only gets what the inner ones exhausted, so the attempt counts
        <span className="text-foreground">multiply</span>: max out every layer and a single hiccup can burn dozens of
        requests. Leaving everything empty keeps the current defaults, identical to the behavior before this page
        existed. The first three layers can be overridden per model profile.
      </div>

      <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        {(Object.keys(RETRY_LAYERS) as LayerKey[]).map((layer) => (
          <RetryRuleFields key={layer} layer={layer} idPrefix="gl" value={policy[layer]} onChange={set(layer)} />
        ))}
      </div>

      <div className="flex gap-2">
        <Button onClick={save} disabled={saving || status !== "ready"}>
          {saving ? <Loader2Icon className="animate-spin" /> : <SaveIcon />}
          Save
        </Button>
        <Button variant="outline" onClick={() => setPolicy(ZERO_POLICY)} disabled={saving || status !== "ready"}>
          Reset all to defaults
        </Button>
      </div>
    </div>
  );
}
