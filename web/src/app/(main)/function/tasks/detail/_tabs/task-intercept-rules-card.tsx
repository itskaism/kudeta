// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CheckIcon, PencilIcon, PlusIcon, ShieldCheckIcon, Trash2Icon, XIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";
import type { AssetInterceptKind, AssetInterceptRule } from "@/lib/types";

const KIND_OPTIONS: { value: AssetInterceptKind; label: string; placeholder: string }[] = [
  { value: "exact_domain", label: "Domain (exact)", placeholder: "example.gov.cn" },
  { value: "exact_ip", label: "IP (exact)", placeholder: "203.0.113.10" },
  { value: "exact_url", label: "URL (exact)", placeholder: "https://example.com/login" },
  { value: "fuzzy_domain", label: "Domain (fuzzy)", placeholder: ".gov.cn" },
  { value: "fuzzy_ip", label: "IP (fuzzy)", placeholder: "203.0.113." },
  { value: "fuzzy_url", label: "URL (fuzzy)", placeholder: "/admin" },
  { value: "cidr", label: "CIDR", placeholder: "192.168.0.0/16" },
];

const KIND_LABEL: Record<AssetInterceptKind, string> = Object.fromEntries(
  KIND_OPTIONS.map((option) => [option.value, option.label]),
) as Record<AssetInterceptKind, string>;

type RuleDraft = {
  action: "block" | "allow";
  kind: AssetInterceptKind;
  pattern: string;
  note: string;
};

