// SPDX-License-Identifier: AGPL-3.0-or-later
import { describe, expect, it } from "vitest";

import { DEFAULT_LOCALE, isLocale, LOCALE_LABELS, LOCALES, resolveLocale } from "./config";

describe("i18n config", () => {
  it("lists the supported locales with their endonyms", () => {
    expect([...LOCALES]).toEqual(["en", "ko", "zh", "es", "ja"]);
    expect(Object.keys(LOCALE_LABELS).sort()).toEqual([...LOCALES].sort());
    expect(LOCALE_LABELS.ko).toBe("한국어");
    expect(LOCALE_LABELS.ja).toBe("日本語");
  });

  it("narrows only known locale strings", () => {
    for (const value of ["ko", "es", "ja"]) expect(isLocale(value)).toBe(true);
    for (const value of ["fr", "", null, undefined, 1]) expect(isLocale(value)).toBe(false);
  });

  it("uses NEXT_PUBLIC_LOCALE only when supported", () => {
    const original = process.env.NEXT_PUBLIC_LOCALE;
    try {
      process.env.NEXT_PUBLIC_LOCALE = "es";
      expect(resolveLocale()).toBe("es");

      process.env.NEXT_PUBLIC_LOCALE = "fr";
      expect(resolveLocale()).toBe(DEFAULT_LOCALE);

      delete process.env.NEXT_PUBLIC_LOCALE;
      expect(resolveLocale()).toBe(DEFAULT_LOCALE);
    } finally {
      if (original === undefined) delete process.env.NEXT_PUBLIC_LOCALE;
      else process.env.NEXT_PUBLIC_LOCALE = original;
    }
  });
});
