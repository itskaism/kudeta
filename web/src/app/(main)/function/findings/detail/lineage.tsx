// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { ExplorationGraph } from "@/components/exploration-graph";
import { api } from "@/lib/api";
import type { Edge, TaskNode } from "@/lib/types";

// The task's origin-to-finding slice drawn on the same canvas as the full graph.
export function FindingLineageView({ findingId }: { findingId: string }) {
  const [nodes, setNodes] = React.useState<TaskNode[]>([]);
  const [edges, setEdges] = React.useState<Edge[]>([]);
  const [loaded, setLoaded] = React.useState(false);

  React.useEffect(() => {
    let alive = true;
    api
      .findingLineage(findingId)
      .then((graph) => {
        if (!alive) return;
        setNodes(graph.nodes ?? []);
        setEdges(graph.edges ?? []);
      })
      .catch(() => {
        /* Keep the empty graph hint. */
      })
      .finally(() => {
        if (alive) setLoaded(true);
      });
    return () => {
      alive = false;
    };
  }, [findingId]);

  if (loaded && nodes.length === 0) {
    return (
      <p className="text-muted-foreground p-6 text-sm">
        No lineage to display (this vulnerability is not linked to an exploration node, or its task has been deleted).
      </p>
    );
  }

  return (
    <ExplorationGraph nodes={nodes} edges={edges} className="h-[68vh]" emptyHint={loaded ? "No lineage" : "Loading…"} />
  );
}
