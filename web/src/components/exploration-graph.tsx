// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";
"use no memo";

import * as React from "react";

import Link from "next/link";

import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  type NodeProps,
  Panel,
  Position,
  ReactFlow,
  type Edge as ReactFlowEdge,
  type Node as ReactFlowNode,
  ReactFlowProvider,
  useEdgesState,
  useNodesState,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import {
  ArrowUpRightIcon,
  Bug,
  Compass,
  Flag,
  FlaskConical,
  Layers,
  Lightbulb,
  type LucideIcon,
  Target,
} from "lucide-react";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { type Tone, toneClasses } from "@/lib/status";
import type { Edge, ExploreKind, TaskNode } from "@/lib/types";
import { cn } from "@/lib/utils";

export const relLabel: Record<string, string> = {
  spawns: "spawns",
  derived_from: "intent chain",
  yields: "yields",
  proves: "proves",
};

export const relColor: Record<string, string> = {
  spawns: "#10b981",
  derived_from: "#6366f1",
  yields: "#f59e0b",
  proves: "#ef4444",
};

type KindMeta = { label: string; icon: LucideIcon; iconBg: string; chip: string; hex: string };

const KIND_META: Record<ExploreKind, KindMeta> = {
  task: {
    label: "Root task",
    icon: Flag,
    iconBg: "bg-slate-500",
    chip: "bg-slate-500/15 text-slate-600 dark:text-slate-300",
    hex: "#64748b",
  },
  begin: {
    label: "Start",
    icon: Flag,
    iconBg: "bg-slate-500",
    chip: "bg-slate-500/15 text-slate-600 dark:text-slate-300",
    hex: "#64748b",
  },
  goal: {
    label: "Goal",
    icon: Target,
    iconBg: "bg-emerald-500",
    chip: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400",
    hex: "#10b981",
  },
  hint: {
    label: "Hint",
    icon: Lightbulb,
    iconBg: "bg-violet-500",
    chip: "bg-violet-500/15 text-violet-600 dark:text-violet-400",
    hex: "#8b5cf6",
  },
  intent: {
    label: "Intent",
    icon: Compass,
    iconBg: "bg-blue-500",
    chip: "bg-blue-500/15 text-blue-600 dark:text-blue-400",
    hex: "#3b82f6",
  },
  fact: {
    label: "Fact",
    icon: FlaskConical,
    iconBg: "bg-amber-500",
    chip: "bg-amber-500/15 text-amber-600 dark:text-amber-400",
    hex: "#f59e0b",
  },
  finding: {
    label: "Vulnerability",
    icon: Bug,
    iconBg: "bg-rose-500",
    chip: "bg-rose-500/15 text-rose-600 dark:text-rose-400",
    hex: "#f43f5e",
  },
  digest: {
    label: "Digest",
    icon: Layers,
    iconBg: "bg-teal-500",
    chip: "bg-teal-500/15 text-teal-600 dark:text-teal-400",
    hex: "#14b8a6",
  },
};

// The origin fact is the task root and reads as a start marker.
function displayKind(node: TaskNode): ExploreKind {
  return node.type === "fact" && node.state === "origin" ? "begin" : node.type;
}

function priorityTone(priority: number): Tone {
  return priority >= 8 ? "red" : priority >= 5 ? "amber" : "slate";
}

const SUMMARY_FIELDS: Record<ExploreKind, string[]> = {
  task: ["summary", "description"],
  begin: ["summary", "description"],
  goal: ["text"],
  hint: [],
  intent: ["summary"],
  fact: ["summary"],
  finding: ["name", "summary"],
  digest: ["body"],
};

function nodeSummary(node: TaskNode): string {
  const raw = node.payload ?? "";
  const fields = SUMMARY_FIELDS[displayKind(node)] ?? [];
  if (fields.length > 0 && raw.trim()) {
    try {
      const parsed: unknown = JSON.parse(raw);
      if (parsed && typeof parsed === "object") {
        for (const field of fields) {
          const value = (parsed as Record<string, unknown>)[field];
          if (typeof value === "string" && value.trim()) return value;
        }
      }
    } catch {
      // Not JSON: fall through and show the raw payload.
    }
  }
  return raw;
}

function digestMemberIds(node: TaskNode): string[] {
  if (node.type !== "digest" || !node.payload) return [];
  try {
    const parsed = JSON.parse(node.payload) as {
      member_ids?: { facts?: (string | number)[]; intents?: (string | number)[] };
    };
    return [...(parsed.member_ids?.facts ?? []), ...(parsed.member_ids?.intents ?? [])].map(String);
  } catch {
    return [];
  }
}

