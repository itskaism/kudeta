"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import type * as React from "react";

import type { SimpleIcon as SimpleIconType } from "simple-icons";

import { cn } from "@/lib/utils";

type SimpleIconProps = {
  icon: SimpleIconType;
  className?: string;
} & React.SVGProps<SVGSVGElement>;

export function SimpleIcon({ icon, className, ...props }: SimpleIconProps) {
  return (
    <svg
      viewBox="0 0 24 24"
      aria-label={icon.title}
      aria-hidden="false"
      focusable="false"
      className={cn("size-5 fill-foreground", className)}
      {...props}
    >
      <title>{icon.title}</title>
      <path d={icon.path} />
    </svg>
  );
}
