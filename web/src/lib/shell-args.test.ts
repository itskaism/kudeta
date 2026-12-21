// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";

import { formatShellArgs, parseShellArgs } from "./shell-args";

describe("parseShellArgs", () => {
  it("handles empty and whitespace-only input", () => {
    expect(parseShellArgs("")).toEqual([]);
    expect(parseShellArgs("   \t\n  ")).toEqual([]);
  });

  it("splits plain whitespace-delimited arguments", () => {
    expect(parseShellArgs("-y @modelcontextprotocol/server-filesystem /data")).toEqual([
      "-y",
      "@modelcontextprotocol/server-filesystem",
      "/data",
    ]);
  });

  it("preserves spaces inside double and single quotes", () => {
    expect(parseShellArgs("--user-agent \"Mozilla/5.0 (X11; Linux x86_64)\" --dir '/tmp/my files'")).toEqual([
      "--user-agent",
      "Mozilla/5.0 (X11; Linux x86_64)",
      "--dir",
      "/tmp/my files",
    ]);
  });

  it("supports adjacent quoted segments and backslash escapes", () => {
    expect(parseShellArgs('--header="X-Test: a b" foo\\ bar "say \\"hi\\" \\\\ ok" \'raw\\text\'')).toEqual([
      "--header=X-Test: a b",
      "foo bar",
      'say "hi" \\ ok',
      "raw\\text",
    ]);
  });

  it("preserves empty quoted strings and handles trailing backslash without throwing", () => {
    expect(parseShellArgs("\"\" '' trailing\\")).toEqual(["", "", "trailing\\"]);
    expect(parseShellArgs('"unterminated value')).toEqual(["unterminated value"]);
  });
});

describe("formatShellArgs", () => {
  it("keeps simple tokens unquoted and quotes tokens containing spaces, quotes, or backslashes", () => {
    expect(formatShellArgs(["-y", "pkg", "/data"])).toBe("-y pkg /data");
    expect(formatShellArgs(["--user-agent", "Mozilla/5.0 (X11; Linux x86_64)"])).toBe(
      '--user-agent "Mozilla/5.0 (X11; Linux x86_64)"',
    );
    expect(formatShellArgs(["", 'say "hi" \\ there'])).toBe('"" "say \\"hi\\" \\\\ there"');
  });

  it("round-trips arbitrary argument arrays losslessly through parseShellArgs", () => {
    const cases: string[][] = [
      [],
      ["--user-agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"],
      ["--header", "Authorization: Bearer tok 123", "--path", "C:\\Program Files\\tool.exe"],
      ["--empty", "", "--quote", `it's "fine" \\ $HOME`],
      ["single", "two words", "tab\there", "escaped\\slash"],
    ];

    for (const argv of cases) {
      expect(parseShellArgs(formatShellArgs(argv))).toEqual(argv);
    }
  });
});
