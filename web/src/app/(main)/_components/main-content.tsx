// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { type ReactNode, useEffect, useState } from "react";

import { usePathname } from "next/navigation";

import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { useCurrentUser } from "@/hooks/use-current-user";
import { api } from "@/lib/api";
import { cn } from "@/lib/utils";

import { AccountSwitcher } from "./sidebar/account-switcher";
import { LayoutControls } from "./sidebar/layout-controls";
import { SearchDialog, SearchTrigger } from "./sidebar/search-dialog";
import { ThemeSwitcher } from "./sidebar/theme-switcher";

// Task detail pages provide their own header, tabs and padding, so the global
// chrome is skipped there. Trailing slashes come from static-export routing.
function isTaskDetail(pathname: string) {
  let decoded = pathname;
  try {
    decoded = decodeURIComponent(pathname);
  } catch {
    /* keep the encoded form */
  }
  return decoded.replace(/\/+$/, "").startsWith("/function/tasks/");
}

export function MainContent({ children }: { children: ReactNode }) {
  const pathname = usePathname();
  return <SearchDialog>{isTaskDetail(pathname) ? children : <MainChrome>{children}</MainChrome>}</SearchDialog>;
}

function MainChrome({ children }: { children: ReactNode }) {
  const currentUser = useCurrentUser();
  const [version, setVersion] = useState("");

  useEffect(() => {
    api
      .health()
      .then((health) => setVersion((health.version ?? "").replace(/^v(?=\d)/, "")))
      .catch(() => setVersion(""));
  }, []);

  return (
    <>
      <header
        className={cn(
          "flex h-12 shrink-0 items-center gap-2 border-b transition-[width,height] ease-linear group-has-data-[collapsible=icon]/sidebar-wrapper:h-12",
          "[html[data-navbar-style=sticky]_&]:sticky [html[data-navbar-style=sticky]_&]:top-0 [html[data-navbar-style=sticky]_&]:z-50 [html[data-navbar-style=sticky]_&]:rounded-t-[inherit] bg-background",
        )}
      >
        <div className="flex w-full items-center justify-between px-4 lg:px-6">
          <div className="flex items-center gap-1 lg:gap-2">
            <SidebarTrigger className="-ml-1" />
            <Separator
              orientation="vertical"
              className="mx-2 data-[orientation=vertical]:h-4 data-[orientation=vertical]:self-center"
            />
            <SearchTrigger />
          </div>
          <div className="flex items-center gap-2">
            {version && (
              <span
                title={`Version ${version}`}
                className="hidden max-w-64 truncate font-medium text-muted-foreground text-xs tabular-nums lg:inline"
              >
                Version {version}
              </span>
            )}
            <LayoutControls />
            <ThemeSwitcher />
            <AccountSwitcher users={[currentUser]} />
          </div>
        </div>
      </header>
      <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden p-4 has-data-[content-padding=false]:p-0 md:p-6 md:has-data-[content-padding=false]:p-0">
        {children}
      </div>
    </>
  );
}
