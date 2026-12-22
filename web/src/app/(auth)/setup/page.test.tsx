// SPDX-License-Identifier: AGPL-3.0-or-later

import "@testing-library/jest-dom/vitest";

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { auth } from "@/lib/auth";

import SetupPage from "./page";

const router = vi.hoisted(() => ({ replace: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => router }));
vi.mock("@/lib/mock/enabled", () => ({ MOCK: false }));

const request = vi.fn<typeof fetch>();
const fresh = { initialized: false, setup_token_required: true };
const initialized = { initialized: true, setup_token_required: false };
const wrongToken =
  "The setup token is incorrect. Enter the setup token printed on the [auth] line of the server console log";
const passwordSet = "A password has already been set";

beforeEach(() => {
  router.replace.mockReset();
  vi.stubGlobal("fetch", request.mockReset());
});

afterEach(() => {
  cleanup();
  auth.clearToken();
  vi.unstubAllGlobals();
});

function reply(data: unknown, status = 200) {
  request.mockResolvedValueOnce(Response.json(data, { status }));
}

async function openForm() {
  reply(fresh);
  render(<SetupPage />);
  return {
    token: await screen.findByLabelText<HTMLInputElement>("Setup token"),
    password: screen.getByLabelText<HTMLInputElement>("New password"),
    confirm: screen.getByLabelText<HTMLInputElement>("Confirm password"),
    submit: screen.getByRole("button", { name: "Set password and sign in" }),
  };
}

async function fillForm(password = "password", token = "console-secret", confirm = password) {
  const fields = await openForm();
  fireEvent.change(fields.token, { target: { value: token } });
  fireEvent.change(fields.password, { target: { value: password } });
  fireEvent.change(fields.confirm, { target: { value: confirm } });
  return fields;
}

function expectNoSession() {
  expect(localStorage.getItem("kudeta_token")).toBeNull();
  expect(document.cookie).not.toContain("kudeta_token=");
  expect(router.replace).not.toHaveBeenCalled();
}

describe("setup status", () => {
  it("keeps setup closed while checking and redirecting an initialized installation", async () => {
    const pending = Promise.withResolvers<Response>();
    request.mockReturnValueOnce(pending.promise);
    render(<SetupPage />);
    expect(screen.getByRole("status")).toHaveTextContent("Checking");
    expect(screen.queryByLabelText("Setup token")).toBeNull();
    pending.resolve(Response.json(initialized));
    await waitFor(() => expect(router.replace).toHaveBeenCalledWith("/login"));
    expect(screen.getByRole("status")).toHaveTextContent("Redirecting");
    expect(screen.queryByLabelText("New password")).toBeNull();
  });

  it.each([
    null,
    {},
    { initialized: false },
    { initialized: true },
    { initialized: false, setup_token_required: false },
    { initialized: true, setup_token_required: true },
    { initialized: 0, setup_token_required: 1 },
  ])("rejects ambiguous status %j and retries without a page reload", async (status) => {
    reply(status);
    render(<SetupPage />);
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(screen.queryByLabelText("Setup token")).toBeNull();
    expectNoSession();
    reply(fresh);
    fireEvent.click(retry);
    expect(screen.getByRole("status")).toHaveTextContent("Checking");
    const setupTokenInput = await screen.findByLabelText("Setup token");
    await waitFor(() => expect(setupTokenInput).toHaveFocus());
  });

  it("hides failed status details and retries into login if another client finished", async () => {
    reply({ error: "private database error" }, 503);
    render(<SetupPage />);
    expect(await screen.findByRole("alert")).not.toHaveTextContent("private database error");
    expect(screen.queryByLabelText("New password")).toBeNull();
    reply(initialized);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(router.replace).toHaveBeenCalledWith("/login"));
  });

  it("ignores a status response after unmount", async () => {
    const pending = Promise.withResolvers<Response>();
    request.mockReturnValueOnce(pending.promise);
    const { unmount } = render(<SetupPage />);
    unmount();
    await act(async () => pending.resolve(Response.json(initialized)));
    expectNoSession();
  });
});

