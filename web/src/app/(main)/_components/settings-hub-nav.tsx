// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";

import { useTranslations } from "next-intl";

import { useCurrentUser } from "@/hooks/use-current-user";
import { cn } from "@/lib/utils";
import { isNavLinkActive, settingsNavGroups } from "@/navigation/sidebar/sidebar-items";

export function SettingsHubNav() {
  const pathname = usePathname();
  const currentUser = useCurrentUser();
  const t = useTranslations("nav");
  const isAdmin = currentUser.role === "admin";

  const visibleGroups = settingsNavGroups
    .map((group) => ({
      ...group,
      items: isAdmin ? group.items : group.items.filter((item) => !item.adminOnly),
    }))
    .filter((group) => group.items.length > 0);

  return (
    <nav
      aria-label="Settings sections"
      className="min-w-0 shrink-0 overflow-x-auto border-b bg-background px-4 py-2.5 md:overflow-visible lg:px-6"
    >
      <div className="flex w-max flex-nowrap items-center gap-x-5 gap-y-2 whitespace-nowrap md:w-auto md:flex-wrap md:whitespace-normal">
        {visibleGroups.map((group) => {
          const groupLabel = t.has(`group.${group.id}`) ? t(`group.${group.id}`) : group.label;
          return (
            <div key={group.id} className="flex flex-nowrap items-center gap-1.5 md:flex-wrap">
              <span className="text-xs font-medium text-muted-foreground">{groupLabel}</span>
              <div className="flex flex-nowrap items-center gap-1 md:flex-wrap">
                {group.items.map((item) => {
                  const active = isNavLinkActive(item, pathname);
                  const label = t.has(`item.${item.id}`) ? t(`item.${item.id}`) : item.title;
                  const Icon = item.icon;
                  return (
                    <Link
                      key={item.id}
                      prefetch={false}
                      href={item.url}
                      aria-current={active ? "page" : undefined}
                      className={cn(
                        "inline-flex min-h-11 scroll-mx-4 items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 md:min-h-8 md:py-1",
                        active
                          ? "bg-primary font-medium text-primary-foreground"
                          : "text-muted-foreground hover:bg-muted hover:text-foreground",
                      )}
                    >
                      {Icon && <Icon className="size-3.5 shrink-0" aria-hidden="true" />}
                      <span>{label}</span>
                    </Link>
                  );
                })}
              </div>
            </div>
          );
        })}
      </div>
    </nav>
  );
}
