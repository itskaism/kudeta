// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { SearchIcon } from "lucide-react";

import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";

// Shared DSL search box. The same field/operator catalogue backs the asset
// store and every task-scoped asset search, so both understand one grammar.

type FieldSpec = { name: string; desc: string; ops: { op: string; desc: string }[] };

const TEXT_OPS = [
  { op: "=", desc: "fuzzy match" },
  { op: "==", desc: "exact match" },
  { op: "!=", desc: "exclude" },
];

const RANGE_OPS = [
  { op: "==", desc: "equals" },
  { op: "!=", desc: "not equals" },
  { op: ">", desc: "greater than" },
  { op: ">=", desc: "greater than or equal" },
  { op: "<", desc: "less than" },
  { op: "<=", desc: "less than or equal" },
];

const EXACT_OPS = [
  { op: "==", desc: "exact match" },
  { op: "!=", desc: "exclude" },
];

const DSL_FIELDS: FieldSpec[] = [
  { name: "domain", desc: "Domain (root domain/subdomain/service domain)", ops: TEXT_OPS },
  { name: "ip", desc: "IPv4/IPv6 address", ops: TEXT_OPS },
  { name: "url", desc: "Full URL (service/endpoint)", ops: TEXT_OPS },
  { name: "root_domain", desc: "Root domain", ops: TEXT_OPS },
  { name: "page_title", desc: "Page title (HTTP service)", ops: TEXT_OPS },
  { name: "icp", desc: "ICP filing number", ops: TEXT_OPS },
  { name: "service_name", desc: "Service name (non-HTTP service)", ops: TEXT_OPS },
  { name: "app_name", desc: "App name", ops: TEXT_OPS },
  { name: "bundle_id", desc: "App Bundle ID", ops: TEXT_OPS },
  { name: "category", desc: "App category", ops: TEXT_OPS },
  { name: "app_icp", desc: "App ICP filing", ops: TEXT_OPS },
  { name: "method", desc: "HTTP method GET/POST/PUT/…", ops: EXACT_OPS },
  { name: "service_type", desc: "Service type: http | other", ops: EXACT_OPS },
  { name: "record_type", desc: "DNS record type A/CNAME/MX/…", ops: EXACT_OPS },
  { name: "technology", desc: "Technology fingerprint (array field)", ops: TEXT_OPS },
  { name: "port", desc: "Port number (integer)", ops: RANGE_OPS },
  { name: "status_code", desc: "HTTP status code (integer)", ops: RANGE_OPS },
  { name: "company_id", desc: "Owning company ID (integer)", ops: [{ op: "==", desc: "equals" }] },
  { name: "task_id", desc: "Source task ID (integer)", ops: [{ op: "==", desc: "equals" }] },
];

const LOGIC_OPS = [
  { label: "AND", desc: "AND (both conditions must match)" },
  { label: "OR", desc: "OR (either one matches)" },
];

interface Suggestion {
  kind: "field" | "operator" | "logic";
  label: string;
  desc: string;
  replaceStart: number;
  replaceEnd: number;
  insertText: string;
}

function suggest(text: string, cursor: number): Suggestion[] {
  const before = text.slice(0, cursor);
  const token = before.match(/[^\s()]*$/)?.[0] ?? "";
  const tokenStart = cursor - token.length;

  // A field followed by an operator means the value is being typed.
  if (/^[a-z_]+(==|!=|>=|<=|=|>|<)/.test(token)) return [];

  const field = DSL_FIELDS.find((candidate) => candidate.name === token.toLowerCase());
  if (field) {
    return field.ops.map(({ op, desc }) => ({
      kind: "operator",
      label: `${field.name}${op}`,
      desc,
      replaceStart: tokenStart,
      replaceEnd: cursor,
      insertText: `${field.name}${op}`,
    }));
  }

  const preceding = before.slice(0, tokenStart).trimEnd();
  const afterExpression = preceding.length > 0 && !/\b(AND|OR)\s*$/i.test(preceding) && !preceding.endsWith("(");

  if (/^(a|an|and|o|or)$/i.test(token) && afterExpression) {
    return LOGIC_OPS.filter((logic) => logic.label.startsWith(token.toUpperCase())).map(({ label, desc }) => ({
      kind: "logic",
      label,
      desc,
      replaceStart: tokenStart,
      replaceEnd: cursor,
      insertText: `${label} `,
    }));
  }

  if (!token && afterExpression) {
    return LOGIC_OPS.map(({ label, desc }) => ({
      kind: "logic",
      label,
      desc,
      replaceStart: cursor,
      replaceEnd: cursor,
      insertText: `${label} `,
    }));
  }

  const prefix = token.toLowerCase();
  return DSL_FIELDS.filter((candidate) => candidate.name.startsWith(prefix)).map((candidate) => ({
    kind: "field",
    label: candidate.name,
    desc: candidate.desc,
    replaceStart: tokenStart,
    replaceEnd: cursor,
    insertText: candidate.name,
  }));
}

