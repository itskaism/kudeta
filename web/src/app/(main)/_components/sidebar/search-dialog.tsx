// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { Search } from "lucide-react";
import { useTranslations } from "next-intl";

import { Button } from "@/components/ui/button";
import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from "@/components/ui/command";
import { useCurrentUser } from "@/hooks/use-current-user";
import { sidebarItems } from "@/navigation/sidebar/sidebar-items";

// Data keeps message keys, not display strings; labels are resolved at render.
interface SearchEntry {
  id: string;
  headingKey: string;
  labelKey: string;
  fallbackLabel: string;
  url: string;
  icon?: (typeof sidebarItems)[number]["items"][number]["icon"];
  adminOnly?: boolean;
  disabled?: boolean;
  newTab?: boolean;
}

const GROUP_MESSAGE_KEY: Record<number, string> = { 1: "function", 2: "system" };

function listSearchEntries(): SearchEntry[] {
  return sidebarItems.flatMap((group) => {
    const headingKey = GROUP_MESSAGE_KEY[group.id] ? `group.${GROUP_MESSAGE_KEY[group.id]}` : `group.${group.id}`;
    return group.items.flatMap((item) => {
      if (item.subItems) {
        return item.subItems.map((sub) => ({
          id: sub.id,
          headingKey,
          labelKey: `item.${sub.id}`,
          fallbackLabel: sub.title,
          url: sub.url,
          icon: item.icon,
          disabled: sub.disabled,
          newTab: sub.newTab,
          adminOnly: item.adminOnly,
        }));
      }
      return [
        {
          id: item.id,
          headingKey,
          labelKey: `item.${item.id}`,
          fallbackLabel: item.title,
          url: item.url,
          icon: item.icon,
          disabled: item.disabled,
          newTab: item.newTab,
          adminOnly: item.adminOnly,
        },
      ];
    });
  });
}

const searchEntries = listSearchEntries();
const recommendations = searchEntries.filter((entry) => !entry.disabled && !entry.url.includes("coming-soon"));

function groupByHeading(entries: SearchEntry[]) {
  return [...new Set(entries.map((entry) => entry.headingKey))].map((headingKey) => ({
    headingKey,
    entries: entries.filter((entry) => entry.headingKey === headingKey),
  }));
}

export function SearchDialog() {
  const [open, setOpen] = React.useState(false);
  const [query, setQuery] = React.useState("");
  const router = useRouter();
  const currentUser = useCurrentUser();
  const visible = (entries: SearchEntry[]) =>
    currentUser.role === "admin" ? entries : entries.filter((entry) => !entry.adminOnly);
  const t = useTranslations("search");
  const tNav = useTranslations("nav");
  const labelOf = (entry: SearchEntry) => (tNav.has(entry.labelKey) ? tNav(entry.labelKey) : entry.fallbackLabel);

  React.useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "j" && (event.metaKey || event.ctrlKey)) {
        event.preventDefault();
        setOpen((previous) => !previous);
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, []);

  function changeOpen(value: boolean) {
    setOpen(value);
    if (!value) setQuery("");
  }

  function select(entry: SearchEntry) {
    if (entry.disabled) return;
    changeOpen(false);
    if (entry.newTab) window.open(entry.url, "_blank", "noopener,noreferrer");
    else router.push(entry.url);
  }

  function renderGroups(entries: SearchEntry[]) {
    return groupByHeading(entries).map(({ headingKey, entries: groupEntries }, index) => {
      const heading = tNav(headingKey);
      return (
        <React.Fragment key={headingKey}>
          {index > 0 && <CommandSeparator />}
          <CommandGroup heading={heading}>
            {groupEntries.map((entry) => (
              <CommandItem
                disabled={entry.disabled}
                key={`${headingKey}-${entry.id}`}
                value={`${heading} ${labelOf(entry)}`}
                onSelect={() => select(entry)}
              >
                <span className="flex min-w-0 items-center gap-2">
                  {entry.icon && <entry.icon />}
                  <span className="truncate">{labelOf(entry)}</span>
                </span>
              </CommandItem>
            ))}
          </CommandGroup>
        </React.Fragment>
      );
    });
  }

  return (
    <>
      <Button
        onClick={() => changeOpen(true)}
        variant="link"
        className="px-0! font-normal text-muted-foreground hover:no-underline"
      >
        <Search data-icon="inline-start" />
        {t("button")}
        <kbd className="hidden h-5 select-none items-center gap-1 rounded border bg-muted px-1.5 font-medium text-[10px] sm:inline-flex">
          <span className="text-xs">⌘</span>J
        </kbd>
      </Button>
      <CommandDialog
        open={open}
        onOpenChange={changeOpen}
        className="top-4! translate-y-0! sm:top-1/2! sm:-translate-y-1/2!"
      >
        <Command label="Search navigation" className="max-h-[calc(100dvh-2rem)]">
          <p className="px-2 pt-2 text-xs font-medium">Search navigation</p>
          <CommandInput placeholder={t("placeholder")} value={query} onValueChange={setQuery} />
          <CommandList>
            <CommandEmpty>{t("empty")}</CommandEmpty>
            {renderGroups(visible(query ? searchEntries : recommendations))}
          </CommandList>
        </Command>
      </CommandDialog>
    </>
  );
}
