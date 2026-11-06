// SPDX-License-Identifier: AGPL-3.0-or-later
import Link from "next/link";

import { siGithub } from "simple-icons";

import { SimpleIcon } from "@/components/simple-icon";
import { Card, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { APP_CONFIG } from "@/config/app-config";

export function SidebarSupportCard() {
  return (
    <Card size="sm" className="overflow-hidden shadow-none group-data-[collapsible=icon]:hidden">
      <CardHeader className="min-w-0 px-4">
        <CardTitle className="truncate text-sm">Source code</CardTitle>
        <CardDescription className="line-clamp-3">
          Report a bug or request a feature on{" "}
          <Link
            href={`${APP_CONFIG.repo}/issues`}
            target="_blank"
            rel="noreferrer"
            aria-label="Open an issue on GitHub"
            className="inline-flex items-center text-foreground"
          >
            <SimpleIcon icon={siGithub} aria-hidden className="size-3 fill-current" />
          </Link>
          .
        </CardDescription>
      </CardHeader>
    </Card>
  );
}
