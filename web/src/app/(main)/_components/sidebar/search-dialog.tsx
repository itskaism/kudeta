// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { Search } from "lucide-react";
import { useTranslations } from "next-intl";

import { Button } from "@/components/ui/button";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from "@/components/ui/command";
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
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

export function SearchTrigger({ compact = false }: { compact?: boolean }) {
  const t = useTranslations("search");
  const [shortcut, setShortcut] = React.useState("Ctrl+J");
  React.useEffect(() => {
    if (/Mac|iPhone|iPad|iPod/.test(navigator.platform)) setShortcut("⌘J");
  }, []);

  return (
    <DialogTrigger asChild>
      <Button
        variant={compact ? "ghost" : "link"}
        size={compact ? "icon" : "default"}
        className={compact ? undefined : "px-0! font-normal text-muted-foreground hover:no-underline"}
        aria-label={t("button")}
        aria-keyshortcuts="Control+J Meta+J Control+K Meta+K"
        title={compact ? `${t("button")} (${shortcut})` : undefined}
      >
        <Search data-icon={compact ? undefined : "inline-start"} />
        {!compact && (
          <>
            {t("button")}
            <kbd className="hidden h-5 select-none items-center rounded border bg-muted px-1.5 font-medium text-xs sm:inline-flex">
              {shortcut}
            </kbd>
          </>
        )}
      </Button>
    </DialogTrigger>
  );
}

export function SearchDialog({ children }: { children: React.ReactNode }) {
  const [open, setOpen] = React.useState(false);
  const shortcutOrigin = React.useRef<HTMLElement | null>(null);
  const [query, setQuery] = React.useState("");
  const router = useRouter();
  const currentUser = useCurrentUser();
  const visible = (entries: SearchEntry[]) =>
    currentUser.role === "admin" ? entries : entries.filter((entry) => !entry.adminOnly);
  const t = useTranslations("search");
  const tNav = useTranslations("nav");
  const labelOf = (entry: SearchEntry) => (tNav.has(entry.labelKey) ? tNav(entry.labelKey) : entry.fallbackLabel);

  const changeOpen = React.useCallback((value: boolean) => {
    setOpen(value);
    if (!value) setQuery("");
  }, []);

  React.useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey || event.isComposing) return;
      const key = event.key.toLowerCase();
      if (key !== "j" && key !== "k") return;
      event.preventDefault();
      if (event.repeat) return;
      if (!open && document.activeElement instanceof HTMLElement && document.activeElement !== document.body) {
        shortcutOrigin.current = document.activeElement;
      }
      changeOpen(!open);
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [open, changeOpen]);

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
    <Dialog open={open} onOpenChange={changeOpen}>
      {children}
      <DialogContent
        aria-describedby={undefined}
        showCloseButton={false}
        className="top-4 max-h-[calc(100dvh-2rem)] translate-y-0 overflow-hidden p-0 sm:top-1/2 sm:-translate-y-1/2"
        onCloseAutoFocus={(event) => {
          const origin = shortcutOrigin.current;
          shortcutOrigin.current = null;
          if (!origin?.isConnected) return;
          event.preventDefault();
          origin.focus({ preventScroll: true });
        }}
      >
        <Command label="Search navigation" vimBindings={false} className="max-h-[calc(100dvh-2rem)]">
          <DialogTitle className="px-2 pt-2 text-xs font-medium">Search navigation</DialogTitle>
          <CommandInput placeholder={t("placeholder")} value={query} onValueChange={setQuery} />
          <CommandList>
            <CommandEmpty>{t("empty")}</CommandEmpty>
            {open && renderGroups(visible(query ? searchEntries : recommendations))}
          </CommandList>
        </Command>
      </DialogContent>
    </Dialog>
  );
}
