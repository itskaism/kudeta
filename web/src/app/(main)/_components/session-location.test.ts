// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";

import { parseSessionKey, sessionHref, sessionKey } from "./session-location";

describe("session-location identity and hrefs", () => {
  it("distinguishes conversations and tasks with identical numeric IDs", () => {
    const convKey = sessionKey({ kind: "conversation", id: "42" });
    const taskKey = sessionKey({ kind: "task", id: "42" });

    expect(convKey).toBe("conversation:42");
    expect(taskKey).toBe("task:42");
    expect(convKey).not.toBe(taskKey);
  });

  it("round-trips valid session keys and rejects malformed keys", () => {
    expect(parseSessionKey("conversation:7")).toEqual({ kind: "conversation", id: "7" });
    expect(parseSessionKey("task:exp-99")).toEqual({ kind: "task", id: "exp-99" });
    expect(parseSessionKey("task:ns:42")).toEqual({ kind: "task", id: "ns:42" });

    expect(parseSessionKey("")).toBeNull();
    expect(parseSessionKey("conversation:")).toBeNull();
    expect(parseSessionKey("task:   ")).toBeNull();
    expect(parseSessionKey("agent:12")).toBeNull();
    expect(parseSessionKey("42")).toBeNull();
  });

  it("builds owner-scoped URLs without leaking unsupported query params", () => {
    expect(sessionHref({ kind: "conversation", id: "15" })).toBe("/chat?c=15");
    expect(sessionHref({ kind: "conversation", id: "15" }, { approval: "req-4", tab: "findings" })).toBe(
      "/chat?c=15&approval=req-4",
    );

    expect(sessionHref({ kind: "task", id: "task-9" })).toBe("/function/tasks/detail?id=task-9");
    expect(sessionHref({ kind: "task", id: "task-9" }, { tab: "findings", approval: "req-8" })).toBe(
      "/function/tasks/detail?id=task-9&tab=findings&approval=req-8",
    );
  });
});
