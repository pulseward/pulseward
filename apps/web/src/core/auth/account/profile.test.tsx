// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, type SessionUser } from "@/kernel/context";
import { ProfilePage } from "./profile";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

type Reply = [status: number, body?: unknown];
/** Renders the page; replies are taken by "METHOD path", one after the other, the last one stays. */
function open(replies: Record<string, Reply[]>) {
  const calls: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const key = `${init?.method ?? "GET"} ${url}`;
    if (init?.method) calls.push(`${key} ${String(init.body ?? "")}`);
    const list = replies[key] ?? [[200, {}]];
    const [status, body] = list.length > 1 ? list.shift()! : list[0]!;
    return new Response(body === undefined ? null : JSON.stringify(body), { status });
  });
  const user = { id: "u", name: "Ann", email: "ann@example.com", emailVerified: true, hasPassword: true, twoFactorEnabled: false } as SessionUser;
  render(
    <ToastProvider>
      <SessionCtx.Provider value={{ user, needsSetup: false, refresh: async () => {} }}>
        <MemoryRouter initialEntries={["/account/profile"]}>
          <Routes>
            <Route path="/account/profile" element={<ProfilePage />} />
            <Route path="/login" element={<p>Signed out</p>} />
          </Routes>
        </MemoryRouter>
      </SessionCtx.Provider>
    </ToastProvider>,
  );
  return calls;
}
const error = (code: string, message: string) => ({ error: { code, message } });

describe("account profile", () => {
  it("asks who you are, then says that the new address needs confirming", async () => {
    open({
      "POST /api/v1/account/email": [[403, error("reauth_required", "Confirm it's you first.")], [200, { status: "sent" }]],
      "POST /api/v1/account/reauth": [[200, { status: "ok" }]],
    });
    await userEvent.type(screen.getByLabelText("New email"), "new@example.com");
    await userEvent.click(screen.getByRole("button", { name: "Change email" }));
    await userEvent.type(await screen.findByLabelText("Password"), "secret");
    await userEvent.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText(/we sent to new@example.com/)).toBeTruthy();
    expect(screen.getByDisplayValue("ann@example.com")).toBeTruthy();
  });

  it("deletes the account only after its address is typed, and shows why it cannot", async () => {
    const calls = open({ "DELETE /api/v1/account": [[409, error("last_owner", "You are the only owner of Acme.")], [204]] });
    const type = async (text: string) => {
      await userEvent.click(screen.getByRole("button", { name: "Delete account" }));
      await userEvent.type(await screen.findByLabelText("Type ann@example.com to confirm"), text);
    };
    await type("ann@example");
    const submit = () => screen.getByRole("button", { name: "Delete my account" });
    expect((submit() as HTMLButtonElement).disabled).toBe(true);
    await userEvent.type(screen.getByLabelText("Type ann@example.com to confirm"), ".com");
    await userEvent.click(submit());
    expect(await screen.findByText("You are the only owner of Acme.")).toBeTruthy();
    await type("ann@example.com");
    await userEvent.click(submit());
    await waitFor(() => expect(screen.getByText("Signed out")).toBeTruthy());
    expect(calls).toHaveLength(2);
  });
});

it("shows why the confirmed change was refused", async () => {
  const calls = open({ "DELETE /api/v1/account": [[403, error("reauth_required", "x")], [409, error("last_owner", "You are the only owner of Acme.")]], "POST /api/v1/account/reauth": [[200, {}]] });
  await userEvent.click(screen.getByRole("button", { name: "Delete account" }));
  await userEvent.type(await screen.findByLabelText("Type ann@example.com to confirm"), "ann@example.com");
  await userEvent.click(screen.getByRole("button", { name: "Delete my account" }));
  await userEvent.type(await screen.findByLabelText("Password"), "secret");
  await userEvent.click(screen.getByRole("button", { name: "Confirm" }));
  await waitFor(() => expect(calls).toHaveLength(3));
  expect(await screen.findByText("You are the only owner of Acme.")).toBeTruthy();
});
