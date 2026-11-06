// SPDX-License-Identifier: AGPL-3.0-or-later
import { describe, expect, it } from "vitest";

import { statusMeta } from "./status";

describe("statusMeta", () => {
  it("falls back to the neutral tone for unknown statuses", () => {
    expect(statusMeta("task", "does-not-exist").tone).toBe("neutral");
    expect(statusMeta("delivery", "queued").tone).toBe("neutral");
  });
});
