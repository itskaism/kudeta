// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import Image from "next/image";
import Link from "next/link";

import { ShieldAlertIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import { mergeAuthorizedScopeRules, suggestScopeRulesFromText } from "@/lib/scope-suggest";
import type { Activity, OperatorQuestion } from "@/lib/types";

const SCOPE_QUESTION_RE =
  /\b(?:authorized|authorize|authoriz(?:ation|ing)|out-of-scope|scope|allow[- ]?list|white[- ]?list|allow\s+(?:https?:\/\/)?(?:\*\.)?(?:[a-z0-9-]+(?:\.[a-z0-9-]+)+|\d{1,3}(?:\.\d{1,3}){3}(?:\/\d{1,2})?|localhost)|(?:di)?izin(?:kan)?|cakupan)\b/i;

type Owner = "tasks" | "conversations";
const terminalLabels: Record<OperatorQuestion["state"], string> = {
  pending: "Waiting for your answer",
  answered: "Answer saved; delivery pending",
  delivered: "Answer sent to this run",
  declined: "Request declined",
  cancelled: "Run cancelled before delivery",
  timed_out: "Request expired without delivery",
  interrupted: "Run ended; this request cannot be resumed",
};

function QuestionImage({ owner, ownerId, questionId }: { owner: Owner; ownerId: string; questionId: string }) {
  const [url, setUrl] = React.useState("");
  const [error, setError] = React.useState("");
  const retryImage = React.useRef<(() => Promise<void>) | null>(null);
  React.useEffect(() => {
    const controller = new AbortController();
    let objectURL = "";
    async function load() {
      setError("");
      setUrl("");
      try {
        const blob = await api.operatorQuestionImage(owner, ownerId, questionId, controller.signal);
        if (controller.signal.aborted) return;
        if (objectURL) URL.revokeObjectURL(objectURL);
        objectURL = URL.createObjectURL(blob);
        setUrl(objectURL);
      } catch (failure) {
        if (!controller.signal.aborted) setError((failure as Error).message);
      }
    }
    retryImage.current = load;
    void load();
    return () => {
      retryImage.current = null;
      controller.abort();
      if (objectURL) URL.revokeObjectURL(objectURL);
    };
  }, [owner, ownerId, questionId]);
  if (error)
    return (
      <div role="alert" className="space-y-2 text-sm">
        <p>{error}</p>
        <Button type="button" variant="outline" onClick={() => void retryImage.current?.()}>
          Retry screenshot
        </Button>
      </div>
    );
  return (
    <div className="max-w-lg space-y-1">
      <div className="flex aspect-video items-center justify-center rounded border bg-muted">
        {url ? (
          <a
            href={url}
            target="_blank"
            rel="noopener noreferrer"
            className="h-full w-full cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2"
          >
            <Image
              src={url}
              alt="Screenshot supplied with this operator question. Open full image."
              width={1280}
              height={720}
              unoptimized
              className="h-full w-full object-contain"
            />
          </a>
        ) : (
          <p role="status" className="text-muted-foreground text-sm">
            Loading screenshot…
          </p>
        )}
      </div>
      <p className="text-muted-foreground text-xs">Select the screenshot to open the full image.</p>
    </div>
  );
}

function QuestionCard({
  question: q,
  owner,
  ownerId,
  refresh,
  onOpenScopeRules,
  onScopeUpdated,
}: {
  question: OperatorQuestion;
  owner: Owner;
  ownerId: string;
  refresh: () => void;
  onOpenScopeRules?: () => void;
  onScopeUpdated?: () => void;
}) {
  const [choices, setChoices] = React.useState<string[]>([]);
  const [note, setNote] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [saved, setSaved] = React.useState<"answered" | "declined" | null>(null);
  const [error, setError] = React.useState("");
  const [scopeBusy, setScopeBusy] = React.useState<"exact" | "wildcard" | null>(null);
  const [scopeNotice, setScopeNotice] = React.useState("");
  const [scopeError, setScopeError] = React.useState("");
  const locked = React.useRef(false);
  const mountedRef = React.useRef(true);
  React.useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  const state = q.state === "pending" && saved ? saved : q.state;
  const pending = state === "pending";
  const noteId = `operator-note-${q.id}`;
  const taskId = owner === "tasks" && ownerId ? ownerId : null;
  const isScopeQuestion = Boolean(pending && taskId && SCOPE_QUESTION_RE.test(q.request.question));
  const scopeSuggestion = React.useMemo(() => {
    if (!isScopeQuestion) return null;
    const text = `${q.request.question} ${q.request.options
      .map((option) => `${option.label} ${option.description ?? ""}`)
      .join(" ")}`;
    return suggestScopeRulesFromText(text);
  }, [isScopeQuestion, q.request.options, q.request.question]);

  async function addScopeRules(mode: "exact" | "wildcard") {
    if (!taskId || !scopeSuggestion || scopeBusy) return;
    const rulesToAdd = mode === "wildcard" ? scopeSuggestion.wildcardRules : scopeSuggestion.rules;
    if (rulesToAdd.length === 0) return;
    setScopeBusy(mode);
    setScopeNotice("");
    setScopeError("");
    try {
      const current = await api.taskAuthorizedScope(taskId);
      const merged = mergeAuthorizedScopeRules(current.source ?? "", rulesToAdd);
      if (merged.added.length === 0) {
        if (mountedRef.current) setScopeNotice("Already covered by authorized scope.");
        return;
      }
      await api.putTaskAuthorizedScope(taskId, merged.source, current.digest ?? "", true);
      onScopeUpdated?.();
      if (mountedRef.current) {
        setScopeNotice(`Added ${merged.added.join(", ")} to authorized scope. Answer below to continue.`);
      }
    } catch (failure) {
      if (mountedRef.current) {
        setScopeError(
          failure instanceof Error && failure.message ? failure.message : "Could not update authorized scope.",
        );
      }
    } finally {
      if (mountedRef.current) setScopeBusy(null);
    }
  }

  async function submit(decline: boolean) {
    if (locked.current || !pending) return;
    locked.current = true;
    setBusy(true);
    setError("");
    try {
      await api.answerOperatorQuestion(owner, ownerId, q.id, {
        run_id: q.run_id,
        choices: decline ? [] : choices,
        note,
        decline,
      });
      setSaved(decline ? "declined" : "answered");
    } catch (failure) {
      locked.current = false;
      setError((failure as Error).message);
    } finally {
      setBusy(false);
      refresh();
    }
  }

  return (
    <section
      aria-labelledby={`operator-title-${q.id}`}
      className="my-3 min-w-0 space-y-3 rounded-md border border-l-2 border-l-primary bg-background p-3 text-foreground sm:p-4"
    >
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 text-xs">
        <p className="font-medium" role="status">
          {terminalLabels[state]}
        </p>
        <p className="break-words text-muted-foreground">
          {q.agent_key}
          {q.intent_id ? ` · Intent ${q.intent_id}` : ""}
        </p>
      </div>
      <h3
        id={`operator-title-${q.id}`}
        className="whitespace-pre-wrap break-words font-medium text-sm [overflow-wrap:anywhere]"
      >
        {q.request.question}
      </h3>
      {q.has_image && <QuestionImage owner={owner} ownerId={ownerId} questionId={q.id} />}
      {isScopeQuestion && taskId && (
        <div className="space-y-2 rounded-md border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-amber-950 dark:text-amber-200">
          <div className="flex items-start gap-2">
            <ShieldAlertIcon className="mt-0.5 size-4 shrink-0 text-amber-700 dark:text-amber-400" aria-hidden="true" />
            <p className="min-w-0 font-medium">Answering a question does not change authorized scope.</p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {scopeSuggestion && scopeSuggestion.rules.length > 0 && (
              <Button
                type="button"
                size="sm"
                className="min-h-11 max-w-full px-2.5 text-xs focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2 sm:min-h-8"
                disabled={scopeBusy !== null}
                onClick={() => void addScopeRules("exact")}
              >
                {scopeBusy === "exact" && <Spinner data-icon="inline-start" />}
                <span className="truncate">Add {scopeSuggestion.primaryLabel} to scope</span>
              </Button>
            )}
            {scopeSuggestion && scopeSuggestion.wildcardSource && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="min-h-11 shrink-0 border-amber-500/40 bg-background px-2.5 text-xs text-foreground hover:bg-accent focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2 sm:min-h-8"
                title={`Add ${scopeSuggestion.wildcardRules.join(", ")} to authorized scope`}
                disabled={scopeBusy !== null}
                onClick={() => void addScopeRules("wildcard")}
              >
                {scopeBusy === "wildcard" && <Spinner data-icon="inline-start" />}
                <span>+ subdomains</span>
              </Button>
            )}
            {onOpenScopeRules ? (
              <button
                type="button"
                onClick={onOpenScopeRules}
                className="inline-flex min-h-11 cursor-pointer items-center px-1 text-xs font-medium text-amber-950 underline underline-offset-4 hover:text-amber-800 focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2 sm:min-h-8 dark:text-amber-200 dark:hover:text-amber-100"
              >
                Open scope rules
              </button>
            ) : (
              <Link
                href={`/function/tasks/detail?id=${encodeURIComponent(taskId)}&tab=overview`}
                className="inline-flex min-h-11 items-center px-1 text-xs font-medium text-amber-950 underline underline-offset-4 hover:text-amber-800 focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2 sm:min-h-8 dark:text-amber-200 dark:hover:text-amber-100"
              >
                Open scope rules
              </Link>
            )}
          </div>
          {scopeNotice && (
            <p aria-live="polite" className="break-words text-xs font-medium text-emerald-800 dark:text-emerald-300">
              {scopeNotice}
            </p>
          )}
          {scopeError && (
            <p role="alert" className="break-words text-xs font-medium text-destructive">
              {scopeError}
            </p>
          )}
        </div>
      )}
      {pending ? (
        <form
          className="space-y-3"
          onSubmit={(event) => {
            event.preventDefault();
            void submit(false);
          }}
        >
          {q.request.options.length > 0 && (
            <fieldset disabled={busy} className="min-w-0 space-y-2">
              <legend className="mb-2 text-muted-foreground text-xs">
                {q.request.multiple
                  ? "Choose any applicable options, or write a custom answer."
                  : "Choose one option, or write a custom answer."}
              </legend>
              {q.request.options.map((option) => (
                <label
                  key={option.id}
                  className="flex min-h-11 cursor-pointer items-start gap-3 rounded border p-3 hover:bg-muted has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-60"
                >
                  <input
                    type={q.request.multiple ? "checkbox" : "radio"}
                    name={`operator-choice-${q.id}`}
                    value={option.id}
                    checked={choices.includes(option.id)}
                    onChange={(event) => {
                      const checked = event.target.checked;
                      setChoices((current) => {
                        if (!q.request.multiple) return [option.id];
                        return checked ? [...current, option.id] : current.filter((id) => id !== option.id);
                      });
                    }}
                    className="mt-0.5 size-4 shrink-0 cursor-pointer accent-primary focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2"
                  />
                  <span className="min-w-0 break-words text-sm [overflow-wrap:anywhere]">
                    <span className="font-medium">{option.label}</span>
                    {q.request.recommended === option.id && (
                      <span className="ml-2 text-muted-foreground text-xs">Recommended by agent</span>
                    )}
                    {option.description && (
                      <span className="mt-1 block text-muted-foreground text-xs">{option.description}</span>
                    )}
                  </span>
                </label>
              ))}
              {!q.request.multiple && (
                <label className="flex min-h-11 cursor-pointer items-center gap-3 rounded border px-3 py-2 text-sm hover:bg-muted has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-60">
                  <input
                    type="radio"
                    name={`operator-choice-${q.id}`}
                    value=""
                    checked={choices.length === 0}
                    onChange={() => setChoices([])}
                    className="size-4 cursor-pointer accent-primary focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2"
                  />
                  Custom answer
                </label>
              )}
            </fieldset>
          )}
          <div className="space-y-2">
            <label htmlFor={noteId} className="block font-medium text-sm">
              {q.request.options.length ? "Additional note or custom answer" : "Your answer"}
            </label>
            <Textarea
              id={noteId}
              value={note}
              onChange={(event) => setNote(event.target.value)}
              disabled={busy}
              required={choices.length === 0}
              maxLength={8192}
              rows={3}
              aria-describedby={`${noteId}-boundary`}
              className="min-h-24 w-full focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2"
            />
          </div>
          <p id={`${noteId}-boundary`} className="text-muted-foreground text-xs">
            This answer does not change target scope or approve blocked tools.
          </p>
          {error && (
            <p role="alert" className="break-words text-destructive text-sm">
              {error}
            </p>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="submit"
              disabled={busy || (choices.length === 0 && !note.trim())}
              className="min-h-11 focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2"
            >
              {busy ? "Saving answer…" : "Send answer"}
            </Button>
            <Button
              type="button"
              variant="outline"
              disabled={busy}
              onClick={() => void submit(true)}
              className="min-h-11 focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-solid focus-visible:outline-offset-2"
            >
              Decline
            </Button>
            <span className="text-muted-foreground text-xs">
              Expires <time dateTime={q.expires_at}>{new Date(q.expires_at).toLocaleTimeString("en-US")}</time>
            </span>
          </div>
        </form>
      ) : (
        <div className="space-y-2 break-words text-sm [overflow-wrap:anywhere]">
          {q.answer && (
            <>
              {q.answer.choices.length > 0 && (
                <p>
                  {q.answer.choices
                    .map((id) => q.request.options.find((option) => option.id === id)?.label ?? id)
                    .join(", ")}
                </p>
              )}
              {q.answer.note && <p className="whitespace-pre-wrap">{q.answer.note}</p>}
              <p className="text-muted-foreground text-xs">Answered by {q.answered_by}</p>
            </>
          )}
          {state !== "delivered" && state !== "answered" && state !== "declined" && (
            <p className="text-muted-foreground text-xs">
              No answer will be injected into another run. Ask the agent to issue a new request if this decision is
              still needed.
            </p>
          )}
          {error && (
            <p role="alert" className="text-destructive text-sm">
              {error}
            </p>
          )}
        </div>
      )}
    </section>
  );
}

export function OperatorQuestions({
  owner,
  ownerId,
  activity,
  live,
  providedQuestions,
  onRefreshProvided,
  onOpenScopeRules,
  onScopeUpdated,
}: {
  owner: Owner;
  ownerId: string;
  activity: Activity[];
  live?: boolean;
  providedQuestions?: OperatorQuestion[];
  onRefreshProvided?: () => void;
  onOpenScopeRules?: () => void;
  onScopeUpdated?: () => void;
}) {
  const calls = new Set<string>();
  for (const entry of activity) {
    if (entry.tool === "ask_operator" && entry.tool_use_id) calls.add(entry.tool_use_id);
  }
  if (calls.size === 0) return null;
  const toolIDs = JSON.stringify([...calls]);
  if (providedQuestions !== undefined) {
    return (
      <ProvidedQuestions
        key={`${owner}:${ownerId}`}
        owner={owner}
        ownerId={ownerId}
        toolIDs={toolIDs}
        questions={providedQuestions}
        live={live}
        onRefresh={onRefreshProvided}
        onOpenScopeRules={onOpenScopeRules}
        onScopeUpdated={onScopeUpdated}
      />
    );
  }
  return (
    <TrackedQuestions
      key={`${owner}:${ownerId}`}
      owner={owner}
      ownerId={ownerId}
      toolIDs={toolIDs}
      live={live}
      onOpenScopeRules={onOpenScopeRules}
      onScopeUpdated={onScopeUpdated}
    />
  );
}

function ProvidedQuestions({
  owner,
  ownerId,
  toolIDs,
  questions,
  live,
  onRefresh,
  onOpenScopeRules,
  onScopeUpdated,
}: {
  owner: Owner;
  ownerId: string;
  toolIDs: string;
  questions: OperatorQuestion[];
  live?: boolean;
  onRefresh?: () => void;
  onOpenScopeRules?: () => void;
  onScopeUpdated?: () => void;
}) {
  const calls = React.useMemo(() => new Set<string>(JSON.parse(toolIDs)), [toolIDs]);
  const visibleQuestions = React.useMemo(
    () => questions.filter((question) => calls.has(question.tool_use_id)).reverse(),
    [calls, questions],
  );
  const missingLiveCall = live && new Set(visibleQuestions.map((question) => question.tool_use_id)).size < calls.size;
  const requestedMissingRef = React.useRef("");

  React.useEffect(() => {
    if (!missingLiveCall || !onRefresh) return;
    if (requestedMissingRef.current === toolIDs) return;
    requestedMissingRef.current = toolIDs;
    onRefresh();
  }, [missingLiveCall, onRefresh, toolIDs]);

  return (
    <div className="min-w-0">
      {visibleQuestions.length === 0 && (
        <p role="status" className="py-2 text-muted-foreground text-xs">
          {live ? "Waiting for the operator request..." : "No operator request was recorded for this call."}
        </p>
      )}
      {visibleQuestions.map((question) => (
        <QuestionCard
          key={`${question.run_id}:${question.id}`}
          question={question}
          owner={owner}
          ownerId={ownerId}
          refresh={() => onRefresh?.()}
          onOpenScopeRules={onOpenScopeRules}
          onScopeUpdated={onScopeUpdated}
        />
      ))}
    </div>
  );
}

function TrackedQuestions({
  owner,
  ownerId,
  toolIDs,
  live,
  onOpenScopeRules,
  onScopeUpdated,
}: {
  owner: Owner;
  ownerId: string;
  toolIDs: string;
  live?: boolean;
  onOpenScopeRules?: () => void;
  onScopeUpdated?: () => void;
}) {
  const calls = React.useMemo(() => new Set<string>(JSON.parse(toolIDs)), [toolIDs]);
  const [questions, setQuestions] = React.useState<OperatorQuestion[]>([]);
  const [error, setError] = React.useState("");
  const [loading, setLoading] = React.useState(true);
  const refreshQuestions = React.useRef<(() => Promise<void>) | null>(null);
  React.useEffect(() => {
    const controller = new AbortController();
    let timer: number | undefined;
    let fetching = false;
    let queued = false;
    let retryDelay = 3000;
    setLoading(true);
    async function load() {
      if (controller.signal.aborted) return;
      if (fetching) {
        queued = true;
        return;
      }
      fetching = true;
      window.clearTimeout(timer);
      try {
        const result = await api.operatorQuestions(owner, ownerId, controller.signal);
        if (controller.signal.aborted || queued) return;
        const visible = result.questions.filter((question) => calls.has(question.tool_use_id)).reverse();
        setQuestions(visible);
        setError("");
        retryDelay = 3000;
        if (
          visible.some((question) => question.state === "pending" || question.state === "answered") ||
          (live && new Set(visible.map((question) => question.tool_use_id)).size < calls.size)
        ) {
          timer = window.setTimeout(load, 1500);
        }
      } catch (failure) {
        if (controller.signal.aborted || queued) return;
        setError((failure as Error).message);
        timer = window.setTimeout(load, retryDelay);
        retryDelay = Math.min(retryDelay * 2, 30000);
      } finally {
        fetching = false;
        if (!controller.signal.aborted) {
          if (queued) {
            queued = false;
            void load();
          } else {
            setLoading(false);
          }
        }
      }
    }
    refreshQuestions.current = load;
    void load();
    return () => {
      refreshQuestions.current = null;
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [owner, ownerId, calls, live]);
  const visibleQuestions = questions.filter((question) => calls.has(question.tool_use_id));
  return (
    <div className="min-w-0">
      {error && (
        <div role="alert" className="space-y-2 py-3 text-sm">
          <p>Could not refresh operator requests: {error}</p>
          <Button type="button" variant="outline" onClick={() => void refreshQuestions.current?.()}>
            Retry requests
          </Button>
        </div>
      )}
      {visibleQuestions.length === 0 && !error && (
        <p role="status" className="py-2 text-muted-foreground text-xs">
          {loading || live ? "Waiting for the operator request…" : "No operator request was recorded for this call."}
        </p>
      )}
      {visibleQuestions.map((question) => (
        <QuestionCard
          key={`${question.run_id}:${question.id}`}
          question={question}
          owner={owner}
          ownerId={ownerId}
          refresh={() => void refreshQuestions.current?.()}
          onOpenScopeRules={onOpenScopeRules}
          onScopeUpdated={onScopeUpdated}
        />
      ))}
    </div>
  );
}
