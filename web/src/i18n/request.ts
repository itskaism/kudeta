// SPDX-License-Identifier: AGPL-3.0-or-later
import { getRequestConfig } from "next-intl/server";

import { type Locale, resolveLocale } from "./config";

// Explicit loaders keep the bundler from pulling the whole messages directory
// in as a context module (and with it the local-only zh.sources.json).
const loaders: Record<Locale, () => Promise<{ default: Record<string, unknown> }>> = {
  en: () => import("../../messages/en.json"),
  ko: () => import("../../messages/ko.json"),
  zh: () => import("../../messages/zh.json"),
  es: () => import("../../messages/es.json"),
  ja: () => import("../../messages/ja.json"),
};

// No i18n path routing: the locale is determined here. requestLocale is not
// read, so prerendering stays non-dynamic. Runtime switching is handled by the
// client IntlRuntimeProvider.
export default getRequestConfig(async () => {
  const locale = resolveLocale();
  const messages = (await loaders[locale]()).default;
  return { locale, messages };
});
