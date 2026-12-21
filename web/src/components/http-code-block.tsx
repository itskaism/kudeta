"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

import { CheckIcon, CopyIcon, WrapTextIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { cn, copyText } from "@/lib/utils";

function statusTone(status: number): string {
  if (status >= 500) return "text-red-500";
  if (status >= 400) return "text-amber-500";
  if (status >= 300) return "text-blue-500";
  if (status >= 200) return "text-emerald-500";
  return "text-muted-foreground";
}

const RESPONSE_START = /^(HTTP\/\S+)(\s+)(\d{3})(.*)$/;
const REQUEST_START = /^([A-Z]+)(\s+)(\S+)(\s+)(HTTP\/\S+)$/;

function StartLine({ line }: { line: string }) {
  const response = RESPONSE_START.exec(line);
  if (response) {
    return (
      <>
        <span className="text-muted-foreground">{response[1]}</span>
        {response[2]}
        <span className={statusTone(Number(response[3]))}>{response[3]}</span>
        {response[4]}
      </>
    );
  }
  const request = REQUEST_START.exec(line);
  if (request) {
    return (
      <>
        <span className="font-semibold text-primary">{request[1]}</span>
        {request[2]}
        <span className="text-chart-2">{request[3]}</span>
        {request[4]}
        <span className="text-muted-foreground">{request[5]}</span>
      </>
    );
  }
  return <>{line}</>;
}

function HeaderLine({ line }: { line: string }) {
  const separator = line.indexOf(":");
  if (separator <= 0) return <>{line}</>;
  return (
    <>
      <span className="text-primary">{line.slice(0, separator)}</span>
      <span className="text-muted-foreground">:</span>
      <span className="text-chart-2">{line.slice(separator + 1)}</span>
    </>
  );
}

const JSON_TOKEN = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;

function JsonBody({ body }: { body: string }) {
  const parts: React.ReactNode[] = [];
  let cursor = 0;
  for (const match of body.matchAll(JSON_TOKEN)) {
    const index = match.index ?? 0;
    if (index > cursor) parts.push(body.slice(cursor, index));
    let className = "text-chart-4";
    if (match[1]) className = match[2] ? "text-primary" : "text-chart-2";
    else if (match[3]) className = "text-chart-3";
    parts.push(
      <span key={`${index}-${match[0].length}`} className={className}>
        {match[0]}
      </span>,
    );
    cursor = index + match[0].length;
  }
  if (cursor < body.length) parts.push(body.slice(cursor));
  return <>{parts}</>;
}

const MARKUP_TOKEN = /<\/?[A-Za-z][^>]*>|<!--[\s\S]*?-->/g;

function MarkupBody({ body }: { body: string }) {
  const parts: React.ReactNode[] = [];
  let cursor = 0;
  for (const match of body.matchAll(MARKUP_TOKEN)) {
    const index = match.index ?? 0;
    if (index > cursor) parts.push(body.slice(cursor, index));
    parts.push(
      <span key={`${index}-${match[0].length}`} className="text-primary">
        {match[0]}
      </span>,
    );
    cursor = index + match[0].length;
  }
  if (cursor < body.length) parts.push(body.slice(cursor));
  return <>{parts}</>;
}

type BodyFormat = "json" | "markup" | "plain";

function detectBodyFormat(body: string): BodyFormat {
  const first = body.trimStart().charAt(0);
  if (first === "{" || first === "[") return "json";
  if (first === "<") return "markup";
  return "plain";
}

function BodyLine({ body, format }: { body: string; format: BodyFormat }) {
  if (format === "json") return <JsonBody body={body} />;
  if (format === "markup") return <MarkupBody body={body} />;
  return <>{body}</>;
}

export const HIGHLIGHT_MAX_BYTES = 32 * 1024;
export const HIGHLIGHT_MAX_LINES = 400;

function countLines(text: string): number {
  let count = 1;
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) === 10) count++;
  }
  return count;
}

function utf8ByteLength(text: string): number {
  if (!text) return 0;
  return new TextEncoder().encode(text).length;
}