function RuleFields({
  draft,
  disabled,
  onChange,
  onEnter,
  onEscape,
}: {
  draft: RuleDraft;
  disabled: boolean;
  onChange: (next: RuleDraft) => void;
  onEnter: () => void;
  onEscape?: () => void;
}) {
  return (
    <>
      <NativeSelect
        size="sm"
        value={draft.action}
        onChange={(event) => onChange({ ...draft, action: event.target.value as "block" | "allow" })}
      >
        <NativeSelectOption value="block">Block</NativeSelectOption>
        <NativeSelectOption value="allow">Allow</NativeSelectOption>
      </NativeSelect>
      <NativeSelect
        size="sm"
        value={draft.kind}
        onChange={(event) => onChange({ ...draft, kind: event.target.value as AssetInterceptKind })}
      >
        {KIND_OPTIONS.map((option) => (
          <NativeSelectOption key={option.value} value={option.value}>
            {option.label}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      <Input
        className="h-7 min-w-56 flex-1 text-sm"
        placeholder={KIND_OPTIONS.find((option) => option.value === draft.kind)?.placeholder ?? ""}
        value={draft.pattern}
        onChange={(event) => onChange({ ...draft, pattern: event.target.value })}
        onKeyDown={(event) => {
          if (event.key === "Enter") onEnter();
          if (event.key === "Escape") onEscape?.();
        }}
        disabled={disabled}
        autoFocus={Boolean(onEscape)}
      />
      <Input
        className="h-7 w-36 text-sm"
        placeholder="Note (optional)"
        value={draft.note}
        onChange={(event) => onChange({ ...draft, note: event.target.value })}
        disabled={disabled}
      />
    </>
  );
}

export function TaskInterceptRulesCard({ taskId }: { taskId: string }) {
  const [rules, setRules] = React.useState<AssetInterceptRule[]>([]);
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");
  const [newRule, setNewRule] = React.useState<RuleDraft>({
    action: "block",
    kind: "fuzzy_domain",
    pattern: "",
    note: "",
  });
  const [editId, setEditId] = React.useState<number | null>(null);
  const [editRule, setEditRule] = React.useState<RuleDraft>({
    action: "block",
    kind: "fuzzy_domain",
    pattern: "",
    note: "",
  });

  const load = React.useCallback(async () => {
    try {
      setRules(await api.taskInterceptRules(taskId));
    } catch {
      // Transient errors are retried by the next open.
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function add() {
    const pattern = newRule.pattern.trim();
    if (!pattern) return;
    setBusy(true);
    setError("");
    try {
      await api.createTaskInterceptRule(taskId, {
        action: newRule.action,
        kind: newRule.kind,
        pattern,
        note: newRule.note.trim(),
        enabled: true,
      });
      setNewRule({ ...newRule, pattern: "", note: "" });
      await load();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }

  function startEdit(rule: AssetInterceptRule) {
    setEditId(rule.id);
    setEditRule({ action: rule.action ?? "block", kind: rule.kind, pattern: rule.pattern, note: rule.note });
    setError("");
  }

  async function saveEdit(rule: AssetInterceptRule) {
    const pattern = editRule.pattern.trim();
    if (!pattern) return;
    setBusy(true);
    setError("");
    try {
      await api.updateTaskInterceptRule(taskId, rule.id, {
        action: editRule.action,
        kind: editRule.kind,
        pattern,
        note: editRule.note.trim(),
        enabled: rule.enabled,
      });
      setEditId(null);
      await load();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function remove(rule: AssetInterceptRule) {
    setRules((current) => current.filter((entry) => entry.id !== rule.id));
    try {
      await api.deleteTaskInterceptRule(taskId, rule.id);
    } catch {
      await load();
    }
  }

  async function toggle(rule: AssetInterceptRule) {
    setRules((current) =>
      current.map((entry) => (entry.id === rule.id ? { ...entry, enabled: !entry.enabled } : entry)),
    );
    try {
      await api.toggleTaskInterceptRule(taskId, rule.id, !rule.enabled);
    } catch {
      await load();
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <ShieldCheckIcon className="size-4 text-sky-500" /> Task-level asset intercept / allow
          <span className="text-muted-foreground text-xs font-normal">
            (this task only, never global; block rules evaluate before allow rules, {rules.length} in total)
          </span>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <RuleFields draft={newRule} disabled={busy} onChange={setNewRule} onEnter={() => void add()} />
          <Button size="sm" variant="outline" disabled={busy || !newRule.pattern.trim()} onClick={() => void add()}>
            <PlusIcon className="size-3.5" /> Add
          </Button>
          {error && <span className="text-xs text-red-500">{error}</span>}
        </div>

        {rules.length > 0 ? (
          <div className="flex flex-col gap-1.5">
            {rules.map((rule) =>
              editId === rule.id ? (
                <div key={rule.id} className="flex flex-wrap items-center gap-2 rounded-md border px-2.5 py-1.5">
                  <RuleFields
                    draft={editRule}
                    disabled={busy}
                    onChange={setEditRule}
                    onEnter={() => void saveEdit(rule)}
                    onEscape={() => setEditId(null)}
                  />
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 shrink-0 px-1.5"
                    disabled={busy || !editRule.pattern.trim()}
                    onClick={() => void saveEdit(rule)}
                  >
                    <CheckIcon className="size-3.5 text-emerald-500" />
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 shrink-0 px-1.5"
                    disabled={busy}
                    onClick={() => setEditId(null)}
                  >
                    <XIcon className="size-3.5" />
                  </Button>
                </div>
              ) : (
                <div key={rule.id} className="flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-sm">
                  <span
                    className={`shrink-0 rounded px-1.5 py-0.5 text-xs ${
                      rule.action === "allow"
                        ? "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                        : "bg-red-500/15 text-red-600 dark:text-red-400"
                    }`}
                  >
                    {rule.action === "allow" ? "Allow" : "Block"}
                  </span>
                  <span className="text-muted-foreground shrink-0 text-xs">{KIND_LABEL[rule.kind]}</span>
                  <code className="bg-muted min-w-0 flex-1 truncate rounded px-1.5 py-0.5 text-xs">{rule.pattern}</code>
                  {rule.note && (
                    <span className="text-muted-foreground max-w-[120px] shrink-0 truncate text-xs">{rule.note}</span>
                  )}
                  <Switch checked={rule.enabled} onCheckedChange={() => void toggle(rule)} />
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 shrink-0 px-1.5"
                    disabled={busy}
                    onClick={() => startEdit(rule)}
                  >
                    <PencilIcon className="size-3.5" />
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 shrink-0 px-1.5"
                    disabled={busy}
                    onClick={() => void remove(rule)}
                  >
                    <Trash2Icon className="size-3.5 text-red-500" />
                  </Button>
                </div>
              ),
            )}
          </div>
        ) : (
          <p className="text-muted-foreground text-sm">
            No task-level rules. A "Block" hit forbids testing; "Allow" is a whitelist — once configured, this task only
            permits assets that match an allow rule (no whitelist when unconfigured).
          </p>
        )}
      </CardContent>
    </Card>
  );
}
