// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { routes } from "@/app";
import { api } from "@/kernel/api";
import { MAINTAIN_SCOPES, SETUP_SCOPES } from "@/core/auth/account/scopes";
import { lastOrgKey } from "./routing";

configure({ asyncUtilTimeout: 5000 });

const user = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: false, twoFactorEnabled: false };
type Reply = [number, unknown];

/** Answers fetch from a map of path (without query) to [status, body]. */
function mockApi(replies: Record<string, Reply>) {
  vi.stubGlobal("fetch", async (input: string) => {
    const [status, body] = replies[input.split("?")[0]!] ?? [404, { error: { code: "not_found", message: "Not found" } }];
    return new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
}

/** Org beta with projects web and api; `permissions` are held org-wide, `projects` per project. */
function acme(permissions: string[], projects: Record<string, string[]> = { web: [], api: [] }): Record<string, Reply> {
  return {
    "/api/v1/auth/session": [200, { user, needsSetup: false }],
    "/api/v1/orgs": [200, { orgs: [{ id: "o1", slug: "acme", name: "Acme", role: "viewer" }, { id: "o2", slug: "beta", name: "Beta", role: "viewer" }] }],
    "/api/v1/orgs/beta": [200, { id: "o2", slug: "beta", name: "Beta", role: "viewer", requireTwoFactor: false }],
    "/api/v1/orgs/beta/projects": [200, { projects: [{ id: "p2", slug: "api", name: "Api" }, { id: "p1", slug: "web", name: "Web" }] }],
    "/api/v1/orgs/beta/access": [200, { role: "viewer", permissions, projects }],
    "/api/v1/orgs/beta/environments": [200, { environments: [{ id: "e1", slug: "prod", name: "Production" }] }],
    "/api/v1/orgs/beta/errors/overview": [200, { unresolved: 12, newIssues24h: 1, events24h: 3, hourly: [], topIssues: [], setUp: true }],
    "/api/v1/orgs/beta/errors/issues": [200, { issues: [], nextCursor: null }],
    "/api/v1/orgs/beta/projects/web/observe/overview": [200, { module: "observe", project: "web", environment: "prod" }],
  };
}

function open(path: string) {
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  render(
    <ToastProvider>
      <RouterProvider router={router} />
    </ToastProvider>,
  );
  return () => router.state.location.pathname + router.state.location.search;
}

beforeEach(() => localStorage.clear());
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("guards", () => {
  it("sends a fresh instance to setup", async () => {
    mockApi({ "/api/v1/auth/session": [200, { user: null, needsSetup: true }] });
    const at = open("/acme");
    await waitFor(() => expect(at()).toBe("/setup"));
  });
  it("sends signed-out visitors to login, keeping where they wanted to go", async () => {
    mockApi({ "/api/v1/auth/session": [200, { user: null, needsSetup: false }] });
    const at = open("/acme/web?env=prod");
    await waitFor(() => expect(at()).toBe("/login?redirect=%2Facme%2Fweb%3Fenv%3Dprod"));
  });
});

describe("navigation", () => {
  it("opens the last org", async () => {
    localStorage.setItem(lastOrgKey, "beta");
    mockApi(acme(["observe.overview.view", "uptime.overview.view"]));
    const at = open("/");
    await waitFor(() => expect(at()).toBe("/beta"));
  });

  it("opens the account pages inside the last org's Settings, keeping its navigation", async () => {
    localStorage.setItem(lastOrgKey, "beta");
    mockApi(acme(["tenancy.org.view", "tenancy.members.view"]));
    const at = open("/account/tokens?x=1");
    await waitFor(() => expect(at()).toBe("/beta/settings/account/tokens?x=1"));
    const settings = within(await screen.findByRole("navigation", { name: "Settings" }));
    expect(settings.getByRole("link", { name: "API tokens" }).getAttribute("aria-current")).toBe("page");
    expect(settings.getByRole("link", { name: "Organization" }).getAttribute("aria-current")).toBeNull();
    await userEvent.click(settings.getByRole("link", { name: "Profile" }));
    await waitFor(() => expect(at()).toBe("/beta/settings/account/profile"));
    expect(screen.getByRole("navigation", { name: "Settings" })).toBeTruthy();
  });

  it("redirects project-first URLs to the org-wide view filtered to the project", async () => {
    mockApi(acme(["observe.overview.view", "uptime.overview.view"]));
    const at = open("/beta/web/observe?env=prod");
    await waitFor(() => expect(at()).toBe("/beta/observe?env=prod&project=web"));
  });

  it("shows only permitted products and keeps the project filter and environment across product switches", async () => {
    mockApi(acme(["observe.overview.view", "uptime.overview.view"]));
    const at = open("/beta/observe?project=web&env=prod");
    // The top bar names the product; its picker lists only permitted products.
    const picker = await screen.findByRole("button", { name: "Product: Observe" });
    expect(screen.getByRole("button", { name: "Project: Web" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Logs" }).getAttribute("href")).toBe("/beta/observe/logs?project=web&env=prod");
    expect(await screen.findByRole("button", { name: "Environment: Production" })).toBeTruthy();
    // The rail's Overview leads to the filtered project's overview, or the org's without a filter.
    const rail = within(screen.getByRole("navigation", { name: "Main" }));
    expect(rail.getByRole("link", { name: "Overview" }).getAttribute("href")).toBe("/beta/web");
    expect(rail.getByRole("link", { name: "Observe" }).getAttribute("aria-current")).toBe("page");
    expect(rail.queryByRole("link", { name: "Errors" })).toBeNull();

    await userEvent.click(picker);
    expect(screen.queryByRole("menuitem", { name: /Errors/ })).toBeNull();
    await userEvent.click(await screen.findByRole("menuitem", { name: /Uptime/ }));
    await waitFor(() => expect(at()).toBe("/beta/uptime?project=web&env=prod"));
    // The module's pages load lazily, so its nav may render a tick after the URL changed.
    await waitFor(() => expect(screen.getByRole("link", { name: "Monitors" }).getAttribute("aria-current")).toBe("page"));
  });

  it("on phones names project and organization in one button and lists a product's pages in a sheet", async () => {
    vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("max-width"), media: query, addEventListener() {}, removeEventListener() {} }));
    mockApi(acme(["errors.overview.view", "observe.overview.view", "errors.settings.manage"]));
    const at = open("/beta/errors/issues?project=web&env=prod");
    // The pages: a button naming the current one instead of the scrolling row.
    await userEvent.click(await screen.findByRole("button", { name: "Errors pages: Issues" }));
    expect(screen.queryByRole("navigation", { name: "Errors" })).toBeNull();
    let sheet = within(await screen.findByRole("dialog", { name: "Errors" }));
    expect(sheet.getByRole("link", { name: "Issues" }).getAttribute("aria-current")).toBe("page");
    expect(within(sheet.getByRole("list", { name: "Configure" })).getByRole("link", { name: "Privacy" })).toBeTruthy();
    await userEvent.click(sheet.getByRole("link", { name: "Events" }));
    await waitFor(() => expect(at()).toBe("/beta/errors/events?project=web&env=prod"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // The context: switching the project keeps page and environment; the other organizations are in the same sheet.
    await userEvent.click(await screen.findByRole("button", { name: "Project: Web, organization: Beta" }));
    sheet = within(await screen.findByRole("dialog", { name: "Switch project" }));
    expect(sheet.getByRole("link", { name: "Acme" }).getAttribute("href")).toBe("/acme");
    await userEvent.click(sheet.getByRole("link", { name: "Api" }));
    await waitFor(() => expect(at()).toBe("/beta/errors/events?project=api&env=prod"));
  });

  it("offers to install the app once the browser allows it", async () => {
    mockApi(acme(["errors.overview.view"]));
    open("/beta");
    await userEvent.click(await screen.findByRole("button", { name: "Account: Ada" }));
    await screen.findByRole("menuitem", { name: "Sign out" });
    expect(screen.queryByRole("menuitem", { name: "Install app" })).toBeNull();
    const prompt = vi.fn(async () => {});
    act(() => void window.dispatchEvent(Object.assign(new Event("beforeinstallprompt"), { prompt })));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Install app" }));
    expect(prompt).toHaveBeenCalledOnce();
    await userEvent.click(await screen.findByRole("button", { name: "Account: Ada" }));
    await screen.findByRole("menuitem", { name: "Sign out" });
    expect(screen.queryByRole("menuitem", { name: "Install app" })).toBeNull();
  });

  it("lists a product's pages, then Configure, then Connect, and project settings only under Settings", async () => {
    mockApi(acme(["errors.overview.view", "errors.settings.manage", "tenancy.keys.manage", "tenancy.org.view", "tenancy.members.view"]));
    open("/beta/errors/issues?project=web");
    const sub = within(await screen.findByRole("navigation", { name: "Errors" }));
    // The subnav's own pages; its footer links out (website, release notes, GitHub).
    const labels = sub.getAllByRole("link").filter((a) => !a.getAttribute("href")!.startsWith("http")).map((a) => a.textContent);
    expect(labels).toEqual(["Overview", "Issues", "Events", "Releases", "Feedback", "Alerts", "Source maps", "Inbound filters", "Privacy", "Issue rules", "Repository", "Connect"]);
    expect(sub.getByText("Configure")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Web settings" })).toBeNull();
    // The rail: Overview and the products; Connect and Settings at the bottom.
    const rail = within(screen.getByRole("navigation", { name: "Main" }));
    expect(rail.getAllByRole("link").map((a) => a.textContent)).toEqual(["Overview", "Inbox", "Errors", "Connect", "Settings"]);
    await userEvent.click(rail.getByRole("link", { name: "Settings" }));
    const settings = within(await screen.findByRole("navigation", { name: "Settings" }));
    expect(settings.getAllByRole("link").map((a) => a.getAttribute("href")).filter((h) => !h!.startsWith("http"))).toEqual(["/beta/settings", "/beta/api/settings", "/beta/web/settings", ...["profile", "security", "linked", "sessions", "notifications", "tokens", "api"].map((p) => `/beta/settings/account/${p}`)]);
  });

  it("lists open work of every visible product in the Inbox, newest first, linking to each item", async () => {
    const issue = { id: "i1", number: 7, project: "web", title: "TypeError: x is undefined", culprit: "app.js", level: "error", lastSeen: "2026-11-28T10:00:00Z", assignee: null };
    const incident = { id: "n1", project: "api", monitorId: "m1", monitorName: "API", monitorType: "http", kind: "down", cause: "timeout", startedAt: "2026-11-29T09:00:00Z", resolvedAt: null, durationSeconds: 60, assignee: null };
    mockApi({
      ...acme(["errors.overview.view", "uptime.overview.view"]),
      "/api/v1/orgs/beta/errors/issues": [200, { issues: [issue], nextCursor: null, total: 37 }],
      "/api/v1/orgs/beta/uptime/incidents": [200, { incidents: [incident], open: 1 }],
    });
    open("/beta/inbox");
    const table = await screen.findByRole("table", { name: "Inbox" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(3)); // header + 2
    const [, first, second] = within(table).getAllByRole("row");
    expect(first!.textContent).toContain("API down");
    expect(second!.textContent).toContain("TypeError");
    expect(second!.textContent).toContain("Regressed");
    expect(screen.getByRole("link", { name: "Errors: 37 regressed" }).getAttribute("href")).toBe("/beta/errors/issues?q=is%3Aregressed");
    expect(screen.getByText(/Errors: showing the first 1\./)).toBeTruthy(); // capped sections say so
    expect(screen.getByRole("link", { name: "Uptime: All unacknowledged open incidents" }).getAttribute("href")).toBe("/beta/uptime/incidents?status=open&ack=false");
    expect(within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", { name: "Inbox" }).getAttribute("aria-current")).toBe("page");
  });

  it("asks for a project before rendering a per-project page", async () => {
    mockApi(acme(["errors.overview.view", "errors.settings.manage"]));
    open("/beta/errors/sourcemaps?env=prod");
    expect(await screen.findByRole("heading", { name: "Select a project" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Web" }).getAttribute("href")).toBe("/beta/errors/sourcemaps?env=prod&project=web");
  });

  it("filters an org-wide product by the projects the user can see in it", async () => {
    mockApi(acme([], { web: ["errors.overview.view"], api: [] }));
    const at = open("/beta/errors/issues?status=all");
    const scopePicker = await screen.findByRole("button", { name: "Project: All projects" });
    expect(within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", { name: "Overview" }).getAttribute("href")).toBe("/beta");
    await userEvent.click(scopePicker);
    expect(screen.queryByRole("menuitem", { name: "Api" })).toBeNull();
    await userEvent.click(await screen.findByRole("menuitem", { name: "Web" }));
    await waitFor(() => expect(at()).toBe("/beta/errors/issues?status=all&project=web"));
    // Per-project configuration needs the filter: without it the shell asks for a project.
    cleanup();
    mockApi(acme([], { web: ["errors.overview.view", "errors.settings.manage"], api: [] }));
    open("/beta/errors/sourcemaps");
    expect(await screen.findByRole("heading", { name: "Select a project" })).toBeTruthy();
  });

  it("shows the version in the subnav footer and switches to the compact density", async () => {
    mockApi({ ...acme(["errors.overview.view"]), "/api/v1/version": [200, { version: "0.5.1" }] });
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" });
    // In the subnav from 1024px, at the end of the page below (CSS shows one; jsdom renders both).
    expect((await screen.findAllByRole("link", { name: "Version 0.5.1, release notes" }))[0]!.getAttribute("href")).toBe("https://github.com/pulseward/pulseward/releases/tag/v0.5.1");
    expect(screen.queryByRole("link", { name: /is available/ })).toBeNull();
    await userEvent.click(screen.getAllByRole("button", { name: "Interface settings" })[0]!);
    await userEvent.click(await screen.findByRole("button", { name: "Compact" }));
    expect(document.documentElement.dataset.density).toBe("compact");
    await userEvent.click(screen.getByRole("button", { name: "Default" }));
    expect(document.documentElement.dataset.density).toBeUndefined();
    await userEvent.keyboard("{Escape}");
    // The subnav collapses to its icons; the browser keeps that across reloads.
    await userEvent.click(screen.getByRole("button", { name: "Collapse navigation" }));
    expect(localStorage.getItem("pulseward:subnav-collapsed")).toBe("1");
    cleanup();
    open("/beta");
    expect(await screen.findByRole("button", { name: "Expand navigation" })).toBeTruthy();
  });

  it("points instance admins to a newer release", async () => {
    const url = "https://github.com/pulseward/pulseward/releases/tag/v0.6.0";
    mockApi({ ...acme(["errors.overview.view"]), "/api/v1/version": [200, { version: "0.5.1", latest: "0.6.0", latestUrl: url, updateAvailable: true }] });
    open("/beta");
    expect((await screen.findByRole("link", { name: "Version 0.6.0 is available, release notes" })).getAttribute("href")).toBe(url);
  });

  it("opens the account pages from the user menu", async () => {
    mockApi(acme(["errors.overview.view"]));
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" }); // the shell re-renders until the org has loaded
    await userEvent.click(screen.getByRole("button", { name: "Account: Ada" }));
    expect((await screen.findByRole("menuitem", { name: /Profile/ })).getAttribute("href")).toBe("/account/profile");
    expect(screen.getByRole("menuitem", { name: "Security" }).getAttribute("href")).toBe("/account/security");
    expect(screen.getByRole("menuitem", { name: "API tokens" }).getAttribute("href")).toBe("/account/tokens");
    expect(screen.getByRole("menuitem", { name: "Sign out" })).toBeTruthy();
  });

  it("makes the org overview actionable: products, their figures and projects link to the views", async () => {
    mockApi(acme(["observe.overview.view"], { web: ["errors.overview.view"], api: [] }));
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" });
    const main = within(screen.getByRole("main"));
    expect((await main.findByRole("link", { name: "Open Errors" })).getAttribute("href")).toBe("/beta/errors");
    expect(main.getByRole("link", { name: "Open Observe" }).getAttribute("href")).toBe("/beta/observe");
    expect(main.queryByRole("link", { name: "Open Uptime" })).toBeNull();
    expect((await main.findByRole("link", { name: "unresolved: 12" })).getAttribute("href")).toBe("/beta/errors/issues");
    // A project opens its overview.
    expect(main.getByRole("link", { name: "Web" }).getAttribute("href")).toBe("/beta/web");
    expect(main.getByRole("link", { name: "Api" }).getAttribute("href")).toBe("/beta/api");
    // The top bar says the org overview covers all projects; there is no product picker without a product.
    expect(screen.getByRole("button", { name: "Project: All projects" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Product:/ })).toBeNull();
    // Errors has data: the header no longer offers the setup prompt for all products.
    expect(main.queryByRole("button", { name: "Copy AI setup prompt" })).toBeNull();
  });

  it("offers the full setup prompt while no product shows data", async () => {
    mockApi({ ...acme(["errors.overview.view"]), "/api/v1/orgs/beta/errors/overview": [200, { unresolved: 0, newIssues24h: 0, events24h: 0, hourly: [], topIssues: [], setUp: false }] });
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" });
    const main = within(screen.getByRole("main"));
    expect((await main.findByRole("button", { name: "Copy AI setup prompt" })).textContent).toContain("Copy AI setup prompt");
    expect(main.getByRole("link", { name: /Connect via MCP/ })).toBeTruthy();
    expect(main.getAllByRole("button", { name: "Set up with AI" })).toHaveLength(1);
  });

  it("has a Connect page with the three ways, linked from the sidebar", async () => {
    mockApi(acme(["errors.overview.view", "uptime.overview.view"]));
    open("/beta/connect?project=web");
    expect(await screen.findByRole("heading", { name: "Connect" })).toBeTruthy();
    const main = within(screen.getByRole("main"));
    // MCP is the default way: token, then the short prompt naming org and project (after the setup status loaded).
    expect(await main.findByRole("button", { name: /Create setup token/ })).toBeTruthy();
    expect(main.getByText(/get_setup_guide with org "beta" and project "web"/)).toBeTruthy();
    await userEvent.click(main.getByRole("tab", { name: "Copy a prompt" }));
    expect(await main.findByRole("button", { name: "Copy setup prompt" })).toBeTruthy();
    await userEvent.click(main.getByRole("tab", { name: "By hand" }));
    expect(await main.findByText("Connect Errors")).toBeTruthy();
    expect(main.getByText("Connect Uptime")).toBeTruthy();
    expect(main.getAllByRole("link", { name: "Open its setup" })[0]!.getAttribute("href")).toBe("/beta/errors/connect?project=web");
    expect(screen.getByRole("link", { name: "Connect" }).getAttribute("href")).toBe("/beta/connect?project=web");
  });

  it("says first when the setup is complete, above the instructions, and lists each project's status", async () => {
    mockApi({ ...acme(["errors.overview.view", "notify.channels.view"]), "/api/v1/orgs/beta/notify/channels": [200, { channels: [{ id: "c1", name: "Ops", type: "email", enabled: true }] }] });
    open("/beta/connect");
    const main = within(await screen.findByRole("main"));
    expect(await main.findByText("Setup complete")).toBeTruthy();
    expect(main.getByRole("button", { name: /Create setup token/ })).toBeTruthy();
    await userEvent.click(main.getByRole("button", { name: "Hide setup instructions" }));
    expect(main.queryByRole("button", { name: /Create setup token/ })).toBeNull();
    await userEvent.click(main.getByRole("button", { name: "Show setup instructions" }));
    expect(main.getByRole("button", { name: /Create setup token/ })).toBeTruthy();
    // Without a project, Finish setup lists every project with its status, linking to its checklist.
    expect(await main.findAllByText("Everything set up")).toHaveLength(2);
    expect(main.getByRole("link", { name: "Web" }).getAttribute("href")).toBe("/beta/connect?project=web");
  });

  it("creates a setup token for this organization only and shows the MCP command", async () => {
    const replies = acme(["errors.overview.view"]);
    let sent: unknown = null;
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      if (input === "/api/v1/account/tokens" && init?.method === "POST") {
        sent = JSON.parse(init.body as string);
        return new Response(JSON.stringify({ secret: "pwt_new" }), { status: 201, headers: { "Content-Type": "application/json" } });
      }
      const [status, body] = replies[input.split("?")[0]!] ?? [404, { error: { code: "not_found", message: "Not found" } }];
      return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    });
    open("/beta/connect");
    await userEvent.click(await screen.findByRole("button", { name: /Create setup token/ }));
    expect(await screen.findByText(/claude mcp add --transport http pulseward .*Bearer pwt_new/)).toBeTruthy();
    expect(sent).toEqual({ name: "AI setup (beta)", org: "beta", expiresInDays: 7, scopes: SETUP_SCOPES });
  });

  it("adds the triage scopes to the setup token when the assistant should maintain the apps", async () => {
    const replies = acme(["errors.overview.view"]);
    let sent: { scopes?: string[] } = {};
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      if (input === "/api/v1/account/tokens" && init?.method === "POST") {
        sent = JSON.parse(init.body as string);
        return new Response(JSON.stringify({ secret: "pwt_new" }), { status: 201, headers: { "Content-Type": "application/json" } });
      }
      const [status, body] = replies[input.split("?")[0]!] ?? [404, { error: { code: "not_found", message: "Not found" } }];
      return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    });
    open("/beta/connect");
    const box = await screen.findByRole("checkbox", { name: "Also let the assistant maintain your apps" });
    expect(box.getAttribute("aria-checked")).toBe("false");
    await userEvent.click(box);
    await userEvent.click(screen.getByRole("button", { name: /Create setup token/ }));
    expect(await screen.findByText(/claude mcp add --transport http pulseward .*Bearer pwt_new/)).toBeTruthy();
    expect(sent.scopes).toEqual(MAINTAIN_SCOPES);
  });

  it("connects an assistant to a finished setup with an AI assistant token, not a setup token", async () => {
    const replies = acme(["errors.overview.view"]);
    let sent: unknown = null;
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      if (input === "/api/v1/account/tokens" && init?.method === "POST") {
        sent = JSON.parse(init.body as string);
        return new Response(JSON.stringify({ secret: "pwt_new" }), { status: 201, headers: { "Content-Type": "application/json" } });
      }
      const [status, body] = replies[input.split("?")[0]!] ?? [404, { error: { code: "not_found", message: "Not found" } }];
      return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    });
    open("/beta/connect?project=web");
    await userEvent.click(await screen.findByRole("tab", { name: "Already set up" }));
    expect(await screen.findByText(/Check Pulseward in the organization "beta", project "web"/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Create setup token/ })).toBeNull();
    expect(screen.queryByRole("checkbox", { name: "Also let the assistant maintain your apps" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: /Create AI assistant token/ }));
    expect(await screen.findByText(/claude mcp add --transport http pulseward .*Bearer pwt_new/)).toBeTruthy();
    expect(sent).toEqual({ name: "AI assistant (beta)", org: "beta", expiresInDays: 90, scopes: MAINTAIN_SCOPES });
  });

  it("shows a failed product figure load with Retry, not the setup", async () => {
    mockApi({ ...acme(["errors.overview.view"]), "/api/v1/orgs/beta/errors/overview": [500, { error: { code: "internal", message: "Something went wrong." } }] });
    open("/beta");
    expect(await screen.findByText("Could not load")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Start setup/ })).toBeNull();
  });

  it("treats a product with data only outside the figures' period as set up", async () => {
    mockApi({ ...acme(["errors.overview.view"]), "/api/v1/orgs/beta/errors/overview": [200, { unresolved: 0, newIssues24h: 0, events24h: 0, hourly: [], topIssues: [], setUp: true }] });
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" });
    const main = within(screen.getByRole("main"));
    expect(await main.findByRole("link", { name: "unresolved: 0" })).toBeTruthy();
    expect(main.queryByRole("link", { name: /Start setup/ })).toBeNull();
    expect(main.queryByRole("button", { name: "Copy AI setup prompt" })).toBeNull();
  });

  it("hides the setup prompt once every product shows data", async () => {
    mockApi(acme(["errors.overview.view"]));
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" });
    const main = within(screen.getByRole("main"));
    await main.findByRole("link", { name: "unresolved: 12" });
    expect(main.queryByRole("button", { name: "Copy AI setup prompt" })).toBeNull();
    expect(main.queryByRole("button", { name: "Set up with AI" })).toBeNull();
  });

  it("opens a project with its overview: only the project's products, figures filtered to it", async () => {
    mockApi(acme(["observe.overview.view"], { web: ["errors.overview.view"], api: [] }));
    open("/beta/web");
    expect(await screen.findByRole("heading", { name: "Web" })).toBeTruthy();
    const main = within(screen.getByRole("main"));
    expect((await main.findByRole("link", { name: "Open Errors" })).getAttribute("href")).toBe("/beta/errors?project=web");
    expect((await main.findByRole("link", { name: "unresolved: 12" })).getAttribute("href")).toBe("/beta/errors/issues?project=web");
    // The scope picker leads back to all projects (the org overview).
    await userEvent.click(screen.getByRole("button", { name: "Project: Web" }));
    expect((await screen.findByRole("menuitem", { name: /All projects/ })).textContent).toContain("Everything in Beta");
    cleanup();
    open("/beta/api");
    expect(await screen.findByRole("heading", { name: "Api" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Open Errors" })).toBeNull();
    expect(screen.getByRole("link", { name: "Open Observe" }).getAttribute("href")).toBe("/beta/observe?project=api");
  });

  it("hides disabled products and explains a disabled product's URL", async () => {
    // Observe is off for the org, Errors only for project web.
    const disabled = (permissions: string[]) => ({
      ...acme(["errors.overview.view", "observe.overview.view", "uptime.overview.view", ...permissions]),
      "/api/v1/orgs/beta": [200, { id: "o2", slug: "beta", name: "Beta", role: "admin", requireTwoFactor: false, disabledModules: ["observe"] }],
      "/api/v1/orgs/beta/projects": [200, { projects: [{ id: "p2", slug: "api", name: "Api" }, { id: "p1", slug: "web", name: "Web", disabledModules: ["errors"] }] }],
    }) satisfies Record<string, Reply>;
    mockApi(disabled([]));
    open("/beta");
    await screen.findByRole("heading", { name: "Beta" });
    let main = within(screen.getByRole("main"));
    // Unfiltered: Errors stays, project api has it enabled.
    expect(await main.findByRole("link", { name: "Open Errors" })).toBeTruthy();
    expect(main.queryByRole("link", { name: "Open Observe" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Observe" })).toBeNull();
    cleanup();
    open("/beta/web");
    await screen.findByRole("heading", { name: "Web" });
    main = within(screen.getByRole("main"));
    expect(await main.findByRole("link", { name: "Open Uptime" })).toBeTruthy();
    expect(main.queryByRole("link", { name: "Open Errors" })).toBeNull();
    cleanup();
    // A direct URL says so; without the settings permission it leads back to the org.
    open("/beta/observe/logs");
    expect(await screen.findByText("This product is disabled")).toBeTruthy();
    expect(within(screen.getByRole("main")).getByRole("link", { name: "Back to Beta" })).toBeTruthy();
    cleanup();
    mockApi(disabled(["tenancy.org.manage", "tenancy.projects.manage"]));
    open("/beta/observe");
    expect((await screen.findByRole("link", { name: "Open settings" })).getAttribute("href")).toBe("/beta/settings");
    cleanup();
    // A project that disables the product (switching projects) leads to its overview.
    const at = open("/beta/errors/issues?project=web");
    expect(await screen.findByRole("heading", { name: "Web" })).toBeTruthy();
    expect(at()).toBe("/beta/web");
  });

  it("explains a missing org and an org requiring two-factor authentication", async () => {
    mockApi({ ...acme([]), "/api/v1/orgs/strict": [403, { error: { code: "two_factor_required", message: "2FA" } }] });
    open("/nope");
    expect(await screen.findByText("Not found")).toBeTruthy();
    cleanup();
    open("/strict");
    expect(await screen.findByRole("link", { name: "Set up two-factor authentication" })).toBeTruthy();
  });
});

describe("quick menu", () => {
  it("opens with Ctrl+K, filters by permission and navigates with the keyboard", async () => {
    mockApi(acme(["errors.overview.view"], { web: ["errors.overview.view"], api: [] }));
    const at = open("/beta/errors?project=web");
    await screen.findByRole("button", { name: /Quick menu/ });
    await userEvent.keyboard("{Control>}k{/Control}");
    const input = await screen.findByRole("combobox", { name: "Search pages and actions" });
    const list = screen.getByRole("listbox", { name: "Results" });
    // Only what a click could reach: no project creation without tenancy.projects.manage.
    expect(within(list).queryByText("Create project")).toBeNull();
    await screen.findByText("Acme"); // the other organization, loaded on open
    await userEvent.type(input, "issues");
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(at()).toBe("/beta/errors/issues?project=web"));
    expect(screen.queryByRole("listbox", { name: "Results" })).toBeNull();
  });
  it("opens a typed IP on its entity page", async () => {
    mockApi(acme(["errors.overview.view"]));
    const at = open("/beta");
    await screen.findByRole("button", { name: "Project: All projects" }); // org loaded
    await userEvent.click(screen.getByRole("button", { name: /Quick menu/ }));
    await userEvent.type(await screen.findByRole("combobox", { name: "Search pages and actions" }), "10.0.0.1{Enter}");
    await waitFor(() => expect(at()).toBe("/beta/ip/10.0.0.1"));
  });
  it("offers setup: a product's Connect page and its AI setup prompt", async () => {
    mockApi(acme(["errors.overview.view"], { web: ["errors.overview.view"], api: [] }));
    const writeText = vi.fn(async () => {});
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    const at = open("/beta/errors?project=web");
    await screen.findByRole("button", { name: "Project: Web" }); // org loaded
    await userEvent.keyboard("{Control>}k{/Control}");
    const input = await screen.findByRole("combobox", { name: "Search pages and actions" });
    await userEvent.type(input, "copy errors prompt{Enter}");
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(expect.stringContaining("Errors")));
    await userEvent.keyboard("{Control>}k{/Control}");
    await userEvent.type(await screen.findByRole("combobox", { name: "Search pages and actions" }), "set up errors{Enter}");
    await waitFor(() => expect(at()).toBe("/beta/errors/connect?project=web"));
  });
  it("recognises a short ID of a visible project, never one the user may not see", async () => {
    mockApi(acme([], { web: ["errors.overview.view"], api: [] }));
    const at = open("/beta");
    await screen.findByRole("button", { name: "Project: All projects" }); // org loaded
    await userEvent.keyboard("{Control>}k{/Control}");
    const input = await screen.findByRole("combobox", { name: "Search pages and actions" });
    await userEvent.type(input, "api-7");
    expect(within(screen.getByRole("listbox", { name: "Results" })).queryByText("Errors Issue")).toBeNull();
    await userEvent.clear(input);
    await userEvent.type(input, "web-42");
    expect(within(screen.getByRole("listbox", { name: "Results" })).getByText("Errors Issue")).toBeTruthy();
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(at()).toBe("/beta/errors/issues/WEB-42"));
  });
});


it("leads to sign-in and back when the session ends while a page is open", async () => {
  const replies = acme(["errors.overview.view"]);
  mockApi(replies);
  const at = open("/beta/errors?project=web");
  await screen.findByRole("button", { name: "Project: Web" });
  replies["/api/v1/auth/session"] = [200, { user: null, needsSetup: false }];
  replies["/api/v1/orgs/beta/errors/issues"] = [401, { error: { code: "unauthenticated", message: "Sign in to continue." } }];
  await expect(api("/api/v1/orgs/beta/errors/issues")).rejects.toMatchObject({ status: 401 });
  await waitFor(() => expect(at()).toBe("/login?redirect=%2Fbeta%2Ferrors%3Fproject%3Dweb"));
});

it("drops a product panel's load error once a later refresh succeeds", async () => {
  const poll: (() => void)[] = [];
  const every = window.setInterval;
  vi.spyOn(window, "setInterval").mockImplementation(((fn: () => void, ms?: number, ...rest: unknown[]) => {
    if (ms === 30000) poll.push(fn);
    return every(fn, ms, ...rest);
  }) as typeof window.setInterval);
  const replies = acme(["errors.overview.view"]);
  const ok = replies["/api/v1/orgs/beta/errors/overview"]!;
  replies["/api/v1/orgs/beta/errors/overview"] = [503, { error: { code: "unavailable", message: "Database is starting" } }];
  mockApi(replies);
  open("/beta");
  expect(await screen.findByText(/Database is starting/)).toBeTruthy();
  replies["/api/v1/orgs/beta/errors/overview"] = ok;
  act(() => poll.forEach((fn) => fn()));
  await waitFor(() => expect(screen.queryByText(/Database is starting/)).toBeNull());
  vi.restoreAllMocks();
});
