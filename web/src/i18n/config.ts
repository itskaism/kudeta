// SPDX-License-Identifier: AGPL-3.0-or-later
// Five display languages ship together. English is the build-time default;
// NEXT_PUBLIC_LOCALE may override it for a prerender. A user choice made in the
// browser always outranks the build default.
export const LOCALES = ["en", "ko", "zh", "es", "ja"] as const;
export type Locale = (typeof LOCALES)[number];

export const DEFAULT_LOCALE: Locale = "en";

// Endonyms: the picker must read naturally regardless of the active language.
export const LOCALE_LABELS: Record<Locale, string> = {
  en: "English",
  ko: "한국어",
  zh: "中文",
  es: "Español",
  ja: "日本語",
};

// Same key in both stores; the cookie mirrors localStorage for future
// server-side detection, while every current reader uses storage.
export const LOCALE_COOKIE = "kudeta_locale";
export const LOCALE_STORAGE_KEY = "kudeta_locale";

export function isLocale(raw: unknown): raw is Locale {
  return typeof raw === "string" && (LOCALES as readonly string[]).includes(raw);
}

// Static export cannot call cookies()/headers(), so only the environment is
// consulted. Unsupported or absent values fall back to English.
export function resolveLocale(): Locale {
  const raw = process.env.NEXT_PUBLIC_LOCALE;
  return isLocale(raw) ? raw : DEFAULT_LOCALE;
}
