// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Link from "next/link";
import { usePathname } from "next/navigation";

import { ChevronRight } from "lucide-react";
import { useTranslations } from "next-intl";

import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  useSidebar,
} from "@/components/ui/sidebar";
import { cn } from "@/lib/utils";
import {
  isNavLinkActive,
  type NavBadge,
  type NavGroup,
  type NavMainLinkItem,
  type NavMainParentItem,
  type NavSubItem,
} from "@/navigation/sidebar/sidebar-items";

import { useNavRowOpen } from "./use-nav-row-open";

interface NavMainProps {
  readonly items: readonly NavGroup[];
  readonly userKey?: string;
}

interface ParentProps {
  item: NavMainParentItem;
  activeId?: string;
  onNavigate: () => void;
}

function useNavLabel() {
  const t = useTranslations("nav");
  return (key: string, fallback: string) => (t.has(key) ? t(key) : fallback);
}

function CollapsedIconFallback({ title }: { title: string }) {
  return (
    <span className="flex size-4 shrink-0 items-center justify-center rounded-xs font-medium text-[10px] outline">
      {title.slice(0, 1)}
    </span>
  );
}

export function NavMain({ items, userKey }: NavMainProps) {
  const label = useNavLabel();
  const pathname = usePathname();
  const { state, isMobile, setOpenMobile } = useSidebar();
  const collapsedDesktop = state === "collapsed" && !isMobile;
  const previousPath = React.useRef(pathname);

  const closeMobile = React.useCallback(() => {
    setOpenMobile(false);
  }, [setOpenMobile]);

  React.useEffect(() => {
    if (previousPath.current !== pathname) {
      previousPath.current = pathname;
      setOpenMobile(false);
    }
  }, [pathname, setOpenMobile]);

  return (
    <nav aria-label="Main">
      {items.map((group) => (
        <SidebarGroup
          key={group.id}
          className={group.label ? undefined : "border-sidebar-border mx-2 mt-1 w-auto border-t px-0 pt-2"}
        >
          {group.label && (
            <SidebarGroupLabel className="text-muted-foreground px-2 text-xs font-medium group-data-[collapsible=icon]:pointer-events-none">
              {label(`group.${group.label.toLowerCase()}`, group.label)}
            </SidebarGroupLabel>
          )}
          <SidebarGroupContent>
            <SidebarMenu>
              {group.items.map((item) => {
                if (!item.subItems) {
                  return (
                    <NavLinkItem
                      key={item.id}
                      item={item}
                      isActive={isNavLinkActive(item, pathname)}
                      showIconFallback={collapsedDesktop}
                      onNavigate={closeMobile}
                    />
                  );
                }
                const activeId = item.subItems.find((sub) => isNavLinkActive(sub, pathname))?.id;
                return collapsedDesktop ? (
                  <NavDropdownItem key={item.id} item={item} activeId={activeId} onNavigate={closeMobile} />
                ) : (
                  <NavCollapsibleItem
                    key={`${userKey}:${item.id}`}
                    item={item}
                    activeId={activeId}
                    userKey={userKey}
                    onNavigate={closeMobile}
                  />
                );
              })}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      ))}
    </nav>
  );
}

function NavLinkItem({
  item,
  isActive,
  showIconFallback,
  onNavigate,
}: {
  item: NavMainLinkItem;
  isActive: boolean;
  showIconFallback: boolean;
  onNavigate: () => void;
}) {
  const label = useNavLabel();
  const title = label(`item.${item.id}`, item.title);
  const Icon = item.icon;

  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild aria-disabled={item.disabled} tooltip={title} isActive={isActive}>
        <Link
          prefetch={false}
          href={item.url}
          aria-current={isActive ? "page" : undefined}
          target={item.newTab ? "_blank" : undefined}
          rel={item.newTab ? "noreferrer" : undefined}
          onClick={() => {
            if (!item.disabled) onNavigate();
          }}
        >
          {Icon ? <Icon /> : showIconFallback ? <CollapsedIconFallback title={title} /> : null}
          <span>{title}</span>
        </Link>
      </SidebarMenuButton>
      <NavItemBadge badge={item.badge} />
    </SidebarMenuItem>
  );
}

