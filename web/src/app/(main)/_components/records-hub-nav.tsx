// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";

import { useTranslations } from "next-intl";

import { cn } from "@/lib/utils";
import { isNavLinkActive, recordsNavItems } from "@/navigation/sidebar/sidebar-items";

export function RecordsHubNav() {
  const pathname = usePathname();
  const t = useTranslations("nav");

  return (
    <nav
      aria-label="All records"
      className="min-w-0 shrink-0 overflow-x-auto border-b bg-background px-4 py-2 md:overflow-visible lg:px-6"
    >
      <div className="flex w-max flex-nowrap items-center gap-x-2 gap-y-1.5 whitespace-nowrap md:w-auto md:flex-wrap md:whitespace-normal">
        <span className="mr-1 text-xs font-medium text-muted-foreground">
          {t.has("item.records") ? t("item.records") : "All records"}
        </span>
        <div className="flex flex-nowrap items-center gap-1 md:flex-wrap">
          {recordsNavItems.map((item) => {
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
    </nav>
  );
}
