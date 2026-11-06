// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { ExplorationGraph } from "@/components/exploration-graph";
import { Card, CardContent } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { Edge, TaskNode } from "@/lib/types";

const POLL_MS = 20_000;

export function GraphTab({ taskId }: { taskId: string }) {
  const [nodes, setNodes] = React.useState<TaskNode[]>([]);
  const [edges, setEdges] = React.useState<Edge[]>([]);
  // Polling must not rebuild the graph while the user drags nodes: compare the
  // render-affecting fields and only commit when they changed.
  const signatureRef = React.useRef("");

  React.useEffect(() => {
    let cancelled = false;
    signatureRef.current = "";

    const load = () => {
      api
        .explorationGraph(taskId)
        .then((graph) => {
          if (cancelled) return;
          const nextNodes = graph.nodes ?? [];
          const nextEdges = graph.edges ?? [];
          const signature = JSON.stringify([
            nextNodes.map((n) => [n.id, n.type, n.state, n.priority, n.payload]),
            nextEdges.map((e) => [e.src, e.dst, e.rel]),
          ]);
          if (signature === signatureRef.current) return;
          signatureRef.current = signature;
          setNodes(nextNodes);
          setEdges(nextEdges);
        })
        .catch(() => {
          // Keep the last good graph; the next poll retries.
        });
    };

    load();
    const timer = setInterval(load, POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [taskId]);

  return (
    <Card>
      <CardContent className="p-0">
        <ExplorationGraph nodes={nodes} edges={edges} className="h-[72vh]" />
      </CardContent>
    </Card>
  );
}
