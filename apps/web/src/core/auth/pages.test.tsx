// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx } from "@/kernel/context";
import { AuthLayout, LoginPage, RegisterPage, ResetPasswordPage, SetupPage, TwoFactorPage } from "./pages";

const credential = { id: "cred" };
const ceremony = vi.fn(async () => ({ toJSON: () => credential }) as unknown as Credential);

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  ceremony.mockClear();
  Reflect.deleteProperty(navigator, "credentials");
});

/** A browser that can do passkeys. */
function browser(run: () => Promise<Credential> = ceremony) {
  vi.stubGlobal("PublicKeyCredential", { parseCreationOptionsFromJSON: (o: unknown) => o, parseRequestOptionsFromJSON: (o: unknown) => o });
  Object.defineProperty(navigator, "credentials", { configurable: true, value: { create: run, get: run } });
}

const origin = window.location.origin;
const providers = (passkeyOrigin: string | undefined = origin) => ({ "GET /api/v1/auth/providers": [200, { providers: [], passwordReset: false, passkeyOrigin }] as Reply });
const codes = Array.from({ length: 10 }, (_, i) => `code-${i}`);
const error = (code: string, message: string, fields?: Record<string, string>) => ({ error: { code, message, fields } });

type Reply = [status: number, body?: unknown];
function Where() {
  const l = useLocation();
  return <p>at {l.pathname + l.search}</p>;
}
/** Renders the pages at `path`; replies are taken by "METHOD path". */
function open(path: string, replies: Record<string, Reply>, needsSetup = false) {
  const calls: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const key = `${init?.method ?? "GET"} ${url}`;
    if (init?.method !== "GET") calls.push(`${key} ${String(init?.body ?? "")}`.trim());
    const [status, body] = replies[key] ?? [200, {}];
    return new Response(body === undefined ? null : JSON.stringify(body), { status });
  });
  const refresh = vi.fn(async () => {});
  render(
    <ToastProvider>
      <SessionCtx.Provider value={{ user: null, needsSetup, refresh }}>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/login/2fa" element={<TwoFactorPage />} />
            <Route path="/setup" element={<SetupPage />} />
            <Route path="/register" element={<RegisterPage />} />
            <Route path="/layout" element={<AuthLayout />} />
            <Route path="/reset-password/:token" element={<ResetPasswordPage />} />
            <Route path="*" element={<Where />} />
          </Routes>
        </MemoryRouter>
      </SessionCtx.Provider>
    </ToastProvider>,
  );
  return { calls, refresh };
}
const button = (name: string) => screen.queryByRole("button", { name });
const click = async (name: string) => userEvent.click(await screen.findByRole("button", { name }));
/** Lets the providers answer arrive before asserting that something is absent. */
const settle = () => new Promise((r) => setTimeout(r, 20));

describe("without passkeys", () => {
  it.each([
    ["origin empty", "", true],
    ["origin missing", undefined, true],
    ["another origin", "https://other.example.com", true],
    ["no browser API", origin, false],
  ])("shows no passkey UI: %s", async (_, passkeyOrigin, api) => {
    if (api) browser();
    else vi.stubGlobal("PublicKeyCredential", undefined);
    const replies = {
      "GET /api/v1/auth/providers": [200, { providers: [], passkeyOrigin }] as Reply,
      "GET /api/v1/auth/login/2fa": [200, { totp: true, passkey: true }] as Reply,
      "POST /api/v1/auth/reset-password": [200, {}] as Reply,
    };
    for (const path of ["/login", "/setup", "/register", "/login/2fa"]) {
      open(path, replies, path === "/setup");
      await settle();
      expect(screen.queryByText(/passkey/i)).toBeNull();
      cleanup();
    }
    open("/reset-password/t", replies);
    await userEvent.type(screen.getByLabelText("New password"), "a long password");
    await click("Change password");
    await screen.findByText("Password changed");
    await settle();
    expect(screen.queryByText(/passkey/i)).toBeNull();
  });

  it("signs in with a password", async () => {
    const { calls, refresh } = open("/login?redirect=/acme", { ...providers(""), "POST /api/v1/auth/login": [200, { status: "ok" }] });
    await userEvent.type(screen.getByLabelText("Email"), "a@example.com");
    await userEvent.type(screen.getByLabelText("Password"), "secret");
    await click("Sign in");
    expect(await screen.findByText("at /acme")).toBeTruthy();
    expect(refresh).toHaveBeenCalled();
    expect(calls).toEqual(['POST /api/v1/auth/login {"email":"a@example.com","password":"secret"}']);
  });
});

describe("passkey sign-in", () => {
  it("posts the credential, refreshes and goes to the redirect", async () => {
    browser();
    const { calls, refresh } = open("/login?redirect=/acme", providers());
    await click("Sign in with a passkey");
    expect(await screen.findByText("at /acme")).toBeTruthy();
    expect(refresh).toHaveBeenCalled();
    expect(calls).toEqual(["POST /api/v1/auth/passkey/options", 'POST /api/v1/auth/passkey {"passkey":{"id":"cred"}}']);
  });

  it("shows a cancelled request and stays", async () => {
    browser(() => Promise.reject(new DOMException("x", "NotAllowedError")));
    const { refresh } = open("/login", providers());
    await click("Sign in with a passkey");
    expect(await screen.findByText("The passkey request was cancelled or timed out. Try again.")).toBeTruthy();
    expect(button("Sign in with a passkey")).toBeTruthy();
    expect(refresh).not.toHaveBeenCalled();
  });

  it("keeps focus on the pressed button while it runs", async () => {
    browser(() => new Promise<Credential>(() => {}));
    open("/login", providers());
    await click("Sign in with a passkey");
    const pressed = button("Sign in with a passkey") ?? screen.getByRole("button", { busy: true });
    expect(pressed.hasAttribute("disabled")).toBe(false);
    expect(document.activeElement).toBe(pressed);
    expect(screen.getByRole("button", { name: "Sign in" }).getAttribute("aria-disabled")).toBe("true");
  });
});

