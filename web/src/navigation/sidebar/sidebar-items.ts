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

export interface NavSubSection {
  id: string;
  label: string;
  items: NavSubItem[];
}

export interface NavMainParentItem extends NavItemBase {
  subItems: NavSubItem[];
  subSections?: NavSubSection[];
}

export type NavMainItem = NavMainLinkItem | NavMainParentItem;

export interface NavGroup {
  id: number;
  label?: string;
  items: NavMainItem[];
}

// Search and the sidebar share destination URLs and role restrictions.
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

function destination(id: string): NavMainLinkItem {
  const item = registryById.get(id);
  if (!item) throw new Error(`Unknown sidebar destination: ${id}`);
  return item;
}

export function buildLeftSidebarGroups(role?: string): NavGroup[] {
  function visible(...ids: string[]) {
    return ids.map(destination).filter((item) => role === "admin" || !item.adminOnly);
  }

  function row(item: NavMainParentItem): NavMainItem[] {
    if (!item.subItems.length) return [];
    return item.subItems.length === 1 ? [item.subItems[0]] : [item];
  }

  const subSections = [
    { id: "operations", label: "Operations", items: visible("tasks", "findings", "commands") },
    {
      id: "telemetry",
      label: "Telemetry & files",
      items: visible("traffic", "llm-records", "assets", "sync", "workspace"),
    },
  ].filter((section) => section.items.length > 0);

  return [
    {
      id: 1,
      label: "Workspace",
      items: [
        { ...destination("chat"), id: "sessions" },
        destination("dashboard"),
        ...row({
          id: "records",
          title: "Records",
          icon: Layers,
          subItems: subSections.flatMap((section) => section.items),
          subSections,
        }),
      ],
    },
    {
      id: 2,
      items: [
        ...row({
          id: "models-agents",
          title: "Models & agents",
          icon: Brain,
          subItems: visible("llm", "agents", "skills"),
        }),
        ...row({ id: "integrations", title: "Integrations", icon: Plug, subItems: visible("mcp", "tools", "notify") }),
        ...row({
          id: "policy-review",
          title: "Policy & review",
          icon: ShieldAlert,
          subItems: visible("intercept", "asset-intercept", "approvals"),
        }),
        ...row({
          id: "administration",
          title: "Administration",
          icon: Settings2,
          subItems: visible("settings", "logs", "operators"),
        }),
      ],
    },
  ];
}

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
  const canonical = DETAIL_PARENT_ROUTE[path] ?? path;
  return canonical === item.url;
}
