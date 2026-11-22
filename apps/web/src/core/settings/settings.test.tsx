// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, TenantCtx, type Role } from "@/kernel/context";
import { AuditPage, auditEntryText, auditQuery } from "./audit";
import type { AuditEvent } from "./lib";

type Reply = [number, unknown];
const me = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: false, twoFactorEnabled: true };

/** Answers fetch from a map of path (without query) to [status, body]; records every request. */
function mockApi(replies: Record<string, Reply>) {
  const calls: { url: string; method: string; body?: unknown }[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    calls.push({ url: input, method: init?.method ?? "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const [status, body] = replies[input.split("?")[0]!] ?? [404, { error: { code: "not_found", message: "Not found" } }];
    return new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

/** Renders element at path inside session and tenant context (org "acme"). */
export function renderPage(element: ReactNode, path: string, permissions: string[], role: Role = "admin") {
  const router = createMemoryRouter([{ path: "*", element }], { initialEntries: [path] });
  render(
    <ToastProvider>
      <SessionCtx value={{ user: me, needsSetup: false, refresh: async () => {} }}>
        <TenantCtx
          value={{ org: { id: "o1", slug: "acme", name: "Acme", role }, project: null, environment: null, can: (p) => permissions.includes(p), refresh: () => {} }}
        >
          <RouterProvider router={router} />
        </TenantCtx>
      </SessionCtx>
    </ToastProvider>,
  );
  return () => router.state.location.pathname + router.state.location.search;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const entry: AuditEvent = {
  id: "e1",
  action: "tenancy.member.role_changed",
  actor: { type: "user", id: "u2", name: "Bob", email: "bob@example.com" },
  projectId: null,
  targetType: "user",
  targetId: "u3",
  meta: { old: "member", new: "admin" },
  ip: "203.0.113.7",
  userAgent: "Firefox",
  createdAt: "2026-11-20T10:00:00Z",
};

describe("audit log", () => {
  it("turns plain dates into an inclusive instant range", () => {
    const q = auditQuery(new URLSearchParams("action=auth.&from=2026-11-01&to=2026-11-02&entry=x"));
    expect(q.get("action")).toBe("auth.");
    expect(q.get("from")).toBe(new Date(2026, 10, 1).toISOString());
    expect(q.get("to")).toBe(new Date(2026, 10, 3).toISOString());
    expect(q.has("entry")).toBe(false);
  });

  it("keeps filters in the URL, opens an entry and offers Copy for AI", async () => {
    const calls = mockApi({ "/api/v1/orgs/acme/audit": [200, { events: [entry], next: null }] });
    const at = renderPage(<AuditPage />, "/acme/settings/audit?action=tenancy.", ["audit.log.view"]);
    expect(await screen.findByText("tenancy.member.role_changed")).toBeTruthy();
    expect(calls[0]!.url).toContain("action=tenancy.");
    expect(screen.getByRole("link", { name: /Export CSV/ }).getAttribute("href")).toBe("/api/v1/orgs/acme/audit/export?action=tenancy.&format=csv");

    // The actor links to the list filtered by them.
    await userEvent.click(screen.getByRole("link", { name: "Bob" }));
    await waitFor(() => expect(at()).toContain("actor=u2"));

    await userEvent.click(screen.getByText("tenancy.member.role_changed"));
    await waitFor(() => expect(at()).toContain("entry=e1"));
    expect(await screen.findByRole("button", { name: /Copy for AI/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy IP" })).toBeTruthy();
  });

  it("finds a linked entry on the loaded page without loading it again", async () => {
    const calls = mockApi({ "/api/v1/orgs/acme/audit": [200, { events: [entry], next: null }] });
    renderPage(<AuditPage />, "/acme/settings/audit?entry=e1", ["audit.log.view"]);
    await screen.findByRole("button", { name: /Copy for AI/ });
    expect(calls.some((c) => c.url.includes("id=e1"))).toBe(false);
  });

  it("builds a self-contained Copy for AI text", () => {
    const t = auditEntryText(entry, "Acme");
    expect(t).toContain("# Audit log entry: tenancy.member.role_changed");
    expect(t).toContain("Bob (user u2)");
    expect(t).toContain('"new": "admin"');
    expect(t).toContain("suspicious");
  });
});
