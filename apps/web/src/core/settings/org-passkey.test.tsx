// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, TenantCtx } from "@/kernel/context";
import type { Org } from "./lib";
import { OrgGeneralPage } from "./org";

const me = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: false, twoFactorEnabled: true };
const acme: Org = { id: "o1", slug: "acme", name: "Acme", role: "owner", requireTwoFactor: false, allowedSignIn: [], allowedEmailDomains: [], disabledModules: [] };

/** Renders the org settings; `passkeyOrigin` is what the server reports. Returns the recorded requests. */
function renderOrg(passkeyOrigin: string, org: Org = acme) {
  const replies: Record<string, unknown> = {
    "/api/v1/orgs/acme": org,
    "/api/v1/auth/providers": { providers: [], passkeyOrigin },
  };
  const calls: { method: string; body?: unknown }[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    calls.push({ method: init?.method ?? "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined });
    return new Response(JSON.stringify(replies[input.split("?")[0]!] ?? {}), { status: 200, headers: { "Content-Type": "application/json" } });
  });
  vi.stubGlobal("PublicKeyCredential", { parseCreationOptionsFromJSON: () => ({}), parseRequestOptionsFromJSON: () => ({}) });
  const router = createMemoryRouter([{ path: "*", element: <OrgGeneralPage /> }], { initialEntries: ["/acme/settings"] });
  render(
    <ToastProvider>
      <SessionCtx value={{ user: me, needsSetup: false, refresh: async () => {} }}>
        <TenantCtx
          value={{ org: { id: "o1", slug: "acme", name: "Acme", role: "owner" }, project: null, environment: null, can: (p) => p === "tenancy.org.security", refresh: () => {} }}
        >
          <RouterProvider router={router} />
        </TenantCtx>
      </SessionCtx>
    </ToastProvider>,
  );
  return calls;
}

const save = async (calls: { method: string; body?: unknown }[]) => {
  await userEvent.click(screen.getAllByRole("button", { name: "Save" })[0]!);
  await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
  return calls.find((c) => c.method === "PATCH")!.body;
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("passkey as an allowed sign-in method", () => {
  it("is offered when available and saved", async () => {
    const calls = renderOrg(window.location.origin);
    const group = await screen.findByRole("group", { name: "Allowed sign-in methods" });
    await userEvent.click(await within(group).findByRole("checkbox", { name: "Passkey" }));
    expect(await save(calls)).toMatchObject({ allowedSignIn: ["passkey"] });
  });

  it("is not offered when unavailable", async () => {
    renderOrg("");
    await screen.findByRole("checkbox", { name: "Email and password" });
    expect(screen.queryByRole("checkbox", { name: /Passkey/ })).toBeNull();
  });

  it("stays listed and removable when saved but not available here", async () => {
    const calls = renderOrg("https://elsewhere.example.com", { ...acme, allowedSignIn: ["passkey"] });
    const box = await screen.findByRole("checkbox", { name: "Passkey (not available here)" });
    expect(box.getAttribute("aria-checked")).toBe("true");
    await userEvent.click(box);
    expect(await save(calls)).toMatchObject({ allowedSignIn: [] });
  });
});