function NavDropdownItem({ item, activeId, onNavigate }: ParentProps) {
  const label = useNavLabel();
  const title = label(`item.${item.id}`, item.title);
  const Icon = item.icon;

  function renderLink(subItem: NavSubItem) {
    const active = activeId === subItem.id;
    const SubIcon = subItem.icon;
    return (
      <DropdownMenuItem
        key={subItem.id}
        asChild
        disabled={subItem.disabled}
        className={cn(active && "bg-accent font-medium")}
      >
        <Link
          prefetch={false}
          href={subItem.url}
          target={subItem.newTab ? "_blank" : undefined}
          rel={subItem.newTab ? "noreferrer" : undefined}
          aria-current={active ? "page" : undefined}
          onClick={() => {
            if (!subItem.disabled) onNavigate();
          }}
        >
          {SubIcon && <SubIcon />}
          <span>{label(`item.${subItem.id}`, subItem.title)}</span>
        </Link>
      </DropdownMenuItem>
    );
  }

  return (
    <SidebarMenuItem>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <SidebarMenuButton tooltip={title} isActive={!!activeId} disabled={item.disabled}>
            {Icon ? <Icon /> : <CollapsedIconFallback title={title} />}
            <span>{title}</span>
          </SidebarMenuButton>
        </DropdownMenuTrigger>
        <DropdownMenuContent side="right" align="start" sideOffset={8} className="w-56">
          <DropdownMenuLabel>{title}</DropdownMenuLabel>
          {item.subSections && item.subSections.length > 1 ? (
            item.subSections.map((section) => (
              <DropdownMenuGroup key={section.id}>
                <DropdownMenuSeparator />
                <DropdownMenuLabel className="text-muted-foreground text-xs font-medium">
                  {label(`group.${section.id}`, section.label)}
                </DropdownMenuLabel>
                {section.items.map(renderLink)}
              </DropdownMenuGroup>
            ))
          ) : (
            <DropdownMenuGroup>{item.subItems.map(renderLink)}</DropdownMenuGroup>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </SidebarMenuItem>
  );
}

function NavCollapsibleItem({ item, activeId, userKey, onNavigate }: ParentProps & { userKey?: string }) {
  const label = useNavLabel();
  const title = label(`item.${item.id}`, item.title);
  const Icon = item.icon;
  const [open, setOpen] = useNavRowOpen(item.id, !!activeId, userKey);

  function renderLink(subItem: NavSubItem) {
    const active = activeId === subItem.id;
    const SubIcon = subItem.icon;
    return (
      <SidebarMenuSubItem key={subItem.id}>
        <SidebarMenuSubButton asChild aria-disabled={subItem.disabled} isActive={active}>
          <Link
            prefetch={false}
            href={subItem.url}
            target={subItem.newTab ? "_blank" : undefined}
            rel={subItem.newTab ? "noreferrer" : undefined}
            aria-current={active ? "page" : undefined}
            onClick={() => {
              if (!subItem.disabled) onNavigate();
            }}
          >
            {SubIcon && <SubIcon />}
            <span>{label(`item.${subItem.id}`, subItem.title)}</span>
          </Link>
        </SidebarMenuSubButton>
      </SidebarMenuSubItem>
    );
  }

  return (
    <Collapsible asChild open={open} onOpenChange={setOpen} className="group/collapsible">
      <SidebarMenuItem>
        <CollapsibleTrigger asChild>
          <SidebarMenuButton tooltip={title} isActive={!!activeId && !open} disabled={item.disabled}>
            {Icon && <Icon />}
            <span className="min-w-0 flex-1 truncate">{title}</span>
            <ChevronRight className="ml-auto size-4 shrink-0 group-data-[state=open]/collapsible:rotate-90" />
          </SidebarMenuButton>
        </CollapsibleTrigger>
        <NavItemBadge badge={item.badge} />
        <CollapsibleContent>
          <SidebarMenuSub className="me-0 pe-0">
            {item.subSections && item.subSections.length > 1
              ? item.subSections.map((section) => (
                  <React.Fragment key={section.id}>
                    <li className="text-muted-foreground px-2 pt-2 first:pt-1 text-xs font-medium">
                      {label(`group.${section.id}`, section.label)}
                    </li>
                    {section.items.map(renderLink)}
                  </React.Fragment>
                ))
              : item.subItems.map(renderLink)}
          </SidebarMenuSub>
        </CollapsibleContent>
      </SidebarMenuItem>
    </Collapsible>
  );
}

function NavItemBadge({ badge }: { badge?: NavBadge }) {
  if (!badge) return null;
  return (
    <SidebarMenuBadge
      className={cn(
        "rounded-sm border capitalize",
        badge === "new" &&
          "border-green-600 text-green-600 peer-hover/menu-button:text-green-600 peer-data-[active=true]/menu-button:text-green-600",
        badge === "soon" && "border-muted-foreground text-muted-foreground",
      )}
    >
      {badge}
    </SidebarMenuBadge>
  );
}