export function HttpCodeBlock({ raw }: { raw: string }) {
  const [wrapLines, setWrapLines] = React.useState(true);
  const [copied, setCopied] = React.useState(false);
  // Track which payload the operator explicitly opted to highlight so switching messages resets safely.
  const [highlightedRaw, setHighlightedRaw] = React.useState<string | null>(null);
  const value = raw || "(empty)";
  const normalized = React.useMemo(() => value.replaceAll("\r\n", "\n"), [value]);
  const byteLength = React.useMemo(() => utf8ByteLength(raw), [raw]);
  const lineCount = React.useMemo(() => countLines(normalized), [normalized]);
  const isLarge = byteLength > HIGHLIGHT_MAX_BYTES || lineCount > HIGHLIGHT_MAX_LINES;
  const plainMode = isLarge && highlightedRaw !== raw;

  const parsed = React.useMemo(() => {
    if (plainMode) return null;
    const lines = normalized.split("\n");
    const separator = lines.indexOf("");
    const body = separator >= 0 ? lines.slice(separator + 1).join("\n") : "";
    return { lines, separator, bodyFormat: detectBodyFormat(body) };
  }, [normalized, plainMode]);

  React.useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  async function copyPacket() {
    if (await copyText(value)) {
      setCopied(true);
      return;
    }
    toast.error("Copy failed; use Ctrl/Cmd+A then copy");
  }

  function renderLine(line: string, index: number, separator: number, bodyFormat: BodyFormat) {
    if (index === 0) return <StartLine line={line} />;
    if (separator < 0 || index < separator) return <HeaderLine line={line} />;
    if (index === separator) return null;
    return <BodyLine body={line} format={bodyFormat} />;
  }

  return (
    <div className="mx-3 my-4 overflow-hidden rounded-md border bg-background shadow-xs">
      {isLarge && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-3 py-1.5 text-xs">
          <span className="text-muted-foreground tabular-nums">
            {plainMode ? "Plain view for large message" : "Syntax highlighting enabled"} (
            {byteLength.toLocaleString("en-US")} bytes, {lineCount.toLocaleString("en-US")}{" "}
            {lineCount === 1 ? "line" : "lines"})
          </span>
          <Button
            type="button"
            variant="outline"
            size="xs"
            aria-pressed={!plainMode}
            onClick={() => setHighlightedRaw(plainMode ? raw : null)}
          >
            {plainMode ? "Highlight syntax" : "Use plain view"}
          </Button>
        </div>
      )}
      <div className="relative">
        <div className="absolute top-2 right-2 flex items-center gap-0.5 rounded-md border bg-background/95 p-0.5 shadow-xs">
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label={wrapLines ? "Disable word wrap" : "Enable word wrap"}
                aria-pressed={wrapLines}
                onClick={() => setWrapLines((current) => !current)}
              >
                <WrapTextIcon aria-hidden="true" />
              </Button>
            </TooltipTrigger>
            <TooltipContent side="bottom">{wrapLines ? "Disable word wrap" : "Enable word wrap"}</TooltipContent>
          </Tooltip>
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label={copied ? "Message copied" : "Copy message"}
                onClick={() => void copyPacket()}
              >
                {copied ? <CheckIcon aria-hidden="true" /> : <CopyIcon aria-hidden="true" />}
              </Button>
            </TooltipTrigger>
            <TooltipContent side="bottom">{copied ? "Copied" : "Copy message"}</TooltipContent>
          </Tooltip>
        </div>
        {/* A textarea cannot carry line numbers or highlighted markup. */}
        {/* biome-ignore lint/a11y/useSemanticElements: highlighted, line-numbered text cannot be a textarea. */}
        <div
          role="textbox"
          aria-label="HTTP message code"
          aria-multiline="true"
          aria-readonly="true"
          tabIndex={0}
          className="max-h-[calc(100vh-15rem)] min-w-0 overflow-auto bg-background py-3 font-mono text-xs outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
          onKeyDown={(event) => {
            if (!(event.ctrlKey || event.metaKey) || event.key.toLowerCase() !== "a") return;
            event.preventDefault();
            const selection = window.getSelection();
            if (!selection) return;
            const range = document.createRange();
            range.selectNodeContents(event.currentTarget);
            selection.removeAllRanges();
            selection.addRange(range);
          }}
        >
          {plainMode || !parsed ? (
            <pre
              className={cn(
                "m-0 min-w-0 px-3 pr-16 leading-relaxed [tab-size:4]",
                wrapLines ? "break-words whitespace-pre-wrap" : "whitespace-pre",
              )}
            >
              {normalized}
            </pre>
          ) : (
            parsed.lines.map((line, index) => (
              <div
                // biome-ignore lint/suspicious/noArrayIndexKey: HTTP lines are positional within a static snapshot.
                key={index}
                data-line={index + 1}
                className="grid min-w-0 grid-cols-[1.5rem_minmax(0,1fr)] leading-relaxed before:sticky before:left-0 before:self-stretch before:border-r before:bg-muted/20 before:px-1 before:text-right before:text-muted-foreground/60 before:content-[attr(data-line)]"
              >
                <code
                  className={cn(
                    "min-h-[1lh] min-w-0 pr-16 pl-1.5 [tab-size:4]",
                    wrapLines ? "break-words whitespace-pre-wrap" : "whitespace-pre",
                  )}
                >
                  {renderLine(line, index, parsed.separator, parsed.bodyFormat)}
                </code>
              </div>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