// Fold every active digest's members into the digest card: members leave the
// canvas, edges touching them move to the digest, self-loops and duplicate
// edges disappear, and the structural covers edges are not drawn. A digest no
// longer covering anything is dropped.
function collapseDigests(nodes: TaskNode[], edges: Edge[]): { viewNodes: TaskNode[]; viewEdges: Edge[] } {
  const active = new Set(
    nodes.filter((node) => node.type === "digest" && node.state === "active").map((node) => node.id),
  );
  const digestOf = new Map<string, string>();
  for (const edge of edges) {
    if (edge.rel === "covers" && active.has(edge.src)) digestOf.set(edge.dst, edge.src);
  }

  const viewNodes = nodes.filter((node) => (node.type === "digest" ? node.state === "active" : !digestOf.has(node.id)));
  const remap = (id: string) => digestOf.get(id) ?? id;
  const seen = new Set<string>();
  const rewired: Edge[] = [];
  const yieldsPairs = new Set<string>();

  for (const edge of edges) {
    if (edge.rel === "covers") continue;
    const src = remap(edge.src);
    const dst = remap(edge.dst);
    if (src === dst) continue;
    const key = `${src}${edge.rel}${dst}`;
    if (seen.has(key)) continue;
    seen.add(key);
    if (edge.rel === "yields") yieldsPairs.add(`${src} ${dst}`);
    rewired.push(src === edge.src && dst === edge.dst ? edge : { ...edge, src, dst });
  }

  // yields(A→B) mirrors derived_from(B→A). Folded members can turn the two into
  // one digest↔member pair; keep the production direction only.
  const viewEdges = rewired.filter(
    (edge) => !(edge.rel === "derived_from" && yieldsPairs.has(`${edge.dst} ${edge.src}`)),
  );
  return { viewNodes, viewEdges };
}

const COLUMN_WIDTH = 360;
const ROW_HEIGHT = 140;

type NodeData = { node: TaskNode };
type FlowNode = ReactFlowNode<NodeData, "explore">;

function append(map: Map<string, string[]>, key: string, value: string) {
  const bucket = map.get(key);
  if (bucket) bucket.push(value);
  else map.set(key, [value]);
}

