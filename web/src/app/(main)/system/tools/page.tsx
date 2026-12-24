// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { PlayIcon, PlusIcon, RotateCcwIcon, SaveIcon, SearchIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Agent, Task, Tool } from "@/lib/types";

const TRAFFIC_TOOL_KEYS = new Set(["traffic_search", "traffic_get", "traffic_blob", "traffic_passive_scan"]);

type ParamRow = {
  name: string;
  type: string;
  required: boolean;
  description: string;
  defaultStr: string;
  scalar: boolean;
  parentKey?: string;
};

const SCALAR_TYPES = ["string", "integer", "number", "boolean"];

type SchemaProperty = {
  type?: string;
  description?: string;
  default?: unknown;
  items?: { properties?: Record<string, SchemaProperty>; required?: string[] };
};

function readProperties(schema: Record<string, unknown>): Record<string, SchemaProperty> {
  const properties = schema.properties;
  if (!properties || typeof properties !== "object") return {};
  return properties as Record<string, SchemaProperty>;
}

function readItemProperties(property: SchemaProperty | undefined): Record<string, SchemaProperty> {
  const items = property?.items;
  if (!items || typeof items !== "object") return {};
  return items.properties ?? {};
}

// Flatten schema.properties into editable rows; name/type/required are welded to
// the Go handler, description/default are editable, arrays expose item fields.
function toRows(schema: Record<string, unknown>): ParamRow[] {
  const properties = readProperties(schema);
  const required = new Set<string>(Array.isArray(schema.required) ? schema.required : []);
  const rows: ParamRow[] = [];
  for (const [name, property] of Object.entries(properties)) {
    const type = String(property?.type ?? "");
    const hasDefault = property?.default != null;
    rows.push({
      name,
      type,
      required: required.has(name),
      description: String(property?.description ?? ""),
      defaultStr: hasDefault ? String(property.default) : "",
      scalar: SCALAR_TYPES.includes(type),
    });
    if (type === "array") {
      const itemProperties = readItemProperties(property);
      const itemRequired = new Set<string>(property.items?.required ?? []);
      for (const [subName, subProperty] of Object.entries(itemProperties)) {
        const subType = String(subProperty?.type ?? "");
        const subHasDefault = subProperty?.default != null;
        rows.push({
          name: subName,
          type: subType,
          required: itemRequired.has(subName),
          description: String(subProperty?.description ?? ""),
          defaultStr: subHasDefault ? String(subProperty.default) : "",
          scalar: SCALAR_TYPES.includes(subType),
          parentKey: name,
        });
      }
    }
  }
  return rows;
}

function coerceDefault(type: string, raw: string): unknown {
  const text = raw.trim();
  if (text === "") return undefined;
  if (type === "integer" || type === "number") {
    const value = Number(text);
    return Number.isNaN(value) ? undefined : value;
  }
  if (type === "boolean") return text === "true";
  return raw;
}

// Write edited rows back into a deep copy; structure is untouched.
function applyRows(schema: Record<string, unknown>, rows: ParamRow[]): Record<string, unknown> {
  const next: Record<string, unknown> = structuredClone(schema ?? {});
  const properties = readProperties(next);
  for (const row of rows) {
    if (row.parentKey) {
      const subProperty = readItemProperties(properties[row.parentKey])[row.name];
      if (!subProperty) continue;
      subProperty.description = row.description;
      if (row.scalar) {
        const value = coerceDefault(row.type, row.defaultStr);
        if (value === undefined) delete subProperty.default;
        else subProperty.default = value;
      }
    } else {
      const property = properties[row.name];
      if (!property) continue;
      property.description = row.description;
      if (row.scalar) {
        const value = coerceDefault(row.type, row.defaultStr);
        if (value === undefined) delete property.default;
        else property.default = value;
      }
    }
  }
  return next;
}

