// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Splits a shell-style argument string into argv tokens, preserving quoted
 * spans (single or double quotes) and backslash escapes.
 */
export function parseShellArgs(input: string): string[] {
  const args: string[] = [];
  let current = "";
  let hasToken = false;
  let quote: "'" | '"' | null = null;

  for (let i = 0; i < input.length; i++) {
    const ch = input[i];

    if (quote === "'") {
      if (ch === "'") {
        quote = null;
      } else {
        current += ch;
      }
      continue;
    }

    if (quote === '"') {
      if (ch === '"') {
        quote = null;
      } else if (ch === "\\" && i + 1 < input.length) {
        const next = input[i + 1];
        if (next === '"' || next === "\\") {
          current += next;
          i++;
        } else {
          current += ch;
        }
      } else {
        current += ch;
      }
      continue;
    }

    if (/\s/.test(ch)) {
      if (hasToken) {
        args.push(current);
        current = "";
        hasToken = false;
      }
      continue;
    }

    if (ch === "'" || ch === '"') {
      quote = ch;
      hasToken = true;
      continue;
    }

    if (ch === "\\") {
      hasToken = true;
      if (i + 1 < input.length) {
        current += input[i + 1];
        i++;
      } else {
        current += "\\";
      }
      continue;
    }

    hasToken = true;
    current += ch;
  }

  if (hasToken) {
    args.push(current);
  }

  return args;
}

const NEEDS_QUOTE_RE = /[\s"'\\]/;

/**
 * Formats an argv list into a shell-style argument string that round-trips
 * losslessly through parseShellArgs.
 */
export function formatShellArgs(args: string[]): string {
  return args
    .map((arg) => {
      if (arg === "") return '""';
      if (!NEEDS_QUOTE_RE.test(arg)) return arg;
      return `"${arg.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`;
    })
    .join(" ");
}
