// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, TenantCtx, type Role, type TenantContext } from "@/kernel/context";
import { AuditPage, auditEntryText, auditQuery } from "./audit";
import type { AuditEvent, Member, Org } from "./lib";
import { MembersPage, parseEmails } from "./members";
import { InvitePage } from "./onboarding";
import { OrgGeneralPage, OrgProjectsPage } from "./org";
import { ProjectGeneralPage } from "./project";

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
export function renderPage(element: ReactNode, path: string, permissions: string[], role: Role = "admin", project: TenantContext["project"] = null) {
  const router = createMemoryRouter([{ path: "*", element }], { initialEntries: [path] });
  render(
    <ToastProvider>
      <SessionCtx value={{ user: me, needsSetup: false, refresh: async () => {} }}>
        <TenantCtx
          value={{ org: { id: "o1", slug: "acme", name: "Acme", role }, project, environment: null, can: (p) => permissions.includes(p), refresh: () => {} }}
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
    expect(screen.getByRole("button", { name: "Copy IP address" })).toBeTruthy();
  });

  it("sorts on the server by column header", async () => {
    const calls = mockApi({ "/api/v1/orgs/acme/audit": [200, { events: [entry], next: null }] });
    const at = renderPage(<AuditPage />, "/acme/settings/audit", ["audit.log.view"]);
    await screen.findByText("tenancy.member.role_changed");
    expect(screen.queryByRole("button", { name: "Actor" })).toBeNull(); // names are resolved after the query
    await userEvent.click(screen.getByRole("button", { name: "Time" }));
    await waitFor(() => expect(at()).toBe("/acme/settings/audit?order=asc"));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("order=asc"));
    await userEvent.click(screen.getByRole("button", { name: "Action" }));
    await waitFor(() => expect(at()).toBe("/acme/settings/audit?order=asc&sort=action"));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("sort=action&order=asc"));
  });

  it("keeps a filter changed while the action box still waits", async () => {
    mockApi({ "/api/v1/orgs/acme/audit": [200, { events: [entry], next: null }] });
    const at = renderPage(<AuditPage />, "/acme/settings/audit", ["audit.log.view"]);
    await screen.findByText("tenancy.member.role_changed");
    fireEvent.change(screen.getByPlaceholderText(/Filter by action/), { target: { value: "auth." } });
    await new Promise((r) => setTimeout(r, 300)); // the box passes its text on after 200 ms, the URL follows 300 ms later
    fireEvent.click(screen.getByRole("button", { name: "Time" }));
    await waitFor(() => expect(at()).toContain("action=auth."));
    expect(at()).toContain("order=asc");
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

const acme: Org = { id: "o1", slug: "acme", name: "Acme", role: "owner", requireTwoFactor: false, allowedSignIn: [], allowedEmailDomains: [], disabledModules: [] };
const member = (userId: string, role: Member["role"], twoFactorEnabled: boolean): Member => ({
  userId,
  name: `User ${userId}`,
  email: `${userId}@example.com`,
  role,
  twoFactorEnabled,
  joinedAt: "2026-01-01T00:00:00Z",
});
const people = [member("u1", "owner", true), member("u2", "owner", true), member("u3", "member", false), member("u4", "viewer", false)];

describe("org security settings", () => {
  it("warns about members without 2FA and saves allowed sign-in methods and domains", async () => {
    const calls = mockApi({
      "/api/v1/orgs/acme": [200, acme],
      "/api/v1/orgs/acme/members": [200, { members: people }],
      "/api/v1/auth/providers": [200, { providers: [{ id: "google", label: "Google" }] }],
    });
    renderPage(<OrgGeneralPage />, "/acme/settings", ["tenancy.org.manage", "tenancy.org.security", "tenancy.members.view"], "owner");
    const warning = await screen.findByRole("link", { name: /2 members have no two-factor/ });
    expect(warning.getAttribute("href")).toBe("/acme/settings/members?twofactor=off");

    await userEvent.click(await screen.findByRole("checkbox", { name: "Google" }));
    await userEvent.type(screen.getByPlaceholderText("Add a domain and press Enter"), "Example.com{Enter}");
    const saves = screen.getAllByRole("button", { name: "Save" });
    await userEvent.click(saves[1]!);
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")!.body).toEqual({ requireTwoFactor: false, allowedSignIn: ["google"], allowedEmailDomains: ["example.com"] });
  });

});

describe("products", () => {
  it("disables a product for the org", async () => {
    const calls = mockApi({ "/api/v1/orgs/acme": [200, acme] });
    renderPage(<OrgGeneralPage />, "/acme/settings", ["tenancy.org.manage", "tenancy.org.security"], "owner");
    const security = await screen.findByRole("checkbox", { name: "Security" });
    expect(security.getAttribute("aria-checked")).toBe("true");
    await userEvent.click(security);
    await userEvent.click(screen.getAllByRole("button", { name: "Save" }).at(-1)!);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ disabledModules: ["security"] }));
  });

  it("enables a product the project disabled", async () => {
    const calls = mockApi({ "/api/v1/orgs/acme/projects/web": [200, { project: { id: "p1", slug: "web", name: "Web" } }] });
    renderPage(<ProjectGeneralPage />, "/acme/web/settings", ["tenancy.projects.manage"], "admin", { id: "p1", slug: "web", name: "Web", disabledModules: ["uptime"] });
    const uptime = await screen.findByRole("checkbox", { name: "Uptime" });
    expect(uptime.getAttribute("aria-checked")).toBe("false");
    await userEvent.click(uptime);
    await userEvent.click(screen.getAllByRole("button", { name: "Save" })[1]!);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ disabledModules: [] }));
  });

  it("is read-only without the manage permission", async () => {
    mockApi({ "/api/v1/orgs/acme": [200, { ...acme, disabledModules: ["observe"] }] });
    renderPage(<OrgGeneralPage />, "/acme/settings", [], "viewer");
    const observe = await screen.findByRole("checkbox", { name: "Observe" });
    expect(observe.getAttribute("aria-checked")).toBe("false");
    expect(observe.hasAttribute("disabled") || observe.getAttribute("aria-disabled") === "true" || observe.hasAttribute("data-disabled")).toBe(true);
  });
});

