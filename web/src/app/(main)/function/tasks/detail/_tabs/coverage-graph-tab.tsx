// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import type { Graph as G6Graph } from "@antv/g6";
import { AppWindow, Building2, Globe, Link2, type LucideIcon, Radio, RefreshCw, Server, Waypoints } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { api } from "@/lib/api";
import type { CoverageAssetRef, CoverageAssetRefs, CoverageGraphEdge, CoverageGraphNode } from "@/lib/types";
import { cn } from "@/lib/utils";

const FOLD_LIMIT = 20;
const FOLD_STEP = 20;

type Kind = CoverageGraphNode["kind"];

type KindMeta = { label: string; icon: LucideIcon; iconBg: string; hex: string; size: number };

const kindMeta: Record<Kind, KindMeta> = {
  company: { label: "Company", icon: Building2, iconBg: "bg-slate-500", hex: "#64748b", size: 46 },
  root_domain: { label: "Root domain", icon: Globe, iconBg: "bg-indigo-500", hex: "#6366f1", size: 38 },
  subdomain: { label: "Subdomain", icon: Waypoints, iconBg: "bg-blue-500", hex: "#3b82f6", size: 30 },
  ip: { label: "IP", icon: Server, iconBg: "bg-cyan-600", hex: "#0891b2", size: 28 },
  service: { label: "Service", icon: Radio, iconBg: "bg-amber-500", hex: "#f59e0b", size: 26 },
  app: { label: "App", icon: AppWindow, iconBg: "bg-fuchsia-500", hex: "#d946ef", size: 26 },
  endpoint: { label: "Endpoint", icon: Link2, iconBg: "bg-rose-500", hex: "#f43f5e", size: 20 },
};

