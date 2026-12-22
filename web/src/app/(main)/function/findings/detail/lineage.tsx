// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import dynamic from "next/dynamic";

import { api } from "@/lib/api";

import { ReadStatus, useResource } from "../../tasks/detail/resource";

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

// The task's origin-to-finding slice drawn on the same canvas as the full graph.
export function FindingLineageView({ findingId, taskId }: { findingId: string; taskId?: string }) {
  const graph = useResource(findingId, () => api.findingLineage(findingId));
  if (!graph.data) return <ReadStatus resource={graph} label="finding lineage" />;
  return (
    <ExplorationGraph
      nodes={graph.data.nodes ?? []}
      edges={graph.data.edges ?? []}
      taskId={taskId}
      className="h-[68vh]"
      emptyHint="No lineage recorded for this finding."
    />
  );
}
