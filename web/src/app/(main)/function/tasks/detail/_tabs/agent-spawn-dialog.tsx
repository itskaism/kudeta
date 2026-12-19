// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CheckIcon, Loader2Icon, PlusIcon, SearchIcon, XIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { RuntimeAgent, RuntimeReasoningEffort, RuntimeRoster, TaskNode } from "@/lib/types";
import { cn } from "@/lib/utils";

import { MAX_CONTEXT_NODES, newRuntimeClientID, utf8Bytes } from "./sessions-model";

const NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const SPAWN_FIELDS = ["name", "brief", "parent", "context", "turns"] as const;
type SpawnField = (typeof SPAWN_FIELDS)[number];

function runtimeNodeID(node: TaskNode): number {
  const direct = Number(node.id);
  if (Number.isFinite(direct)) return direct;
  return Number(node.id.replace(/\D/g, "")) || 0;
}

export function AgentSpawnDialog({
  taskId,
  roster,
  open,
  onOpenChange,
  defaultParentID,
  onSpawned,
}: {
  taskId: string;
  roster: RuntimeRoster;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  defaultParentID: number;
  onSpawned: (agent: RuntimeAgent) => void;
}) {
  const [name, setName] = React.useState("");
  const [brief, setBrief] = React.useState("");
  const [context, setContext] = React.useState("");
  const [parentID, setParentID] = React.useState(defaultParentID);
  const [nodeQuery, setNodeQuery] = React.useState("");
  const [nodes, setNodes] = React.useState<TaskNode[]>([]);
  const [nodesLoading, setNodesLoading] = React.useState(false);
  const [nodesError, setNodesError] = React.useState("");
  const [nodeReload, setNodeReload] = React.useState(0);
  const [selectedNodes, setSelectedNodes] = React.useState<Map<number, TaskNode>>(new Map());
  const [tools, setTools] = React.useState<Set<string>>(new Set());
  const [maxTurns, setMaxTurns] = React.useState(roster.limits.max_turns);
  const [reasoningEffort, setReasoningEffort] = React.useState<RuntimeReasoningEffort | "">("");
  const [error, setError] = React.useState("");
  const [fieldErrors, setFieldErrors] = React.useState<Partial<Record<SpawnField, string>>>({});
  const [submitting, setSubmitting] = React.useState(false);
  const clientIDRef = React.useRef("");
  const nameRef = React.useRef<HTMLInputElement>(null);
  const briefRef = React.useRef<HTMLTextAreaElement>(null);
  const contextRef = React.useRef<HTMLTextAreaElement>(null);
  const turnsRef = React.useRef<HTMLInputElement>(null);
  const parentRef = React.useRef<HTMLSelectElement>(null);
  const openerRef = React.useRef<HTMLElement | null>(null);
  const wasOpenRef = React.useRef(open);

  if (open !== wasOpenRef.current) {
    if (open && typeof document !== "undefined") {
      const active = document.activeElement;
      openerRef.current = active instanceof HTMLElement && active !== document.body ? active : null;
    }
    wasOpenRef.current = open;
  }

  const contextBytes = utf8Bytes(context.trim());
  const briefBytes = utf8Bytes(brief.trim());
  const overContext = contextBytes > roster.limits.max_context_bytes;
  const overBrief = briefBytes > roster.limits.max_context_bytes;
  const coordinator = roster.agents.find((agent) => agent.agent_key === "planner");
  const workers = roster.agents.filter((agent) => agent.agent_key !== "planner").length;
  const running = roster.agents.filter((agent) => agent.agent_key !== "planner" && agent.state === "running").length;
  const parents = roster.agents.filter(
    (agent) =>
      agent.depth < roster.limits.max_depth &&
      (agent.agent_key === "planner" || (agent.state !== "blocked" && agent.state !== "stopped")),
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: reset only on open; roster objects are rebuilt every poll.
  React.useEffect(() => {
    if (!open) return;
    setName("");
    setBrief("");
    setContext("");
    setParentID(
      defaultParentID ||
        coordinator?.id ||
        roster.agents.find((agent) => agent.depth < roster.limits.max_depth)?.id ||
        0,
    );
    setNodeQuery("");
    setNodes([]);
    setNodesError("");
    setSelectedNodes(new Map());
    setTools(new Set());
    setMaxTurns(roster.limits.max_turns);
    setReasoningEffort("");
    setError("");
    setFieldErrors({});
    clientIDRef.current = "";
  }, [open, defaultParentID, coordinator?.id, roster.limits.max_turns]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: nodeReload is the manual search retrigger.
  React.useEffect(() => {
    if (!open) return;
    let active = true;
    const timer = setTimeout(() => {
      setNodesLoading(true);
      setNodesError("");
      api
        .explorationNodes(taskId, {
          kinds: ["intent", "fact"],
          states: ["open", "running", "paused", "done"],
          q: nodeQuery.trim(),
          size: 60,
        })
        .then((page) => {
          if (active) setNodes(page.items.filter((node) => !node.inherited));
        })
        .catch((reason) => {
          if (active) setNodesError((reason as Error).message || "Node search failed");
        })
        .finally(() => {
          if (active) setNodesLoading(false);
        });
    }, 220);
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [open, nodeQuery, nodeReload, taskId]);

  function edited(field?: SpawnField) {
    clientIDRef.current = "";
    setError("");
    if (field) {
      setFieldErrors((current) => {
        if (!current[field]) return current;
        const next = { ...current };
        delete next[field];
        return next;
      });
    }
  }

  function focusField(field: SpawnField) {
    const refs = { name: nameRef, brief: briefRef, context: contextRef, turns: turnsRef, parent: parentRef };
    refs[field].current?.focus();
    if (field === "name") nameRef.current?.select();
  }

  function restoreOpener() {
    const opener = openerRef.current;
    openerRef.current = null;
    const target = [
      opener,
      document.querySelector<HTMLElement>('[aria-label="Spawn named worker agent"]'),
      document.querySelector<HTMLElement>('[id^="agent-composer-"]'),
      document.querySelector<HTMLElement>('[aria-controls^="agent-mailbox-"]'),
      document.querySelector<HTMLElement>('[aria-controls="session-list-panel"]'),
    ].find((element) => element?.isConnected && element.getClientRects().length > 0);
    if (!target) return;
    const active = document.activeElement;
    // A different open modal owns focus; a closing one does not.
    if (active instanceof HTMLElement && active !== document.body && active !== target) {
      if (active.closest('[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"]')) return;
    }
    target.focus({ preventScroll: true });
  }

  function toggleNode(node: TaskNode) {
    edited();
    if (node.inherited) return;
    const numeric = runtimeNodeID(node);
    if (!numeric) return;
    setSelectedNodes((current) => {
      const next = new Map(current);
      if (next.has(numeric)) next.delete(numeric);
      else if (next.size < MAX_CONTEXT_NODES) next.set(numeric, node);
      else toast.error(`At most ${MAX_CONTEXT_NODES} context nodes`);
      return next;
    });
  }

  function toggleTool(key: string) {
    edited();
    setTools((current) => {
      const next = new Set(current);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }

  function submit() {
    if (submitting) return;
    const trimmedName = name.trim();
    const trimmedBrief = brief.trim();
    const trimmedContext = context.trim();
    const turns = Math.floor(maxTurns);
    const issues: Partial<Record<SpawnField, string>> = {};
    if (!trimmedName) {
      issues.name = "Name is required.";
    } else if (!NAME_PATTERN.test(trimmedName)) {
      issues.name = "Name must be 1-64 letters, digits, dot, dash or underscore and start alphanumeric.";
    }
    if (!trimmedBrief) {
      issues.brief = "Brief is required; it is the agent's task instruction.";
    } else if (utf8Bytes(trimmedBrief) > roster.limits.max_context_bytes) {
      issues.brief = `Brief exceeds ${roster.limits.max_context_bytes} UTF-8 bytes.`;
    }
    if (utf8Bytes(trimmedContext) > roster.limits.max_context_bytes) {
      issues.context = `Context exceeds ${roster.limits.max_context_bytes} UTF-8 bytes.`;
    }
    if (!Number.isFinite(turns) || turns < 1 || turns > roster.limits.max_turns) {
      issues.turns = `Max turns must be between 1 and ${roster.limits.max_turns}.`;
    }
    if (!parentID) {
      issues.parent = "Select a parent agent.";
    }
    const first = SPAWN_FIELDS.find((field) => issues[field]);
    if (first) {
      setFieldErrors(issues);
      setError("");
      focusField(first);
      return;
    }
    setFieldErrors({});
    const clientID = clientIDRef.current || newRuntimeClientID("agent-spawn");
    clientIDRef.current = clientID;
    setSubmitting(true);
    setError("");
    api
      .spawnTaskAgent(taskId, {
        client_id: clientID,
        name: trimmedName,
        brief: trimmedBrief,
        context: trimmedContext,
        parent_id: parentID,
        context_node_ids: [...selectedNodes.keys()],
        tool_names: [...tools],
        max_turns: turns,
        ...(reasoningEffort && { reasoning_effort: reasoningEffort }),
      })
      .then(({ agent, created }) => {
        toast.success(created ? `Agent "${agent.name}" created` : `Agent "${agent.name}" already existed`);
        onSpawned(agent);
        onOpenChange(false);
      })
      .catch((reason) => {
        const failure = reason as Error & { status?: number };
        const message = failure.message || "Spawn failed.";
        if (failure.status === 409 || /conflict|already used/i.test(message)) clientIDRef.current = "";
        const field: SpawnField | null =
          failure.status === 409 && /name .+ is (taken|reserved)/i.test(message)
            ? "name"
            : failure.status === 400 && /^name /.test(message)
              ? "name"
              : failure.status === 400 && /^brief is required/.test(message)
                ? "brief"
                : failure.status === 400 && /brief or context/.test(message)
                  ? utf8Bytes(trimmedContext) > roster.limits.max_context_bytes
                    ? "context"
                    : "brief"
                  : null;
        if (field) {
          setFieldErrors({ [field]: message.replace(/^runtime state conflict:\s*/i, "") });
          setError("");
          focusField(field);
          return;
        }
        setFieldErrors({});
        setError(message);
      })
      .finally(() => setSubmitting(false));
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="max-h-[88svh] w-[calc(100vw-2rem)] max-w-lg overflow-y-auto"
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          restoreOpener();
        }}
        onKeyDown={(event) => {
          if (event.key !== "Enter" || event.defaultPrevented || event.nativeEvent.isComposing) return;
          const target = event.target;
          if (target instanceof HTMLTextAreaElement || target instanceof HTMLButtonElement) return;
          if (target instanceof HTMLSelectElement) return;
          event.preventDefault();
          submit();
        }}
      >
        <DialogHeader>
          <DialogTitle>Spawn named agent</DialogTitle>
          <DialogDescription>
            Creates an intent and a durable agent identity in one step. Messages and completion stay attached to that
            identity across continuations.
          </DialogDescription>
        </DialogHeader>

        <div className="text-muted-foreground flex flex-wrap gap-x-3 gap-y-1 rounded-md border px-2.5 py-1.5 text-[11px]">
          <span>
            {running} running / {roster.limits.max_concurrent_workers} concurrent
          </span>
          <span>depth {roster.limits.max_depth}</span>
          <span>
            {workers} active of {roster.limits.max_lifetime_instances} lifetime instances
          </span>
          <span>{roster.limits.max_turns} turns per run</span>
        </div>

        <FieldGroup className="gap-4 py-1">
          <Field>
            <FieldLabel htmlFor="agent-spawn-name">Name</FieldLabel>
            <Input
              ref={nameRef}
              id="agent-spawn-name"
              value={name}
              onChange={(event) => {
                setName(event.target.value);
                edited("name");
              }}
              placeholder="e.g. Auth surface mapper"
              autoFocus
              aria-invalid={Boolean(fieldErrors.name)}
              aria-describedby={
                fieldErrors.name ? "agent-spawn-name-error agent-spawn-name-desc" : "agent-spawn-name-desc"
              }
            />
            {fieldErrors.name && <FieldError id="agent-spawn-name-error">{fieldErrors.name}</FieldError>}
            <FieldDescription id="agent-spawn-name-desc">
              Stable identity shown in Sessions and message senders.
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="agent-spawn-brief">Brief</FieldLabel>
            <Textarea
              ref={briefRef}
              id="agent-spawn-brief"
              value={brief}
              onChange={(event) => {
                setBrief(event.target.value);
                edited("brief");
              }}
              rows={3}
              placeholder="The concrete objective, expected output, and when to stop."
              aria-invalid={overBrief || Boolean(fieldErrors.brief)}
              aria-describedby={
                fieldErrors.brief ? "agent-spawn-brief-error agent-spawn-brief-desc" : "agent-spawn-brief-desc"
              }
            />
            {fieldErrors.brief && <FieldError id="agent-spawn-brief-error">{fieldErrors.brief}</FieldError>}
            <FieldDescription id="agent-spawn-brief-desc" className={cn(overBrief && "text-destructive")}>
              Required. {briefBytes}/{roster.limits.max_context_bytes} UTF-8 bytes
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="agent-spawn-parent">Parent</FieldLabel>
            <NativeSelect
              ref={parentRef}
              id="agent-spawn-parent"
              className="w-full"
              value={String(parentID)}
              aria-invalid={Boolean(fieldErrors.parent)}
              aria-describedby={
                fieldErrors.parent ? "agent-spawn-parent-error agent-spawn-parent-desc" : "agent-spawn-parent-desc"
              }
              onChange={(event) => {
                setParentID(Number(event.target.value));
                edited("parent");
              }}
            >
              {parents.map((agent) => (
                <NativeSelectOption key={agent.id} value={String(agent.id)}>
                  {agent.name} · {agent.agent_key === "planner" ? "Coordinator" : `depth ${agent.depth}`}
                </NativeSelectOption>
              ))}
            </NativeSelect>
            {fieldErrors.parent && <FieldError id="agent-spawn-parent-error">{fieldErrors.parent}</FieldError>}
            <FieldDescription id="agent-spawn-parent-desc">
              Results return to this parent. Depth must stay below {roster.limits.max_depth}.
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="agent-spawn-context">
              Context <span className="text-muted-foreground font-normal">(optional)</span>
            </FieldLabel>
            <Textarea
              ref={contextRef}
              id="agent-spawn-context"
              value={context}
              onChange={(event) => {
                setContext(event.target.value);
                edited("context");
              }}
              rows={3}
              placeholder="Bounded background the agent cannot infer from selected nodes."
              aria-invalid={overContext || Boolean(fieldErrors.context)}
              aria-describedby={
                fieldErrors.context ? "agent-spawn-context-error agent-spawn-context-desc" : "agent-spawn-context-desc"
              }
            />
            {fieldErrors.context && <FieldError id="agent-spawn-context-error">{fieldErrors.context}</FieldError>}
            <FieldDescription id="agent-spawn-context-desc" className={cn(overContext && "text-destructive")}>
              {contextBytes}/{roster.limits.max_context_bytes} UTF-8 bytes
            </FieldDescription>
          </Field>

          <Field>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <FieldLabel htmlFor="agent-spawn-node-query">Context nodes</FieldLabel>
              <span className="text-muted-foreground text-xs tabular-nums">
                {selectedNodes.size}/{MAX_CONTEXT_NODES}
              </span>
            </div>
            {selectedNodes.size > 0 && (
              <div className="flex flex-wrap gap-1">
                {[...selectedNodes.values()].map((node) => (
                  <Badge key={node.id} variant="secondary" className="max-w-full gap-1">
                    <span className="max-w-52 truncate">
                      #{node.id} {(node.payload ?? "").trim() || node.type}
                    </span>
                    <button
                      type="button"
                      onClick={() => toggleNode(node)}
                      aria-label={`Remove context node ${node.id}`}
                    >
                      <XIcon className="size-3" />
                    </button>
                  </Badge>
                ))}
              </div>
            )}
            <div className="relative">
              <SearchIcon className="text-muted-foreground absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2" />
              <Input
                id="agent-spawn-node-query"
                value={nodeQuery}
                onChange={(event) => setNodeQuery(event.target.value)}
                placeholder="Search local intents and facts"
                className="pl-8"
              />
            </div>
            <div className="bg-muted/25 max-h-40 overflow-y-auto rounded-md border">
              {nodesLoading && !nodes.length ? (
                <div className="text-muted-foreground flex items-center gap-2 px-2 py-2 text-xs" role="status">
                  <Loader2Icon className="size-3.5 animate-spin" />
                  Searching…
                </div>
              ) : nodesError ? (
                <div className="flex flex-wrap items-center gap-2 px-2 py-2 text-xs text-red-600 dark:text-red-400">
                  <span className="min-w-0 [overflow-wrap:anywhere]">{nodesError}</span>
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 px-2 text-xs"
                    onClick={() => setNodeReload((value) => value + 1)}
                  >
                    Retry
                  </Button>
                </div>
              ) : nodes.length ? (
                nodes.map((node) => {
                  const selected = selectedNodes.has(runtimeNodeID(node));
                  return (
                    <div
                      key={node.id}
                      className="hover:bg-accent/50 flex items-start gap-2 border-b px-2 py-1.5 last:border-b-0"
                    >
                      <Checkbox
                        checked={selected}
                        onCheckedChange={() => toggleNode(node)}
                        className="mt-0.5"
                        aria-label={`Select context node ${node.id}`}
                      />
                      <button type="button" onClick={() => toggleNode(node)} className="min-w-0 flex-1 text-left">
                        <span className="block truncate text-xs">
                          <span className="text-muted-foreground font-mono">#{node.id}</span>{" "}
                          {(node.payload ?? "").trim() || node.type}
                        </span>
                        <span className="text-muted-foreground block text-[10px]">
                          {node.type} · {node.state}
                        </span>
                      </button>
                      {selected && <CheckIcon className="mt-0.5 size-3.5 shrink-0 text-emerald-600" />}
                    </div>
                  );
                })
              ) : (
                <p className="text-muted-foreground px-2 py-2 text-xs">
                  {nodeQuery.trim() ? "No matching local nodes." : "No local intents or facts yet."}
                </p>
              )}
            </div>
          </Field>

          <Field>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <FieldLabel>Tool subset</FieldLabel>
              <span className="text-muted-foreground text-xs">
                {tools.size ? `${tools.size} selected` : "all permitted"}
              </span>
            </div>
            {(roster.spawn_tools ?? []).length ? (
              <div className="grid max-h-40 grid-cols-1 gap-1 overflow-y-auto rounded-md border p-2 sm:grid-cols-2">
                {(roster.spawn_tools ?? []).map((key) => (
                  <div key={key} className="hover:bg-accent/50 flex items-center gap-2 rounded px-1 py-0.5">
                    <Checkbox
                      checked={tools.has(key)}
                      onCheckedChange={() => toggleTool(key)}
                      aria-label={`Allow tool ${key}`}
                    />
                    <button type="button" onClick={() => toggleTool(key)} className="min-w-0 flex-1 text-left">
                      <span className="block truncate font-mono text-[11px]">{key}</span>
                    </button>
                  </div>
                ))}
              </div>
            ) : (
              <p className="text-muted-foreground text-xs">No executable worker tools are currently permitted.</p>
            )}
            <FieldDescription>
              Empty selection keeps the worker role's full permitted set. A selection intersects it.
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="agent-spawn-effort">Reasoning effort</FieldLabel>
            <NativeSelect
              id="agent-spawn-effort"
              aria-describedby="agent-spawn-effort-desc"
              className="w-full max-sm:[&>select]:min-h-11"
              value={reasoningEffort}
              onChange={(event) => {
                setReasoningEffort(event.target.value as RuntimeReasoningEffort | "");
                edited();
              }}
            >
              <NativeSelectOption value="">Inherit profile default</NativeSelectOption>
              <NativeSelectOption value="low">Low</NativeSelectOption>
              <NativeSelectOption value="medium">Medium</NativeSelectOption>
              <NativeSelectOption value="high">High</NativeSelectOption>
              <NativeSelectOption value="max">Max</NativeSelectOption>
            </NativeSelect>
            <FieldDescription id="agent-spawn-effort-desc">
              Lower effort for fast recon; higher for complex chains.
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="agent-spawn-turns">Max turns</FieldLabel>
            <Input
              ref={turnsRef}
              id="agent-spawn-turns"
              type="number"
              min={1}
              max={roster.limits.max_turns}
              value={maxTurns}
              onChange={(event) => {
                setMaxTurns(Number(event.target.value));
                edited("turns");
              }}
              className="w-28"
              aria-invalid={Boolean(fieldErrors.turns)}
              aria-describedby={
                fieldErrors.turns ? "agent-spawn-turns-error agent-spawn-turns-desc" : "agent-spawn-turns-desc"
              }
            />
            {fieldErrors.turns && <FieldError id="agent-spawn-turns-error">{fieldErrors.turns}</FieldError>}
            <FieldDescription id="agent-spawn-turns-desc">
              Per generation. The runtime cap is {roster.limits.max_turns}.
            </FieldDescription>
          </Field>

          {error && <FieldError>{error}</FieldError>}
        </FieldGroup>

        <DialogFooter>
          <DialogClose asChild>
            <Button variant="outline" disabled={submitting}>
              Cancel
            </Button>
          </DialogClose>
          <Button onClick={submit} disabled={submitting || overBrief || overContext}>
            {submitting ? <Loader2Icon className="animate-spin" /> : <PlusIcon />}
            Spawn agent
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