// Longest-path layering with a DFS back-edge break, then barycenter sweeps, so
// the chain reads left to right without loops breaking the layout.
function computeLayout(nodes: TaskNode[], edges: Edge[]) {
  const order = nodes.map((node) => node.id);
  const known = new Set(order);
  const valid = edges.filter((edge) => known.has(edge.src) && known.has(edge.dst));
  const pairKey = (src: string, dst: string) => `${src}->${dst}`;

  const outgoing = new Map<string, string[]>();
  for (const edge of valid) append(outgoing, edge.src, edge.dst);

  const visit = new Map<string, 0 | 1 | 2>();
  const backEdges = new Set<string>();
  for (const root of order) {
    if ((visit.get(root) ?? 0) !== 0) continue;
    const stack = [{ id: root, cursor: 0 }];
    visit.set(root, 1);
    while (stack.length > 0) {
      const frame = stack[stack.length - 1];
      const targets = outgoing.get(frame.id) ?? [];
      if (frame.cursor >= targets.length) {
        visit.set(frame.id, 2);
        stack.pop();
        continue;
      }
      const target = targets[frame.cursor++];
      const state = visit.get(target) ?? 0;
      if (state === 1) backEdges.add(pairKey(frame.id, target));
      else if (state === 0) {
        visit.set(target, 1);
        stack.push({ id: target, cursor: 0 });
      }
    }
  }

  const successors = new Map<string, string[]>();
  const indegree = new Map<string, number>(order.map((id) => [id, 0]));
  for (const edge of valid) {
    if (backEdges.has(pairKey(edge.src, edge.dst))) continue;
    append(successors, edge.src, edge.dst);
    indegree.set(edge.dst, (indegree.get(edge.dst) ?? 0) + 1);
  }

  const layerOf = new Map<string, number>(order.map((id) => [id, 0]));
  const queue = order.filter((id) => (indegree.get(id) ?? 0) === 0);
  for (let index = 0; index < queue.length; index++) {
    const current = queue[index];
    for (const next of successors.get(current) ?? []) {
      layerOf.set(next, Math.max(layerOf.get(next) ?? 0, (layerOf.get(current) ?? 0) + 1));
      const remaining = (indegree.get(next) ?? 0) - 1;
      indegree.set(next, remaining);
      if (remaining === 0) queue.push(next);
    }
  }

  const lastLayer = Math.max(0, ...layerOf.values());
  const columns: string[][] = Array.from({ length: lastLayer + 1 }, () => []);
  for (const id of order) columns[layerOf.get(id) ?? 0].push(id);

  const columnOf = new Map<string, number>();
  columns.forEach((ids, column) => {
    ids.forEach((id) => {
      columnOf.set(id, column);
    });
  });

  const neighbors = new Map<string, string[]>();
  for (const edge of valid) {
    const from = columnOf.get(edge.src);
    const to = columnOf.get(edge.dst);
    if (from === undefined || to === undefined || Math.abs(from - to) !== 1) continue;
    append(neighbors, edge.src, edge.dst);
    append(neighbors, edge.dst, edge.src);
  }

  const sweep = (direction: 1 | -1) => {
    const start = direction === 1 ? 1 : columns.length - 2;
    const stop = direction === 1 ? columns.length : -1;
    for (let column = start; column !== stop; column += direction) {
      const reference = column - direction;
      const referenceIndex = new Map(columns[reference].map((id, index) => [id, index]));
      const scored = columns[column].map((id, index) => {
        const positions = (neighbors.get(id) ?? [])
          .map((other) => referenceIndex.get(other))
          .filter((value): value is number => value !== undefined);
        const center = positions.length > 0 ? positions.reduce((a, b) => a + b, 0) / positions.length : index;
        return { id, center, index };
      });
      scored.sort((a, b) => a.center - b.center || a.index - b.index);
      columns[column] = scored.map((entry) => entry.id);
    }
  };
  for (let round = 0; round < 4; round++) {
    sweep(1);
    sweep(-1);
  }

  const tallest = Math.max(1, ...columns.map((ids) => ids.length));
  const middle = ((tallest - 1) * ROW_HEIGHT) / 2;
  const positions = new Map<string, { x: number; y: number }>();
  columns.forEach((ids, column) => {
    const first = middle - ((ids.length - 1) * ROW_HEIGHT) / 2;
    ids.forEach((id, index) => {
      positions.set(id, { x: column * COLUMN_WIDTH, y: first + index * ROW_HEIGHT });
    });
  });
  return positions;
}

function ExploreNode({ data, selected }: NodeProps<FlowNode>) {
  const node = data.node;
  const kind = displayKind(node);
  const meta = KIND_META[kind] ?? KIND_META.intent;
  const Icon = meta.icon;
  const showState = node.type === "goal" || node.type === "intent";
  const showPriority = showState && node.priority > 0;
  const live = !node.inherited && node.type === "intent" && node.state === "running";

  return (
    <div
      className={cn(
        "w-[240px] cursor-pointer rounded-2xl border-2 transition-colors",
        selected ? "border-blue-500" : live ? "border-blue-400/70" : "border-transparent",
      )}
    >
      <div className="group relative rounded-[14px] border border-black/[0.06] bg-white shadow-sm transition-shadow hover:shadow-lg dark:border-white/10 dark:bg-neutral-900">
        <Handle
          type="target"
          position={Position.Left}
          className="!size-2 !border-2 !border-neutral-300 !bg-white opacity-0 transition-opacity group-hover:opacity-100 dark:!border-neutral-600 dark:!bg-neutral-800"
        />
        <div className="flex items-center gap-2 px-3 pt-3 pb-1.5">
          <span className={cn("flex size-6 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}>
            <Icon className="size-3.5 text-white" />
          </span>
          <span className="grow truncate text-[13px] font-semibold text-neutral-700 dark:text-neutral-100">
            {meta.label}
          </span>
          {live ? (
            <span className="relative flex size-2 shrink-0">
              <span className="absolute inline-flex size-full animate-ping rounded-full bg-blue-400 opacity-70" />
              <span className="relative inline-flex size-2 rounded-full bg-blue-500" />
            </span>
          ) : null}
          {showPriority ? (
            <span
              className={cn(
                "shrink-0 rounded-md px-1.5 py-0.5 text-[10px] font-semibold tabular-nums",
                toneClasses[priorityTone(node.priority)],
              )}
            >
              P{node.priority}
            </span>
          ) : null}
        </div>
        <div className="line-clamp-3 px-3 pb-2 text-[13px] leading-snug text-neutral-500 dark:text-neutral-400">
          {nodeSummary(node) || meta.label}
        </div>
        <div className="flex items-center justify-between gap-2 px-3 pb-2.5">
          {node.inherited && node.source_task_id ? (
            <Badge
              variant="outline"
              className="max-w-32 truncate"
              title={`Inherited from task #${node.source_task_id}, read-only`}
            >
              Source #{node.source_task_id}
            </Badge>
          ) : showState ? (
            <StatusBadge
              domain={node.type === "goal" ? "goal" : "intent"}
              value={node.state}
              dot
              className="px-1.5 py-0 text-[10px]"
            />
          ) : (
            <span className="text-[10px] text-neutral-400 dark:text-neutral-500">{meta.label}</span>
          )}
          <span className="shrink-0 font-mono text-[10px] text-neutral-400 dark:text-neutral-500">#{node.id}</span>
        </div>
        <Handle
          type="source"
          position={Position.Right}
          className="!size-2 !border-2 !border-neutral-300 !bg-white opacity-0 transition-opacity group-hover:opacity-100 dark:!border-neutral-600 dark:!bg-neutral-800"
        />
      </div>
    </div>
  );
}

const NODE_TYPES = { explore: ExploreNode };

function DetailRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-start gap-3 py-1.5 text-sm">
      <span className="text-muted-foreground w-14 shrink-0">{label}</span>
      <span className="text-foreground min-w-0 flex-1 break-words">{children}</span>
    </div>
  );
}