describe("first password", () => {
  it("focuses the masked token and links both hints to required fields", async () => {
    const { token, password, confirm } = await openForm();
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Set the first password");
    await waitFor(() => expect(token).toHaveFocus());
    expect(token).toHaveAttribute("autocomplete", "off");
    expect(token).toHaveAttribute("spellcheck", "false");
    expect(token).toHaveAccessibleDescription(/\[auth\].*KUDETA_SETUP_TOKEN/);
    expect(password).toHaveAccessibleDescription("At least 8 characters, up to 72 UTF-8 bytes.");
    for (const field of [token, password, confirm]) {
      expect(field).toHaveAttribute("type", "password");
      expect(field).toBeRequired();
    }
    for (const field of [password, confirm]) expect(field).toHaveAttribute("autocomplete", "new-password");
  });

  it.each([
    { field: "token", token: "   ", password: "password", message: "Enter the setup token" },
    { field: "password", password: "", message: "Enter a password" },
    { field: "password", password: "𐐀".repeat(4), message: "at least 8 characters" },
    { field: "password", password: `${"界".repeat(24)}a`, message: "must not exceed 72 bytes" },
    { field: "confirm", password: "password", confirm: "password ", message: "Passwords don't match" },
  ] as const)("focuses $field on invalid input: $message", async (test) => {
    const fields = await fillForm(
      test.password,
      "token" in test ? test.token : undefined,
      "confirm" in test ? test.confirm : undefined,
    );
    fireEvent.click(fields.submit);
    expect(screen.getByRole("alert")).toHaveTextContent(test.message);
    expect(fields[test.field]).toHaveFocus();
    expect(fields[test.field]).toHaveAttribute("aria-invalid", "true");
    expect(fields[test.field]).toHaveAccessibleDescription(expect.stringContaining(test.message));
    expect(request).toHaveBeenCalledTimes(1);
    expectNoSession();
  });

  it.each([
    "𐐀".repeat(8),
    "界".repeat(24),
    "  pass  ",
  ])("accepts a boundary password without trimming: %s", async (password) => {
    const fields = await fillForm(password, "  setup-key ");
    const pending = Promise.withResolvers<Response>();
    request.mockReturnValueOnce(pending.promise);
    fields.confirm.focus();
    // jsdom does not perform the implicit form submission after Enter.
    expect(fireEvent.keyDown(fields.confirm, { key: "Enter" })).toBe(true);
    const form = fields.confirm.form;
    if (!form) throw new Error("Password confirmation must belong to the setup form");
    act(() => form.requestSubmit());
    expect(fields.submit).toBeDisabled();
    fireEvent.submit(form);
    expect(request).toHaveBeenCalledTimes(2);
    const [url, init] = request.mock.calls[1];
    expect(url).toBe("/api/auth/init");
    expect(JSON.parse(String(init?.body))).toEqual({ password, setup_token: "setup-key" });
    expectNoSession();
    pending.resolve(Response.json({ token: "session.jwt.value" }));
    await waitFor(() => expect(router.replace).toHaveBeenCalledWith("/chat"));
    expect(screen.getByRole("status")).toHaveTextContent("Redirecting");
    expect(localStorage.getItem("kudeta_token")).toBe("session.jwt.value");
    expect(document.cookie).toContain("kudeta_token=session.jwt.value");
    expect(localStorage.length).toBe(1);
    expect(window.location.href).not.toContain("setup-key");
  });
});

describe("initialization failures", () => {
  it("keeps the token invalid when 403 is followed by an uninitialized status", async () => {
    const fields = await fillForm();
    reply({ error: wrongToken }, 403);
    reply(fresh);
    fireEvent.click(fields.submit);
    expect(await screen.findByRole("alert")).toHaveTextContent("The setup token is incorrect");
    const token = screen.getByLabelText("Setup token");
    await waitFor(() => expect(token).toHaveFocus());
    expect(token).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("New password")).toHaveValue("password");
    expectNoSession();
  });

  it("does not trust an already-set message without a matching status", async () => {
    const { submit } = await fillForm();
    reply({ error: passwordSet }, 403);
    reply(fresh);
    fireEvent.click(submit);
    expect(await screen.findByRole("alert")).toHaveTextContent(passwordSet);
    expectNoSession();
  });

  it.each([
    [400, "Enter a password"],
    [400, "The password must be at least 8 characters"],
    [400, "The password must not exceed 72 bytes"],
    [429, "Too many failed attempts. Try again later"],
    [503, "The data source is temporarily unavailable. Try again shortly"],
  ] as const)("shows %i without retrying the POST: %s", async (status, message) => {
    const fields = await fillForm();
    reply({ error: message }, status);
    fireEvent.click(fields.submit);
    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    if (status === 400) await waitFor(() => expect(fields.password).toHaveFocus());
    expect(fields.submit).toBeEnabled();
    expect(request).toHaveBeenCalledTimes(2);
    expectNoSession();
  });

  it.each([
    [403, passwordSet],
    [403, wrongToken],
    [500, "Failed to generate a token"],
    [0, "Connection reset"],
  ] as const)("rechecks after %i (%s) and sends an initialized operator to login", async (status, message) => {
    const { submit } = await fillForm();
    if (status) reply({ error: message }, status);
    else request.mockRejectedValueOnce(new TypeError(message));
    reply(initialized);
    fireEvent.click(submit);
    await waitFor(() => expect(router.replace).toHaveBeenCalledWith("/login"));
    expect(request.mock.calls.map(([url]) => url)).toEqual(["/api/auth/status", "/api/auth/init", "/api/auth/status"]);
    expect(localStorage.length).toBe(0);
    expect(screen.queryByLabelText("Setup token")).toBeNull();
  });

  it("keeps setup closed when post-save verification fails, without exposing raw errors", async () => {
    const { submit } = await fillForm();
    reply({ error: "Failed to save: db console-secret" }, 500);
    request.mockRejectedValueOnce(new TypeError("console-secret"));
    fireEvent.click(submit);
    expect(await screen.findByRole("alert")).not.toHaveTextContent("console-secret");
    expect(screen.queryByLabelText("Setup token")).toBeNull();
    expectNoSession();
    reply(fresh);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("alert")).not.toHaveTextContent(/db|console-secret/);
    expect(screen.getByLabelText("Setup token")).toBeInTheDocument();
    expect(request).toHaveBeenCalledTimes(4);
  });

  it.each([
    {},
    { token: "" },
    { token: "  " },
    { token: 123 },
  ])("never stores an invalid response %j", async (result) => {
    const { submit } = await fillForm();
    reply(result);
    reply(fresh);
    fireEvent.click(submit);
    expect(await screen.findByRole("alert")).toHaveTextContent("No sign-in token");
    expectNoSession();
  });
});
