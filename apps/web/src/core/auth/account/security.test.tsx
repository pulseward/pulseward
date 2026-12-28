// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, type SessionUser } from "@/kernel/context";
import { SecurityPage } from "./security";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

type Reply = [status: number, body?: unknown];
const error = (code: string, message: string) => ({ error: { code, message } });
const stale: Reply = [403, error("reauth_required", "Confirm it's you first.")];
const laptop = { id: "p1", name: "Laptop", createdAt: "2026-11-01T10:00:00Z", lastUsedAt: null };
const list = (...passkeys: unknown[]): Reply => [200, { passkeys }];

/** Renders the page; replies are taken by "METHOD path", one after the other, the last one stays. */
function open(user: Partial<SessionUser>, replies: Record<string, Reply[]> = {}, { available = true } = {}) {
  const calls: string[] = [];
  const all: Record<string, Reply[]> = {
    "GET /api/v1/auth/providers": [[200, { providers: [], passkeyOrigin: available ? window.location.origin : "" }]],
    "GET /api/v1/account/passkeys": [list()],
    ...replies,
  };
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const key = `${init?.method ?? "GET"} ${url}`;
    if (init?.method && init.method !== "GET") calls.push(`${key} ${String(init.body ?? "")}`.trim());
    const queue = all[key] ?? [[200, {}]];
    const [status, body] = queue.length > 1 ? queue.shift()! : queue[0]!;
    return new Response(body === undefined ? null : JSON.stringify(body), { status });
  });
  vi.stubGlobal("PublicKeyCredential", { parseCreationOptionsFromJSON: (o: unknown) => o, parseRequestOptionsFromJSON: (o: unknown) => o });
  const credential = async () => ({ toJSON: () => ({ id: "cred" }) });
  Object.defineProperty(navigator, "credentials", { configurable: true, value: { create: credential, get: credential } });
  const session = { id: "u", name: "Ann", email: "ann@example.com", hasPassword: true, twoFactorEnabled: false, ...user } as SessionUser;
  const refresh = vi.fn(async () => {});
  render(
    <ToastProvider>
      <SessionCtx.Provider value={{ user: session, needsSetup: false, refresh }}>
        <SecurityPage />
      </SessionCtx.Provider>
    </ToastProvider>,
  );
  return { calls, refresh };
}

const addPasskey = async (name: string) => {
  await userEvent.type(await screen.findByLabelText("Name"), name);
  await userEvent.click(screen.getByRole("button", { name: "Add passkey" }));
};
const create = "POST /api/v1/account/passkeys";
const options = "POST /api/v1/account/passkeys/options";

