"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

import { format, subDays } from "date-fns";
import type { DateRange } from "react-day-picker";

import { Button } from "@/components/ui/button";
import { Calendar } from "@/components/ui/calendar";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";

interface DateRangePickerProps {
  value?: DateRange;
  onChange?: (value: DateRange | undefined) => void;
}

const DAY_FORMAT = "d MMM yyyy";

function rangeLabel(value: DateRange | undefined): string {
  if (!value?.from) return "Select date";
  if (!value.to) return format(value.from, DAY_FORMAT);
  return `${format(value.from, DAY_FORMAT)} - ${format(value.to, DAY_FORMAT)}`;
}

export function DateRangePicker({ value, onChange }: DateRangePickerProps) {
  const [open, setOpen] = React.useState(false);
  const [fallback, setFallback] = React.useState<DateRange | undefined>(() => {
    const to = new Date();
    return { from: subDays(to, 29), to };
  });
  const range = value ?? fallback;

  function select(next: DateRange | undefined) {
    if (!value) setFallback(next);
    onChange?.(next);
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button variant="outline" id="date" className="font-normal">
          {rangeLabel(range)}
        </Button>
      </PopoverTrigger>
      <PopoverContent className="w-auto overflow-hidden p-0" align="end">
        <Calendar mode="range" defaultMonth={range?.from} selected={range} onSelect={select} numberOfMonths={2} />
      </PopoverContent>
    </Popover>
  );
}
