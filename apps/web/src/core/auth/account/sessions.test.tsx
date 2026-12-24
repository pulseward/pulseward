// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx } from "@/kernel/context";
import { SessionsPage } from "./sessions";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const other = { id: "s2", current: false, createdAt: "2026-11-01T00:00:00Z", lastSeenAt: "2026-11-02T00:00:00Z", userAgent: "Firefox", device: "Firefox", method: "password" };

describe("sessions", () => {
  it("shows the error when revoking fails", async () => {
    vi.stubGlobal("fetch", async (_: string, init?: RequestInit) =>
      init?.method === "DELETE"
        ? new Response(JSON.stringify({ error: { code: "internal", message: "Could not revoke the session" } }), { status: 500 })
        : new Response(JSON.stringify({ sessions: [other] }), { status: 200 }),
    );
    render(
      <ToastProvider>
      <SessionCtx.Provider value={{ user: null, needsSetup: false, refresh: async () => {} }}>
        <MemoryRouter>
          <SessionsPage />
        </MemoryRouter>
      </SessionCtx.Provider>
      </ToastProvider>,
    );
    await userEvent.click(await screen.findByRole("button", { name: "Revoke" }));
    expect(await screen.findByText("Could not revoke the session")).toBeTruthy();
  });

  it("signs out all other sessions at once", async () => {
    let signedOut = false;
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (init?.method === "DELETE") {
        signedOut = url === "/api/v1/account/sessions";
        return new Response(null, { status: 204 });
      }
      return new Response(JSON.stringify({ sessions: signedOut ? [{ ...other, id: "s1", current: true }] : [{ ...other, id: "s1", current: true }, other] }), { status: 200 });
    });
    render(
      <ToastProvider>
        <SessionCtx.Provider value={{ user: null, needsSetup: false, refresh: async () => {} }}>
          <MemoryRouter>
            <SessionsPage />
          </MemoryRouter>
        </SessionCtx.Provider>
      </ToastProvider>,
    );
    await userEvent.click(await screen.findByRole("button", { name: "Sign out all other sessions" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Sign out all other sessions" })).toBeNull());
    expect(signedOut).toBe(true);
  });
});
