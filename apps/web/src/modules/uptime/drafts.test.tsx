// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { uptime } from "./index";
import { fromCron, toCron } from "./maintenance";
import type { PublicPage } from "./types";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/uptime";
const web = { id: "p1", slug: "web", name: "Web" };
const shop = { id: "p2", slug: "shop", name: "Shop" };

/** Answers from `replies`, read per request, so a test can change them; records writes. */
function mockApi(replies: Record<string, unknown>) {
  const writes: { url: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    if (method !== "GET") writes.push({ url, body: JSON.parse(String(init?.body ?? "{}")) });
    const body = replies[`${method} ${url.split("?")[0]}`];
    return body === undefined
      ? new Response(JSON.stringify({ error: { code: "unavailable", message: "Service unavailable" } }), { status: 503 })
      : new Response(JSON.stringify(body), { status: 200 });
  });
  return writes;
}

function open(path: string, projects = [web]) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project: projects.length === 1 ? web : null,
    projects,
    environment: null,
    can: () => true,
    canIn: () => true,
    refresh: () => {},
  };
  const router = createMemoryRouter([{ path: "/:org/uptime", children: uptime.routes }, ...(uptime.publicRoutes ?? [])], { initialEntries: [path] });
  render(
    <ToastProvider>
      <TenantCtx.Provider value={tenant}>
        <RouterProvider router={router} />
      </TenantCtx.Provider>
    </ToastProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("maintenance windows", () => {
  it("keeps schedules the simple fields cannot hold as cron", () => {
    for (const c of ["*/30 * * * *", "0 */6 * * *", "0 2,14 * * *", "0 */6 * * 1", "0 */6 1 * *"]) {
      const f = fromCron(c);
      expect(f.repeat).toBe("cron");
      expect(toCron(f.repeat, f.time, f.days, f.dom, c)).toBe(c);
    }
    expect(fromCron("30 4 * * *")).toMatchObject({ repeat: "daily", time: "04:30" });
    expect(fromCron("0 2 * * 1,3")).toMatchObject({ repeat: "weekly", days: ["1", "3"] });
    expect(fromCron("0 2 15 * *")).toMatchObject({ repeat: "monthly", dom: "15" });
  });

  it("creates a recurring window without an end nobody entered", async () => {
    const writes = mockApi({ [`GET ${API}/maintenance`]: { windows: [] }, [`GET ${API}/monitors`]: { monitors: [] }, [`POST ${API}/maintenance`]: {} });
    open("/acme/uptime/maintenance?window=new");
    await userEvent.type(await screen.findByLabelText(/^Title/), "Nightly");
    await userEvent.click(screen.getByText("Recurring"));
    await userEvent.click(screen.getByRole("button", { name: "Save window" }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]!.body).toMatchObject({ mode: "recurring", endsAt: null });
  });
});

describe("status pages", () => {
  const page = {
    id: "0195f000-0000-7000-8000-0000000000c1", project: "web", slug: "acme", title: "Acme status", description: "", logoUrl: "", footer: "",
    showCertExpiry: false, published: false, domain: "", subscriptions: false, monitors: [], updatedAt: "2026-11-22T10:00:00Z", createdAt: "2026-11-22T10:00:00Z",
  };

  it("keeps a post being written when the page is saved", async () => {
    const path = `${API}/status-pages/${page.id}`;
    const replies: Record<string, unknown> = {
      [`GET ${path}`]: { page, mailEnabled: false },
      [`GET ${path}/posts`]: { posts: [], nextCursor: null },
      [`GET ${API}/monitors`]: { monitors: [] },
    };
    const saved = { ...page, title: "Renamed", updatedAt: "2026-11-22T11:00:00Z" };
    replies[`PUT ${path}`] = { page: saved };
    const writes = mockApi(replies);
    open(`/acme/uptime/status-pages/${page.id}`);
    const [, post] = await screen.findAllByLabelText(/^Title/);
    await userEvent.type(post!, "Database outage");
    replies[`GET ${path}`] = { page: saved, mailEnabled: false };
    await userEvent.click(screen.getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(await screen.findByRole("heading", { name: "Renamed" })).toBeTruthy();
    expect(screen.getByDisplayValue("Database outage")).toBeTruthy();
  });

  it("asks for the password of a private page, then shows it without the feed", async () => {
    const shown: PublicPage = { title: "Acme status", description: "", logoUrl: "", footer: "", private: true, status: "operational", groups: [], posts: [], maintenance: [], subscribe: false, generatedAt: "2026-11-22T10:06:00Z" };
    const path = "/api/v1/uptime/public/status-pages/acme";
    let unlocked = false;
    const sent: string[] = [];
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
      const reply = (status: number, body?: unknown) => Promise.resolve(new Response(body ? JSON.stringify(body) : null, { status, headers: { "Content-Type": "application/json" } }));
      if (String(input) === `${path}/unlock`) {
        sent.push(String(init?.body));
        unlocked = String(init?.body).includes("correct horse");
        return unlocked ? reply(204) : reply(422, { error: { code: "invalid", message: "Invalid", fields: { password: "is not correct" } } });
      }
      return unlocked ? reply(200, shown) : reply(403, { error: { code: "password_required", message: "This status page needs a password." } });
    });
    open("/status/acme");
    await userEvent.type(await screen.findByLabelText("Password"), "wrong");
    await userEvent.click(screen.getByRole("button", { name: "Show page" }));
    expect(await screen.findByText(/is not correct/i)).toBeTruthy();
    await userEvent.clear(screen.getByLabelText("Password"));
    await userEvent.type(screen.getByLabelText("Password"), "correct horse{Enter}");
    expect(await screen.findByRole("heading", { name: "Acme status" })).toBeTruthy();
    expect(screen.queryByText("Atom feed of incidents")).toBeNull();
    expect(sent).toHaveLength(2);
  });

  it("sends visitors of a members page to sign in and back", async () => {
    vi.stubGlobal("fetch", () => Promise.resolve(new Response(JSON.stringify({ error: { code: "sign_in_required", message: "This status page is for members only. Sign in to see it." } }), { status: 403 })));
    open("/status/acme");
    expect((await screen.findByRole("link", { name: "Sign in" })).getAttribute("href")).toBe("/login?redirect=%2Fstatus%2Facme");
  });

  it("saves who can see a page, and turns email updates off for members", async () => {
    const path = `${API}/status-pages/${page.id}`;
    const writes = mockApi({
      [`GET ${path}`]: { page: { ...page, access: "password", subscriptions: true }, mailEnabled: true },
      [`GET ${path}/posts`]: { posts: [], nextCursor: null },
      [`GET ${path}/subscribers`]: { subscribers: [] },
      [`GET ${API}/monitors`]: { monitors: [] },
      [`PUT ${path}`]: { page },
    });
    open(`/acme/uptime/status-pages/${page.id}`);
    await userEvent.type(await screen.findByLabelText(/^Page password/), "another horse");
    await userEvent.click(screen.getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(JSON.stringify(writes[0])).toContain("another horse");
    await userEvent.click(screen.getByRole("combobox", { name: /Who can see it/ }));
    await userEvent.click(await screen.findByRole("option", { name: "Members only" }));
    expect(screen.queryByLabelText(/^Page password/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(writes).toHaveLength(2));
    expect(JSON.stringify(writes[1])).toMatch(/members/);
    expect(JSON.stringify(writes[1])).not.toContain("another horse");
  });

  it("warns that existing subscribers keep their emails when a public page gets a password", async () => {
    const path = `${API}/status-pages/${page.id}`;
    mockApi({
      [`GET ${path}`]: { page: { ...page, access: "public", subscriptions: true, subscribers: 3 }, mailEnabled: true },
      [`GET ${path}/posts`]: { posts: [], nextCursor: null },
      [`GET ${path}/subscribers`]: { subscribers: [] },
      [`GET ${API}/monitors`]: { monitors: [] },
    });
    open(`/acme/uptime/status-pages/${page.id}`);
    await userEvent.click(await screen.findByRole("combobox", { name: /Who can see it/ }));
    await userEvent.click(await screen.findByRole("option", { name: "Visitors with the password" }));
    expect(await screen.findByText("3 people keep getting this page's emails")).toBeTruthy();
  });

  it("says when the public page could not be refreshed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const shown: PublicPage = { title: "Acme status", description: "", logoUrl: "", footer: "", status: "operational", groups: [], posts: [], maintenance: [], subscribe: false, generatedAt: "2026-11-22T10:06:00Z" };
    const replies: Record<string, unknown> = { "GET /api/v1/uptime/public/status-pages/acme": shown };
    mockApi(replies);
    open("/status/acme");
    await screen.findByRole("heading", { name: "Acme status" });
    expect(screen.queryByText(/Could not refresh/)).toBeNull();
    delete replies["GET /api/v1/uptime/public/status-pages/acme"];
    await act(() => vi.advanceTimersByTimeAsync(61_000));
    expect(await screen.findByText(/Could not refresh/)).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Acme status" })).toBeTruthy();
  });
});

it("drops the picked monitors when the project of a new window changes", async () => {
  const m = (id: string, project: string, name: string) => ({ id, project, name, type: "http", target: "", tags: [], parentId: null, config: {}, status: "up" });
  const writes = mockApi({ [`GET ${API}/maintenance`]: { windows: [] }, [`GET ${API}/monitors`]: { monitors: [m("m1", "web", "Web API"), m("m2", "shop", "Shop API")] }, [`POST ${API}/maintenance`]: {} });
  open("/acme/uptime/maintenance?window=new", [web, shop]);
  await userEvent.type(await screen.findByLabelText(/^Title/), "Nightly");
  const user = userEvent.setup({ pointerEventsCheck: 0 }); // the select's list inside a modal drawer, without layout
  const pick = async (field: string, name: string) => {
    await user.click(screen.getByRole("combobox", { name: field }));
    await user.click(await screen.findByRole("option", { name, hidden: true }));
  };
  await pick("Project", "Web");
  await pick("Monitors", "Web API");
  await user.keyboard("{Escape}");
  await pick("Project", "Web"); // the same project again changes nothing
  expect(screen.getAllByText("Web API").length).toBeGreaterThan(0);
  await pick("Project", "Shop");
  await userEvent.click(screen.getByRole("button", { name: "Save window" }));
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]!.body).toMatchObject({ project: "shop", monitorIds: [] });
});
