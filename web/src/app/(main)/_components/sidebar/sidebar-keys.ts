// SPDX-License-Identifier: AGPL-3.0-or-later
import type { KeyboardEvent } from "react";

const ROW_SELECTOR = '[data-sidebar="menu-button"],[data-sidebar="menu-sub-button"]';

interface SidebarKeyRow {
  subItem: boolean;
  expanded?: boolean;
}

export function sidebarKeyMove(rows: readonly SidebarKeyRow[], at: number, key: string, rtl: boolean) {
  const row = rows[at];
  if (!row) return;

  switch (key) {
    case "Home":
      return 0;
    case "End":
      return rows.length - 1;
    case "ArrowDown":
      return Math.min(at + 1, rows.length - 1);
    case "ArrowUp":
      return Math.max(at - 1, 0);
    case rtl ? "ArrowLeft" : "ArrowRight":
      if (row.expanded === false) return "toggle";
      if (row.expanded && rows[at + 1]?.subItem) return at + 1;
      break;
    case rtl ? "ArrowRight" : "ArrowLeft":
      if (row.expanded) return "toggle";
      if (row.subItem) {
        for (let i = at - 1; i >= 0; i--) {
          if (!rows[i].subItem) return i;
        }
      }
      break;
  }
}

export function onSidebarKeyDown(event: KeyboardEvent<HTMLElement>) {
  const { target, currentTarget, key } = event;
  if (
    event.defaultPrevented ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey ||
    !(target instanceof HTMLElement) ||
    !target.matches(ROW_SELECTOR) ||
    !(key.startsWith("Arrow") || key === "Home" || key === "End")
  ) {
    return;
  }

  const elements = Array.from(currentTarget.querySelectorAll<HTMLElement>(ROW_SELECTOR)).filter(
    (element) =>
      !element.matches(':disabled,[aria-disabled="true"]') &&
      !element.closest('[hidden],[inert],[aria-hidden="true"]') &&
      element.checkVisibility?.({ visibilityProperty: true }) !== false,
  );
  const rows = elements.map((element) => ({
    subItem: element.dataset.sidebar === "menu-sub-button",
    expanded:
      element.hasAttribute("aria-expanded") && !element.hasAttribute("aria-haspopup")
        ? element.getAttribute("aria-expanded") === "true"
        : undefined,
  }));
  const rtl = currentTarget.closest("[dir]")?.getAttribute("dir") === "rtl";
  const move = sidebarKeyMove(rows, elements.indexOf(target), key, rtl);
  if (move === undefined) return;

  event.preventDefault();
  if (move === "toggle") target.click();
  else elements[move].focus();
}
