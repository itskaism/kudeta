// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { Badge } from "@/components/ui/badge";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Textarea } from "@/components/ui/textarea";
import type { ParsedCompanyScopeText } from "@/lib/company-scope";
import type { CompanyScopeKind } from "@/lib/types";

const KIND_LABELS: Record<CompanyScopeKind, string> = {
  domain: "domain",
  ip: "IP",
  cidr: "CIDR",
  icp: "ICP",
  keyword: "keyword",
};

// Textarea with live parse feedback: recognized-rule tallies plus the first
// errors, so malformed scope lines are fixed before saving.
export function ScopeTextEditor({
  id,
  value,
  onValueChange,
  parsed,
  label = "Asset scope",
  description = "One per line; domains, IPs, CIDRs, ICP filings, and company keywords are recognized automatically.",
}: {
  id: string;
  value: string;
  onValueChange: (value: string) => void;
  parsed: ParsedCompanyScopeText;
  label?: string;
  description?: string;
}) {
  const counts = React.useMemo(() => {
    const tally = new Map<CompanyScopeKind, number>();
    for (const rule of parsed.rules) tally.set(rule.kind, (tally.get(rule.kind) ?? 0) + 1);
    return tally;
  }, [parsed.rules]);

  const invalid = parsed.errors.length > 0;

  return (
    <Field data-invalid={invalid}>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <FieldDescription>{description}</FieldDescription>
      <Textarea
        id={id}
        rows={8}
        value={value}
        aria-invalid={invalid}
        placeholder={"example.com\n203.0.113.10\n198.51.100.0/24\nBeijing ICP 12345678-1\nCompany name keyword"}
        className="min-h-36 resize-y font-mono text-sm"
        onChange={(event) => onValueChange(event.target.value)}
      />
      {parsed.rules.length > 0 ? (
        <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
          <span>{parsed.rules.length} recognized</span>
          {(Object.keys(KIND_LABELS) as CompanyScopeKind[]).map((kind) => {
            const count = counts.get(kind) ?? 0;
            if (!count) return null;
            return (
              <Badge key={kind} variant="secondary" className="font-mono tabular-nums">
                {KIND_LABELS[kind]} {count}
              </Badge>
            );
          })}
        </div>
      ) : null}
      {invalid ? (
        <FieldError>
          {parsed.errors.slice(0, 5).map((issue) => (
            <span key={`${issue.line}-${issue.error}`} className="block">
              Line {issue.line}: {issue.error}
            </span>
          ))}
          {parsed.errors.length > 5 ? <span className="block">{parsed.errors.length - 5} more errors</span> : null}
        </FieldError>
      ) : null}
    </Field>
  );
}