function applySuggestion(text: string, suggestion: Suggestion) {
  return {
    text: text.slice(0, suggestion.replaceStart) + suggestion.insertText + text.slice(suggestion.replaceEnd),
    cursor: suggestion.replaceStart + suggestion.insertText.length,
  };
}

const KIND_CLASS: Record<Suggestion["kind"], string> = {
  field: "text-blue-500 dark:text-blue-400",
  operator: "text-amber-500 dark:text-amber-400",
  logic: "text-emerald-500 dark:text-emerald-400",
};

// Monospace DSL input with a keyboard-navigable suggestion popover and a
// one-line result/status readout.
export function AssetDslSearch({
  query,
  onChange,
  loading,
  error,
  count,
}: {
  query: string;
  onChange: (v: string) => void;
  loading: boolean;
  error: string;
  count?: number;
}) {
  const inputRef = React.useRef<HTMLInputElement>(null);
  const [suggestions, setSuggestions] = React.useState<Suggestion[]>([]);
  const [activeIndex, setActiveIndex] = React.useState(0);
  const [open, setOpen] = React.useState(false);

  const refresh = React.useCallback((value: string, position: number) => {
    const next = suggest(value, position);
    setSuggestions(next);
    setActiveIndex(0);
    setOpen(next.length > 0);
  }, []);

  const handleChange = (event: React.ChangeEvent<HTMLInputElement>) => {
    const value = event.target.value;
    onChange(value);
    refresh(value, event.target.selectionStart ?? value.length);
  };

  const choose = React.useCallback(
    (suggestion: Suggestion) => {
      const cursor = inputRef.current?.selectionStart ?? query.length;
      const target =
        suggestion.kind === "logic" && !query.slice(suggestion.replaceStart, suggestion.replaceEnd)
          ? { ...suggestion, replaceStart: cursor, replaceEnd: cursor }
          : suggestion;
      const applied = applySuggestion(query, target);
      onChange(applied.text);
      requestAnimationFrame(() => {
        const input = inputRef.current;
        if (!input) return;
        input.setSelectionRange(applied.cursor, applied.cursor);
        input.focus();
        refresh(applied.text, applied.cursor);
      });
    },
    [onChange, query, refresh],
  );

  const handleKeyDown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    if (!open || suggestions.length === 0) return;
    switch (event.key) {
      case "ArrowDown":
        event.preventDefault();
        setActiveIndex((index) => Math.min(index + 1, suggestions.length - 1));
        return;
      case "ArrowUp":
        event.preventDefault();
        setActiveIndex((index) => Math.max(index - 1, 0));
        return;
      case "Tab":
      case "Enter": {
        const suggestion = suggestions[activeIndex];
        if (!suggestion) return;
        event.preventDefault();
        choose(suggestion);
        return;
      }
      case "Escape":
        setOpen(false);
        return;
      default:
        return;
    }
  };

  const caret = () => inputRef.current?.selectionStart ?? query.length;

  return (
    <div className="flex flex-col gap-1">
      <div className="relative max-w-lg">
        <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
        <Input
          ref={inputRef}
          placeholder="DSL search: domain=example AND status_code>=400"
          value={query}
          onChange={handleChange}
          onKeyDown={handleKeyDown}
          onFocus={() => refresh(query, caret())}
          onClick={() => refresh(query, caret())}
          onBlur={() => setTimeout(() => setOpen(false), 120)}
          className="h-8 pl-8 font-mono text-xs"
        />
        {open && suggestions.length > 0 ? (
          <div className="absolute top-full left-0 z-50 mt-1 w-max min-w-full max-w-sm rounded-md border bg-popover py-1 shadow-md">
            {suggestions.map((suggestion, index) => (
              <button
                type="button"
                key={`${suggestion.kind}-${suggestion.label}-${index}`}
                className={cn(
                  "flex w-full cursor-pointer items-center gap-3 px-3 py-1.5 text-left",
                  index === activeIndex ? "bg-accent" : "hover:bg-accent/50",
                )}
                onMouseEnter={() => setActiveIndex(index)}
                onMouseDown={(event) => {
                  event.preventDefault();
                  choose(suggestion);
                }}
              >
                <span className={cn("shrink-0 font-mono text-xs font-semibold", KIND_CLASS[suggestion.kind])}>
                  {suggestion.label}
                </span>
                <span className="text-xs text-muted-foreground">{suggestion.desc}</span>
              </button>
            ))}
          </div>
        ) : null}
      </div>
      {query.trim() && !open ? (
        <p className="pl-1 text-[11px] text-muted-foreground">
          {loading ? "Searching…" : error ? <span className="text-destructive">{error}</span> : `Found ${count ?? 0}`}
        </p>
      ) : null}
    </div>
  );
}
