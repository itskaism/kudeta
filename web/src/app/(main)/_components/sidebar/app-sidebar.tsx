// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import Link from "next/link";

import { useShallow } from "zustand/react/shallow";

import { KudetaMark } from "@/components/kudeta-mark";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";
import { APP_CONFIG } from "@/config/app-config";
import { useCurrentUser } from "@/hooks/use-current-user";
import { type NavGroup, recordsHubLinkItem, resolvePrimaryNavItems } from "@/navigation/sidebar/sidebar-items";
import { usePreferencesStore } from "@/stores/preferences/preferences-provider";

import { NavMain } from "./nav-main";
import { NavUser } from "./nav-user";
import { SearchTrigger } from "./search-dialog";

// Variant and collapse mode follow the preference store once its DOM hydration
// has run; before that the props supplied by the layout are authoritative.
export function AppSidebar({ ...props }: React.ComponentProps<typeof Sidebar>) {
  const currentUser = useCurrentUser();
  const primaryGroups: NavGroup[] = [
    {
      id: 1,
      items: resolvePrimaryNavItems(currentUser.role),
    },
  ];
  const secondaryGroups: NavGroup[] = [
    {
      id: 2,
      items: [recordsHubLinkItem],
    },
  ];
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
              <Link prefetch={false} href="/chat" aria-label={APP_CONFIG.name}>
                <KudetaMark className="size-5 shrink-0" />
                <span className="font-heading font-semibold text-xl tracking-tight group-data-[collapsible=icon]:hidden">
                  {APP_CONFIG.name}
                </span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent className="justify-between">
        <NavMain items={primaryGroups} />
        <div className="mt-auto border-t pt-1">
          <NavMain items={secondaryGroups} />
          <SidebarGroup className="pt-0">
            <SidebarGroupContent>
              <SidebarMenu>
                <SidebarMenuItem>
                  <SearchTrigger sidebar />
                </SidebarMenuItem>
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        </div>
      </SidebarContent>
      <SidebarFooter className="border-t">
        <NavUser user={currentUser} />
      </SidebarFooter>
    </Sidebar>
  );
}
