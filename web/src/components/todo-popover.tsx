"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

import { ListTodo } from "lucide-react";

import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { cn } from "@/lib/utils";

const MARKS: Record<string, string> = { pending: "☐", in_progress: "▶", completed: "✔" };

/**
 * Shows the latest TodoWrite state for a session. The activity list only holds
 * a seq, so opening the popover fetches that step's detail and parses its
 * `{todos: […]}` payload.
 */
export function TodoPopover({
  seq,
  fetchDetail,
}: {
  seq: number | null;
  fetchDetail: (seq: number) => Promise<string>;
}) {
  const [open, setOpen] = React.useState(false);
  const [todos, setTodos] = React.useState<{ content: string; status: string }[] | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");

  const load = React.useCallback(async () => {
    if (seq == null) return;
    setLoading(true);
    setError("");
    try {
      const detail = await fetchDetail(seq);
      // Detail may carry a "TodoWrite " prefix before the JSON object.
      const start = detail.indexOf("{");
      const parsed = JSON.parse(start >= 0 ? detail.slice(start) : detail);
      setTodos(Array.isArray(parsed?.todos) ? parsed.todos : []);
    } catch {
      setError("Failed to parse todos");
      setTodos(null);
    } finally {
      setLoading(false);
    }
  }, [seq, fetchDetail]);

  // Refetch on each open: the list changes while a run progresses.
  React.useEffect(() => {
    if (open) void load();
  }, [open, load]);

  const disabled = seq == null;

  return (
    <Popover open={open} onOpenChange={disabled ? undefined : setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          disabled={disabled}
          title={disabled ? "No todos in this session" : "View latest todos"}
          className="flex items-center gap-0.5 text-muted-foreground/70 text-xs hover:text-primary disabled:pointer-events-none disabled:opacity-40"
        >
          <ListTodo className="size-3" />
          Todo
        </button>
      </PopoverTrigger>
      <PopoverContent align="end" className="max-h-80 w-80 overflow-auto p-2">
        <p className="px-1 pb-1 font-medium text-[11px] text-muted-foreground">
          Latest todos{loading ? " · Loading…" : ""}
        </p>
        {error && <p className="px-1 text-destructive text-xs">{error}</p>}
        {todos && todos.length === 0 && !loading && <p className="px-1 text-muted-foreground text-xs">(empty)</p>}
        <ul className="space-y-0.5">
          {(todos ?? []).map((todo, index) => (
            <li
              key={`${index}:${todo.content}`}
              className={cn(
                "flex gap-1.5 px-1 text-xs",
                todo.status === "completed" && "text-muted-foreground line-through",
              )}
            >
              <span className="shrink-0">{MARKS[todo.status] ?? "☐"}</span>
              <span className="break-words">{todo.content}</span>
            </li>
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  );
}
