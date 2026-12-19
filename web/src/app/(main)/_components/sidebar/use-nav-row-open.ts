// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { useEffect, useState } from "react";

function storedRows(key: string): Record<string, boolean> {
  try {
    return JSON.parse(window.localStorage.getItem(key) ?? "{}") ?? {};
  } catch {
    return {};
  }
}

export function useNavRowOpen(id: string, current: boolean, userKey?: string): [boolean, (open: boolean) => void] {
  const key = `kudeta.sidebar-open-rows:${userKey?.length ? userKey : "signed-out"}`;
  const [open, setOpen] = useState(() => current || storedRows(key)[id] === true);

  useEffect(() => {
    if (current) setOpen(true);
  }, [current]);

  function toggle(next: boolean) {
    setOpen(next);
    try {
      window.localStorage.setItem(key, JSON.stringify({ ...storedRows(key), [id]: next }));
    } catch {
      // Keep the in-memory choice when storage is unavailable.
    }
  }

  return [open, toggle];
}