describe("second factor", () => {
  const second = (totp: boolean, passkey: boolean) => ({ ...providers(), "GET /api/v1/auth/login/2fa": [200, { totp, passkey }] as Reply });

  it("offers a passkey and a recovery code", async () => {
    browser();
    const { calls, refresh } = open("/login/2fa?redirect=/acme", second(false, true));
    expect(await screen.findByText("Use your passkey, or enter a recovery code.")).toBeTruthy();
    expect(document.activeElement).toBe(button("Use your passkey"));
    expect(document.title).toBe("Two-factor authentication - Pulseward");
    expect(screen.getByRole("button", { name: "Verify" }).className).toContain("rax-btn--secondary");
    await click("Use your passkey");
    expect(await screen.findByText("at /acme")).toBeTruthy();
    expect(refresh).toHaveBeenCalled();
    expect(calls).toEqual(["POST /api/v1/auth/login/2fa/options", 'POST /api/v1/auth/login/2fa {"passkey":{"id":"cred"}}']);
  });

  it("asks for a code with TOTP only", async () => {
    browser();
    open("/login/2fa", second(true, false));
    await settle();
    expect(screen.getByLabelText("Code")).toBeTruthy();
    expect(screen.getByText(/authenticator app/)).toBeTruthy();
    expect(button("Use your passkey")).toBeNull();
  });

  it("offers both", async () => {
    browser();
    open("/login/2fa", second(true, true));
    expect(await screen.findByRole("button", { name: "Use your passkey" })).toBeTruthy();
    expect(screen.getByText("Use your passkey, or enter a code from your authenticator app or a recovery code.")).toBeTruthy();
    expect(screen.getByLabelText("Code")).toBeTruthy();
    expect(button("Verify")).toBeTruthy();
  });

  it("links back when the step expired", async () => {
    browser();
    open("/login/2fa?redirect=/acme", { ...providers(), "GET /api/v1/auth/login/2fa": [401, error("two_factor_expired", "Sign in again.")] });
    expect(await screen.findByText("Sign in again.")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Back to sign-in" }).getAttribute("href")).toBe("/login?redirect=%2Facme");
  });
});

describe("sign-up with a passkey", () => {
  const fill = async () => {
    await userEvent.type(screen.getByLabelText("Name"), "Ann");
    await userEvent.type(screen.getByLabelText("Email"), "a@example.com");
    await click("Use a passkey instead");
    expect(screen.queryByLabelText("Password")).toBeNull();
    await click("Create account with a passkey");
  };

  it.each([
    ["/setup", "setup", "/", "", true],
    ["/register", "register", "/", "", false],
    ["/register?invite=tok", "register", "/invite/tok", ',"invite":"tok"', false],
  ])("%s sends no password and waits for the codes to be confirmed", async (path, route, next, invite, needsSetup) => {
    browser();
    const { calls, refresh } = open(path, { ...providers(), [`POST /api/v1/auth/${route}`]: [200, { status: "ok", recoveryCodes: codes }] }, needsSetup);
    await fill();
    expect(await screen.findByText(route === "setup" ? /on the server/ : /first set a password with a reset link/)).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Recovery codes" }));
    expect(document.title).toBe("Recovery codes - Pulseward");
    expect(screen.queryByLabelText("Name")).toBeNull();
    expect(screen.getByText(/code-9/)).toBeTruthy();
    expect(refresh).not.toHaveBeenCalled();
    const identity = `{"name":"Ann","email":"a@example.com"${invite}`;
    expect(calls).toEqual([`POST /api/v1/auth/${route}/options ${identity}}`, `POST /api/v1/auth/${route} ${identity},"passkey":{"id":"cred"}}`]);
    await click("I stored them safely");
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(await screen.findByText(`at ${next}`)).toBeTruthy();
  });

  it("shows field errors at the fields, and switches back to a password", async () => {
    browser();
    open("/register", { ...providers(), "POST /api/v1/auth/register/options": [422, error("invalid", "Invalid.", { email: "Already taken." })] });
    await fill();
    expect(await screen.findByText("Already taken.")).toBeTruthy();
    expect(ceremony).not.toHaveBeenCalled();
    await click("Use a password instead");
    expect(screen.getByLabelText("Password")).toBeTruthy();
    expect(screen.queryByText("Already taken.")).toBeNull();
    expect(button("Create account")).toBeTruthy();
  });
});

it("says after a reset that passkeys still work", async () => {
  browser();
  open("/reset-password/t", providers());
  await userEvent.type(screen.getByLabelText("New password"), "a long password");
  await click("Change password");
  expect(await screen.findByText(/Passkeys still work. If you did not expect this reset, check them under Account > Security./)).toBeTruthy();
});

it("names the tab after the page, with one heading and a main landmark", async () => {
  open("/login", providers(""));
  expect(document.title).toBe("Sign in - Pulseward");
  cleanup();
  expect(document.title).toBe("Pulseward");
  open("/layout", {});
  expect(within(screen.getByRole("main")).getByRole("heading", { level: 1, name: "Pulseward" })).toBeTruthy();
});
