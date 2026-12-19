// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it } from "vitest";

import {
  clearAllSessionDrafts,
  clearSessionDraft,
  getSessionDraft,
  MAX_SESSION_DRAFT_BYTES,
  MAX_SESSION_DRAFT_KEYS,
  setSessionDraft,
} from "./session-drafts";

afterEach(() => {
  clearAllSessionDrafts();
});

describe("session-drafts", () => {
  it("preserves separate drafts across session switches A -> B -> A", () => {
    setSessionDraft("conv:1", "Check auth cookies on /login");
    setSessionDraft("conv:2", "Review rate limiting headers");
    setSessionDraft("draft:new", "Unstarted prompt");
    setSessionDraft("task:9:s-main-0", "Focus on staging API");

    expect(getSessionDraft("conv:2")).toBe("Review rate limiting headers");
    expect(getSessionDraft("conv:1")).toBe("Check auth cookies on /login");
    expect(getSessionDraft("draft:new")).toBe("Unstarted prompt");
    expect(getSessionDraft("task:9:s-main-0")).toBe("Focus on staging API");
    expect(getSessionDraft("conv:999")).toBe("");
  });

  it("clears keys when given empty or whitespace-only text", () => {
    setSessionDraft("conv:5", "Draft message");
    expect(getSessionDraft("conv:5")).toBe("Draft message");

    setSessionDraft("conv:5", "   \n\t  ");
    expect(getSessionDraft("conv:5")).toBe("");

    setSessionDraft("conv:5", "Second draft");
    setSessionDraft("conv:5", "");
    expect(getSessionDraft("conv:5")).toBe("");
  });

  it("clears individual drafts and all drafts", () => {
    setSessionDraft("conv:1", "One");
    setSessionDraft("conv:2", "Two");

    clearSessionDraft("conv:1");
    expect(getSessionDraft("conv:1")).toBe("");
    expect(getSessionDraft("conv:2")).toBe("Two");

    clearAllSessionDrafts();
    expect(getSessionDraft("conv:2")).toBe("");
  });

  it("evicts the least-recently-used key when exceeding MAX_SESSION_DRAFT_KEYS", () => {
    for (let index = 0; index < MAX_SESSION_DRAFT_KEYS; index++) {
      setSessionDraft(`conv:${index}`, `message-${index}`);
    }

    // Touch conv:0 so conv:1 becomes the least-recently-used entry.
    expect(getSessionDraft("conv:0")).toBe("message-0");

    setSessionDraft("conv:overflow", "latest");

    expect(getSessionDraft("conv:0")).toBe("message-0");
    expect(getSessionDraft("conv:1")).toBe("");
    expect(getSessionDraft("conv:overflow")).toBe("latest");
  });

  it("caps stored drafts at MAX_SESSION_DRAFT_BYTES UTF-8 bytes without splitting surrogate pairs", () => {
    const encoder = new TextEncoder();

    const oversizedAscii = "a".repeat(MAX_SESSION_DRAFT_BYTES + 250);
    setSessionDraft("conv:ascii", oversizedAscii);
    const savedAscii = getSessionDraft("conv:ascii");
    expect(encoder.encode(savedAscii).byteLength).toBe(MAX_SESSION_DRAFT_BYTES);

    // 4-byte UTF-8 characters (surrogate pairs in UTF-16) preceded by 1 ASCII byte
    // force a boundary split if sliced naively by UTF-16 length.
    const fourByteChar = "\u{1D11E}";
    const oversizedUnicode = `x${fourByteChar.repeat(MAX_SESSION_DRAFT_BYTES / 4 + 10)}`;
    setSessionDraft("conv:unicode", oversizedUnicode);
    const savedUnicode = getSessionDraft("conv:unicode");
    const encodedBytes = encoder.encode(savedUnicode).byteLength;

    expect(encodedBytes).toBeLessThanOrEqual(MAX_SESSION_DRAFT_BYTES);
    expect(encodedBytes).toBe(MAX_SESSION_DRAFT_BYTES - 3);
    // Ensure no trailing lone high surrogate remains.
    const lastUnit = savedUnicode.charCodeAt(savedUnicode.length - 1);
    expect(lastUnit < 0xd800 || lastUnit > 0xdbff).toBe(true);
  });
});
