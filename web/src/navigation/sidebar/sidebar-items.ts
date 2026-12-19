// SPDX-License-Identifier: AGPL-3.0-or-later
import {
  Activity,
  Ban,
  BellRing,
  Bot,
  Brain,
  Bug,
  ClipboardList,
  FolderOpen,
  FolderSync,
  Layers,
  LayoutDashboard,
  type LucideIcon,
  MessageSquare,
  Network,
  Plug,
  Radio,
  ScrollText,
  Settings2,
  ShieldAlert,
  Sparkles,
  Target,
  Terminal,
  Users,
  Wrench,
} from "lucide-react";

export type NavBadge = "new" | "soon";

export interface NavSubItem {
  id: string;
  title: string;
  url: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

interface NavItemBase {
  id: string;
  title: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
  /** Hidden for operator accounts; the backend enforces the same split. */
  adminOnly?: boolean;
}

export interface NavMainLinkItem extends NavItemBase {
  url: string;
  subItems?: never;
}

export interface NavMainParentItem extends NavItemBase {
  subItems: NavSubItem[];
}

export type NavMainItem = NavMainLinkItem | NavMainParentItem;

export interface NavGroup {
  id: number;
  label?: string;
  items: NavMainItem[];
}

// Complete 22-destination registry; search palette, records hub, and settings
// hub all project from this single source so roles and URLs never drift.
// Titles are the fallback; components resolve `nav.item.<id>`.
export const sidebarItems: NavGroup[] = [
  {
    id: 1,
    label: "Function",
    items: [
      { id: "dashboard", title: "Dashboard", url: "/dashboard", icon: LayoutDashboard },
      { id: "chat", title: "Sessions", url: "/chat", icon: MessageSquare },
      { id: "tasks", title: "Tasks", url: "/function/tasks", icon: Target },
      { id: "findings", title: "Findings", url: "/function/findings", icon: Bug },
      { id: "traffic", title: "Traffic", url: "/function/traffic", icon: Activity },
      { id: "commands", title: "Tool runs", url: "/function/commands", icon: Terminal },
      { id: "llm-records", title: "LLM records", url: "/function/llm-records", icon: Radio },
      { id: "assets", title: "Assets", url: "/function/assets", icon: Network },
      { id: "sync", title: "Asset sync", url: "/function/sync", icon: FolderSync },
      { id: "workspace", title: "Files", url: "/function/workspace", icon: FolderOpen },
    ],
  },
  {
    id: 2,
    label: "System",
    items: [
      { id: "llm", title: "LLM", url: "/system/llm", icon: Brain, adminOnly: true },
      { id: "agents", title: "Agent definitions", url: "/system/agents", icon: Bot, adminOnly: true },
      { id: "mcp", title: "MCP", url: "/system/mcp", icon: Plug, adminOnly: true },
      { id: "skills", title: "Skills", url: "/system/skills", icon: Sparkles },
      { id: "tools", title: "Tools", url: "/system/tools", icon: Wrench, adminOnly: true },
      { id: "notify", title: "Notifications", url: "/system/notify", icon: BellRing, adminOnly: true },
      { id: "intercept", title: "Interception rules", url: "/system/intercept", icon: ShieldAlert },
      { id: "asset-intercept", title: "Asset blocking", url: "/system/intercept/assets", icon: Ban },
      { id: "approvals", title: "Approvals", url: "/system/intercept/approvals", icon: ClipboardList },
      { id: "logs", title: "Logs", url: "/system/logs", icon: ScrollText },
      { id: "settings", title: "System settings", url: "/system/settings", icon: Settings2, adminOnly: true },
      { id: "operators", title: "Operators", url: "/system/operators", icon: Users, adminOnly: true },
    ],
  },
];

const registryById = new Map<string, NavMainLinkItem>(
  sidebarItems.flatMap((group) =>
    group.items
      .filter((item): item is NavMainLinkItem => !("subItems" in item && item.subItems))
      .map((item) => [item.id, item]),
  ),
);

function pickNavItems(ids: readonly string[]): NavMainLinkItem[] {
  const result: NavMainLinkItem[] = [];
  for (const id of ids) {
    const entry = registryById.get(id);
    if (entry) result.push(entry);
  }
  return result;
}

export interface PrimaryNavItem {
  id: "sessions" | "settings-hub";
  title: string;
  url: string;
  nonAdminUrl?: string;
  icon: LucideIcon;
}

// Only two fixed top-level destinations in the primary rail.
export const primaryNavItems: readonly PrimaryNavItem[] = [
  { id: "sessions", title: "Sessions", url: "/chat", icon: MessageSquare },
  {
    id: "settings-hub",
    title: "Settings",
    url: "/system/settings",
    nonAdminUrl: "/system/skills",
    icon: Settings2,
  },
];

export const recordsHubLinkItem: NavMainLinkItem = {
  id: "records",
  title: "All records",
  url: "/function/tasks",
  icon: Layers,
};

export function resolvePrimaryNavItems(role?: string): NavMainLinkItem[] {
  const isAdmin = role === "admin";
  return primaryNavItems.map((item) => ({
    id: item.id,
    title: item.title,
    url: !isAdmin && item.nonAdminUrl ? item.nonAdminUrl : item.url,
    icon: item.icon,
  }));
}

export const recordsNavItems: NavMainLinkItem[] = pickNavItems([
  "tasks",
  "dashboard",
  "findings",
  "traffic",
  "commands",
  "llm-records",
  "assets",
  "sync",
  "workspace",
]);

export interface SettingsNavGroup {
  id: "models-agents" | "integrations" | "policy-review" | "administration";
  label: string;
  items: NavMainLinkItem[];
}

export const settingsNavGroups: SettingsNavGroup[] = [
  {
    id: "models-agents",
    label: "Models & agents",
    items: pickNavItems(["llm", "agents", "skills"]),
  },
  {
    id: "integrations",
    label: "Integrations",
    items: pickNavItems(["mcp", "tools", "notify"]),
  },
  {
    id: "policy-review",
    label: "Policy & review",
    items: pickNavItems(["intercept", "asset-intercept", "approvals"]),
  },
  {
    id: "administration",
    label: "Administration",
    items: pickNavItems(["logs", "settings", "operators"]),
  },
];

// Explicit detail-to-parent mapping avoids naive prefix collisions such as
// `/system/intercept/approvals` matching `/system/intercept`.
export const DETAIL_PARENT_ROUTE: Readonly<Record<string, string>> = {
  "/function/tasks/detail": "/function/tasks",
  "/function/findings/detail": "/function/findings",
  "/system/agents/detail": "/system/agents",
};

export function normalizePathname(rawPath: string): string {
  let decoded = rawPath;
  try {
    decoded = decodeURIComponent(rawPath);
  } catch {
    decoded = rawPath;
  }
  return decoded.replace(/[?#].*$/, "").replace(/\/+$/, "") || "/";
}

export function isNavLinkActive(item: Pick<NavMainLinkItem, "id" | "url">, rawPath: string): boolean {
  const path = normalizePathname(rawPath);
  if (item.id === "sessions") {
    return path === "/chat" || path === "/function/tasks/detail";
  }
  if (item.id === "records") {
    return path === "/dashboard" || (path.startsWith("/function/") && path !== "/function/tasks/detail");
  }
  if (item.id === "settings-hub") {
    return path.startsWith("/system/");
  }
  const canonical = DETAIL_PARENT_ROUTE[path] ?? path;
  return canonical === item.url;
}