describe("passkeys", () => {
  it("lists them, never used ones too", async () => {
    open({ twoFactorEnabled: true, hasPasskey: true }, { "GET /api/v1/account/passkeys": [list(laptop)] });
    const row = (await screen.findByText("Laptop")).closest("tr")!;
    expect(within(row).getByText("Never")).toBeTruthy();
  });

  it("adds the first factor and shows the recovery codes", async () => {
    const { calls, refresh } = open(
      {},
      { "GET /api/v1/account/passkeys": [list(), list(laptop)], [create]: [[201, { passkey: laptop, recoveryCodes: ["aaaa-bbbb"] }]] },
    );
    expect(await screen.findByText(/Your first passkey turns on two-factor authentication/)).toBeTruthy();
    await addPasskey("Laptop");
    expect(await screen.findByText(/aaaa-bbbb/)).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Recovery codes" }));
    expect(await screen.findByText("Laptop")).toBeTruthy();
    expect(screen.queryByText("Passkey added")).toBeNull();
    expect(refresh).toHaveBeenCalled();
    expect(calls).toEqual([`${options} {"name":"Laptop"}`, `${create} {"name":"Laptop","passkey":{"id":"cred"}}`]);
  });

  it("adds a later one without codes", async () => {
    const { refresh } = open({ twoFactorEnabled: true, hasPasskey: true }, { [create]: [[201, { passkey: laptop, recoveryCodes: [] }]] });
    await addPasskey("Phone");
    expect(await screen.findByText("Passkey added")).toBeTruthy();
    expect(refresh).toHaveBeenCalled();
    expect(screen.queryByText(/Your first passkey/)).toBeNull();
    expect(screen.queryByRole("button", { name: "I stored them safely" })).toBeNull();
    expect((screen.getByLabelText("Name") as HTMLInputElement).value).toBe("");
  });

  it("confirms with the passkey on a stale session, then runs options, create and save again", async () => {
    const { calls } = open(
      { twoFactorEnabled: true, hasPasskey: true },
      { [create]: [stale, [201, { passkey: laptop, recoveryCodes: [] }]], "POST /api/v1/account/reauth/options": [[200, {}]] },
    );
    await addPasskey("Phone");
    const passkey = await screen.findByRole("button", { name: "Use your passkey" });
    const code = screen.getByLabelText("Recovery code");
    expect(passkey.compareDocumentPosition(code) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(document.activeElement).toBe(passkey);
    expect(passkey.className).toContain("rax-btn--primary");
    expect(screen.getByRole("button", { name: "Confirm" }).className).toContain("rax-btn--secondary");
    await userEvent.click(passkey);
    await waitFor(() => expect(calls).toHaveLength(6));
    const save = `${create} {"name":"Phone","passkey":{"id":"cred"}}`;
    expect(calls).toEqual([
      `${options} {"name":"Phone"}`,
      save,
      "POST /api/v1/account/reauth/options",
      'POST /api/v1/account/reauth {"passkey":{"id":"cred"}}',
      `${options} {"name":"Phone"}`,
      save,
    ]);
  });

  it("removes one, saying what goes with the last factor, and shows why it cannot", async () => {
    const { calls, refresh } = open(
      { twoFactorEnabled: true, hasPasskey: true },
      {
        "GET /api/v1/account/passkeys": [list(laptop), list()],
        "DELETE /api/v1/account/passkeys/p1": [[409, error("last_sign_in_method", "This is your only way to sign in.")], [204]],
      },
    );
    await userEvent.click(await screen.findByRole("button", { name: "Remove" }));
    expect(await screen.findByText(/two-factor authentication turns off and your recovery codes stop working/)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Remove passkey" }));
    expect(await screen.findByText("This is your only way to sign in.")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Remove passkey" }));
    await waitFor(() => expect(screen.queryByText("Laptop")).toBeNull());
    expect(await screen.findByText("Passkey removed")).toBeTruthy();
    await new Promise((r) => setTimeout(r, 50)); // past the closing dialog
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Passkeys" }));
    expect(refresh).toHaveBeenCalled();
    expect(calls).toHaveLength(2);
  });

  it("does not warn about two-factor when another factor stays", async () => {
    open({ twoFactorEnabled: true, hasPasskey: true, totpEnabled: true }, { "GET /api/v1/account/passkeys": [list(laptop)] });
    await userEvent.click(await screen.findByRole("button", { name: "Remove" }));
    await screen.findByRole("button", { name: "Remove passkey" });
    expect(screen.queryByText(/turns off/)).toBeNull();
  });

  it("shows why one could not be added", async () => {
    open({}, { [options]: [[409, error("too_many_passkeys", "You have 10 passkeys. Remove one first.")]] });
    await addPasskey("Phone");
    expect(await screen.findByText("You have 10 passkeys. Remove one first.")).toBeTruthy();
  });

  it("is hidden where passkeys are unavailable, in the dialog too", async () => {
    open(
      { twoFactorEnabled: true, hasPasskey: true },
      { "POST /api/v1/account/2fa/setup": [stale] },
      { available: false },
    );
    await userEvent.click(screen.getByRole("button", { name: "Add an authenticator app" }));
    expect(await screen.findByLabelText("Recovery code")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Use your passkey" })).toBeNull();
    expect(screen.queryByText("Add a passkey")).toBeNull();
    expect(screen.queryByLabelText("Name")).toBeNull();
  });
});

describe("two-factor panel", () => {
  const setUp = () => screen.queryByRole("button", { name: "Set up two-factor authentication" });
  const addApp = () => screen.queryByRole("button", { name: "Add an authenticator app" });
  const regenerate = () => screen.queryByRole("button", { name: "Generate new recovery codes" });

  it("offers the app and new codes to an account with only a passkey", () => {
    open({ twoFactorEnabled: true, hasPasskey: true, totpEnabled: false });
    expect(addApp()!.className).toContain("rax-btn--secondary");
    expect(setUp()).toBeNull();
    expect(screen.getByText(/Ask for a passkey or a code/)).toBeTruthy();
    expect(regenerate()).toBeTruthy();
    expect(screen.getByText("Enabled")).toBeTruthy();
    expect(screen.queryByLabelText("Authenticator code")).toBeNull();
  });

  it("enables the app next to a passkey without new codes or a sign-out", async () => {
    const { refresh } = open(
      { twoFactorEnabled: true, hasPasskey: true },
      { "POST /api/v1/account/2fa/setup": [[200, { secret: "S", otpauthUrl: "otpauth://x" }]], "POST /api/v1/account/2fa/enable": [[200, { recoveryCodes: [] }]] },
    );
    await userEvent.click(addApp()!);
    await userEvent.type(await screen.findByLabelText("Code"), "123456");
    expect(screen.queryByText(/Enabling it signs out/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Enable" }));
    await waitFor(() => expect(refresh).toHaveBeenCalled());
    expect(await screen.findByText("Authenticator app added")).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Two-factor authentication" }));
    expect(screen.queryByRole("button", { name: "I stored them safely" })).toBeNull();
  });

  it("moves focus to new recovery codes, past the closing dialog", async () => {
    open({ twoFactorEnabled: true, totpEnabled: true }, { "POST /api/v1/account/2fa/recovery-codes": [[200, { recoveryCodes: ["cccc-dddd"] }]] });
    await userEvent.click(regenerate()!);
    await userEvent.click(await screen.findByRole("button", { name: "Generate codes" }));
    await screen.findByText(/cccc-dddd/);
    await new Promise((r) => setTimeout(r, 50));
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Recovery codes" }));
  });

  it("is unchanged for an account with only the app", () => {
    open({ twoFactorEnabled: true, totpEnabled: true });
    expect(setUp()).toBeNull();
    expect(regenerate()).toBeTruthy();
    expect(screen.getByRole("button", { name: "Disable two-factor authentication" })).toBeTruthy();
    // The password form and the removal form.
    expect(screen.getAllByLabelText("Authenticator code")).toHaveLength(2);
  });

  // Password managers such as Bitwarden offer no code for a field whose own texts mention recovery or backup.
  it("keeps recovery codes out of the code fields' own texts", async () => {
    open(
      { twoFactorEnabled: true, totpEnabled: true },
      { "POST /api/v1/account/2fa/recovery-codes": [[403, error("reauth_required", "Confirm it's you first.")]] },
    );
    await userEvent.click(regenerate()!);
    await userEvent.click(await screen.findByRole("button", { name: "Generate codes" }));
    await screen.findByText(/^This is a sensitive change.*recovery codes works too/);
    const fields = [...document.querySelectorAll('input[autocomplete="one-time-code"]')];
    expect(fields).toHaveLength(3); // password form, removal form, confirm dialog
    for (const f of fields) expect(f.closest(".rax-field")!.textContent).not.toMatch(/recovery|backup/i);
  });

  it.each([
    [true, "Remove authenticator app", "Authenticator app removed"],
    [false, "Disable two-factor authentication", "Two-factor authentication disabled"],
  ])("says that the app was removed and keeps focus (passkey stays: %s)", async (hasPasskey, name, toast) => {
    const { calls } = open({ twoFactorEnabled: true, totpEnabled: true, hasPasskey });
    const form = screen.getByRole("heading", { level: 3, name }).closest("form")!;
    await userEvent.type(within(form).getByLabelText("Authenticator code"), "123456");
    await userEvent.click(within(form).getByRole("button", { name }));
    expect(await screen.findByText(toast)).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Two-factor authentication" }));
    expect(calls).toEqual(['POST /api/v1/account/2fa/disable {"code":"123456"}']);
  });
});