function ToolEditor({
  tool,
  agents,
  captureOn,
  onSaved,
  onClose,
}: {
  tool: Tool;
  agents: Agent[];
  captureOn: boolean;
  onSaved: () => void;
  onClose: () => void;
}) {
  const trafficGated = TRAFFIC_TOOL_KEYS.has(tool.key) && !captureOn;
  const [description, setDescription] = React.useState(tool.description);
  const [bound, setBound] = React.useState<string[]>(tool.agents);
  const [enabled, setEnabled] = React.useState(tool.enabled);
  const [rows, setRows] = React.useState<ParamRow[]>(() => toRows(tool.schema));
  const [saving, setSaving] = React.useState(false);

  function setRow(index: number, patch: Partial<ParamRow>) {
    setRows((current) => current.map((row, position) => (position === index ? { ...row, ...patch } : row)));
  }

  function toggleAgent(key: string) {
    setBound((current) => (current.includes(key) ? current.filter((entry) => entry !== key) : [...current, key]));
  }

  async function save() {
    setSaving(true);
    try {
      await api.saveTool(tool.key, {
        description,
        schema: applyRows(tool.schema, rows),
        agents: bound,
        enabled,
      });
      toast.success(`Tool "${tool.key}" saved`);
      onSaved();
      onClose();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function reset() {
    try {
      await api.resetTool(tool.key);
      toast.success(`Restored "${tool.key}" to the code default`);
      onSaved();
      onClose();
    } catch (error) {
      toast.error(`Restore failed: ${(error as Error).message}`);
    }
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4">
        {trafficGated && (
          <div className="text-muted-foreground rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs">
            This tool depends on <b>traffic capture</b>. Enable traffic capture under &quot;System settings&quot; first
            before binding it to agents and enabling it.
          </div>
        )}
        <div className="flex flex-wrap items-center gap-x-6 gap-y-3">
          <div className="grid gap-1.5">
            <Label className="text-muted-foreground text-xs">Bind agents (controls which agents get this tool)</Label>
            <div className="flex flex-wrap gap-3">
              {agents.map((agent) => (
                <label key={agent.key} className="flex items-center gap-2 text-sm">
                  <Checkbox
                    checked={bound.includes(agent.key)}
                    disabled={trafficGated}
                    onCheckedChange={() => toggleAgent(agent.key)}
                  />
                  {agent.name}
                  <span className="text-muted-foreground font-mono text-xs">{agent.key}</span>
                </label>
              ))}
              {agents.length === 0 && <span className="text-muted-foreground text-xs">(no agents)</span>}
            </div>
          </div>
          <div className="flex items-center gap-2">
            <Switch checked={enabled} onCheckedChange={setEnabled} id={`en-${tool.key}`} />
            <Label htmlFor={`en-${tool.key}`} className="text-sm">
              Enable
            </Label>
          </div>
        </div>

        <div className="grid gap-1.5">
          <Label className="text-muted-foreground text-xs">Tool description (sent to the model)</Label>
          <Textarea
            className="font-mono text-xs"
            rows={6}
            value={description}
            onChange={(event) => setDescription(event.target.value)}
          />
        </div>

        <div className="grid gap-2">
          <Label className="text-muted-foreground text-xs">
            Parameters (name / type / required are read-only; description and default are editable)
          </Label>
          {rows.length === 0 && <span className="text-muted-foreground text-xs">(no parameters)</span>}
          {rows.map((row, index) => (
            <div
              key={`${row.parentKey ?? ""}.${row.name}`}
              className={
                row.parentKey ? "border-muted ml-3 grid gap-2 border-l-2 py-2 pl-3" : "grid gap-2 rounded-md border p-3"
              }
            >
              <div className="flex flex-wrap items-center gap-2">
                {row.parentKey && <span className="text-muted-foreground font-mono text-[10px]">↳</span>}
                <span className="font-mono text-sm">{row.name}</span>
                <Badge variant="secondary" className="px-1.5 py-0 text-[10px]">
                  {row.type || "?"}
                </Badge>
                {row.required && (
                  <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                    Required
                  </Badge>
                )}
                {row.parentKey && <span className="text-muted-foreground text-[10px]">items sub-field</span>}
              </div>
              <div className="grid gap-2">
                <div className="grid gap-1">
                  <Label className="text-muted-foreground text-[11px]">Description</Label>
                  <Input
                    className="text-xs"
                    value={row.description}
                    onChange={(event) => setRow(index, { description: event.target.value })}
                  />
                </div>
                <div className="grid gap-1">
                  <Label className="text-muted-foreground text-[11px]">Default</Label>
                  <Input
                    className="text-xs"
                    placeholder={row.scalar ? "(empty = no default)" : "scalars only"}
                    disabled={!row.scalar}
                    value={row.defaultStr}
                    onChange={(event) => setRow(index, { defaultStr: event.target.value })}
                  />
                </div>
              </div>
            </div>
          ))}
        </div>
      </div>

      <Separator className="mt-4" />
      <div className="flex flex-wrap gap-2 p-4">
        <Button size="sm" onClick={save} disabled={saving}>
          <SaveIcon /> Save
        </Button>
        <Button size="sm" variant="outline" onClick={reset}>
          <RotateCcwIcon /> Restore defaults
        </Button>
      </div>
    </div>
  );
}

function ToolGridCard({ tool, onClick }: { tool: Tool; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className="hover:border-primary/50 hover:bg-muted/40 focus-visible:ring-ring flex flex-col gap-2 rounded-lg border p-4 text-left transition-colors focus-visible:ring-2 focus-visible:outline-none"
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono text-sm font-medium">{tool.key}</span>
        {tool.system ? (
          <Badge variant="secondary" className="px-1.5 py-0 text-[10px]">
            System
          </Badge>
        ) : (
          <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
            Custom · {tool.kind}
          </Badge>
        )}
        {tool.deferred && (
          <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
            deferred
          </Badge>
        )}
        {!tool.enabled && (
          <Badge variant="outline" className="text-destructive px-1.5 py-0 text-[10px]">
            Disabled
          </Badge>
        )}
        <Badge
          variant="secondary"
          className="ml-auto px-1.5 py-0 text-[10px] tabular-nums"
          title={`${tool.calls ?? 0} calls in total`}
        >
          {tool.calls ?? 0} calls
        </Badge>
      </div>
      <p className="text-muted-foreground line-clamp-1 h-4 text-xs">{tool.description || "(no description)"}</p>
      <div className="mt-auto flex flex-wrap gap-1 pt-1">
        {tool.agents.length === 0 && <span className="text-muted-foreground text-[10px]">(no agents bound)</span>}
        {tool.agents.map((agent) => (
          <Badge key={agent} variant="outline" className="px-1.5 py-0 text-[10px]">
            {agent}
          </Badge>
        ))}
      </div>
    </button>
  );
}

export default function ToolsPage() {
  const [tools, setTools] = React.useState<Tool[]>([]);
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [captureOn, setCaptureOn] = React.useState(false);
  const [selectedKey, setSelectedKey] = React.useState<string | null>(null);
  const [customEdit, setCustomEdit] = React.useState<Tool | "new" | null>(null);
  const [query, setQuery] = React.useState("");

  const [state, setState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const request = React.useRef(0);
  const reload = React.useCallback(async () => {
    const id = ++request.current;
    setState("loading");
    try {
      const result = await Promise.all([api.tools(), api.agents(), api.settings()]);
      if (id !== request.current) return;
      setTools(result[0]);
      setAgents(result[1]);
      setCaptureOn(!!result[2].traffic_capture);
      setState("ready");
    } catch {
      if (id === request.current) setState("unavailable");
    }
  }, []);

  React.useEffect(() => {
    void reload();
  }, [reload]);

  const selected = tools.find((tool) => tool.key === selectedKey) ?? null;

  const matches = React.useCallback(
    (tool: Tool) => {
      const needle = query.trim().toLowerCase();
      if (!needle) return true;
      return (
        tool.key.toLowerCase().includes(needle) ||
        tool.description.toLowerCase().includes(needle) ||
        tool.agents.some((agent) => agent.toLowerCase().includes(needle))
      );
    },
    [query],
  );

  const systemTools = tools.filter((tool) => tool.system && matches(tool));
  const customTools = tools.filter((tool) => !tool.system && matches(tool));
  const allSystemCount = tools.filter((tool) => tool.system).length;
  const allCustomCount = tools.filter((tool) => !tool.system).length;

  function openTool(tool: Tool) {
    if (tool.system) setSelectedKey(tool.key);
    else setCustomEdit(tool);
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Tools</h1>
          <p className="text-muted-foreground text-sm">
            Descriptions/bindings for system tools, plus custom tools (command/script/http)
          </p>
        </div>
        <div className="grid w-full max-w-xs gap-1">
          <Label htmlFor="tool-filter">Filter tools</Label>
          <div className="relative">
            <SearchIcon className="text-muted-foreground absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2" />
            <Input
              id="tool-filter"
              className="h-8 pl-8 text-sm"
              placeholder="Search tool name, description, agent…"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
          </div>
        </div>
      </div>

      {state === "loading" ? (
        <p className="p-4 text-sm">Loading tools, agents or settings…</p>
      ) : state === "unavailable" ? (
        <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
          Could not load tools, agents or settings.{" "}
          <Button type="button" variant="outline" size="sm" onClick={reload}>
            Retry
          </Button>
        </div>
      ) : (
        <Tabs defaultValue="system">
          <TabsList>
            <TabsTrigger value="system">System tools</TabsTrigger>
            <TabsTrigger value="custom">Custom tools</TabsTrigger>
          </TabsList>

          <TabsContent value="system">
            <Card>
              <CardHeader>
                <CardTitle>System tools</CardTitle>
                <CardDescription>
                  {query.trim()
                    ? `${systemTools.length} / ${allSystemCount} matching; click a card to edit the description, parameter defaults and agent bindings`
                    : `${allSystemCount} total; click a card to edit the description, parameter defaults and agent bindings`}
                </CardDescription>
              </CardHeader>
              <CardContent>
                {systemTools.length === 0 ? (
                  <p className="text-muted-foreground py-6 text-center text-sm">
                    {query.trim() ? "No matching system tools" : "(no system tools yet, waiting for the backend seed)"}
                  </p>
                ) : (
                  <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                    {systemTools.map((tool) => (
                      <ToolGridCard key={tool.key} tool={tool} onClick={() => openTool(tool)} />
                    ))}
                  </div>
                )}
              </CardContent>
            </Card>
          </TabsContent>

          <TabsContent value="custom">
            <Card>
              <CardHeader>
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div>
                    <CardTitle>Custom tools</CardTitle>
                    <CardDescription>
                      {query.trim()
                        ? `shell/command/script/http, ${customTools.length} / ${allCustomCount} matching; click a card to edit`
                        : `shell (bash declaration) / command (command template) / script (Python) / http (API), ${allCustomCount} total; click a card to edit`}
                    </CardDescription>
                  </div>
                  <Button size="sm" onClick={() => setCustomEdit("new")}>
                    <PlusIcon /> Create custom tool
                  </Button>
                </div>
              </CardHeader>
              <CardContent>
                {customTools.length === 0 ? (
                  <p className="text-muted-foreground py-6 text-center text-sm">
                    {query.trim()
                      ? "No matching custom tools"
                      : "(no custom tools yet; click 'Create custom tool' in the top right)"}
                  </p>
                ) : (
                  <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                    {customTools.map((tool) => (
                      <ToolGridCard key={tool.key} tool={tool} onClick={() => openTool(tool)} />
                    ))}
                  </div>
                )}
              </CardContent>
            </Card>
          </TabsContent>
        </Tabs>
      )}

      <Sheet open={!!selected} onOpenChange={(open) => !open && setSelectedKey(null)}>
        <SheetContent side="right" className="gap-0 p-0 w-full! sm:max-w-xl!">
          {selected && (
            <>
              <SheetHeader className="px-4">
                <SheetTitle className="font-mono">{selected.key}</SheetTitle>
                <SheetDescription>Edit the description, parameter defaults and agent bindings</SheetDescription>
              </SheetHeader>
              <ToolEditor
                key={selected.key}
                tool={selected}
                agents={agents}
                captureOn={captureOn}
                onSaved={reload}
                onClose={() => setSelectedKey(null)}
              />
            </>
          )}
        </SheetContent>
      </Sheet>

      <CustomToolDialog
        edit={customEdit}
        agents={agents}
        onClose={() => setCustomEdit(null)}
        onSaved={() => {
          setCustomEdit(null);
          void reload();
        }}
      />
    </div>
  );
}

// ---- custom tool editor ----

type ExecState = {
  command: string;
  code: string;
  method: string;
  url: string;
  headers: string;
  body: string;
  timeout_ms: string;
};

const EMPTY_EXEC: ExecState = {
  command: "",
  code: "",
  method: "GET",
  url: "",
  headers: "",
  body: "",
  timeout_ms: "",
};

function CustomToolDialog({
  edit,
  agents,
  onClose,
  onSaved,
}: {
  edit: Tool | "new" | null;
  agents: Agent[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const isNew = edit === "new";
  const tool = edit && edit !== "new" ? edit : null;
  const [key, setKey] = React.useState("");
  const [description, setDescription] = React.useState("");
  const [kind, setKind] = React.useState<"shell" | "command" | "script" | "http">("shell");
  const [exec, setExec] = React.useState<ExecState>(EMPTY_EXEC);
  const [schemaText, setSchemaText] = React.useState("");
  const [bound, setBound] = React.useState<string[]>([]);
  const [deferred, setDeferred] = React.useState(false);
  const [enabled, setEnabled] = React.useState(true);
  const [saving, setSaving] = React.useState(false);
  const [paramsText, setParamsText] = React.useState("");
  const [testing, setTesting] = React.useState(false);
  const [testResult, setTestResult] = React.useState<{ output: string; is_error: boolean } | null>(null);
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [tasksState, setTasksState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const [selectedTaskId, setSelectedTaskId] = React.useState("");
  const tasksRequest = React.useRef(0);

  const loadTasks = React.useCallback(async () => {
    const id = ++tasksRequest.current;
    setTasksState("loading");
    try {
      const result = await api.tasks();
      if (id !== tasksRequest.current) return;
      setTasks(result.tasks);
      setSelectedTaskId((current) =>
        current && result.tasks.some((item) => item.id === current) ? current : (result.tasks[0]?.id ?? ""),
      );
      setTasksState("ready");
    } catch {
      if (id === tasksRequest.current) setTasksState("unavailable");
    }
  }, []);

  React.useEffect(() => {
    if (!edit) return;
    setParamsText("");
    setTestResult(null);
    void loadTasks();
    if (edit === "new") {
      setKey("");
      setDescription("");
      setKind("shell");
      setExec(EMPTY_EXEC);
      setSchemaText("");
      setBound([]);
      setDeferred(false);
      setEnabled(true);
      return;
    }
    const stored = edit.exec ?? {};
    setKey(edit.key);
    setDescription(edit.description);
    setKind((edit.kind as "shell" | "command" | "script" | "http") ?? "shell");
    setExec({
      command: String(stored.command ?? ""),
      code: String(stored.code ?? ""),
      method: String(stored.method ?? "GET"),
      url: String(stored.url ?? ""),
      headers: stored.headers ? JSON.stringify(stored.headers, null, 2) : "",
      body: String(stored.body ?? ""),
      timeout_ms: stored.timeout_ms ? String(stored.timeout_ms) : "",
    });
    setSchemaText(edit.schema && Object.keys(edit.schema).length ? JSON.stringify(edit.schema, null, 2) : "");
    setBound(edit.agents ?? []);
    setDeferred(!!edit.deferred);
    setEnabled(edit.enabled);
  }, [edit, loadTasks]);

  function toggleAgent(agentKey: string) {
    setBound((current) =>
      current.includes(agentKey) ? current.filter((entry) => entry !== agentKey) : [...current, agentKey],
    );
  }

  function buildExec(): Record<string, unknown> {
    if (kind === "shell") return {};
    const timeout = exec.timeout_ms ? Number(exec.timeout_ms) : undefined;
    if (kind === "command") return { command: exec.command, timeout_ms: timeout };
    if (kind === "script") return { code: exec.code, timeout_ms: timeout };
    let headers: Record<string, string> = {};
    if (exec.headers.trim()) {
      try {
        headers = JSON.parse(exec.headers);
      } catch {
        // Validated on save.
      }
    }
    return {
      method: exec.method,
      url: exec.url,
      headers,
      body: exec.body,
      timeout_ms: timeout,
    };
  }

  async function save() {
    if (isNew && !/^[a-z][a-z0-9_]*$/.test(key.trim())) {
      toast.error("key must start with a lowercase letter and contain only lowercase letters/digits/underscores");
      return;
    }
    let schema: Record<string, unknown> = {};
    if (schemaText.trim()) {
      try {
        schema = JSON.parse(schemaText);
      } catch {
        toast.error("Invalid parameter JSON Schema");
        return;
      }
    }
    if (kind === "http" && exec.headers.trim()) {
      try {
        JSON.parse(exec.headers);
      } catch {
        toast.error("Invalid headers JSON");
        return;
      }
    }
    if (kind === "http") {
      const properties = readProperties(schema);
      if (Object.keys(properties).length === 0) {
        toast.error("http tools must provide a parameter JSON Schema (with properties; cannot be empty)");
        return;
      }
    }
    setSaving(true);
    const payload = {
      description,
      schema: kind === "shell" ? {} : schema,
      agents: bound,
      enabled,
      kind,
      exec: buildExec(),
      deferred: kind === "shell" ? false : deferred,
    };
    try {
      if (isNew || !tool) await api.createCustomTool({ key: key.trim(), ...payload });
      else await api.updateCustomTool(tool.key, payload);
      toast.success(isNew ? "Custom tool created" : "Saved");
      onSaved();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function remove() {
    if (!tool) return;
    try {
      await api.deleteCustomTool(tool.key);
      toast.success("Deleted");
      onSaved();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  const requiresTask = kind === "command" || kind === "script" || kind === "http";

  // Dry-run the current unsaved form with sample params.
  async function runTest() {
    if (requiresTask && !selectedTaskId) {
      toast.error("Select a task with authorized scope first");
      return;
    }
    let params: Record<string, unknown> = {};
    if (paramsText.trim()) {
      try {
        params = JSON.parse(paramsText);
      } catch {
        toast.error("Invalid test parameter JSON");
        return;
      }
    }
    if (kind === "http" && exec.headers.trim()) {
      try {
        JSON.parse(exec.headers);
      } catch {
        toast.error("Invalid headers JSON");
        return;
      }
    }
    setTesting(true);
    setTestResult(null);
    try {
      setTestResult(
        await api.testCustomTool({
          kind,
          exec: buildExec(),
          params,
          ...(requiresTask ? { task_id: selectedTaskId } : {}),
        }),
      );
    } catch (error) {
      setTestResult({ output: (error as Error).message, is_error: true });
    } finally {
      setTesting(false);
    }
  }

  return (
    <Sheet open={!!edit} onOpenChange={(open) => !open && onClose()}>
      <SheetContent side="right" className="flex flex-col gap-0 p-0 w-full! sm:max-w-2xl!">
        <SheetHeader className="px-4">
          <SheetTitle>{isNew ? "Create custom tool" : `Edit ${tool?.key}`}</SheetTitle>
          <SheetDescription>
            shell = a bash environment declaration (name + description only, telling the model bash is available);
            command/script/http need an execution spec.
          </SheetDescription>
        </SheetHeader>

        <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-4">
          <div className="grid gap-1.5">
            <Label className="text-xs">Key</Label>
            <Input
              className="font-mono"
              placeholder="e.g. nmap_scan"
              value={key}
              disabled={!isNew}
              onChange={(event) => setKey(event.target.value)}
            />
          </div>
          <div className="grid gap-1.5">
            <Label className="text-xs">Description (sent to the model)</Label>
            <Textarea rows={2} value={description} onChange={(event) => setDescription(event.target.value)} />
          </div>

          <div className="grid gap-1.5">
            <Label className="text-xs">Type</Label>
            <Select value={kind} onValueChange={(value) => setKind(value as "shell" | "command" | "script" | "http")}>
              <SelectTrigger className="w-56">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="shell">shell (bash environment declaration)</SelectItem>
                <SelectItem value="command">command (shell command template)</SelectItem>
                <SelectItem value="script">script (Python script)</SelectItem>
                <SelectItem value="http">http (API request)</SelectItem>
              </SelectContent>
            </Select>
            {kind === "shell" && (
              <p className="text-muted-foreground text-xs">
                Suited to well-known tools like nmap, sqlmap, ffuf: the model already knows their usage; you only need
                to declare &quot;can be invoked in bash&quot;. The name + description are appended to the Bash
                tool&apos;s description.
              </p>
            )}
          </div>

          {kind === "command" && (
            <div className="grid gap-1.5">
              <Label className="text-xs">
                Command template (placeholder {"{param}"}, e.g. nmap -p {"{ports}"} {"{target}"})
              </Label>
              <Textarea
                className="font-mono text-xs"
                rows={2}
                value={exec.command}
                onChange={(event) => setExec({ ...exec, command: event.target.value })}
              />
            </div>
          )}
          {kind === "script" && (
            <div className="grid gap-1.5">
              <Label className="text-xs">
                Python body (params arrive via stdin JSON / os.environ[&quot;TOOL_X&quot;])
              </Label>
              <Textarea
                className="font-mono text-xs"
                rows={10}
                value={exec.code}
                placeholder={"import json,sys\nargs=json.load(sys.stdin)\nprint(...)"}
                onChange={(event) => setExec({ ...exec, code: event.target.value })}
              />
            </div>
          )}
          {kind === "http" && (
            <div className="grid gap-2">
              <div className="flex gap-2">
                <div className="grid gap-1.5">
                  <Label className="text-xs">Method</Label>
                  <Input
                    className="w-24"
                    value={exec.method}
                    onChange={(event) => setExec({ ...exec, method: event.target.value })}
                  />
                </div>
                <div className="grid flex-1 gap-1.5">
                  <Label className="text-xs">URL (may contain {"{param}"})</Label>
                  <Input
                    className="font-mono text-xs"
                    value={exec.url}
                    onChange={(event) => setExec({ ...exec, url: event.target.value })}
                  />
                </div>
              </div>
              <div className="grid gap-1.5">
                <Label className="text-xs">Headers (JSON, may contain {"{param}"})</Label>
                <Textarea
                  className="font-mono text-xs"
                  rows={2}
                  value={exec.headers}
                  placeholder={'{"Authorization": "Bearer {token}"}'}
                  onChange={(event) => setExec({ ...exec, headers: event.target.value })}
                />
              </div>
              <div className="grid gap-1.5">
                <Label className="text-xs">Body (may contain {"{param}"})</Label>
                <Textarea
                  className="font-mono text-xs"
                  rows={2}
                  value={exec.body}
                  onChange={(event) => setExec({ ...exec, body: event.target.value })}
                />
              </div>
              <p className="text-muted-foreground text-xs">
                HTTP requests always route through the task&apos;s scope-enforced execution gateway.
              </p>
            </div>
          )}

          {kind !== "shell" && (
            <div className="flex items-center gap-3">
              <div className="grid gap-1.5">
                <Label className="text-xs">Timeout (ms, empty = default)</Label>
                <Input
                  type="number"
                  className="w-32"
                  value={exec.timeout_ms}
                  onChange={(event) => setExec({ ...exec, timeout_ms: event.target.value })}
                />
              </div>
            </div>
          )}

          {kind !== "shell" && (
            <div className="grid gap-1.5">
              <Label className="text-xs">
                Parameter JSON Schema
                {kind === "http"
                  ? " (required for http tools, must include properties)"
                  : " (empty = a thin {args} shell is generated automatically)"}
              </Label>
              <Textarea
                className="font-mono text-xs"
                rows={4}
                value={schemaText}
                placeholder={'{"type":"object","properties":{"target":{"type":"string"}},"required":["target"]}'}
                onChange={(event) => setSchemaText(event.target.value)}
              />
            </div>
          )}

          <div className="grid gap-1.5">
            <Label className="text-muted-foreground text-xs">Bind agents</Label>
            <div className="flex flex-wrap gap-3">
              {agents.map((agent) => (
                <label key={agent.key} className="flex items-center gap-2 text-sm">
                  <Checkbox checked={bound.includes(agent.key)} onCheckedChange={() => toggleAgent(agent.key)} />
                  {agent.name}
                  <span className="text-muted-foreground font-mono text-xs">{agent.key}</span>
                </label>
              ))}
            </div>
          </div>

          <div className="flex items-center gap-6">
            <label className="flex items-center gap-2 text-sm">
              <Switch checked={enabled} onCheckedChange={setEnabled} /> Enable
            </label>
            {kind !== "shell" && (
              <label className="flex items-center gap-2 text-sm">
                <Switch checked={deferred} onCheckedChange={setDeferred} /> deferred (enable only for many rarely-used
                tools)
              </label>
            )}
          </div>

          {kind !== "shell" && (
            <div className="grid gap-2.5 rounded-md border p-3">
              <Label className="text-xs font-medium">Test run (uses the current form, nothing is saved)</Label>
              {requiresTask && (
                <div className="grid gap-1.5">
                  <Label htmlFor="custom-tool-test-task" className="text-xs">
                    Task (authorized scope)
                  </Label>
                  {tasksState === "loading" ? (
                    <p role="status" className="text-muted-foreground text-xs">
                      Loading tasks…
                    </p>
                  ) : tasksState === "unavailable" ? (
                    <div role="alert" className="flex flex-wrap items-center gap-2 text-xs">
                      <span className="text-destructive">Could not load tasks.</span>
                      <Button type="button" size="sm" variant="outline" onClick={() => void loadTasks()}>
                        Retry
                      </Button>
                    </div>
                  ) : tasks.length === 0 ? (
                    <p className="text-muted-foreground text-xs">
                      Create a task with authorized scope first to test execution tools.
                    </p>
                  ) : (
                    <Select value={selectedTaskId} onValueChange={setSelectedTaskId}>
                      <SelectTrigger id="custom-tool-test-task" className="w-full">
                        <SelectValue placeholder="Select a task" />
                      </SelectTrigger>
                      <SelectContent>
                        {tasks.map((task) => {
                          const title = task.name?.trim() || task.description?.trim() || `Task #${task.id}`;
                          return (
                            <SelectItem key={task.id} value={task.id}>
                              #{task.id} · {title} ({task.status})
                            </SelectItem>
                          );
                        })}
                      </SelectContent>
                    </Select>
                  )}
                </div>
              )}
              <Textarea
                className="font-mono text-xs"
                rows={2}
                value={paramsText}
                placeholder={'Sample params JSON, e.g. {"target":"example.com"}'}
                onChange={(event) => setParamsText(event.target.value)}
              />
              <div>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={runTest}
                  disabled={testing || (requiresTask && !selectedTaskId)}
                >
                  <PlayIcon /> {testing ? "Running…" : "Test run"}
                </Button>
              </div>
              {testResult && (
                <pre
                  className={
                    "bg-muted max-h-64 overflow-auto rounded p-2 font-mono text-xs break-words whitespace-pre-wrap " +
                    (testResult.is_error ? "text-destructive" : "")
                  }
                >
                  {testResult.output || "(no output)"}
                </pre>
              )}
            </div>
          )}
        </div>

        <Separator />
        <div className="flex items-center gap-2 p-4">
          <Button size="sm" onClick={save} disabled={saving}>
            <SaveIcon /> {isNew ? "Create" : "Save"}
          </Button>
          {!isNew && (
            <Button size="sm" variant="outline" className="text-destructive" onClick={remove}>
              <Trash2Icon /> Delete
            </Button>
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
