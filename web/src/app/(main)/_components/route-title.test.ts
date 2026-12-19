// SPDX-License-Identifier: AGPL-3.0-or-later

import { createElement } from "react";

import { usePathname } from "next/navigation";

import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { APP_CONFIG } from "@/config/app-config";
import { sidebarItems } from "@/navigation/sidebar/sidebar-items";

import { RouteTitle, routeTitle } from "./route-title";

vi.mock("next/navigation", () => ({ usePathname: vi.fn() }));

afterEach(cleanup);

describe("document title", () => {
  it("updates the same browser tab across auth, list and detail routes", () => {
    const pathname = vi.mocked(usePathname);
    pathname.mockReturnValue("/setup/");
    const { rerender } = render(createElement(RouteTitle));
    expect(document.title).toBe("Setup · Kudeta");
    for (const [path, label] of [
      ["/login", "Sign in"],
      ["/function/tasks/", "Tasks"],
      ["/function/tasks/detail", "Task Detail"],
      ["/system/llm/", "LLM Profiles"],
      ["/system/logs", "Logs"],
    ]) {
      pathname.mockReturnValue(path);
      rerender(createElement(RouteTitle));
      expect(document.title).toBe(`${label} · Kudeta`);
      expect(document.head.querySelectorAll("title")).toHaveLength(1);
    }
  });

  it("never reflects a record identifier, query or unknown path", () => {
    expect(routeTitle("/function/findings/detail/?id=123#private")).toBe("Finding Detail · Kudeta");
    expect(routeTitle("/function/tasks/private-project?token=hidden")).toBe(APP_CONFIG.meta.title);
    expect(routeTitle("/setup#private")).toBe("Setup · Kudeta");
  });

  it("distinguishes every navigation destination and its detail views", () => {
    const paths = sidebarItems.flatMap((group) =>
      group.items.flatMap((item) => (item.subItems ?? [item]).map((link) => link.url)),
    );
    const titles = [...paths, "/function/tasks/detail", "/function/findings/detail", "/system/agents/detail"].map(
      routeTitle,
    );
    expect(titles).not.toContain(APP_CONFIG.meta.title);
    expect(new Set(titles).size).toBe(titles.length);
  });
});
