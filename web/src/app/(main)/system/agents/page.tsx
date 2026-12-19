// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Bot, PlusIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { AgentEditor } from "@/components/agent-editor";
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
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Agent } from "@/lib/types";

const KEY_RE = /^[a-z][a-z0-9_]*$/;

function AgentTile({ agent, onOpen, onChanged }: { agent: Agent; onOpen: () => void; onChanged: () => void }) {
  async function remove() {
    try {
      await api.deleteAgent(agent.key);
      toast.success(`Agent "${agent.name}" deleted`);
      onChanged();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  return (
    <div className="hover:border-primary/50 group relative flex flex-col gap-2 rounded-lg border p-4 transition-colors">
      <button type="button" onClick={onOpen} className="flex flex-col gap-2 pr-8 break-all text-left">
        <div className="flex flex-wrap items-center gap-2">
          <Bot className="text-muted-foreground size-4" />
          <span className="text-sm font-medium">{agent.name}</span>
          <span className="text-muted-foreground font-mono text-xs">{agent.key}</span>
          <Badge variant={agent.builtin ? "secondary" : "outline"} className="px-1.5 py-0 text-[10px]">
            {agent.builtin ? "Built-in" : "Custom"}
          </Badge>
          {!agent.enabled && (
            <Badge variant="outline" className="text-destructive px-1.5 py-0 text-[10px]">
              Disabled
            </Badge>
          )}
        </div>
        <p className="text-muted-foreground line-clamp-2 min-h-8 text-xs">
          {agent.description ? agent.description : "(no description)"}
        </p>
        <div className="text-muted-foreground flex flex-wrap gap-1.5 text-[10px]">
          <span className="rounded border px-1.5 py-0.5">MCP {agent.mcp_count ?? 0}</span>
          <span className="rounded border px-1.5 py-0.5">Skill {agent.skill_count ?? 0}</span>
          <span className="rounded border px-1.5 py-0.5">Tools {agent.tool_count ?? 0}</span>
        </div>
      </button>

      {!agent.builtin && (
        <AlertDialog>
          <AlertDialogTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={`Delete ${agent.name}`}
              className="text-muted-foreground hover:text-destructive absolute top-2 right-2 opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
            >
              <Trash2Icon className="size-3.5" />
            </Button>
          </AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Delete agent &quot;{agent.name}&quot;?</AlertDialogTitle>
              <AlertDialogDescription>
                This also deletes its prompt, variables, visibility and tool bindings. This action cannot be undone.
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Cancel</AlertDialogCancel>
              <AlertDialogAction onClick={remove}>Delete</AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      )}
    </div>
  );
}

function CreateAgentDialog({ onCreated }: { onCreated: (key: string) => void }) {
  const [open, setOpen] = React.useState(false);
  const [key, setKey] = React.useState("");
  const [name, setName] = React.useState("");
  const [description, setDescription] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  const keyOk = KEY_RE.test(key.trim());
  const canCreate = keyOk && name.trim().length > 0 && !busy;
  const showKeyError = key.length > 0 && !keyOk;

  function reset() {
    setKey("");
    setName("");
    setDescription("");
  }

  async function create() {
    setBusy(true);
    try {
      const created = await api.createAgent(key.trim(), name.trim(), description.trim());
      toast.success(`Agent "${created.name}" created`);
      setOpen(false);
      reset();
      onCreated(created.key);
    } catch (error) {
      toast.error(`Create failed: ${(error as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button size="sm">
          <PlusIcon /> Create agent
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Create custom agent</DialogTitle>
          <DialogDescription>
            Create a conversational assistant. The key is the internal identifier and cannot change after creation; the
            name and description are for identification.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4 py-2">
          <div className="grid gap-1.5">
            <Label htmlFor="agent-key">Key</Label>
            <Input
              id="agent-key"
              placeholder="e.g. research_helper"
              value={key}
              onChange={(event) => setKey(event.target.value)}
              className="font-mono"
            />
            {showKeyError && (
              <span className="text-destructive text-xs">
                Must start with a lowercase letter; only lowercase letters/digits/underscores
              </span>
            )}
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor="agent-name">Name</Label>
            <Input
              id="agent-name"
              placeholder="e.g. Research assistant"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor="agent-desc">Description</Label>
            <Textarea
              id="agent-desc"
              placeholder="One line on what this agent does"
              rows={2}
              value={description}
              onChange={(event) => setDescription(event.target.value)}
            />
          </div>
        </div>
        <DialogFooter>
          <Button onClick={create} disabled={!canCreate}>
            Create
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export default function AgentsPage() {
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [editingKey, setEditingKey] = React.useState<string | null>(null);

  const [state, setState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const request = React.useRef(0);
  const load = React.useCallback(async () => {
    const id = ++request.current;
    setState("loading");
    try {
      const result = await api.agents();
      if (id !== request.current) return;
      setAgents(result);
      setState("ready");
    } catch {
      if (id === request.current) setState("unavailable");
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const editing = agents.find((agent) => agent.key === editingKey) ?? null;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Agent</h1>
          <p className="text-muted-foreground text-sm">
            Prompts/configs for built-in agents, plus creating and managing custom conversational agents
          </p>
        </div>
        {state === "ready" && (
          <CreateAgentDialog
            onCreated={(key) => {
              void load();
              setEditingKey(key);
            }}
          />
        )}
      </div>

      <Card>
        <CardHeader>
          <CardTitle>Agent list</CardTitle>
          {state === "ready" && <CardDescription>{agents.length} total</CardDescription>}
        </CardHeader>
        <CardContent>
          {state === "loading" ? (
            <p className="p-4 text-sm">Loading agents…</p>
          ) : state === "unavailable" ? (
            <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
              Could not load agents.{" "}
              <Button type="button" variant="outline" size="sm" onClick={load}>
                Retry
              </Button>
            </div>
          ) : agents.length === 0 ? (
            <p className="text-muted-foreground py-6 text-center text-sm">(no agents)</p>
          ) : (
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {agents.map((agent) => (
                <AgentTile key={agent.key} agent={agent} onOpen={() => setEditingKey(agent.key)} onChanged={load} />
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      <Sheet open={!!editing} onOpenChange={(open) => !open && setEditingKey(null)}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 w-full! sm:max-w-2xl!">
          {editing && (
            <>
              <SheetHeader className="px-4">
                <SheetTitle className="flex flex-wrap break-all items-center gap-2">
                  {editing.name}
                  <span className="text-muted-foreground font-mono text-xs">{editing.key}</span>
                  {!editing.builtin && (
                    <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                      Custom
                    </Badge>
                  )}
                </SheetTitle>
                <SheetDescription>
                  {editing.description || "Prompt, config, visible resources and tool bindings"}
                </SheetDescription>
              </SheetHeader>
              <AgentEditor key={editing.key} agentKey={editing.key} onSaved={load} />
            </>
          )}
        </SheetContent>
      </Sheet>
    </div>
  );
}
