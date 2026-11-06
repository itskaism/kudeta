// SPDX-License-Identifier: AGPL-3.0-or-later
import type { NewAssetType } from "@/lib/types";

const ASSET_TYPE_LABELS: Record<NewAssetType, string> = {
  app: "App",
  endpoint: "Endpoint",
  ip: "IP",
  root_domain: "Root domain",
  service: "Service",
  subdomain: "Subdomain",
};

const ASSET_SOURCE_LABELS: Record<string, string> = {
  agent: "Agent-discovered",
  anchor: "Blackboard anchor",
  api: "Assets API",
  company: "Company association",
  legacy: "Legacy association",
  manual: "Manually added",
  system: "System association",
  task: "Task initialization",
};

export function taskAssetTypeLabel(type: NewAssetType): string {
  return ASSET_TYPE_LABELS[type];
}

export function taskAssetSourceLabel(source: string): string {
  return ASSET_SOURCE_LABELS[source] ?? source;
}
