// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { BotIcon, ListFilterIcon, PencilIcon, PlusIcon, ShieldAlertIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type {
  InterceptAction,
  InterceptRule,
  JudgeConfig,
  JudgeDayUsage,
  JudgeUsage,
  LLMProfile,
  Tool,
} from "@/lib/types";

// 1200 -> "1.2k", 3_400_000 -> "3.4M".
function fmtTokens(count: number): string {
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(1)}M`;
  if (count >= 1000) return `${(count / 1000).toFixed(1)}k`;
  return String(count);
}

function JudgeStat({ label, value }: { label: string; value: string }) {
  return (
    <div className="bg-muted/20 rounded-lg border px-3 py-2">
      <div className="text-muted-foreground text-[10px]">{label}</div>
      <div className="mt-0.5 text-lg font-semibold tabular-nums">{value}</div>
    </div>
  );
}

// Plain divs instead of a chart library.
function JudgeSparkbars({ daily }: { daily: JudgeDayUsage[] }) {
  const max = Math.max(1, ...daily.map((day) => day.input_tokens + day.output_tokens));
  return (
    <div className="flex h-16 items-end gap-0.5">
      {daily.map((day) => {
        const total = day.input_tokens + day.output_tokens;
        return (
          <div
            key={day.date}
            title={`${day.date} · ${day.calls} calls · ${fmtTokens(total)} tokens`}
            className="min-w-[2px] flex-1 rounded-sm bg-violet-500/60 hover:bg-violet-500"
            style={{ height: `${Math.max(2, Math.round((total / max) * 100))}%` }}
          />
        );
      })}
    </div>
  );
}

// ---- tool scope ----

// SDK tools are not seeded in the DB (they apply to every agent); hardcode them.
function sdkTool(key: string, description: string): Tool {
  return { key, system: true, description, schema: {}, agents: [], enabled: true, kind: "builtin" };
}

const SDK_EXEC: Tool[] = [
  sdkTool("Bash", "Execute commands in a shell"),
  sdkTool("WebFetch", "Make HTTP/HTTPS requests (with proxy support)"),
  sdkTool("web_search", "Web search"),
  sdkTool("shell_open", "Open a persistent PTY interactive session"),
  sdkTool("shell_send", "Send input to an interactive session"),
  sdkTool("shell_read", "Read output from an interactive session"),
  sdkTool("shell_close", "Close an interactive session"),
  sdkTool("shell_list", "List all interactive sessions"),
];

const SDK_WRITE: Tool[] = [
  sdkTool("Write", "Write files"),
  sdkTool("Edit", "Edit files (exact replacement)"),
  sdkTool("MultiEdit", "Edit files in batch"),
];

const SDK_KEYS = new Set([...SDK_EXEC, ...SDK_WRITE].map((tool) => tool.key));

function groupTools(dbTools: Tool[]) {
  const system: Tool[] = [];
  const custom: Tool[] = [];
  for (const tool of dbTools) {
    if (SDK_KEYS.has(tool.key)) continue;
    if (tool.system) system.push(tool);
    else custom.push(tool);
  }
  return [
    { label: "Execution", tools: SDK_EXEC },
    { label: "Write/Edit", tools: SDK_WRITE },
    { label: "System tools", tools: system },
    { label: "Custom tools", tools: custom },
  ].filter((group) => group.tools.length > 0);
}

type RuleForm = {
  name: string;
  enabled: boolean;
  priority: number;
  match_target: "tool_name" | "tool_input";
  match_type: "string" | "regex";
  pattern: string;
  action: InterceptAction;
  message: string;
  timeout_enabled: boolean;
  timeout_seconds: number;
  timeout_action: "deny" | "allow";
};

const defaultForm = (): RuleForm => ({
  name: "",
  enabled: true,
  priority: 0,
  match_target: "tool_name",
  match_type: "string",
  pattern: "",
  action: "deny",
  message: "",
  timeout_enabled: true,
  timeout_seconds: 60,
  timeout_action: "deny",
});

function ActionBadge({ action }: { action: InterceptAction }) {
  if (action === "allow") return <Badge variant="secondary">Allow</Badge>;
  if (action === "deny") return <Badge variant="destructive">Block</Badge>;
  return (
    <Badge variant="outline" className="border-amber-400 text-amber-600">
      Ask
    </Badge>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <Label className="text-muted-foreground text-xs font-medium tracking-wide uppercase">{label}</Label>
      {children}
    </div>
  );
}

// ---- LLM fallback judge ----

const FOLLOW_ACTIVE = "0";

const defaultJudge = (): JudgeConfig => ({
  enabled: false,
  profile_id: 0,
  prompt: "",
  timeout_seconds: 15,
  fail_action: "allow",
  ask_timeout_seconds: 300,
  ask_timeout_action: "deny",
});

function JudgeCard() {
  const [config, setConfig] = React.useState<JudgeConfig>(defaultJudge());
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [saving, setSaving] = React.useState(false);
  const [usage, setUsage] = React.useState<JudgeUsage | null>(null);

  const loadUsage = React.useCallback(async () => {
    try {
      setUsage(await api.interceptJudgeUsage(30));
    } catch {
      // Stats are non-critical.
    }
  }, []);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const [judge, allProfiles] = await Promise.all([api.interceptGetJudgeConfig(), api.llmProfiles()]);
      setConfig(judge);
      setProfiles(allProfiles);
    } catch (error) {
      toast.error(`Failed to load model fallback config: ${(error as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  React.useEffect(() => {
    if (config.enabled) void loadUsage();
  }, [config.enabled, loadUsage]);

  function patch(next: Partial<JudgeConfig>) {
    setConfig((current) => ({ ...current, ...next }));
  }

  async function save() {
    setSaving(true);
    try {
      await api.interceptSetJudgeConfig(config);
      toast.success("Model fallback config saved");
      await load(); // clearing the prompt makes the backend refill the template
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function restorePrompt() {
    setSaving(true);
    try {
      await api.interceptSetJudgeConfig({ ...config, prompt: "" });
      setConfig(await api.interceptGetJudgeConfig());
      toast.success("Built-in default template restored");
    } catch (error) {
      toast.error(`Restore failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="space-y-4">
      <div
        className={`flex items-center justify-between gap-3 rounded-lg border px-4 py-3 ${
          config.enabled ? "border-violet-400/50 bg-violet-50/40 dark:bg-violet-950/20" : "bg-muted/40"
        }`}
      >
        <div className="flex items-center gap-2.5">
          <BotIcon className={`h-5 w-5 shrink-0 ${config.enabled ? "text-violet-600" : "text-muted-foreground"}`} />
          <div>
            <p className="text-sm leading-tight font-semibold">Model fallback approval</p>
            <p className="text-muted-foreground mt-0.5 text-xs">
              Only commands inside the <span className="text-foreground font-medium">interception scope</span> that{" "}
              <span className="text-foreground font-medium">match no interception rule</span> are semantically judged by
              the model (allow / escalate to human / block)
            </p>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <span className="text-muted-foreground text-xs">{config.enabled ? "Enabled" : "Disabled"}</span>
          <Switch checked={config.enabled} disabled={loading} onCheckedChange={(value) => patch({ enabled: value })} />
        </div>
      </div>

      {config.enabled && usage && (
        <Card>
          <CardContent className="p-4">
            <div className="mb-3 flex items-center justify-between">
              <div>
                <p className="text-sm font-medium">Approval token consumption</p>
                <p className="text-muted-foreground text-xs">
                  Cumulative model fallback approval usage, metered separately (worker=judge), not mixed with per-model
                  config stats
                </p>
              </div>
              <Button variant="ghost" size="sm" className="h-7 text-xs" onClick={loadUsage}>
                Refresh
              </Button>
            </div>
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-5">
              <JudgeStat label="Approval calls" value={usage.calls.toLocaleString("en-US")} />
              <JudgeStat label="Input tokens" value={fmtTokens(usage.input_tokens)} />
              <JudgeStat label="Output tokens" value={fmtTokens(usage.output_tokens)} />
              <JudgeStat label="Cache read" value={fmtTokens(usage.cache_read_tokens)} />
              <JudgeStat label="Cache write" value={fmtTokens(usage.cache_write_tokens)} />
            </div>
            {usage.daily.length > 0 && (
              <div className="mt-4">
                <p className="text-muted-foreground mb-2 text-[10px] tracking-wider uppercase">
                  Daily consumption over the last 30 days (input + output)
                </p>
                <JudgeSparkbars daily={usage.daily} />
              </div>
            )}
          </CardContent>
        </Card>
      )}

      {config.enabled && (
        <div className="grid gap-4 lg:grid-cols-5">
          <Card className="lg:col-span-3">
            <CardContent className="flex h-full flex-col gap-2 p-4">
              <div className="flex items-center justify-between">
                <div>
                  <p className="text-sm font-medium">Approval prompt</p>
                  <p className="text-muted-foreground text-xs">
                    The model decides ALLOW / ASK / DENY based on this; directly editable
                  </p>
                </div>
                <Button variant="ghost" size="sm" className="h-7 text-xs" onClick={restorePrompt} disabled={saving}>
                  Restore default template
                </Button>
              </div>
              <Textarea
                className="min-h-[22rem] flex-1 resize-none font-mono text-xs leading-relaxed"
                value={config.prompt}
                onChange={(event) => patch({ prompt: event.target.value })}
                placeholder="Leave empty to use the built-in template"
                spellCheck={false}
              />
              <p className="text-muted-foreground text-right text-[11px]">{config.prompt.length} chars</p>
            </CardContent>
          </Card>

          <Card className="lg:col-span-2">
            <CardContent className="space-y-5 p-4">
              <div className="space-y-4">
                <p className="text-muted-foreground text-[10px] font-semibold tracking-wider uppercase">
                  Judge model and policy
                </p>
                <Field label="Approval model">
                  <Select
                    value={String(config.profile_id || 0)}
                    onValueChange={(value) => patch({ profile_id: Number(value) })}
                  >
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value={FOLLOW_ACTIVE}>Follow active profile</SelectItem>
                      {profiles.map((profile) => (
                        <SelectItem key={profile.id} value={profile.id}>
                          {profile.name} ({profile.model})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </Field>
                <Field label="Model judge timeout (seconds)">
                  <Input
                    type="number"
                    min={1}
                    value={config.timeout_seconds}
                    onChange={(event) => {
                      const value = parseInt(event.target.value, 10);
                      if (value > 0) patch({ timeout_seconds: value });
                    }}
                  />
                </Field>
                <Field label="When the model fails (error / timeout / unparsable)">
                  <Select
                    value={config.fail_action}
                    onValueChange={(value) => patch({ fail_action: value as JudgeConfig["fail_action"] })}
                  >
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="allow">Allow</SelectItem>
                      <SelectItem value="ask">Escalate to human approval</SelectItem>
                      <SelectItem value="deny">Block</SelectItem>
                    </SelectContent>
                  </Select>
                </Field>
              </div>

              <Separator />

              <div className="space-y-4">
                <p className="text-muted-foreground text-[10px] font-semibold tracking-wider uppercase">
                  Human approval (when the model decides &quot;ask&quot;)
                </p>
                <Field label="Approval wait timeout (seconds)">
                  <Input
                    type="number"
                    min={5}
                    value={config.ask_timeout_seconds}
                    onChange={(event) => {
                      const value = parseInt(event.target.value, 10);
                      if (value > 0) patch({ ask_timeout_seconds: value });
                    }}
                  />
                </Field>
                <Field label="Default action after timeout">
                  <Select
                    value={config.ask_timeout_action}
                    onValueChange={(value) => patch({ ask_timeout_action: value as JudgeConfig["ask_timeout_action"] })}
                  >
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="deny">Block</SelectItem>
                      <SelectItem value="allow">Allow</SelectItem>
                    </SelectContent>
                  </Select>
                </Field>
              </div>
            </CardContent>
          </Card>
        </div>
      )}

      <div className="flex justify-end">
        <Button size="sm" onClick={save} disabled={saving || loading}>
          {saving ? "Saving…" : "Save config"}
        </Button>
      </div>
    </div>
  );
}

// ---- page ----

export default function InterceptPage() {
  const [rules, setRules] = React.useState<InterceptRule[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<InterceptRule | null>(null);
  const [form, setForm] = React.useState<RuleForm>(defaultForm());
  const [saving, setSaving] = React.useState(false);
  const [regexErr, setRegexErr] = React.useState("");
  const [regexWarn, setRegexWarn] = React.useState(false);

  const [scopeOpen, setScopeOpen] = React.useState(false);
  const [allTools, setAllTools] = React.useState<Tool[]>([]);
  const [enabledTools, setEnabledTools] = React.useState<Set<string>>(new Set());
  const [scopeLoading, setScopeLoading] = React.useState(false);
  const [scopeSaving, setScopeSaving] = React.useState(false);
  const [scopeTools, setScopeTools] = React.useState<string[]>([]);

  const loadScope = React.useCallback(async () => {
    try {
      setScopeTools((await api.interceptGetToolConfig()).enabled_tools);
    } catch {
      // The info bar is non-critical.
    }
  }, []);

  const load = React.useCallback(async () => {
    try {
      setRules(await api.interceptRules());
    } catch {
      toast.error("Failed to load interception rules");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
    void loadScope();
  }, [load, loadScope]);

  React.useEffect(() => {
    if (form.match_type !== "regex" || !form.pattern) {
      setRegexErr("");
      setRegexWarn(false);
      return;
    }
    try {
      new RegExp(form.pattern);
      setRegexErr("");
      setRegexWarn(false);
    } catch {
      // JS lacks Go RE2 extensions such as (?i); the server makes the final call.
      setRegexErr("");
      setRegexWarn(true);
    }
  }, [form.pattern, form.match_type]);

  function setField(patch: Partial<RuleForm>) {
    setForm((current) => ({ ...current, ...patch }));
  }

  function openNew() {
    setEditing(null);
    setForm(defaultForm());
    setRegexErr("");
    setOpen(true);
  }

  function openEdit(rule: InterceptRule) {
    setEditing(rule);
    setForm({
      name: rule.name,
      enabled: rule.enabled,
      priority: rule.priority,
      match_target: rule.match_target,
      match_type: rule.match_type,
      pattern: rule.pattern,
      action: rule.action,
      message: rule.message,
      timeout_enabled: rule.timeout_enabled,
      timeout_seconds: rule.timeout_seconds,
      timeout_action: rule.timeout_action,
    });
    setRegexErr("");
    setOpen(true);
  }

  async function handleSave() {
    if (!form.name.trim()) {
      toast.error("Name cannot be empty");
      return;
    }
    if (!form.pattern.trim()) {
      toast.error("Pattern cannot be empty");
      return;
    }
    if (regexErr) {
      toast.error("Invalid regex syntax");
      return;
    }
    setSaving(true);
    try {
      if (editing) {
        await api.updateInterceptRule(editing.id, form);
        toast.success("Rule updated");
      } else {
        await api.createInterceptRule(form);
        toast.success("Rule created");
      }
      setOpen(false);
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function handleDelete(id: number) {
    try {
      await api.deleteInterceptRule(id);
      toast.success("Rule deleted");
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function handleToggle(rule: InterceptRule) {
    try {
      await api.toggleInterceptRule(rule.id, !rule.enabled);
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function openScope() {
    setScopeOpen(true);
    setScopeLoading(true);
    try {
      const [tools, config] = await Promise.all([api.tools(), api.interceptGetToolConfig()]);
      setAllTools(tools);
      setEnabledTools(new Set(config.enabled_tools));
    } catch (error) {
      toast.error(`Load failed: ${(error as Error).message}`);
    } finally {
      setScopeLoading(false);
    }
  }

  function toggleTool(key: string, value: boolean) {
    setEnabledTools((current) => {
      const next = new Set(current);
      if (value) next.add(key);
      else next.delete(key);
      return next;
    });
  }

  async function saveScope() {
    setScopeSaving(true);
    try {
      await api.interceptSetToolConfig([...enabledTools]);
      toast.success("Interception scope saved");
      setScopeTools([...enabledTools]);
      setScopeOpen(false);
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setScopeSaving(false);
    }
  }

  const toolGroups = React.useMemo(() => groupTools(allTools), [allTools]);

  return (
    <div className="flex flex-1 flex-col gap-5 p-6">
      <div className="flex items-center gap-2.5">
        <ShieldAlertIcon className="h-5 w-5 shrink-0" />
        <div>
          <h1 className="text-lg font-semibold leading-tight">Command interception</h1>
          <p className="text-muted-foreground mt-0.5 text-sm">
            Tools are matched against interception rules before execution; unmatched commands can be judged by the model
            fallback
          </p>
        </div>
      </div>

      <div
        className={`flex items-center justify-between gap-3 rounded-lg border px-4 py-2.5 ${
          scopeTools.length === 0 ? "border-amber-400/60 bg-amber-50/50 dark:bg-amber-950/20" : "bg-muted/40"
        }`}
      >
        <div className="flex min-w-0 items-center gap-2 text-sm">
          <ListFilterIcon className="text-muted-foreground h-4 w-4 shrink-0" />
          <span className="shrink-0 font-medium">Interception scope</span>
          {scopeTools.length === 0 ? (
            <span className="text-amber-700 dark:text-amber-500">
              No tools enabled. Neither interception rules nor the model fallback take effect
            </span>
          ) : (
            <>
              <Badge variant="secondary" className="shrink-0">
                {scopeTools.length} tools
              </Badge>
              <span className="text-muted-foreground truncate" title={scopeTools.join(", ")}>
                {scopeTools.join(", ")}
              </span>
            </>
          )}
        </div>
        <Button
          variant={scopeTools.length === 0 ? "default" : "outline"}
          size="sm"
          className="shrink-0"
          onClick={openScope}
        >
          <ListFilterIcon className="h-4 w-4" />
          Adjust scope
        </Button>
      </div>

      <Tabs defaultValue="rules" className="flex-1">
        <TabsList>
          <TabsTrigger value="rules">Interception rules</TabsTrigger>
          <TabsTrigger value="judge">Model config</TabsTrigger>
        </TabsList>

        <TabsContent value="rules" className="mt-4 flex flex-col gap-4">
          <div className="flex items-center justify-between gap-3">
            <p className="text-muted-foreground text-xs">
              Rules are matched one by one in priority order (higher numbers first); the first match wins
            </p>
            <Button onClick={openNew} size="sm" className="shrink-0">
              <PlusIcon className="h-4 w-4" />
              Create rule
            </Button>
          </div>

          <Card>
            <CardContent className="p-0">
              {loading ? (
                <p className="text-muted-foreground p-6 text-sm">Loading…</p>
              ) : rules.length === 0 ? (
                <div className="flex flex-col items-center justify-center gap-2 py-16 text-center">
                  <ShieldAlertIcon className="text-muted-foreground/40 h-8 w-8" />
                  <p className="text-muted-foreground text-sm">No rules yet</p>
                  <Button size="sm" variant="outline" onClick={openNew}>
                    <PlusIcon className="h-4 w-4" />
                    Create the first rule
                  </Button>
                </div>
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="w-[72px]">Priority</TableHead>
                      <TableHead>Name</TableHead>
                      <TableHead className="w-[90px]">Target</TableHead>
                      <TableHead className="w-[80px]">Type</TableHead>
                      <TableHead>Pattern</TableHead>
                      <TableHead className="w-[72px]">Policy</TableHead>
                      <TableHead className="w-[64px] text-center">Enabled</TableHead>
                      <TableHead className="w-[80px]" />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rules.map((rule) => (
                      <TableRow key={rule.id} className={!rule.enabled ? "opacity-40" : ""}>
                        <TableCell>
                          <span className="font-mono text-xs tabular-nums">{rule.priority}</span>
                        </TableCell>
                        <TableCell className="text-sm font-medium">{rule.name}</TableCell>
                        <TableCell>
                          <span className="text-muted-foreground text-xs">
                            {rule.match_target === "tool_name" ? "Tool name" : "Input content"}
                          </span>
                        </TableCell>
                        <TableCell>
                          <span className="text-muted-foreground text-xs">
                            {rule.match_type === "regex" ? "Regex" : "String"}
                          </span>
                        </TableCell>
                        <TableCell className="max-w-[220px]">
                          <code className="bg-muted block truncate rounded px-1.5 py-0.5 font-mono text-xs">
                            {rule.pattern}
                          </code>
                        </TableCell>
                        <TableCell>
                          <ActionBadge action={rule.action} />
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
                              onClick={() => handleDelete(rule.id)}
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
        </TabsContent>

        <TabsContent value="judge" className="mt-4">
          <JudgeCard />
        </TabsContent>
      </Tabs>

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-md">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>{editing ? "Edit rule" : "Create rule"}</SheetTitle>
            <SheetDescription className="text-xs">
              Higher priority matches first; the first matching rule wins and the rest are skipped
            </SheetDescription>
          </SheetHeader>

          <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-6 py-5">
            <Field label="Name">
              <Input
                placeholder="Give the rule a name"
                value={form.name}
                onChange={(event) => setField({ name: event.target.value })}
              />
            </Field>

            <Field label="Priority (higher numbers match first)">
              <Input
                type="number"
                value={form.priority}
                onChange={(event) => setField({ priority: parseInt(event.target.value, 10) || 0 })}
              />
            </Field>

            <Separator />

            <Field label="Match target">
              <Select
                value={form.match_target}
                onValueChange={(value) => setField({ match_target: value as RuleForm["match_target"] })}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="tool_name">Tool name (tool_name)</SelectItem>
                  <SelectItem value="tool_input">Input content (tool_input JSON)</SelectItem>
                </SelectContent>
              </Select>
            </Field>

            <Field label="Match type">
              <Select
                value={form.match_type}
                onValueChange={(value) => setField({ match_type: value as RuleForm["match_type"] })}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="string">String contains</SelectItem>
                  <SelectItem value="regex">Regular expression</SelectItem>
                </SelectContent>
              </Select>
            </Field>

            <Field label="Pattern">
              <Input
                placeholder={form.match_type === "regex" ? "^Bash$" : "rm -rf"}
                value={form.pattern}
                onChange={(event) => setField({ pattern: event.target.value })}
                className={regexErr ? "border-destructive focus-visible:ring-destructive" : ""}
              />
              {regexErr && <p className="text-destructive mt-1 text-xs">{regexErr}</p>}
              {regexWarn && (
                <p className="mt-1 text-xs text-amber-600">
                  Contains Go RE2 extended syntax (e.g. <code className="font-mono">(?i)</code>); the browser cannot
                  preview it, and the server validates on submission
                </p>
              )}
            </Field>

            <Separator />

            <Field label="Interception policy">
              <Select value={form.action} onValueChange={(value) => setField({ action: value as InterceptAction })}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="allow">Allow: pass through and skip the remaining rules</SelectItem>
                  <SelectItem value="deny">Block: cut it off and return a denial message to the model</SelectItem>
                  <SelectItem value="ask">Ask the user: wait for approval</SelectItem>
                </SelectContent>
              </Select>
            </Field>

            {form.action !== "allow" && (
              <Field
                label={form.action === "deny" ? "Denial message (returned to the model)" : "Approval note (optional)"}
              >
                <Textarea
                  placeholder={form.action === "deny" ? "Blocked by the security policy" : ""}
                  value={form.message}
                  onChange={(event) => setField({ message: event.target.value })}
                  rows={2}
                  className="resize-none"
                />
              </Field>
            )}

            {form.action === "ask" && (
              <>
                <Separator />
                <div className="flex items-center justify-between">
                  <div>
                    <p className="text-sm font-medium">Enable approval timeout</p>
                    <p className="text-muted-foreground text-xs">
                      Handle automatically after the timeout instead of waiting
                    </p>
                  </div>
                  <Switch
                    checked={form.timeout_enabled}
                    onCheckedChange={(value) => setField({ timeout_enabled: value })}
                  />
                </div>
                {form.timeout_enabled && (
                  <div className="flex items-end gap-3">
                    <Field label="Timeout (seconds)">
                      <Input
                        type="number"
                        min={5}
                        className="w-28"
                        value={form.timeout_seconds}
                        onChange={(event) => {
                          const value = parseInt(event.target.value, 10);
                          if (value > 0) setField({ timeout_seconds: value });
                        }}
                      />
                    </Field>
                    <Field label="Timeout action">
                      <Select
                        value={form.timeout_action}
                        onValueChange={(value) => setField({ timeout_action: value as "deny" | "allow" })}
                      >
                        <SelectTrigger className="w-32">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="deny">Auto-deny</SelectItem>
                          <SelectItem value="allow">Auto-allow</SelectItem>
                        </SelectContent>
                      </Select>
                    </Field>
                  </div>
                )}
              </>
            )}

            <Separator />

            <div className="flex items-center gap-3">
              <Switch
                id="rule-enabled"
                checked={form.enabled}
                onCheckedChange={(value) => setField({ enabled: value })}
              />
              <Label htmlFor="rule-enabled" className="cursor-pointer">
                Enable this rule
              </Label>
            </div>
          </div>

          <SheetFooter className="flex-row justify-end gap-2 border-t px-6 py-4">
            <Button variant="outline" onClick={() => setOpen(false)}>
              Cancel
            </Button>
            <Button onClick={handleSave} disabled={saving || !!regexErr}>
              {saving ? "Saving…" : "Save"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <Dialog open={scopeOpen} onOpenChange={setScopeOpen}>
        <DialogContent
          className="flex flex-col gap-0 overflow-hidden p-0 sm:max-w-lg"
          style={{ maxHeight: "min(80vh, 560px)" }}
        >
          <DialogHeader className="shrink-0 border-b px-6 py-4">
            <DialogTitle className="flex items-center gap-2">
              <ListFilterIcon className="h-4 w-4" />
              Interception scope
            </DialogTitle>
            <DialogDescription className="text-xs">
              Only tools with interception enabled go through rule matching; all other tools pass through directly
            </DialogDescription>
          </DialogHeader>

          <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-6 py-4">
            {scopeLoading ? (
              <p className="text-muted-foreground py-4 text-sm">Loading…</p>
            ) : (
              toolGroups.map((group, groupIndex) => (
                <div key={group.label}>
                  {groupIndex > 0 && <Separator className="mb-5" />}
                  <p className="text-muted-foreground mb-2 text-[10px] font-semibold tracking-wider uppercase">
                    {group.label}
                  </p>
                  <div className="space-y-0.5">
                    {group.tools.map((tool) => (
                      <div key={tool.key} className="hover:bg-muted/50 flex items-center gap-3 rounded-md px-2 py-1.5">
                        <Switch
                          id={`scope-${tool.key}`}
                          checked={enabledTools.has(tool.key)}
                          onCheckedChange={(value) => toggleTool(tool.key, value)}
                        />
                        <label htmlFor={`scope-${tool.key}`} className="min-w-0 flex-1 cursor-pointer">
                          <div className="flex items-center gap-1.5">
                            <span className="font-mono text-sm">{tool.key}</span>
                            {tool.kind && tool.kind !== "builtin" && (
                              <Badge variant="outline" className="px-1 py-0 text-[10px]">
                                {tool.kind}
                              </Badge>
                            )}
                          </div>
                          {tool.description && (
                            <p className="text-muted-foreground line-clamp-1 text-[11px]">{tool.description}</p>
                          )}
                        </label>
                      </div>
                    ))}
                  </div>
                </div>
              ))
            )}
          </div>

          <div className="flex shrink-0 justify-end gap-2 border-t px-6 py-3">
            <Button variant="outline" size="sm" onClick={() => setScopeOpen(false)}>
              Cancel
            </Button>
            <Button size="sm" onClick={saveScope} disabled={scopeSaving || scopeLoading}>
              {scopeSaving ? "Saving…" : "Save"}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  );
}
