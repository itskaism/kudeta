"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

// There is no typography plugin here, so every element is styled explicitly.
// `node` is react-markdown metadata and is stripped before spreading to the DOM.
const components: Components = {
  h1: ({ node: _node, ...props }) => <div className="mt-2.5 font-semibold text-base" {...props} />,
  h2: ({ node: _node, ...props }) => <div className="mt-2 font-semibold text-sm" {...props} />,
  h3: ({ node: _node, ...props }) => <div className="mt-1.5 font-medium text-foreground/90 text-sm" {...props} />,
  h4: ({ node: _node, ...props }) => <div className="mt-1.5 font-medium text-foreground/90 text-sm" {...props} />,
  p: ({ node: _node, ...props }) => <p className="leading-relaxed" {...props} />,
  ul: ({ node: _node, ...props }) => <ul className="my-1 list-disc space-y-0.5 pl-5" {...props} />,
  ol: ({ node: _node, ...props }) => <ol className="my-1 list-decimal space-y-0.5 pl-5" {...props} />,
  strong: ({ node: _node, ...props }) => <strong className="font-semibold" {...props} />,
  a: ({ node: _node, ...props }) => (
    <a className="text-primary underline underline-offset-2" target="_blank" rel="noreferrer" {...props} />
  ),
  hr: () => <hr className="my-2 border-border" />,
  blockquote: ({ node: _node, ...props }) => (
    <blockquote className="my-1 border-border border-l-2 pl-2.5 text-muted-foreground" {...props} />
  ),
  pre: ({ node: _node, ...props }) => (
    <pre className="my-1.5 overflow-auto rounded-md bg-muted/70 p-2.5 text-xs leading-relaxed" {...props} />
  ),
  code: ({ node: _node, className, children, ...props }) => {
    if (className?.includes("language-")) {
      return (
        <code className={`font-mono text-xs ${className}`} {...props}>
          {children}
        </code>
      );
    }
    return (
      <code className="break-all rounded bg-muted px-1 py-0.5 font-mono text-[0.85em]" {...props}>
        {children}
      </code>
    );
  },
  table: ({ node: _node, ...props }) => (
    <div className="my-1.5 overflow-x-auto">
      <table className="w-full border-collapse text-xs" {...props} />
    </div>
  ),
  th: ({ node: _node, ...props }) => (
    <th className="border border-border bg-muted/60 px-2 py-1 text-left font-medium" {...props} />
  ),
  td: ({ node: _node, ...props }) => <td className="border border-border px-2 py-1 align-top" {...props} />,
};

export function Markdown({ text }: { text: string }) {
  return (
    <div className="min-w-0 space-y-1.5 text-sm [&>*:first-child]:mt-0">
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}>
        {text}
      </ReactMarkdown>
    </div>
  );
}
