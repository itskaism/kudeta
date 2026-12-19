// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from "vitest";

import {
  clearAllDrafts,
  clearDraft,
  draftScopeKey,
  getDraft,
  MAX_DRAFT_ENTRIES,
  parseSessionKey,
  sessionHref,
  sessionKey,
  setDraft,
} from "./session-location";

afterEach(() => {
  clearAllDrafts();
});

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

describe("session-location draft persistence", () => {
  it("preserves unsent text across owner and chapter switches A -> B -> A", () => {
    const scopeA = draftScopeKey({ kind: "conversation", id: "1" });
    const scopeB = draftScopeKey({ kind: "task", id: "1" }, 2);
    const scopeBChapter3 = draftScopeKey({ kind: "task", id: "1" }, 3);

    setDraft(scopeA, "Follow up on endpoint auth");
    setDraft(scopeB, "Check chapter 2 evidence");
    setDraft(scopeBChapter3, "Check chapter 3 evidence");

    expect(getDraft(scopeA)).toBe("Follow up on endpoint auth");
    expect(getDraft(scopeB)).toBe("Check chapter 2 evidence");
    expect(getDraft(scopeBChapter3)).toBe("Check chapter 3 evidence");

    clearDraft(scopeB);
    expect(getDraft(scopeB)).toBe("");
    expect(getDraft(scopeA)).toBe("Follow up on endpoint auth");
    expect(getDraft(scopeBChapter3)).toBe("Check chapter 3 evidence");
  });

  it("removes empty drafts and caps storage at MAX_DRAFT_ENTRIES with LRU eviction", () => {
    setDraft("conversation:1", "initial");
    setDraft("conversation:1", "");
    expect(getDraft("conversation:1")).toBe("");

    for (let index = 1; index <= MAX_DRAFT_ENTRIES; index++) {
      setDraft(`conversation:${index}`, `draft-${index}`);
    }
    // Touch entry 1 so entry 2 becomes the oldest entry.
    setDraft("conversation:1", "draft-1-updated");

    // Adding two more entries should evict 2 and 3, keeping 1 and the newest entries.
    setDraft(`conversation:${MAX_DRAFT_ENTRIES + 1}`, "draft-next-1");
    setDraft(`conversation:${MAX_DRAFT_ENTRIES + 2}`, "draft-next-2");

    expect(getDraft("conversation:1")).toBe("draft-1-updated");
    expect(getDraft("conversation:2")).toBe("");
    expect(getDraft("conversation:3")).toBe("");
    expect(getDraft("conversation:4")).toBe("draft-4");
    expect(getDraft(`conversation:${MAX_DRAFT_ENTRIES + 2}`)).toBe("draft-next-2");
  });
});
