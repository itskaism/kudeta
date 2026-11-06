// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { PlusIcon, RefreshCwIcon, ServerIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Agent, MCPServer, MCPTool } from "@/lib/types";

type Transport = "stdio" | "http" | "sse";

type FormState = {
  name: string;
  transport: Transport;
  command: string;
  args: string;
  url: string;
  env: string;
  insecure: boolean;
  timeoutSeconds: string;
};

const EMPTY_FORM: FormState = {
  name: "",
  transport: "stdio",
  command: "",
  args: "",
  url: "",
  env: "",
  insecure: false,
  timeoutSeconds: "",
};

function parseEnv(text: string): Record<string, string> {
  const result: Record<string, string> = {};
  for (const line of text.split("\n")) {
    const entry = line.trim();
    if (!entry) continue;
    const split = entry.indexOf("=");
    if (split > 0) {
      const key = entry.slice(0, split).trim();
      if (key) result[key] = entry.slice(split + 1).trim();
    }
  }
  return result;
}

export default function MCPPage() {
  const [servers, setServers] = React.useState<MCPServer[]>([]);
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [visibility, setVisibility] = React.useState<Record<number, string[]>>({});
  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<MCPServer | null>(null);
  const [tab, setTab] = React.useState<"config" | "tools">("config");
  const [form, setForm] = React.useState<FormState>(EMPTY_FORM);
  const [saving, setSaving] = React.useState(false);
  const [tools, setTools] = React.useState<MCPTool[]>([]);
  const [toolsLoading, setToolsLoading] = React.useState(false);
  const [refreshing, setRefreshing] = React.useState(false);

  const load = React.useCallback(() => {
    api
      .agents()
      .then(setAgents)
      .catch((error: Error) => toast.error(`Failed to load agents: ${error.message}`));
    api
      .mcpServers()
      .then((list) => {
        setServers(list);
        for (const server of list) {
          api
            .resourceVisibility("mcp", server.id)
            .then((ids) => setVisibility((current) => ({ ...current, [server.id]: ids })))
            .catch((error: Error) => toast.error(`Failed to load visibility for ${server.name}: ${error.message}`));
        }
      })
      .catch((error: Error) => toast.error(`Failed to load MCP servers: ${error.message}`));
  }, []);

  React.useEffect(() => {
    load();
  }, [load]);

  function setField(patch: Partial<FormState>) {
    setForm((current) => ({ ...current, ...patch }));
  }

  function openAdd() {
    setEditing(null);
    setForm(EMPTY_FORM);
    setTools([]);
    setTab("config");
    setOpen(true);
  }

  function openEdit(server: MCPServer) {
    setEditing(server);
    setForm({
      name: server.name,
      transport: server.transport,
      command: server.command ?? "",
      args: (server.args ?? []).join(" "),
      url: server.url ?? "",
      env: Object.entries(server.env ?? {})
        .map(([key, value]) => `${key}=${value}`)
        .join("\n"),
      insecure: server.insecure ?? false,
      timeoutSeconds: server.timeout_seconds ? String(server.timeout_seconds) : "",
    });
    setTab("config");
    setOpen(true);
    void loadTools(server.id);
  }

  async function loadTools(id: number) {
    setToolsLoading(true);
    try {
      setTools(await api.mcpTools(id));
    } catch {
      setTools([]);
    } finally {
      setToolsLoading(false);
    }
  }

  async function saveForm() {
    if (!form.name.trim()) {
      toast.error("Please fill in the name");
      return;
    }
    if (form.transport === "stdio" && !form.command.trim()) {
      toast.error("Please fill in the command");
      return;
    }
    if (form.transport !== "stdio" && !form.url.trim()) {
      toast.error("Please fill in the remote URL");
      return;
    }
    setSaving(true);
    const remote = form.transport !== "stdio";
    const timeout = Number(form.timeoutSeconds);
    try {
      await api.saveMcpServer({
        ...(editing ? { id: editing.id } : {}),
        name: form.name.trim(),
        enabled: editing ? editing.enabled : true,
        ...(remote
          ? {
              transport: form.transport,
              url: form.url.trim(),
              command: "",
              args: [] as string[],
              env: parseEnv(form.env), // remote env carries request headers
              insecure: form.insecure,
              ...(Number.isFinite(timeout) && timeout > 0 ? { timeout_seconds: timeout } : {}),
            }
          : {
              transport: "stdio" as const,
              command: form.command.trim(),
              args: form.args.trim() ? form.args.trim().split(/\s+/) : [],
              env: parseEnv(form.env),
              insecure: false,
            }),
      });
      toast.success(editing ? "Saved" : "MCP server added");
      if (!editing) setOpen(false);
      load();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function refreshTools() {
    if (!editing) return;
    setRefreshing(true);
    try {
      const found = await api.refreshMcpServer(editing.id);
      setTools(found);
      toast.success(`Found ${found.length} tools`);
      load();
    } catch (error) {
      toast.error(`Refresh failed: ${(error as Error).message}`);
    } finally {
      setRefreshing(false);
    }
  }

  async function removeServer(server: MCPServer) {
    try {
      await api.deleteMcpServer(server.id);
      toast.success(`Deleted: ${server.name}`);
      setOpen(false);
      load();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  async function toggleEnabled(server: MCPServer) {
    try {
      await api.saveMcpServer({ ...server, enabled: !server.enabled });
      load();
    } catch (error) {
      toast.error(`Operation failed: ${(error as Error).message}`);
    }
  }

  async function toggleVisibility(serverId: number, agentId: string, agentName: string) {
    const on = (visibility[serverId] ?? []).includes(agentId);
    try {
      await api.toggleVisibility(agentId, "mcp", serverId, !on);
      toast.success(`${on ? "Revoked" : "Granted"} visibility to "${agentName}"`);
      load();
    } catch (error) {
      toast.error(`Operation failed: ${(error as Error).message}`);
    }
  }

  function renderForm() {
    return (
      <div className="grid gap-4 py-4">
        <div className="grid gap-2">
          <Label>Transport</Label>
          <div className="flex gap-2">
            {(["stdio", "http", "sse"] as const).map((transport) => (
              <Button
                key={transport}
                type="button"
                variant={form.transport === transport ? "default" : "outline"}
                onClick={() => setField({ transport })}
              >
                {transport === "stdio" ? "stdio (local)" : transport === "http" ? "http (remote)" : "sse (legacy)"}
              </Button>
            ))}
          </div>
        </div>
        <div className="grid gap-2">
          <Label htmlFor="m-name">Name</Label>
          <Input
            id="m-name"
            placeholder="filesystem"
            value={form.name}
            onChange={(event) => setField({ name: event.target.value })}
          />
        </div>
        {form.transport === "stdio" ? (
          <>
            <div className="grid gap-2">
              <Label htmlFor="m-cmd">Command</Label>
              <Input
                id="m-cmd"
                className="font-mono"
                placeholder="npx"
                value={form.command}
                onChange={(event) => setField({ command: event.target.value })}
              />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="m-args">Arguments (space-separated)</Label>
              <Input
                id="m-args"
                className="font-mono"
                placeholder="-y @modelcontextprotocol/server-filesystem /data"
                value={form.args}
                onChange={(event) => setField({ args: event.target.value })}
              />
            </div>
          </>
        ) : (
          <div className="grid gap-2">
            <Label htmlFor="m-url">Remote URL</Label>
            <Input
              id="m-url"
              className="font-mono"
              placeholder="https://mcp.example.com/mcp"
              value={form.url}
              onChange={(event) => setField({ url: event.target.value })}
            />
            <label className="flex items-center gap-2 text-sm">
              <Checkbox checked={form.insecure} onCheckedChange={(value) => setField({ insecure: value === true })} />
              Skip TLS certificate verification (self-signed certs)
            </label>
            <Label htmlFor="m-timeout">Request timeout (seconds, default 120)</Label>
            <Input
              id="m-timeout"
              type="number"
              min={5}
              placeholder="120"
              value={form.timeoutSeconds}
              onChange={(event) => setField({ timeoutSeconds: event.target.value })}
            />
          </div>
        )}
        <div className="grid gap-2">
          <Label htmlFor="m-env">
            {form.transport !== "stdio"
              ? "Request headers (one KEY=VALUE per line, e.g. Authorization=Bearer xxx)"
              : "Environment variables (one KEY=VALUE per line)"}
          </Label>
          <Textarea
            id="m-env"
            className="font-mono"
            placeholder={form.transport !== "stdio" ? "Authorization=Bearer xxxx" : "API_KEY=xxxx\nFOO=bar"}
            value={form.env}
            onChange={(event) => setField({ env: event.target.value })}
          />
        </div>
      </div>
    );
  }

  function renderTools() {
    return (
      <div className="flex flex-col gap-3 py-4">
        <div className="flex items-center justify-between">
          <span className="text-muted-foreground text-sm">{tools.length} tools</span>
          <Button size="sm" variant="outline" disabled={refreshing} onClick={refreshTools}>
            <RefreshCwIcon className={refreshing ? "animate-spin" : ""} /> Refresh
          </Button>
        </div>
        {toolsLoading ? (
          <p className="text-muted-foreground text-sm">Loading…</p>
        ) : tools.length === 0 ? (
          <p className="text-muted-foreground text-sm">No tools discovered yet; click refresh to fetch again.</p>
        ) : (
          <div className="flex flex-col divide-y">
            {tools.map((tool) => (
              <div key={tool.name} className="py-2.5">
                <code className="font-mono text-sm">{tool.name}</code>
                {tool.description && (
                  <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">{tool.description}</p>
                )}
              </div>
            ))}
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">MCP</h1>
        <p className="text-muted-foreground text-sm">External MCP tool servers · visibility granted per agent</p>
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <button
          type="button"
          onClick={openAdd}
          className="text-foreground/70 border-foreground/70 hover:bg-muted/60 hover:shadow-sm flex min-h-[116px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed transition"
        >
          <PlusIcon className="size-6" />
          <span className="text-sm">Add MCP</span>
        </button>

        {servers.map((server) => (
          <Card key={server.id} className="gap-3">
            <CardHeader>
              <div className="flex items-center gap-2">
                <ServerIcon className="text-muted-foreground size-4 shrink-0" />
                <CardTitle className="min-w-0 text-base">
                  <button
                    type="button"
                    onClick={() => openEdit(server)}
                    className="max-w-full truncate rounded text-left underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-ring"
                  >
                    {server.name}
                  </button>
                </CardTitle>
                <Badge variant="outline" className="uppercase">
                  {server.transport}
                </Badge>
                {server.last_connect_ok === false ? (
                  <Badge
                    variant="destructive"
                    className="max-w-55 truncate font-normal"
                    title={server.last_connect_err ?? "connect failed"}
                  >
                    down: {server.last_connect_err ? server.last_connect_err.slice(0, 60) : "connect failed"}
                  </Badge>
                ) : server.last_connect_ok === true ? (
                  <Badge variant="secondary" className="font-normal">
                    ok {server.last_connect_at ? new Date(server.last_connect_at).toLocaleTimeString("en-US") : ""}
                  </Badge>
                ) : (
                  <Badge variant="outline" className="text-muted-foreground font-normal">
                    not connected yet
                  </Badge>
                )}
                <div className="ml-auto flex items-center gap-2">
                  <Switch checked={server.enabled} onCheckedChange={() => toggleEnabled(server)} aria-label="Enable" />
                  <Button size="icon" variant="outline" aria-label="Delete" onClick={() => removeServer(server)}>
                    <Trash2Icon className="text-destructive" />
                  </Button>
                </div>
              </div>
            </CardHeader>
            <CardContent className="grid gap-3">
              <p className="text-muted-foreground text-sm">
                {server.tools && server.tools.length > 0 ? `${server.tools.length} tools` : "No tools discovered yet"}
              </p>
              <div className="grid gap-2">
                <span className="text-muted-foreground text-xs">Visibility (granted per agent)</span>
                <div className="flex flex-wrap gap-x-4 gap-y-2">
                  {agents.map((agent) => (
                    <label key={agent.key} className="flex items-center gap-2 text-sm">
                      <Checkbox
                        checked={(visibility[server.id] ?? []).includes(agent.id)}
                        onCheckedChange={() => toggleVisibility(server.id, agent.id, agent.name)}
                      />
                      {agent.name}
                    </label>
                  ))}
                </div>
              </div>
            </CardContent>
          </Card>
        ))}
      </div>

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{editing ? editing.name : "Add MCP server"}</SheetTitle>
            <SheetDescription>stdio (local process) or http (remote Streamable HTTP)</SheetDescription>
          </SheetHeader>

          {editing ? (
            <Tabs
              value={tab}
              onValueChange={(value) => setTab(value as "config" | "tools")}
              className="flex min-h-0 flex-1 flex-col px-4"
            >
              <TabsList>
                <TabsTrigger value="config">Config</TabsTrigger>
                <TabsTrigger value="tools">Tools{tools.length ? ` (${tools.length})` : ""}</TabsTrigger>
              </TabsList>
              <TabsContent value="config" className="min-h-0 flex-1 overflow-y-auto">
                {renderForm()}
                <div className="flex gap-2 pt-2 pb-6">
                  <Button onClick={saveForm} disabled={saving}>
                    Save
                  </Button>
                </div>
              </TabsContent>
              <TabsContent value="tools" className="min-h-0 flex-1 overflow-y-auto">
                {renderTools()}
              </TabsContent>
            </Tabs>
          ) : (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4">
              {renderForm()}
              <div className="pt-2 pb-6">
                <Button onClick={saveForm} disabled={saving}>
                  <PlusIcon /> Add
                </Button>
              </div>
            </div>
          )}
        </SheetContent>
      </Sheet>
    </div>
  );
}
