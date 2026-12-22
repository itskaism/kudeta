// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import dynamic from "next/dynamic";

import { Card, CardContent } from "@/components/ui/card";
import { api } from "@/lib/api";

import { ReadStatus, useResource } from "../resource";

const ExplorationGraph = dynamic(
  () => import("@/components/exploration-graph").then((module) => module.ExplorationGraph),
  {
    ssr: false,
    loading: () => (
      <p role="status" className="p-4 text-sm text-muted-foreground">
        Loading graph…
      </p>
    ),
  },
);

const POLL_MS = 20_000;

export function GraphTab({ taskId }: { taskId: string }) {
  const graph = useResource(taskId, () => api.explorationGraph(taskId), POLL_MS);
  // Preserve node positions while the user drags an unchanged graph.
  const nodes = graph.data?.nodes ?? [];
  const edges = graph.data?.edges ?? [];
  const signature = JSON.stringify([
    nodes.map((n) => [n.id, n.type, n.state, n.priority, n.payload]),
    edges.map((e) => [e.src, e.dst, e.rel]),
  ]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: only render-affecting fields invalidate the canvas.
  const canvas = React.useMemo(
    () => graph.data && <ExplorationGraph nodes={nodes} edges={edges} taskId={taskId} className="h-[72vh]" />,
    [signature, Boolean(graph.data), taskId],
  );

  return (
    <Card>
      <CardContent className="p-0">
        <ReadStatus resource={graph} label="exploration graph" />
        {canvas}
      </CardContent>
    </Card>
  );
}
