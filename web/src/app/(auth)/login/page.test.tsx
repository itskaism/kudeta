// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { auth } from "@/lib/auth";

import LoginPage from "./page";

const router = vi.hoisted(() => ({ replace: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => router }));
vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const request = vi.fn<typeof fetch>();

class StubResizeObserver {
  observe = vi.fn();
  unobserve = vi.fn();
  disconnect = vi.fn();
}

beforeEach(() => {
  router.replace.mockReset();
  vi.stubGlobal("fetch", request.mockReset());
  vi.stubGlobal("ResizeObserver", StubResizeObserver);
  auth.clearToken();
});

afterEach(() => {
  cleanup();
  auth.clearToken();
  vi.unstubAllGlobals();
});

async function renderLoginAndAgree() {
  request.mockResolvedValueOnce(Response.json({ initialized: true, setup_token_required: false }, { status: 200 }));
  render(<LoginPage />);
  const password = await screen.findByLabelText<HTMLInputElement>("Password");
  fireEvent.change(password, { target: { value: "SomePass123!" } });
  fireEvent.click(screen.getByRole("checkbox"));
  return {
    submit: screen.getByRole("button", { name: /^Sign in$/i }),
  };
}

describe("LoginPage error surfacing", () => {
  it("shows 429 rate-limit message instead of masking it as wrong password", async () => {
    const { submit } = await renderLoginAndAgree();
    request.mockResolvedValueOnce(
      Response.json({ error: "Too many failed attempts. Try again later" }, { status: 429 }),
    );
    fireEvent.click(submit);
    expect(await screen.findByText("Too many failed attempts. Try again later")).toBeInTheDocument();
  });

  it("shows 503 service unavailable message verbatim", async () => {
    const { submit } = await renderLoginAndAgree();
    request.mockResolvedValueOnce(
      Response.json({ error: "The data source is temporarily unavailable. Try again shortly" }, { status: 503 }),
    );
    fireEvent.click(submit);
    expect(
      await screen.findByText("The data source is temporarily unavailable. Try again shortly"),
    ).toBeInTheDocument();
  });

  it("keeps 401 credential failure message", async () => {
    const { submit } = await renderLoginAndAgree();
    request.mockResolvedValueOnce(Response.json({ error: "Incorrect username or password" }, { status: 401 }));
    fireEvent.click(submit);
    expect(await screen.findByText("Incorrect username or password")).toBeInTheDocument();
  });
});