function NodeDetailSheet({
  node,
  taskId,
  nodesById,
  onSelect,
  onOpenChange,
}: {
  node: TaskNode | null;
  taskId?: string;
  nodesById: Map<string, TaskNode>;
  onSelect: (node: TaskNode) => void;
  onOpenChange: (open: boolean) => void;
}) {
  const [copied, setCopied] = React.useState(false);
  const meta = node ? (KIND_META[displayKind(node)] ?? KIND_META.intent) : null;
  const Icon = meta?.icon;
  const raw = node ? JSON.stringify(node, null, 2) : "";
  const memberIds = node ? digestMemberIds(node) : [];
  const members = memberIds.map((id) => nodesById.get(id)).filter((member): member is TaskNode => Boolean(member));

  const copy = () => {
    void navigator.clipboard?.writeText(raw).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    });
  };

  return (
    <Sheet open={node !== null} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-md">
        {node && meta && Icon ? (
          <>
            <SheetHeader className="border-b p-4">
              <div className="flex items-center gap-2.5 pr-8">
                <span
                  className={cn("flex size-8 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}
                >
                  <Icon className="size-4 text-white" />
                </span>
                <div className="min-w-0">
                  <SheetTitle className="leading-tight">{meta.label}</SheetTitle>
                  <span className="text-muted-foreground font-mono text-xs">{node.id}</span>
                </div>
                {node.inherited && node.source_task_id ? (
                  <Badge variant="outline" className="ml-auto shrink-0">
                    Source task #{node.source_task_id} · read-only
                  </Badge>
                ) : null}
              </div>
            </SheetHeader>

            <ScrollArea className="min-h-0 flex-1">
              <div className="flex w-full min-w-0 flex-col gap-4 p-4">
                <section>
                  <h4 className="text-muted-foreground mb-1 text-xs font-medium">Properties</h4>
                  <DetailRow label="Type">{meta.label}</DetailRow>
                  <DetailRow label="Status">
                    {node.type === "goal" || node.type === "intent" ? (
                      <StatusBadge
                        domain={node.type === "goal" ? "goal" : "intent"}
                        value={node.state}
                        dot
                        className="px-1.5 py-0 text-[10px]"
                      />
                    ) : (
                      <span className="font-mono text-xs">{node.state}</span>
                    )}
                  </DetailRow>
                  <DetailRow label="Priority">
                    <span className="tabular-nums">{node.priority}</span>
                  </DetailRow>
                  <DetailRow label="Source">
                    <span className="font-mono text-xs">{node.origin}</span>
                  </DetailRow>
                  {node.inherited && node.source_task_id ? (
                    <DetailRow label="Source task">
                      <span className="font-mono text-xs">#{node.source_task_id} (inherited, read-only)</span>
                    </DetailRow>
                  ) : null}
                  <DetailRow label="Time">{new Date(node.ts).toLocaleString("en-US")}</DetailRow>
                  {taskId && (node.type === "intent" || node.type === "fact" || node.type === "finding") ? (
                    <div className="pt-2">
                      <Link
                        href={`/function/tasks/detail?id=${encodeURIComponent(node.inherited && node.source_task_id ? String(node.source_task_id) : taskId)}&tab=overview&node=${encodeURIComponent(node.id)}`}
                        className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
                      >
                        View session log
                        <ArrowUpRightIcon className="size-3" />
                      </Link>
                    </div>
                  ) : null}
                </section>

                {node.type === "digest" ? (
                  <>
                    {nodeSummary(node) ? (
                      <section className="border-t pt-3">
                        <h4 className="text-muted-foreground mb-1.5 text-xs font-medium">Digest conclusions</h4>
                        <p className="text-foreground text-sm leading-relaxed break-words whitespace-pre-wrap">
                          {nodeSummary(node)}
                        </p>
                      </section>
                    ) : null}
                    <section className="border-t pt-3">
                      <h4 className="text-muted-foreground mb-1.5 text-xs font-medium">
                        Compressed nodes ({memberIds.length})
                      </h4>
                      <div className="flex flex-col gap-1.5">
                        {members.map((member) => {
                          const memberMeta = KIND_META[displayKind(member)] ?? KIND_META.intent;
                          const MemberIcon = memberMeta.icon;
                          return (
                            <button
                              key={member.id}
                              type="button"
                              onClick={() => onSelect(member)}
                              className="hover:bg-accent flex items-start gap-2 rounded-md border p-2 text-left transition-colors"
                            >
                              <span
                                className={cn(
                                  "mt-0.5 flex size-5 shrink-0 items-center justify-center rounded",
                                  memberMeta.iconBg,
                                )}
                              >
                                <MemberIcon className="size-3 text-white" />
                              </span>
                              <span className="min-w-0 flex-1">
                                <span className="text-foreground line-clamp-2 text-xs leading-snug">
                                  {nodeSummary(member) || memberMeta.label}
                                </span>
                                <span className="text-muted-foreground block font-mono text-[10px]">
                                  {memberMeta.label} · #{member.id}
                                </span>
                              </span>
                            </button>
                          );
                        })}
                        {members.length < memberIds.length ? (
                          <span className="text-muted-foreground text-[10px]">
                            {memberIds.length - members.length} more member nodes not loaded with the current graph
                          </span>
                        ) : null}
                      </div>
                    </section>
                  </>
                ) : null}

                <section className="border-t pt-3">
                  <div className="mb-1.5 flex items-center justify-between">
                    <h4 className="text-muted-foreground text-xs font-medium">Raw data</h4>
                    <button
                      type="button"
                      onClick={copy}
                      className="text-muted-foreground hover:text-foreground text-xs transition-colors"
                    >
                      {copied ? "Copied" : "Copy"}
                    </button>
                  </div>
                  <pre className="bg-muted/50 text-foreground max-w-full overflow-hidden rounded-md border p-3 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap">
                    {raw}
                  </pre>
                </section>
              </div>
            </ScrollArea>
          </>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}

function ExplorationGraphInner({
  nodes,
  edges,
  taskId,
  emptyHint = "No exploration data",
}: {
  nodes: TaskNode[];
  edges: Edge[];
  taskId?: string;
  emptyHint?: string;
}) {
  const [flowNodes, setFlowNodes, onNodesChange] = useNodesState<FlowNode>([]);
  const [flowEdges, setFlowEdges, onEdgesChange] = useEdgesState<ReactFlowEdge>([]);
  const [selected, setSelected] = React.useState<TaskNode | null>(null);
  const nodesById = React.useMemo(() => new Map(nodes.map((node) => [node.id, node])), [nodes]);
  const { viewNodes, viewEdges } = React.useMemo(() => collapseDigests(nodes, edges), [nodes, edges]);
  const empty = viewNodes.length === 0;

  React.useEffect(() => {
    setSelected((current) => (current ? (nodesById.get(current.id) ?? current) : current));
    const liveTargets = new Set(
      viewNodes
        .filter((node) => !node.inherited && node.type === "intent" && node.state === "running")
        .map((node) => node.id),
    );
    const layout = computeLayout(viewNodes, viewEdges);
    setFlowNodes((previous) => {
      const previousPositions = new Map(previous.map((item) => [item.id, item.position]));
      return viewNodes.map((node) => ({
        id: node.id,
        type: "explore" as const,
        position: previousPositions.get(node.id) ?? layout.get(node.id) ?? { x: 0, y: 0 },
        data: { node },
        sourcePosition: Position.Right,
        targetPosition: Position.Left,
      }));
    });
    setFlowEdges(
      viewEdges.map((edge, index) => {
        const color = relColor[edge.rel] ?? "#94a3b8";
        const animated = liveTargets.has(edge.dst);
        return {
          id: `e${index}-${edge.src}-${edge.dst}`,
          source: edge.src,
          target: edge.dst,
          label: relLabel[edge.rel] ?? edge.rel,
          type: "default",
          animated,
          labelShowBg: false,
          labelStyle: { fontSize: 10, fontWeight: 600, fill: color },
          style: { stroke: color, strokeWidth: 2, strokeOpacity: animated ? 0.9 : 0.55 },
          markerEnd: { type: MarkerType.ArrowClosed, color, width: 14, height: 14 },
        } satisfies ReactFlowEdge;
      }),
    );
  }, [viewNodes, viewEdges, nodesById, setFlowNodes, setFlowEdges]);

  return (
    <>
      <ReactFlow
        nodes={flowNodes}
        edges={flowEdges}
        onNodesChange={onNodesChange}
        onEdgesChange={onEdgesChange}
        onNodeClick={(_, node) => setSelected(node.data.node)}
        nodeTypes={NODE_TYPES}
        fitView
        fitViewOptions={{ padding: 0.2 }}
        proOptions={{ hideAttribution: true }}
        onlyRenderVisibleElements
        minZoom={0.1}
        className="!bg-[#f0f2f7] dark:!bg-neutral-950"
      >
        <Background
          variant={BackgroundVariant.Dots}
          gap={16}
          size={1}
          className="text-neutral-400/50 dark:text-neutral-700/60"
        />
        <Controls
          showInteractive={false}
          className="!rounded-lg !border !shadow-sm [&>button]:!border-border [&>button]:!bg-card [&>button:hover]:!bg-accent [&_svg]:!fill-foreground"
        />
        <MiniMap
          pannable
          zoomable
          className="!bg-card !rounded-lg !border !shadow-sm"
          maskColor="rgb(148 163 184 / 0.18)"
          nodeColor={(node) => {
            const data = node.data as NodeData | undefined;
            const kind = data?.node ? displayKind(data.node) : "intent";
            return KIND_META[kind]?.hex ?? "#94a3b8";
          }}
          nodeStrokeWidth={0}
          nodeBorderRadius={4}
        />
        <Panel position="top-left">
          <div className="bg-card/95 flex flex-col gap-2.5 rounded-lg border p-3 text-xs shadow-sm backdrop-blur">
            {empty ? <span className="text-muted-foreground">{emptyHint}</span> : null}
            <div className="flex flex-wrap gap-x-3 gap-y-1.5">
              {(["begin", "goal", "intent", "fact", "finding", "hint", "digest"] as ExploreKind[]).map((kind) => {
                const meta = KIND_META[kind];
                const Icon = meta.icon;
                return (
                  <span key={kind} className="text-foreground inline-flex items-center gap-1.5">
                    <span className={cn("flex size-4 items-center justify-center rounded", meta.iconBg)}>
                      <Icon className="size-2.5 text-white" />
                    </span>
                    {meta.label}
                  </span>
                );
              })}
            </div>
            <div className="border-border/60 text-muted-foreground flex flex-wrap gap-x-3 gap-y-1.5 border-t pt-2">
              {Object.entries(relLabel).map(([rel, label]) => (
                <span key={rel} className="inline-flex items-center gap-1.5">
                  <span className="h-0.5 w-4 rounded-full" style={{ backgroundColor: relColor[rel] }} />
                  {label}
                </span>
              ))}
            </div>
          </div>
        </Panel>
      </ReactFlow>
      <NodeDetailSheet
        node={selected}
        taskId={taskId}
        nodesById={nodesById}
        onSelect={setSelected}
        onOpenChange={(open) => !open && setSelected(null)}
      />
    </>
  );
}

// Shared canvas for the full task graph and the finding lineage view.
export function ExplorationGraph({
  nodes,
  edges,
  taskId,
  className,
  emptyHint,
}: {
  nodes: TaskNode[];
  edges: Edge[];
  taskId?: string;
  className?: string;
  emptyHint?: string;
}) {
  return (
    <div className={cn("w-full overflow-hidden rounded-xl", className)}>
      <ReactFlowProvider>
        <ExplorationGraphInner nodes={nodes} edges={edges} taskId={taskId} emptyHint={emptyHint} />
      </ReactFlowProvider>
    </div>
  );
}
