// SPDX-License-Identifier: AGPL-3.0-or-later
import { describe, expect, it } from "vitest";

import { parseIDs, parseKV, parseKeywords } from "./channel-fields";

describe("parseKV", () => {
  it("reads one KEY=VALUE per line and trims both sides", () => {
    expect(parseKV(" Authorization = Bearer abc \nX-Trace=1")).toEqual({
      Authorization: "Bearer abc",
      "X-Trace": "1",
    });
  });

  it("keeps '=' inside the value", () => {
    expect(parseKV("token=a=b")).toEqual({ token: "a=b" });
  });

  it("skips blank lines and lines without a key", () => {
    expect(parseKV("\n =orphan\nvalid=1\n")).toEqual({ valid: "1" });
  });
});

describe("parseIDs", () => {
  it("splits commas and whitespace and keeps positive integers", () => {
    expect(parseIDs(" 3, 7\n12 ")).toEqual([3, 7, 12]);
  });

  it("drops zero, negatives, and non-numeric entries", () => {
    expect(parseIDs("0 -2 abc 5 1.5")).toEqual([5, 1.5]);
  });
});

describe("parseKeywords", () => {
  it("splits lines and commas while preserving internal spaces", () => {
    expect(parseKeywords("SQL injection\ncommand execution, XSS")).toEqual([
      "SQL injection",
      "command execution",
      "XSS",
    ]);
  });

  it("drops empty entries", () => {
    expect(parseKeywords(" , \n a ,")).toEqual(["a"]);
  });
});
