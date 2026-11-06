// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import type { ReactNode } from "react";

import { NextIntlClientProvider } from "next-intl";

import messages from "../../messages/en.json";

// The static export cannot inherit the request config's time zone, so the
// runtime zone is supplied explicitly here.
const TIME_ZONE = Intl.DateTimeFormat().resolvedOptions().timeZone;

export function IntlRuntimeProvider({ children }: Readonly<{ children: ReactNode }>) {
  return (
    <NextIntlClientProvider
      locale="en"
      messages={messages as Record<string, unknown>}
      timeZone={TIME_ZONE}
    >
      {children}
    </NextIntlClientProvider>
  );
}