describe("project deletion", () => {
  const project = { id: "p1", slug: "web", name: "Web" };
  it("is not offered with tenancy.projects.manage alone", async () => {
    mockApi({});
    renderPage(<ProjectGeneralPage />, "/acme/web/settings", ["tenancy.projects.manage"], "admin", project);
    await screen.findByRole("checkbox", { name: "Uptime" });
    expect(screen.queryByRole("button", { name: "Delete project" })).toBeNull();
  });

  it("is offered with tenancy.projects.delete", async () => {
    mockApi({});
    renderPage(<ProjectGeneralPage />, "/acme/web/settings", ["tenancy.projects.delete"], "admin", project);
    expect(await screen.findByRole("button", { name: "Delete project" })).toBeTruthy();
  });
});

describe("org deletion", () => {
  it("needs the slug typed in and sends it along", async () => {
    const calls = mockApi({ "/api/v1/orgs/acme": [200, acme] });
    renderPage(<OrgGeneralPage />, "/acme/settings", ["tenancy.org.delete"], "owner");
    await userEvent.click(await screen.findByRole("button", { name: "Delete organization" }));
    const submit = screen.getAllByRole("button", { name: "Delete organization" }).at(-1)!;
    expect(submit.hasAttribute("disabled")).toBe(true);
    await userEvent.type(screen.getByRole("textbox", { name: "Type acme to confirm" }), "acme");
    await userEvent.click(submit);
    await waitFor(() => expect(calls.find((c) => c.method === "DELETE")?.body).toEqual({ confirm: "acme" }));
  });
});

describe("projects list", () => {
  it.each(["/acme/settings/projects", "/acme/settings/projects?new"])("opens the new project's Connect page after creating it from %s", async (path) => {
    mockApi({ "/api/v1/orgs/acme/projects": [200, { projects: [], project: { id: "p1", slug: "web", name: "Web" } }] });
    const at = renderPage(<OrgProjectsPage />, path, ["tenancy.projects.manage"]);
    if (!path.endsWith("?new")) await userEvent.click(await screen.findByRole("button", { name: "New project" }));
    await userEvent.type(await screen.findByRole("textbox", { name: /^Name/ }), "Web");
    await userEvent.click(screen.getByRole("button", { name: "Create project" }));
    await waitFor(() => expect(at()).toBe("/acme/connect?project=web"));
  });

  it("shows each project's enabled products, without those the org disables, and links its settings", async () => {
    mockApi({ "/api/v1/orgs/acme/projects": [200, { projects: [{ id: "p1", slug: "web", name: "Web", disabledModules: ["uptime"] }] }] });
    const router = createMemoryRouter([{ path: "*", element: <OrgProjectsPage /> }], { initialEntries: ["/acme/settings/projects"] });
    render(
      <ToastProvider>
        <TenantCtx
          value={{
            org: { id: "o1", slug: "acme", name: "Acme", role: "admin", disabledModules: ["security"] },
            project: null,
            environment: null,
            can: (p) => p === "tenancy.projects.manage",
            refresh: () => {},
          }}
        >
          <RouterProvider router={router} />
        </TenantCtx>
      </ToastProvider>,
    );
    expect(await screen.findByText("Errors")).toBeTruthy();
    expect(screen.getByText("Observe")).toBeTruthy();
    expect(screen.queryByText("Security")).toBeNull();
    expect(screen.queryByText("Uptime")).toBeNull();
    expect(screen.getByRole("link", { name: "Settings" }).getAttribute("href")).toBe("/acme/web/settings");
  });
});

