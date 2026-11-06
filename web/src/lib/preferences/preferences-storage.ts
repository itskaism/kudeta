// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { setClientCookie } from "../cookie.client";
import { setLocalStorageValue } from "../local-storage.client";
import { PREFERENCE_PERSISTENCE, type PreferenceKey } from "./preferences-config";

// Static export has no server action to call, so server-cookie preferences take
// the browser-cookie path; the write semantics are equivalent.
export async function persistPreference(key: PreferenceKey, value: string) {
  switch (PREFERENCE_PERSISTENCE[key]) {
    case "server-cookie":
    case "client-cookie":
      setClientCookie(key, value);
      break;
    case "localStorage":
      setLocalStorageValue(key, value);
      break;
    case "none":
    default:
      break;
  }
}
