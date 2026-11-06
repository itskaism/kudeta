// SPDX-License-Identifier: AGPL-3.0-or-later
import { DEFAULT_LOCALE, isLocale, LOCALE_STORAGE_KEY, type Locale, resolveLocale } from "@/i18n/config";
import { getLocalStorageValue } from "@/lib/local-storage.client";

// BCP47 tags for date/number formatting follow the active display language.
// SSR has no storage and uses the build locale.
const DATE_LOCALE: Record<Locale, string> = {
  en: "en-US",
  ko: "ko-KR",
  zh: "zh-CN",
  es: "es-ES",
  ja: "ja-JP",
};

export function getDateLocale(): string {
  if (typeof window === "undefined") return DATE_LOCALE[DEFAULT_LOCALE];
  const stored = getLocalStorageValue(LOCALE_STORAGE_KEY);
  return DATE_LOCALE[isLocale(stored) ? stored : resolveLocale()];
}
