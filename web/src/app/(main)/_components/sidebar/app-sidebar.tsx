// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { useMemo } from "react";

import Link from "next/link";

import { useShallow } from "zustand/react/shallow";

import { KudetaMark } from "@/components/kudeta-mark";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarRail,
  useSidebar,
} from "@/components/ui/sidebar";
import { APP_CONFIG } from "@/config/app-config";
import { useCurrentUser } from "@/hooks/use-current-user";
import { buildLeftSidebarGroups } from "@/navigation/sidebar/sidebar-items";
import { usePreferencesStore } from "@/stores/preferences/preferences-provider";

import { NavMain } from "./nav-main";
import { NavUser } from "./nav-user";
import { onSidebarKeyDown } from "./sidebar-keys";

// Variant and collapse mode follow the preference store once its DOM hydration
// has run; before that the props supplied by the layout are authoritative.
export function AppSidebar({ ...props }: React.ComponentProps<typeof Sidebar>) {
  const currentUser = useCurrentUser();
  const { setOpenMobile } = useSidebar();
  const groups = useMemo(() => buildLeftSidebarGroups(currentUser.role), [currentUser.role]);
  const { sidebarVariant, sidebarCollapsible, isSynced } = usePreferencesStore(
    useShallow((state) => ({
      sidebarVariant: state.sidebarVariant,
      sidebarCollapsible: state.sidebarCollapsible,
      isSynced: state.isSynced,
    })),
  );

  return (
    <Sidebar
      {...props}
      variant={isSynced ? sidebarVariant : props.variant}
      collapsible={isSynced ? sidebarCollapsible : props.collapsible}
    >
      <SidebarHeader className="border-b px-3 py-3 group-data-[collapsible=icon]:px-0">
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              asChild
              className="group-data-[collapsible=icon]:mx-auto group-data-[collapsible=icon]:justify-center [&_svg]:size-5"
            >
              <Link prefetch={false} href="/chat" aria-label={APP_CONFIG.name} onClick={() => setOpenMobile(false)}>
                <KudetaMark className="size-5 shrink-0" />
                <span className="font-heading font-semibold text-xl tracking-tight group-data-[collapsible=icon]:hidden">
                  {APP_CONFIG.name}
                </span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent onKeyDown={onSidebarKeyDown}>
        <NavMain items={groups} userKey={currentUser.username} />
      </SidebarContent>
      <SidebarFooter className="border-t">
        <NavUser user={currentUser} />
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  );
}
