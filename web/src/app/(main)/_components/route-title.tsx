// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { usePathname } from "next/navigation";

import { APP_CONFIG } from "@/config/app-config";

const labels: Record<string, string> = {
  "/login": "Sign in",
  "/setup": "Setup",
  "/dashboard": "Dashboard",
  "/chat": "Sessions",
  "/function/assets": "Assets",
  "/function/commands": "Tool Runs",
  "/function/findings": "Findings",
  "/function/findings/detail": "Finding Detail",
  "/function/llm-records": "LLM Records",
  "/function/sync": "Asset Sync",
  "/function/tasks": "Tasks",
  "/function/tasks/detail": "Task Detail",
  "/function/traffic": "Traffic",
  "/function/workspace": "Files",
  "/system/agents": "Agent Definitions",
  "/system/agents/detail": "Agent Detail",
  "/system/intercept": "Interception Rules",
  "/system/intercept/approvals": "Approvals",
  "/system/intercept/assets": "Asset Blocking",
  "/system/llm": "LLM Profiles",
  "/system/logs": "Logs",
  "/system/mcp": "MCP Servers",
  "/system/notify": "Notifications",
  "/system/operators": "Operators",
  "/system/settings": "System Settings",
  "/system/skills": "Skills",
  "/system/tools": "Tools",
};

export function routeTitle(pathname: string) {
  const path = pathname.replace(/[?#].*$/, "").replace(/\/+$/, "");
  const label = Object.hasOwn(labels, path) ? labels[path] : undefined;
  return label ? `${label} · ${APP_CONFIG.name}` : APP_CONFIG.meta.title;
}

export function RouteTitle() {
  return <title>{routeTitle(usePathname())}</title>;
}
