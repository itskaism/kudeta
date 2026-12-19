// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { BanIcon, PencilIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { AssetInterceptKind, AssetInterceptRule } from "@/lib/types";

type KindOption = { value: AssetInterceptKind; label: string; group: string; placeholder: string };

const KIND_OPTIONS: KindOption[] = [
  { value: "exact_domain", label: "Domain (exact)", group: "Exact match", placeholder: "example.gov.cn" },
  { value: "exact_ip", label: "IP (exact)", group: "Exact match", placeholder: "203.0.113.10" },
  { value: "exact_url", label: "URL (exact)", group: "Exact match", placeholder: "https://example.gov.cn/login" },
  { value: "fuzzy_domain", label: "Domain (fuzzy)", group: "Fuzzy match", placeholder: ".gov.cn" },
  { value: "fuzzy_ip", label: "IP (fuzzy)", group: "Fuzzy match", placeholder: "203.0.113." },
  { value: "fuzzy_url", label: "URL (fuzzy)", group: "Fuzzy match", placeholder: "/admin" },
  { value: "cidr", label: "CIDR network", group: "CIDR", placeholder: "192.168.0.0/16" },
];

const KIND_LABEL = Object.fromEntries(KIND_OPTIONS.map((option) => [option.value, option.label])) as Record<
  AssetInterceptKind,
  string
>;

const KIND_GROUPS = ["Exact match", "Fuzzy match", "CIDR"];

function KindBadge({ kind }: { kind: AssetInterceptKind }) {
  const tone =
    kind === "cidr"
      ? "border-sky-400 text-sky-600"
      : kind.startsWith("fuzzy_")
        ? "border-amber-400 text-amber-600"
        : "border-emerald-400 text-emerald-600";
  return (
    <Badge variant="outline" className={tone}>
      {KIND_LABEL[kind]}
    </Badge>
  );
}

function Field({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <Label className="text-muted-foreground text-xs font-medium tracking-wide uppercase">{label}</Label>
      {children}
      {hint && <p className="text-muted-foreground text-[11px]">{hint}</p>}
    </div>
  );
}

type RuleForm = {
  enabled: boolean;
  kind: AssetInterceptKind;
  pattern: string;
  note: string;
};

const defaultForm = (): RuleForm => ({ enabled: true, kind: "fuzzy_domain", pattern: "", note: "" });

// Only CIDR gets a front-end format check; the backend validates the rest.
function frontValidate(form: RuleForm): string | null {
  const pattern = form.pattern.trim();
  if (!pattern) return "Match content cannot be empty";
  if (form.kind === "cidr" && !/^[0-9a-fA-F:.]+\/\d{1,3}$/.test(pattern)) {
    return "Invalid CIDR format, e.g. 192.168.0.0/16";
  }
  return null;
}

