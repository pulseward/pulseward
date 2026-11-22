// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { routes } from "@/app";
import { lastOrgKey, lastProjectKey } from "./routing";

const user = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: false, twoFactorEnabled: false };
type Reply = [number, unknown];

/** Answers fetch from a map of path (without query) to [status, body]. */
function mockApi(replies: Record<string, Reply>) {
  vi.stubGlobal("fetch", async (input: string) => {
    const [status, body] = replies[input.split("?")[0]!] ?? [404, { error: { code: "not_found", message: "Not found" } }];
    return new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
}

function acme(permissions: string[]): Record<string, Reply> {
  return {
    "/api/v1/auth/session": [200, { user, needsSetup: false }],
    "/api/v1/orgs": [200, { orgs: [{ id: "o1", slug: "acme", name: "Acme", role: "viewer" }, { id: "o2", slug: "beta", name: "Beta", role: "viewer" }] }],
    "/api/v1/orgs/beta": [200, { id: "o2", slug: "beta", name: "Beta", role: "viewer", requireTwoFactor: false }],
    "/api/v1/orgs/beta/projects": [200, { projects: [{ id: "p1", slug: "web", name: "Web" }] }],
    "/api/v1/orgs/beta/access": [200, { role: "viewer", permissions }],
    "/api/v1/orgs/beta/projects/web/environments": [200, { environments: [{ id: "e1", slug: "prod", name: "Production" }] }],
    "/api/v1/orgs/beta/projects/web/observe/overview": [200, { module: "observe", project: "web", environment: "prod" }],
  };
}

function open(path: string) {
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  render(<RouterProvider router={router} />);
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
  it("opens the last org and project, then the first product the user can see", async () => {
    localStorage.setItem(lastOrgKey, "beta");
    localStorage.setItem(lastProjectKey("beta"), "web");
    mockApi(acme(["observe.overview.view", "uptime.overview.view"]));
    const at = open("/");
    await waitFor(() => expect(at()).toBe("/beta/web/observe"));
  });

  it("shows only permitted products and keeps the environment across product switches", async () => {
    mockApi(acme(["observe.overview.view", "uptime.overview.view"]));
    const at = open("/beta/web/observe?env=prod");
    // The top bar names the product; its picker lists only permitted products.
    const picker = await screen.findByRole("button", { name: "Product: Observe" });
    expect(screen.getByRole("link", { name: "Logs" }).getAttribute("href")).toBe("/beta/web/observe/logs?env=prod");
    // The module round trip: the overview page shows its API response.
    expect(await screen.findByText("Production")).toBeTruthy();

    await userEvent.click(picker);
    expect(screen.queryByRole("menuitem", { name: /Errors/ })).toBeNull();
    await userEvent.click(await screen.findByRole("menuitem", { name: /Uptime/ }));
    await waitFor(() => expect(at()).toBe("/beta/web/uptime?env=prod"));
    // The module's pages load lazily, so its nav may render a tick after the URL changed.
    await waitFor(() => expect(screen.getByRole("link", { name: "Monitors" }).getAttribute("aria-current")).toBe("page"));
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
