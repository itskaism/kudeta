// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Activity, OperatorQuestion } from "@/lib/types";

import { OperatorQuestions } from "./operator-questions";

vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const request = vi.fn<typeof fetch>();
const activity: Activity[] = [
  {
    seq: 1,
    worker: "main",
    ts: "2026-01-01T00:00:00Z",
    kind: "tool_use",
    tool: "ask_operator",
    tool_use_id: "call-1",
    summary: "Choose a format",
  },
];
const question: OperatorQuestion = {
  id: "q1",
  run_id: "run-1",
  tool_use_id: "call-1",
  agent_key: "main",
  request: { question: "Which format?", multiple: false, options: [] },
  state: "pending",
  answer: null,
  answered_by: "",
  created_at: activity[0].ts,
  expires_at: "2026-01-01T00:05:00Z",
  answered_at: null,
  delivered_at: null,
  has_image: false,
};

function list(...questions: OperatorQuestion[]) {
  return Response.json({ questions });
}

async function advance(ms = 0) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

function questions(ownerId = "1", events = activity) {
  return <OperatorQuestions owner="tasks" ownerId={ownerId} activity={events} live />;
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("fetch", request.mockReset());
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("operator question refresh", () => {
  it("locks a saved answer, discards an in-flight stale GET and immediately reconciles once", async () => {
    const stale = Promise.withResolvers<Response>();
    const post = Promise.withResolvers<Response>();
    request.mockResolvedValueOnce(list(question)).mockReturnValueOnce(stale.promise).mockReturnValueOnce(post.promise);
    render(questions());
    await advance();
    fireEvent.change(screen.getByLabelText("Your answer"), { target: { value: "PDF" } });
    await advance(1500);
    const send = screen.getByRole("button", { name: "Send answer" });
    fireEvent.click(send);
    fireEvent.click(send);
    expect(send).toBeDisabled();
    expect(screen.getByRole("button", { name: "Decline" })).toBeDisabled();
    expect(request).toHaveBeenCalledTimes(3);
    const [url, init] = request.mock.calls[2];
    expect(url).toBe("/api/tasks/1/operator-questions/q1/answer");
    expect(JSON.parse(String(init?.body))).toEqual({ run_id: "run-1", choices: [], note: "PDF", decline: false });
    post.resolve(Response.json({ status: "accepted" }));
    await advance();
    expect(screen.getByRole("status")).toHaveTextContent("Answer saved; delivery pending");
    expect(screen.queryByRole("button", { name: "Send answer" })).toBeNull();
    expect(request).toHaveBeenCalledTimes(3);
    request.mockResolvedValueOnce(list(question));
    stale.resolve(list());
    await advance();
    expect(request).toHaveBeenCalledTimes(4);
    expect(screen.getByRole("status")).toHaveTextContent("Answer saved; delivery pending");
    expect(screen.queryByLabelText("Your answer")).toBeNull();
    request.mockResolvedValueOnce(list({ ...question, state: "answered" }));
    await advance(1500);
    expect(screen.getByRole("status")).toHaveTextContent("delivery pending");
    request.mockResolvedValueOnce(list({ ...question, state: "delivered" }));
    await advance(1500);
    expect(screen.getByRole("status")).toHaveTextContent("Answer sent to this run");
    await advance(30000);
    expect(request).toHaveBeenCalledTimes(6);
  });

  it("backs off transient GET errors, preserves the draft, and stops when the request expires", async () => {
    request
      .mockResolvedValueOnce(list(question))
      .mockRejectedValueOnce(new TypeError("Offline"))
      .mockRejectedValueOnce(new TypeError("Still offline"));
    render(questions());
    await advance();
    fireEvent.change(screen.getByLabelText("Your answer"), { target: { value: "draft" } });
    await advance(1500);
    expect(screen.getByRole("alert")).toHaveTextContent("Offline");
    expect(screen.getByLabelText("Your answer")).toHaveValue("draft");
    await advance(2999);
    expect(request).toHaveBeenCalledTimes(2);
    await advance(1);
    expect(screen.getByRole("alert")).toHaveTextContent("Still offline");
    await advance(5999);
    expect(request).toHaveBeenCalledTimes(3);
    request.mockResolvedValueOnce(list({ ...question, state: "timed_out" }));
    await advance(1);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("status")).toHaveTextContent("Request expired");
    await advance(30000);
    expect(request).toHaveBeenCalledTimes(4);
  });

  it("unlocks failed submissions, never resends a POST, and keeps a decline locked across GET failures", async () => {
    request
      .mockResolvedValueOnce(list(question))
      .mockResolvedValueOnce(Response.json({ error: "Cannot save" }, { status: 500 }))
      .mockResolvedValueOnce(list(question));
    render(questions());
    await advance();
    fireEvent.click(screen.getByRole("button", { name: "Decline" }));
    await advance();
    expect(screen.getByRole("alert")).toHaveTextContent("Cannot save");
    expect(request).toHaveBeenCalledTimes(3);
    request
      .mockResolvedValueOnce(Response.json({ status: "accepted" }))
      .mockRejectedValueOnce(new TypeError("Offline"));
    fireEvent.click(screen.getByRole("button", { name: "Decline" }));
    await advance();
    expect(screen.getByRole("status")).toHaveTextContent("Request declined");
    expect(screen.queryByRole("button", { name: "Decline" })).toBeNull();
    request.mockResolvedValueOnce(list({ ...question, state: "declined" }));
    fireEvent.click(screen.getByRole("button", { name: "Retry requests" }));
    await advance(10000);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(request.mock.calls.filter(([, init]) => init?.method === "POST")).toHaveLength(2);
    expect(request).toHaveBeenCalledTimes(6);
  });

  it("resumes for a new tracked call not yet returned by the server and ignores unrelated pending calls", async () => {
    const done = { ...question, state: "delivered" } as const;
    const unrelated = { ...question, id: "other", tool_use_id: "other" };
    request.mockResolvedValueOnce(list(done, unrelated));
    const view = render(questions());
    await advance(6000);
    expect(request).toHaveBeenCalledTimes(1);
    const second = { ...activity[0], seq: 2, tool_use_id: "call-2" };
    request.mockResolvedValueOnce(list(done, unrelated));
    view.rerender(questions("1", [...activity, second]));
    await advance();
    request.mockResolvedValueOnce(
      list(done, unrelated, { ...done, id: "q2", tool_use_id: "call-2", state: "cancelled" }),
    );
    await advance(1500);
    expect(screen.getByText("Run cancelled before delivery")).toBeInTheDocument();
    await advance(10000);
    expect(request).toHaveBeenCalledTimes(3);
  });

  it("aborts stale loads and does not leak another owner's draft, refresh, or timer after unmount", async () => {
    const stale = Promise.withResolvers<Response>();
    request.mockResolvedValueOnce(list(question)).mockReturnValueOnce(stale.promise);
    const view = render(questions());
    await advance();
    fireEvent.change(screen.getByLabelText("Your answer"), { target: { value: "owner 1 draft" } });
    await advance(1500);
    const previousSignal = request.mock.calls[1][1]?.signal;
    request.mockResolvedValueOnce(list(question));
    view.rerender(questions("2"));
    expect(previousSignal?.aborted).toBe(true);
    await advance();
    expect(screen.getByLabelText("Your answer")).toHaveValue("");
    stale.resolve(list({ ...question, state: "delivered" }));
    await advance();
    expect(screen.getByLabelText("Your answer")).toBeInTheDocument();
    const currentSignal = request.mock.calls[2][1]?.signal;
    view.unmount();
    expect(currentSignal?.aborted).toBe(true);
    await advance(10000);
    expect(request).toHaveBeenCalledTimes(3);
  });
});