export default function AssetInterceptPage() {
  const [rules, setRules] = React.useState<AssetInterceptRule[]>([]);
  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<AssetInterceptRule | null>(null);
  const [form, setForm] = React.useState<RuleForm>(defaultForm());
  const [saving, setSaving] = React.useState(false);

  const [state, setState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const request = React.useRef(0);
  const load = React.useCallback(async () => {
    const id = ++request.current;
    setState("loading");
    try {
      const result = await api.assetInterceptRules();
      if (id !== request.current) return;
      setRules(result);
      setState("ready");
    } catch {
      if (id === request.current) setState("unavailable");
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  function setField(patch: Partial<RuleForm>) {
    setForm((current) => ({ ...current, ...patch }));
  }

  function openNew() {
    setEditing(null);
    setForm(defaultForm());
    setOpen(true);
  }

  function openEdit(rule: AssetInterceptRule) {
    setEditing(rule);
    setForm({ enabled: rule.enabled, kind: rule.kind, pattern: rule.pattern, note: rule.note });
    setOpen(true);
  }

  async function handleSave() {
    const error = frontValidate(form);
    if (error) {
      toast.error(error);
      return;
    }
    const payload = { ...form, pattern: form.pattern.trim() };
    setSaving(true);
    try {
      if (editing) {
        await api.updateAssetInterceptRule(editing.id, payload);
        toast.success("Rule updated");
      } else {
        await api.createAssetInterceptRule(payload);
        toast.success("Rule created");
      }
      setOpen(false);
      await load();
    } catch (caught) {
      toast.error((caught as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function handleDelete(rule: AssetInterceptRule) {
    if (!window.confirm(`Are you sure you want to delete asset interception rule "${rule.pattern}"?`)) return;
    try {
      await api.deleteAssetInterceptRule(rule.id);
      toast.success("Rule deleted");
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function handleToggle(rule: AssetInterceptRule) {
    try {
      await api.toggleAssetInterceptRule(rule.id, !rule.enabled);
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  const placeholder = KIND_OPTIONS.find((option) => option.value === form.kind)?.placeholder ?? "";

  return (
    <div className="flex flex-1 flex-col gap-5 p-6">
      <div className="flex items-center gap-2.5">
        <BanIcon className="h-5 w-5 shrink-0" />
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Asset interception</h1>
          <p className="text-muted-foreground mt-0.5 text-sm">
            Global asset blocklist: matching domains / IPs / URLs / networks are intercepted; no operations run against
            them
          </p>
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-muted-foreground text-xs">
          Supports exact and fuzzy matching for domains / IPs / URLs, plus CIDR networks; ships with built-in fuzzy
          blocks for government (.gov / .gov.cn) and education (.edu / .edu.cn) sites
        </p>
        <Button disabled={state !== "ready"} onClick={openNew} size="sm" className="shrink-0">
          <PlusIcon className="h-4 w-4" />
          Create rule
        </Button>
      </div>

      <Card>
        <CardContent className="p-0">
          {state === "loading" ? (
            <p className="p-4 text-sm">Loading asset interception rules…</p>
          ) : state === "unavailable" ? (
            <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
              Could not load asset interception rules.{" "}
              <Button type="button" variant="outline" size="sm" onClick={load}>
                Retry
              </Button>
            </div>
          ) : rules.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-2 py-16 text-center">
              <BanIcon className="text-muted-foreground/40 h-8 w-8" />
              <p className="text-muted-foreground text-sm">No asset interception rules yet</p>
              <Button size="sm" variant="outline" onClick={openNew}>
                <PlusIcon className="h-4 w-4" />
                Create the first rule
              </Button>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="w-[130px]">Type</TableHead>
                  <TableHead>Match content</TableHead>
                  <TableHead>Note</TableHead>
                  <TableHead className="w-[64px] text-center">Enabled</TableHead>
                  <TableHead className="w-[80px]" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {rules.map((rule) => (
                  <TableRow key={rule.id} className={!rule.enabled ? "opacity-40" : ""}>
                    <TableCell>
                      <KindBadge kind={rule.kind} />
                    </TableCell>
                    <TableCell className="max-w-[280px]">
                      <code className="bg-muted block truncate rounded px-1.5 py-0.5 font-mono text-xs">
                        {rule.pattern}
                      </code>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-sm">
                      <div className="flex items-center gap-1.5">
                        {rule.builtin && (
                          <Badge variant="secondary" className="shrink-0 px-1 py-0 text-[10px]">
                            Built-in
                          </Badge>
                        )}
                        <span className="truncate">{rule.note}</span>
                      </div>
                    </TableCell>
                    <TableCell className="text-center">
                      <Switch checked={rule.enabled} onCheckedChange={() => handleToggle(rule)} />
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center justify-end gap-0.5">
                        <Button
                          size="icon"
                          variant="ghost"
                          className="h-7 w-7"
                          onClick={() => openEdit(rule)}
                          aria-label="Edit rule"
                        >
                          <PencilIcon className="h-3.5 w-3.5" />
                        </Button>
                        <Button
                          size="icon"
                          variant="ghost"
                          className="text-destructive hover:text-destructive h-7 w-7"
                          onClick={() => handleDelete(rule)}
                          aria-label="Delete rule"
                        >
                          <Trash2Icon className="h-3.5 w-3.5" />
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-md">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>{editing ? "Edit asset interception rule" : "Create asset interception rule"}</SheetTitle>
            <SheetDescription className="text-xs">
              Target assets matching this rule are intercepted globally
            </SheetDescription>
          </SheetHeader>

          <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-6 py-5">
            <Field label="Match type">
              <Select value={form.kind} onValueChange={(value) => setField({ kind: value as AssetInterceptKind })}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {KIND_GROUPS.map((group) => (
                    <React.Fragment key={group}>
                      <div className="text-muted-foreground px-2 py-1 text-[10px] font-semibold tracking-wider uppercase">
                        {group}
                      </div>
                      {KIND_OPTIONS.filter((option) => option.group === group).map((option) => (
                        <SelectItem key={option.value} value={option.value}>
                          {option.label}
                        </SelectItem>
                      ))}
                    </React.Fragment>
                  ))}
                </SelectContent>
              </Select>
            </Field>

            <Field
              label="Match content"
              hint={
                form.kind === "cidr"
                  ? "CIDR network, e.g. 192.168.0.0/16"
                  : form.kind.startsWith("fuzzy_")
                    ? "Fuzzy match: hits when the target contains this content"
                    : "Exact match: the target must equal this content exactly"
              }
            >
              <Input
                placeholder={placeholder}
                value={form.pattern}
                onChange={(event) => setField({ pattern: event.target.value })}
              />
            </Field>

            <Field label="Note (optional)">
              <Textarea
                placeholder="Describe what this rule is for"
                value={form.note}
                onChange={(event) => setField({ note: event.target.value })}
                rows={2}
                className="resize-none"
              />
            </Field>

            <Separator />

            <div className="flex items-center gap-3">
              <Switch
                id="asset-rule-enabled"
                checked={form.enabled}
                onCheckedChange={(value) => setField({ enabled: value })}
              />
              <Label htmlFor="asset-rule-enabled" className="cursor-pointer">
                Enable this rule
              </Label>
            </div>
          </div>

          <SheetFooter className="flex-row justify-end gap-2 border-t px-6 py-4">
            <Button variant="outline" onClick={() => setOpen(false)}>
              Cancel
            </Button>
            <Button onClick={handleSave} disabled={saving}>
              {saving ? "Saving…" : "Save"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
    </div>
  );
}