describe("members", () => {
  it("parses pasted addresses", () => {
    expect(parseEmails("a@x.com, b@x.com\nA@x.com;c@x.com  ")).toEqual(["a@x.com", "b@x.com", "c@x.com"]);
  });

  it("filters members without 2FA from the URL and lets an owner step down while another owner remains", async () => {
    mockApi({ "/api/v1/orgs/acme/members": [200, { members: people }], "/api/v1/orgs/acme/invitations": [200, { invitations: [] }] });
    renderPage(<MembersPage />, "/acme/settings/members?twofactor=off", ["tenancy.members.view", "tenancy.members.manage"], "owner");
    expect(await screen.findByText("User u3")).toBeTruthy();
    expect(screen.queryByText("User u2")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Show all" }));
    expect(await screen.findByText("User u2")).toBeTruthy();
    // u1 is "you" (an owner) and u2 is another owner: own role is editable.
    expect(screen.getByRole("combobox", { name: "Role of User u1" })).toBeTruthy();
  });

  it("invites several addresses and reports the ones that failed", async () => {
    let n = 0;
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      const path = input.split("?")[0];
      const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
      if (path === "/api/v1/orgs/acme/members") return json(200, { members: people });
      if (path === "/api/v1/orgs/acme/invitations" && init?.method === "POST") {
        const { email } = JSON.parse(String(init.body)) as { email: string };
        return email.endsWith("@other.org")
          ? json(422, { error: { code: "invalid", message: "Some fields are invalid.", fields: { email: "must be an address at example.com" } } })
          : json(201, { token: `tok${++n}` });
      }
      if (path === "/api/v1/orgs/acme/invitations") return json(200, { invitations: [] });
      return json(404, { error: { code: "not_found", message: "Not found" } });
    });
    renderPage(<MembersPage />, "/acme/settings/members", ["tenancy.members.view", "tenancy.members.manage"], "owner");
    await userEvent.click(await screen.findByRole("button", { name: /Invite member/ }));
    await userEvent.type(screen.getByRole("textbox", { name: /Email addresses/ }), "a@example.com, b@example.com, x@other.org");
    await userEvent.click(screen.getByRole("button", { name: "Create 3 invitations" }));
    expect(await screen.findByText(/1 not invited/)).toBeTruthy();
    expect(screen.getByText(/x@other.org: must be an address at example.com/)).toBeTruthy();
    expect(screen.getByDisplayValue(/\/invite\/tok2$/)).toBeTruthy();
  });
});

describe("invitation acceptance", () => {
  it("asks an unverified account to verify first and sends the link again", async () => {
    const calls = mockApi({
      "/api/v1/invitations/tok": [200, { orgName: "Acme", email: "ada@example.com", role: "member" }],
      "/api/v1/invitations/tok/accept": [403, { error: { code: "email_unverified", message: "Verify your email address first." } }],
      "/api/v1/account/verify-email": [200, { status: "ok" }],
    });
    const router = createMemoryRouter([{ path: "/invite/:token", element: <InvitePage /> }], { initialEntries: ["/invite/tok"] });
    render(
      <SessionCtx value={{ user: { ...me, emailVerified: false }, needsSetup: false, refresh: async () => {} }}>
        <RouterProvider router={router} />
      </SessionCtx>,
    );
    await userEvent.click(await screen.findByRole("button", { name: "Join Acme" }));
    await userEvent.click(await screen.findByRole("button", { name: "Send the link again" }));
    expect(await screen.findByText(/A new link is on its way/)).toBeTruthy();
    expect(calls.some((c) => c.method === "POST" && c.url === "/api/v1/account/verify-email")).toBe(true);
  });
});
