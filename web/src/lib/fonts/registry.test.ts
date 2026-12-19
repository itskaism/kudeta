// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";

import { fontOptions, normalizeFont } from "./registry";

describe("saved font preferences", () => {
  it("keeps the bundled face when a retired family was selected", () => {
    expect(normalizeFont("jetBrainsMono")).toBe("geistMono");
    for (const retired of ["inter", "notoSans", "lora", "playfairDisplay"]) {
      expect(normalizeFont(retired)).toBe("geist");
    }
  });

  it("preserves every current choice and offers no aliases", () => {
    expect(fontOptions.map(({ label }) => label)).toEqual(["Geist", "Geist Mono", "Geist Pixel"]);
    for (const { key } of fontOptions) expect(normalizeFont(key)).toBe(key);
  });

  it.each([null, undefined, "", "unknown", "__proto__", "constructor"])("falls back for %s", (value) => {
    expect(normalizeFont(value)).toBe("geist");
  });
});
