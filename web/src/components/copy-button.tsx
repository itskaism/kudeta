"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

import type { VariantProps } from "class-variance-authority";
import { CheckIcon, CopyIcon } from "lucide-react";
import { toast } from "sonner";

import { Button, type buttonVariants } from "@/components/ui/button";
import { cn, copyText } from "@/lib/utils";

type CopyButtonProps = {
  /** Text to copy; empty disables the button. */
  text: string | null | undefined;
  /** Toast shown after a successful copy. */
  successMessage?: string;
  label?: React.ReactNode;
  size?: VariantProps<typeof buttonVariants>["size"];
  variant?: VariantProps<typeof buttonVariants>["variant"];
  className?: string;
};

/**
 * Shared clipboard button with success feedback. In insecure HTTP contexts it
 * still works through the fallback inside `copyText`.
 */
export function CopyButton({
  text,
  successMessage = "Copied",
  label = "Copy",
  size = "sm",
  variant = "outline",
  className,
}: CopyButtonProps) {
  const [copied, setCopied] = React.useState(false);
  const resetTimer = React.useRef<ReturnType<typeof setTimeout> | null>(null);

  React.useEffect(
    () => () => {
      if (resetTimer.current) clearTimeout(resetTimer.current);
    },
    [],
  );

  async function copy() {
    if (!text) return;
    if (await copyText(text)) {
      setCopied(true);
      toast.success(successMessage);
      if (resetTimer.current) clearTimeout(resetTimer.current);
      resetTimer.current = setTimeout(() => setCopied(false), 1500);
      return;
    }
    toast.error("Copy failed; select the text manually to copy");
  }

  return (
    <Button
      type="button"
      size={size}
      variant={variant}
      className={cn(className)}
      disabled={!text}
      onClick={() => void copy()}
    >
      {copied ? <CheckIcon /> : <CopyIcon />}
      {label}
    </Button>
  );
}