describe("operator question inline scope helper", () => {
  const scopeQuestion: OperatorQuestion = {
    ...question,
    id: "q-scope",
    request: {
      question: "Could you update the authorized scope to include api.refuseless.com?",
      multiple: false,
      options: [
        { id: "saved", label: "Scope saved, retry", description: "Retry api.refuseless.com once authorized." },
        { id: "skip", label: "Skip subdomain" },
      ],
    },
  };

  it("renders the warning, 1-click scope actions, and scope rules link for scope questions", () => {
    render(<OperatorQuestions owner="tasks" ownerId="9" activity={activity} providedQuestions={[scopeQuestion]} />);

    expect(screen.getByText("Answering a question does not change authorized scope.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add api.refuseless.com to scope" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "+ subdomains" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open scope rules" })).toHaveAttribute(
      "href",
      "/function/tasks/detail?id=9&tab=overview",
    );
  });

  it("merges detected host into existing scope and saves with auto_resume=true", async () => {
    request
      .mockResolvedValueOnce(
        Response.json({
          source: "# Task 9 scope\nallow refuseless.com\nallow www.refuseless.com",
          digest: "digest-9",
          open: false,
        }),
      )
      .mockResolvedValueOnce(
        Response.json({
          source: "# Task 9 scope\nallow refuseless.com\nallow www.refuseless.com\nallow api.refuseless.com",
          digest: "digest-10",
          open: false,
          resumed: true,
        }),
      );

    const onScopeUpdated = vi.fn();
    render(
      <OperatorQuestions
        owner="tasks"
        ownerId="9"
        activity={activity}
        providedQuestions={[scopeQuestion]}
        onScopeUpdated={onScopeUpdated}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Add api.refuseless.com to scope" }));
    await advance();

    expect(request).toHaveBeenCalledTimes(2);
    expect(request.mock.calls[0][0]).toBe("/api/tasks/9/authorized-scope");
    const [putUrl, putInit] = request.mock.calls[1];
    expect(putUrl).toBe("/api/tasks/9/authorized-scope");
    expect(putInit?.method).toBe("PUT");
    expect(JSON.parse(String(putInit?.body))).toEqual({
      source: "# Task 9 scope\nallow refuseless.com\nallow www.refuseless.com\nallow api.refuseless.com",
      digest: "digest-9",
      auto_resume: true,
    });
    expect(onScopeUpdated).toHaveBeenCalledTimes(1);
    expect(
      screen.getByText("Added allow api.refuseless.com to authorized scope. Answer below to continue."),
    ).toBeInTheDocument();
  });

  it("supports + subdomains merge, reports already-covered scope, and surfaces save errors", async () => {
    request
      .mockResolvedValueOnce(Response.json({ source: "allow refuseless.com", digest: "digest-1", open: false }))
      .mockResolvedValueOnce(
        Response.json({
          source: "allow refuseless.com\nallow *.refuseless.com",
          digest: "digest-2",
          open: false,
          resumed: true,
        }),
      )
      .mockResolvedValueOnce(
        Response.json({ source: "allow refuseless.com\nallow *.refuseless.com", digest: "digest-2", open: false }),
      )
      .mockResolvedValueOnce(Response.json({ source: "allow refuseless.com", digest: "digest-2", open: false }))
      .mockResolvedValueOnce(Response.json({ error: "Scope digest conflict" }, { status: 409 }));

    const onScopeUpdated = vi.fn();
    render(
      <OperatorQuestions
        owner="tasks"
        ownerId="9"
        activity={activity}
        providedQuestions={[scopeQuestion]}
        onScopeUpdated={onScopeUpdated}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "+ subdomains" }));
    await advance();
    const [, firstPut] = request.mock.calls[1];
    expect(JSON.parse(String(firstPut?.body))).toEqual({
      source: "allow refuseless.com\nallow *.refuseless.com",
      digest: "digest-1",
      auto_resume: true,
    });
    expect(onScopeUpdated).toHaveBeenCalledTimes(1);
    expect(
      screen.getByText("Added allow *.refuseless.com to authorized scope. Answer below to continue."),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "+ subdomains" }));
    await advance();
    expect(screen.getByText("Already covered by authorized scope.")).toBeInTheDocument();
    expect(onScopeUpdated).toHaveBeenCalledTimes(1);
    expect(request).toHaveBeenCalledTimes(3);

    fireEvent.click(screen.getByRole("button", { name: "Add api.refuseless.com to scope" }));
    await advance();
    expect(screen.getByRole("alert")).toHaveTextContent("Scope digest conflict");
    expect(onScopeUpdated).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["authorize", "Please authorize staging.example.com before I continue."],
    ["authorized", "Is api.example.com authorized for active testing?"],
    ["allowlist", "Should I add api.example.com to the allowlist?"],
    ["whitelist", "Can we whitelist api.example.com?"],
    ["allow host", "Should we allow api.example.com for this run?"],
    ["out-of-scope", "Host api.example.com is currently out-of-scope."],
    ["izin", "Apakah ada izin untuk menguji api.example.com?"],
    ["cakupan", "Target api.example.com berada di luar cakupan."],
  ])("shows the inline scope helper for %s phrasing", (_label, text) => {
    const prompt: OperatorQuestion = {
      ...scopeQuestion,
      id: `q-${_label}`,
      request: { question: text, multiple: false, options: [] },
    };
    render(<OperatorQuestions owner="tasks" ownerId="9" activity={activity} providedQuestions={[prompt]} />);

    expect(screen.getByText("Answering a question does not change authorized scope.")).toBeInTheDocument();
  });

  it("does not show the scope helper strip for non-scope questions or conversation questions", () => {
    const redirectQuestion: OperatorQuestion = {
      ...question,
      id: "q-redirect",
      request: { question: "Should I allow redirects during login checks?", multiple: false, options: [] },
    };
    const { rerender } = render(
      <OperatorQuestions owner="tasks" ownerId="9" activity={activity} providedQuestions={[question]} />,
    );
    expect(screen.queryByText("Answering a question does not change authorized scope.")).toBeNull();
    expect(screen.queryByRole("link", { name: "Open scope rules" })).toBeNull();

    rerender(
      <OperatorQuestions owner="tasks" ownerId="9" activity={activity} providedQuestions={[redirectQuestion]} />,
    );
    expect(screen.queryByText("Answering a question does not change authorized scope.")).toBeNull();

    rerender(
      <OperatorQuestions owner="conversations" ownerId="4" activity={activity} providedQuestions={[scopeQuestion]} />,
    );
    expect(screen.queryByText("Answering a question does not change authorized scope.")).toBeNull();
  });
});