function svgUri(inner: string, filled = false): string {
  const attrs = filled
    ? 'fill="#fff" stroke="none"'
    : 'fill="none" stroke="#fff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"';
  return `data:image/svg+xml,${encodeURIComponent(
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" ${attrs}>${inner}</svg>`,
  )}`;
}

const KIND_ICON: Record<Kind, string> = {
  company: svgUri(
    '<path d="M10 12h4"/><path d="M10 8h4"/><path d="M14 21v-3a2 2 0 0 0-4 0v3"/><path d="M6 10H4a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V9a2 2 0 0 0-2-2h-2"/><path d="M6 21V5a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v16"/>',
  ),
  root_domain: svgUri(
    '<circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/>',
  ),
  subdomain: svgUri(
    '<path d="m10.586 5.414-5.172 5.172"/><path d="m18.586 13.414-5.172 5.172"/><path d="M6 12h12"/><circle cx="12" cy="20" r="2"/><circle cx="12" cy="4" r="2"/><circle cx="20" cy="12" r="2"/><circle cx="4" cy="12" r="2"/>',
  ),
  ip: svgUri(
    '<rect width="20" height="8" x="2" y="2" rx="2" ry="2"/><rect width="20" height="8" x="2" y="14" rx="2" ry="2"/><line x1="6" x2="6.01" y1="6" y2="6"/><line x1="6" x2="6.01" y1="18" y2="18"/>',
  ),
  service: svgUri(
    '<path d="M16.247 7.761a6 6 0 0 1 0 8.478"/><path d="M19.075 4.933a10 10 0 0 1 0 14.134"/><path d="M4.925 19.067a10 10 0 0 1 0-14.134"/><path d="M7.753 16.239a6 6 0 0 1 0-8.478"/><circle cx="12" cy="12" r="2"/>',
  ),
  app: svgUri(
    '<rect x="2" y="4" width="20" height="16" rx="2"/><path d="M10 4v4"/><path d="M2 8h20"/><path d="M6 4v4"/>',
  ),
  endpoint: svgUri(
    '<path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/>',
  ),
};

const FOLD_ICON = svgUri(
  '<circle cx="5" cy="12" r="1.6"/><circle cx="12" cy="12" r="1.6"/><circle cx="19" cy="12" r="1.6"/>',
  true,
);

type FoldNode = {
  fold: true;
  key: string;
  groupId: string;
  parentKey: string;
  kind: Kind;
  hidden: CoverageGraphNode[];
};
type AssetRenderNode = { fold: false; key: string; kind: Kind; node: CoverageGraphNode };
type RenderNode = AssetRenderNode | FoldNode;

function sortChildren(left: CoverageGraphNode, right: CoverageGraphNode): number {
  if (left.tested !== right.tested) return left.tested ? -1 : 1;
  return (left.label || "").localeCompare(right.label || "");
}

function computeVisible(
  nodes: CoverageGraphNode[],
  edges: CoverageGraphEdge[],
  expanded: Map<string, number>,
): { renderNodes: RenderNode[]; renderEdges: CoverageGraphEdge[] } {
  const byKey = new Map(nodes.map((node) => [node.key, node]));
  const parentOf = new Map<string, string>();
  const childrenOf = new Map<string, string[]>();
  for (const edge of edges) {
    if (!byKey.has(edge.src) || !byKey.has(edge.dst)) continue;
    if (!parentOf.has(edge.src)) parentOf.set(edge.src, edge.dst);
    const children = childrenOf.get(edge.dst);
    if (children) children.push(edge.src);
    else childrenOf.set(edge.dst, [edge.src]);
  }

  const renderNodes: RenderNode[] = [];
  const visible = new Set<string>();
  const foldNodes: FoldNode[] = [];
  const queue: string[] = [];
  for (const node of nodes) {
    if (!parentOf.has(node.key)) {
      queue.push(node.key);
      visible.add(node.key);
    }
  }

  for (let index = 0; index < queue.length; index++) {
    const parent = queue[index];
    const kids = childrenOf.get(parent) ?? [];
    if (kids.length === 0) continue;
    const groups = new Map<Kind, CoverageGraphNode[]>();
    for (const childKey of kids) {
      const child = byKey.get(childKey);
      if (!child) continue;
      const group = groups.get(child.kind);
      if (group) group.push(child);
      else groups.set(child.kind, [child]);
    }
    for (const [kind, group] of groups) {
      group.sort(sortChildren);
      const groupId = `${parent}::${kind}`;
      const shown = expanded.get(groupId) ?? FOLD_LIMIT;
      for (const child of group.slice(0, shown)) {
        if (!visible.has(child.key)) {
          visible.add(child.key);
          queue.push(child.key);
        }
      }
      const hidden = group.slice(shown);
      if (hidden.length > 0) {
        foldNodes.push({ fold: true, key: `fold:${groupId}`, groupId, parentKey: parent, kind, hidden });
      }
    }
  }

  for (const node of nodes) {
    if (visible.has(node.key)) renderNodes.push({ fold: false, key: node.key, kind: node.kind, node });
  }
  const renderEdges = edges.filter((edge) => visible.has(edge.src) && visible.has(edge.dst));
  for (const fold of foldNodes) {
    renderNodes.push(fold);
    renderEdges.push({ src: fold.key, dst: fold.parentKey });
  }
  return { renderNodes, renderEdges };
}

type G6NodeDatum = {
  id: string;
  kind: Kind;
  fold: boolean;
  tested: boolean;
  inScope: boolean;
  lbl: string;
  size: number;
};

function trunc(value: string, max = 26): string {
  return value.length > max ? `${value.slice(0, max - 1)}…` : value;
}

function graphLabel(node: CoverageGraphNode): string {
  if (node.kind === "service") {
    const parts: string[] = [];
    if (node.port) parts.push(`:${node.port}`);
    if (node.page_title) parts.push(node.page_title);
    if (node.status_code) parts.push(String(node.status_code));
    return parts.length ? parts.join(" · ") : (node.domain ?? node.ip ?? node.label);
  }
  if (node.kind === "endpoint" && node.url) {
    try {
      return new URL(node.url).pathname || "/";
    } catch {
      // Invalid URL: fall back to the supplied label.
    }
  }
  return node.label;
}

function toG6Nodes(renderNodes: RenderNode[]): G6NodeDatum[] {
  return renderNodes.map((renderNode) => {
    if (renderNode.fold) {
      return {
        id: renderNode.key,
        kind: renderNode.kind,
        fold: true,
        tested: false,
        inScope: false,
        lbl: `${renderNode.hidden.length} more ${kindMeta[renderNode.kind].label}`,
        size: 24,
      };
    }
    return {
      id: renderNode.key,
      kind: renderNode.kind,
      fold: false,
      tested: renderNode.node.tested,
      inScope: renderNode.node.in_scope,
      lbl: trunc(graphLabel(renderNode.node) || kindMeta[renderNode.kind].label),
      size: kindMeta[renderNode.kind].size,
    };
  });
}

const nd = (datum: unknown) => datum as G6NodeDatum;

function nodeFill(datum: G6NodeDatum): string {
  if (datum.fold) return "#f1f5f9";
  if (!datum.inScope) return "#e2e8f0";
  if (datum.tested) return kindMeta[datum.kind].hex;
  return "#94a3b8";
}

function nodeStroke(datum: G6NodeDatum): string {
  if (datum.fold || !datum.inScope) return "#94a3b8";
  if (datum.tested) return "#0f766e";
  return "#64748b";
}

function DetailRow({ label, children }: { label: string; children: React.ReactNode }) {
  if (children === "") return null;
  return (
    <div className="flex items-start gap-3 py-1 text-sm">
      <span className="text-muted-foreground w-16 shrink-0">{label}</span>
      <span className="text-foreground min-w-0 flex-1 break-words">{children}</span>
    </div>
  );
}

function RefList({ title, items }: { title: string; items: CoverageAssetRef[] }) {
  if (items.length === 0) return null;
  return (
    <div>
      <h4 className="text-muted-foreground mb-1 text-xs font-medium">
        {title} ({items.length})
      </h4>
      <div className="flex flex-col gap-1">
        {items.map((ref) => (
          <div
            key={`${ref.kind}-${ref.id}`}
            className="flex flex-wrap items-start gap-2 rounded-md bg-muted/50 px-2 py-1.5 text-xs"
          >
            <span className="font-mono text-muted-foreground shrink-0">#{ref.id}</span>
            {ref.state && <span className="text-muted-foreground shrink-0">{ref.state}</span>}
            <span className="text-foreground min-w-32 flex-1 break-words">{ref.summary || "—"}</span>
            {ref.inherited && ref.source_task_id && (
              <Badge variant="outline" className="shrink-0">
                Source #{ref.source_task_id} · read-only
              </Badge>
            )}
          </div>
        ))}
      </div>
    </div>
  );
}

function AssetSheet({
  node,
  taskId,
  onOpenChange,
}: {
  node: CoverageGraphNode | null;
  taskId: string;
  onOpenChange: (open: boolean) => void;
}) {
  const meta = node ? kindMeta[node.kind] : null;
  const Icon = meta?.icon;
  const [refs, setRefs] = React.useState<CoverageAssetRefs | null>(null);

  React.useEffect(() => {
    setRefs(null);
    if (!node?.asset_id) return;
    let cancelled = false;
    api
      .taskAssetRefs(taskId, node.asset_id)
      .then((value) => {
        if (!cancelled) setRefs(value);
      })
      .catch(() => {
        // No refs or an error: skip the section.
      });
    return () => {
      cancelled = true;
    };
  }, [node, taskId]);

  return (
    <Sheet open={node !== null} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-md">
        {node && meta && Icon && (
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
                  <span className="text-muted-foreground truncate font-mono text-xs" title={node.label}>
                    {node.label}
                  </span>
                </div>
              </div>
            </SheetHeader>
            <ScrollArea className="min-h-0 flex-1">
              <div className="flex w-full min-w-0 flex-col gap-4 p-4">
                <section>
                  <h4 className="text-muted-foreground mb-1 text-xs font-medium">Properties</h4>
                  <DetailRow label="Type">{meta.label}</DetailRow>
                  <DetailRow label="Test status">
                    {node.in_scope ? (
                      node.tested ? (
                        <span className="text-emerald-600 dark:text-emerald-400">Tested</span>
                      ) : (
                        <span className="text-neutral-500">Untested</span>
                      )
                    ) : (
                      <span className="text-neutral-400">Out of scope (connecting node)</span>
                    )}
                  </DetailRow>
                  <DetailRow label="Domain">{node.domain}</DetailRow>
                  <DetailRow label="Root domain">{node.root_domain}</DetailRow>
                  <DetailRow label="IP">{node.ip}</DetailRow>
                  <DetailRow label="Port">{node.port ? node.port : undefined}</DetailRow>
                  <DetailRow label="URL">
                    {node.url ? <span className="font-mono text-xs break-all">{node.url}</span> : undefined}
                  </DetailRow>
                  <DetailRow label="Title">{node.page_title}</DetailRow>
                  <DetailRow label="Status code">{node.status_code ? node.status_code : undefined}</DetailRow>
                  <DetailRow label="App">{node.app_name}</DetailRow>
                  <DetailRow label="Asset ID">
                    {node.asset_id ? <span className="font-mono text-xs">{node.asset_id}</span> : undefined}
                  </DetailRow>
                </section>
                {refs && (refs.intents.length > 0 || refs.facts.length > 0 || refs.findings.length > 0) && (
                  <section className="flex flex-col gap-3 border-t pt-3">
                    <RefList title="Related intents" items={refs.intents} />
                    <RefList title="Related facts" items={refs.facts} />
                    <RefList title="Related findings" items={refs.findings} />
                  </section>
                )}
                <section className="border-t pt-3">
                  <h4 className="text-muted-foreground mb-1.5 text-xs font-medium">Raw data</h4>
                  <pre className="bg-muted/50 text-foreground max-w-full overflow-hidden rounded-md border p-3 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap">
                    {JSON.stringify(node, null, 2)}
                  </pre>
                </section>
              </div>
            </ScrollArea>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

function FoldSheet({
  fold,
  onOpenChange,
  onShowMore,
  onPick,
}: {
  fold: FoldNode | null;
  onOpenChange: (open: boolean) => void;
  onShowMore: (groupId: string) => void;
  onPick: (node: CoverageGraphNode) => void;
}) {
  const meta = fold ? kindMeta[fold.kind] : null;
  const Icon = meta?.icon;
  return (
    <Sheet open={fold !== null} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-md">
        {fold && meta && Icon && (
          <>
            <SheetHeader className="border-b p-4">
              <SheetTitle className="text-base">
                Hidden {meta.label} ({fold.hidden.length})
              </SheetTitle>
              <p className="text-muted-foreground text-xs">
                Tested items are shown first. Click "Show more" to pull the next batch into the graph.
              </p>
            </SheetHeader>
            <ScrollArea className="min-h-0 flex-1">
              <div className="flex flex-col gap-1 p-3">
                {fold.hidden.map((node) => (
                  <button
                    key={node.key}
                    type="button"
                    onClick={() => onPick(node)}
                    className="hover:bg-accent flex items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm"
                  >
                    <span
                      className={cn(
                        "flex size-5 shrink-0 items-center justify-center rounded",
                        node.tested ? meta.iconBg : "bg-neutral-400 dark:bg-neutral-600",
                      )}
                    >
                      <Icon className="size-3 text-white" />
                    </span>
                    <span className="min-w-0 flex-1 truncate font-mono text-xs" title={node.label}>
                      {node.label}
                    </span>
                    {node.tested && <span className="size-1.5 shrink-0 rounded-full bg-emerald-500" />}
                  </button>
                ))}
              </div>
            </ScrollArea>
            <div className="border-t p-3">
              <Button className="w-full" variant="outline" onClick={() => onShowMore(fold.groupId)}>
                Show more (+{FOLD_STEP})
              </Button>
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

function GraphInner({ taskId, coverageEnabled = true }: { taskId: string; coverageEnabled?: boolean }) {
  const [data, setData] = React.useState<{ nodes: CoverageGraphNode[]; edges: CoverageGraphEdge[] } | null>(null);
  const [expanded, setExpanded] = React.useState<Map<string, number>>(new Map());
  const [selectedAsset, setSelectedAsset] = React.useState<CoverageGraphNode | null>(null);
  const [selectedFoldId, setSelectedFoldId] = React.useState<string | null>(null);
  const [loading, setLoading] = React.useState(true);

  const containerRef = React.useRef<HTMLDivElement>(null);
  const graphRef = React.useRef<G6Graph | null>(null);
  const renderMapRef = React.useRef<Map<string, RenderNode>>(new Map());
  const graphDataRef = React.useRef<{ nodes: G6NodeDatum[]; edges: Array<{ source: string; target: string }> }>({
    nodes: [],
    edges: [],
  });

  const fetchGraph = React.useCallback(() => {
    setLoading(true);
    api
      .taskCoverageGraph(taskId)
      .then((graph) => {
        // Coverage-disabled tasks keep the graph but flatten tested state.
        const nodes = coverageEnabled
          ? (graph.nodes ?? [])
          : (graph.nodes ?? []).map((node) => ({ ...node, tested: false }));
        setData({ nodes, edges: graph.edges ?? [] });
      })
      .catch(() => {
        // Keep the previous data.
      })
      .finally(() => setLoading(false));
  }, [taskId, coverageEnabled]);

  React.useEffect(() => {
    fetchGraph();
  }, [fetchGraph]);

  const { renderNodes, renderEdges } = React.useMemo(
    () =>
      data
        ? computeVisible(data.nodes, data.edges, expanded)
        : { renderNodes: [] as RenderNode[], renderEdges: [] as CoverageGraphEdge[] },
    [data, expanded],
  );

  const signature = React.useMemo(
    () =>
      `${renderNodes
        .map((node) => `${node.key}:${node.fold ? "f" : node.node.tested ? "t" : "u"}`)
        .sort()
        .join(",")}|${renderEdges.length}`,
    [renderNodes, renderEdges],
  );

  graphDataRef.current = {
    nodes: toG6Nodes(renderNodes),
    edges: renderEdges.map((edge) => ({ source: edge.src, target: edge.dst })),
  };
  const renderMap = new Map<string, RenderNode>();
  for (const renderNode of renderNodes) renderMap.set(renderNode.key, renderNode);
  renderMapRef.current = renderMap;

  const applyData = React.useCallback(() => {
    const graph = graphRef.current;
    if (!graph || graph.destroyed) return;
    graph.setData(graphDataRef.current);
    // render() runs the force layout asynchronously; teardown can clear its
    // context, so only log errors when the graph is still alive.
    void graph.render().catch((error) => {
      if (!graph.destroyed) console.error("[coverage-graph] render:", error);
    });
  }, []);

  React.useEffect(() => {
    let destroyed = false;
    let graph: G6Graph | null = null;
    void (async () => {
      const { Graph } = await import("@antv/g6");
      if (destroyed || !containerRef.current) return;
      graph = new Graph({
        container: containerRef.current,
        autoResize: true,
        autoFit: "view",
        background: "#f0f2f7",
        node: {
          style: {
            size: (datum: unknown) => nd(datum).size,
            fill: (datum: unknown) => nodeFill(nd(datum)),
            stroke: (datum: unknown) => nodeStroke(nd(datum)),
            lineWidth: (datum: unknown) => (nd(datum).fold || !nd(datum).inScope ? 1 : 1.5),
            lineDash: (datum: unknown) => (nd(datum).fold || !nd(datum).inScope ? [3, 3] : [0]),
            iconSrc: (datum: unknown) => (nd(datum).fold ? FOLD_ICON : KIND_ICON[nd(datum).kind]),
            iconWidth: (datum: unknown) => Math.max(12, nd(datum).size * 0.55),
            iconHeight: (datum: unknown) => Math.max(12, nd(datum).size * 0.55),
            labelText: (datum: unknown) => nd(datum).lbl,
            labelFontSize: 10,
            labelPlacement: "bottom",
            labelFill: "#475569",
            labelBackground: true,
            labelBackgroundFill: "rgba(255,255,255,0.75)",
            labelBackgroundRadius: 3,
            labelPadding: [1, 3],
          },
        },
        edge: {
          style: { stroke: "#cbd5e1", lineWidth: 1, endArrow: false },
        },
        layout: {
          type: "d3-force",
          collide: { radius: (datum: unknown) => (nd(datum).size ? nd(datum).size : 20) + 8 },
          link: {
            distance: (edge: unknown) => {
              const source = (edge as { source: string | { id?: string } }).source;
              const sourceId = typeof source === "string" ? source : (source?.id ?? "");
              const sourceNode = renderMapRef.current.get(sourceId);
              const kind = sourceNode && !sourceNode.fold ? sourceNode.kind : "endpoint";
              return kind === "company" || kind === "root_domain" ? 120 : 60;
            },
          },
          manyBody: { strength: (datum: unknown) => (nd(datum).kind === "endpoint" || nd(datum).fold ? -60 : -200) },
        },
        behaviors: ["drag-element-force", "drag-canvas", "zoom-canvas"],
      });
      graph.on("node:click", (event: unknown) => {
        const id = (event as { target?: { id?: string } }).target?.id;
        if (!id) return;
        const renderNode = renderMapRef.current.get(id);
        if (!renderNode) return;
        if (renderNode.fold) setSelectedFoldId(renderNode.key);
        else setSelectedAsset(renderNode.node);
      });
      graphRef.current = graph;
      applyData();
    })();

    return () => {
      destroyed = true;
      try {
        graph?.stopLayout();
      } catch {
        // The graph may not be built or may have no layout context.
      }
      graph?.destroy();
      graphRef.current = null;
    };
  }, [applyData]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: signature is a deliberate re-layout trigger.
  React.useEffect(() => {
    applyData();
  }, [signature, applyData]);

  const showMore = React.useCallback((groupId: string) => {
    setExpanded((previous) => {
      const next = new Map(previous);
      next.set(groupId, (next.get(groupId) ?? FOLD_LIMIT) + FOLD_STEP);
      return next;
    });
  }, []);

  const selectedFold =
    selectedFoldId != null
      ? ((renderNodes.find((node) => node.fold && node.key === selectedFoldId) as FoldNode | undefined) ?? null)
      : null;

  React.useEffect(() => {
    if (selectedFoldId != null && !selectedFold) setSelectedFoldId(null);
  }, [selectedFoldId, selectedFold]);

  const total = data?.nodes.length ?? 0;
  const tested = data?.nodes.filter((node) => node.in_scope && node.tested).length ?? 0;
  const inScope = data?.nodes.filter((node) => node.in_scope).length ?? 0;

  return (
    <div className="relative h-full w-full">
      <div ref={containerRef} className="h-full w-full" />

      <div className="bg-card/95 pointer-events-auto absolute top-3 left-3 flex max-w-[340px] flex-col gap-2.5 rounded-lg border p-3 text-xs shadow-sm backdrop-blur">
        <div className="flex items-center justify-between gap-3">
          {total > 0 ? (
            <span className="text-muted-foreground">
              In scope <span className="text-foreground font-semibold tabular-nums">{inScope}</span>
              {coverageEnabled && (
                <>
                  {" "}
                  · Tested{" "}
                  <span className="font-semibold tabular-nums text-emerald-600 dark:text-emerald-400">{tested}</span>
                </>
              )}
            </span>
          ) : (
            <span className="text-muted-foreground">
              {loading ? "Loading…" : "No in-scope assets yet (anchor the task scope first)"}
            </span>
          )}
          <Button variant="ghost" size="icon" className="size-6" onClick={fetchGraph} title="Refresh">
            <RefreshCw className={cn("size-3.5", loading && "animate-spin")} />
          </Button>
        </div>
        <div className="flex flex-wrap gap-x-3 gap-y-1.5">
          {(Object.keys(kindMeta) as Kind[]).map((kind) => {
            const meta = kindMeta[kind];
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
          {coverageEnabled && (
            <>
              <span className="inline-flex items-center gap-1.5">
                <span className="size-3 rounded-full bg-emerald-500" /> Tested (highlighted)
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="size-3 rounded-full bg-neutral-400" /> Untested
              </span>
            </>
          )}
          <span className="inline-flex items-center gap-1.5">
            <span className="size-3 rounded-full border border-dashed border-neutral-400 bg-neutral-200" /> Out of scope
          </span>
        </div>
        <p className="text-muted-foreground/80 border-border/60 border-t pt-2 leading-relaxed">
          Force-directed layout; drag nodes and scroll to zoom. The gray "⋯" is a fold node — click it to expand more.
        </p>
      </div>

      <AssetSheet node={selectedAsset} taskId={taskId} onOpenChange={(open) => !open && setSelectedAsset(null)} />
      <FoldSheet
        fold={selectedFold}
        onOpenChange={(open) => !open && setSelectedFoldId(null)}
        onShowMore={showMore}
        onPick={(node) => {
          setSelectedFoldId(null);
          setSelectedAsset(node);
        }}
      />
    </div>
  );
}

export function CoverageGraphTab({ taskId, coverageEnabled = true }: { taskId: string; coverageEnabled?: boolean }) {
  return (
    <Card>
      <CardContent className="p-0">
        <div className="h-[72vh] w-full overflow-hidden rounded-xl">
          <GraphInner taskId={taskId} coverageEnabled={coverageEnabled} />
        </div>
      </CardContent>
    </Card>
  );
}
