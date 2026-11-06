// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { PlusIcon, Trash2Icon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import type { AssetInterceptKind, AssetInterceptRuleInput } from "@/lib/types";

// Native <select>s keep their popup inside the DOM, so a Sheet's outside-click
// handler cannot treat an open option list as a click outside the drawer.
export const ASSET_INTERCEPT_KIND_OPTIONS: {
  value: AssetInterceptKind;
  label: string;
  placeholder: string;
}[] = [
  { value: "exact_domain", label: "Domain (exact)", placeholder: "example.gov.cn" },
  { value: "exact_ip", label: "IP (exact)", placeholder: "203.0.113.10" },
  { value: "exact_url", label: "URL (exact)", placeholder: "https://example.com/login" },
  { value: "fuzzy_domain", label: "Domain (fuzzy)", placeholder: ".gov.cn" },
  { value: "fuzzy_ip", label: "IP (fuzzy)", placeholder: "203.0.113." },
  { value: "fuzzy_url", label: "URL (fuzzy)", placeholder: "/admin" },
  { value: "cidr", label: "CIDR range", placeholder: "192.168.0.0/16" },
];

const BLANK_RULE: AssetInterceptRuleInput = {
  action: "block",
  kind: "fuzzy_domain",
  pattern: "",
  note: "",
  enabled: true,
};

// Controlled editor; persistence belongs to the caller.
export function AssetInterceptRulesEditor({
  value,
  onChange,
}: {
  value: AssetInterceptRuleInput[];
  onChange: (v: AssetInterceptRuleInput[]) => void;
}) {
  const patch = (index: number, fields: Partial<AssetInterceptRuleInput>) => {
    onChange(value.map((rule, i) => (i === index ? { ...rule, ...fields } : rule)));
  };

  return (
    <div className="grid gap-2">
      {value.map((rule, index) => {
        const placeholder =
          ASSET_INTERCEPT_KIND_OPTIONS.find((option) => option.value === rule.kind)?.placeholder ?? "";
        return (
          // Rows carry no identity beyond their position; index keys are intentional.
          <div key={index} className="flex items-center gap-2">
            <NativeSelect
              size="sm"
              className="w-[84px] shrink-0"
              value={rule.action}
              onChange={(event) => patch(index, { action: event.target.value as "block" | "allow" })}
            >
              <NativeSelectOption value="block">Block</NativeSelectOption>
              <NativeSelectOption value="allow">Allow</NativeSelectOption>
            </NativeSelect>
            <NativeSelect
              size="sm"
              className="w-[120px] shrink-0"
              value={rule.kind}
              onChange={(event) => patch(index, { kind: event.target.value as AssetInterceptKind })}
            >
              {ASSET_INTERCEPT_KIND_OPTIONS.map((option) => (
                <NativeSelectOption key={option.value} value={option.value}>
                  {option.label}
                </NativeSelectOption>
              ))}
            </NativeSelect>
            <Input
              className="flex-1"
              placeholder={placeholder}
              value={rule.pattern}
              onChange={(event) => patch(index, { pattern: event.target.value })}
            />
            <Input
              className="w-[120px] shrink-0"
              placeholder="Note (optional)"
              value={rule.note}
              onChange={(event) => patch(index, { note: event.target.value })}
            />
            <Button
              type="button"
              size="icon"
              variant="ghost"
              className="size-8 shrink-0 text-destructive hover:text-destructive"
              onClick={() => onChange(value.filter((_, i) => i !== index))}
            >
              <Trash2Icon className="size-4" />
            </Button>
          </div>
        );
      })}
      <Button
        type="button"
        size="sm"
        variant="outline"
        className="w-fit"
        onClick={() => onChange([...value, { ...BLANK_RULE }])}
      >
        <PlusIcon className="size-4" /> Add row
      </Button>
    </div>
  );
}
