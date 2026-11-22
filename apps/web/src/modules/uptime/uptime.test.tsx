// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { uptime } from "./index";
import { monitorMarkdown } from "./ai";
import type { Monitor, PublicPage } from "./types";

configure({ asyncUtilTimeout: 5000 });

type Call = { method: string; url: string; body?: unknown };
type Reply = { status?: number; body: unknown };

function mockApi(replies: Record<string, Reply>) {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ method, url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const r = replies[`${method} ${url.split("?")[0]}`];
    if (!r) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    if (r.status === 204) return new Response(null, { status: 204 });
    return new Response(JSON.stringify(r.body), { status: r.status ?? 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function open(path: string, permissions: string[] = ["uptime.monitors.manage", "uptime.statuspages.manage"], project: TenantContext["project"] = null) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project,
    environment: null,
    can: (p) => permissions.includes(p),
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
  return () => router.state.location.pathname + router.state.location.search;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const API = "/api/v1/orgs/acme/uptime";
const days = Array.from({ length: 30 }, (_, i) => ({ day: `2026-10-${String(i + 1).padStart(2, "0")}`, up: 10, down: 0, degraded: 0, uptime: 100 }));
const monitor: Monitor = {
  id: "0195f000-0000-7000-8000-000000000001",
  project: "web",
  name: "API health",
  type: "http",
  target: "https://api.example/health",
  config: { url: "https://api.example/health", keyword: "ok" },
  headers: [{ name: "Authorization", set: true }],
  interval: 60,
  timeout: 10,
  retries: 1,
  paused: false,
  status: "down",
  statusSince: "2026-11-22T10:00:00Z",
  inMaintenance: false,
  lastCheckAt: "2026-11-22T10:05:00Z",
  lastResponseMs: 120,
  lastMessage: 'Keyword "ok" not found in the response',
  tlsExpiresAt: null,
  lastPingAt: null,
  nextCheckAt: "2026-11-22T10:06:00Z",
  createdAt: "2026-11-20T10:00:00Z",
  updatedAt: "2026-11-20T10:00:00Z",
  uptime24h: 97.5,
  days,
  spark: [100, 120, 110],
};
const counts = { up: 4, down: 1, degraded: 0, pending: 0, paused: 2, maintenance: 0 };

describe("uptime", () => {
  it("lists monitors with counts that link to the filtered list", async () => {
    const calls = mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [monitor], counts } } });
    const location = open("/acme/uptime");
    expect(await screen.findByText("API health")).toBeTruthy();
    expect(screen.getByText("97.50%")).toBeTruthy();
    expect(calls[0]?.url).toContain("kind=checks");
    await userEvent.click(screen.getByRole("link", { name: "1 down" }));
    await waitFor(() => expect(location()).toBe("/acme/uptime?status=down"));
    expect(screen.getByRole("link", { name: "2 paused" })).toBeTruthy();
  });

  it("sends the project filter and keeps it in links", async () => {
    const calls = mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [monitor], counts } } });
    open("/acme/uptime?project=web", [], { id: "p1", slug: "web", name: "Web" });
    expect(await screen.findByText("API health")).toBeTruthy();
    expect(calls[0]?.url).toContain("project=web");
    expect(screen.getByRole("link", { name: "1 down" }).getAttribute("href")).toBe("/acme/uptime?status=down&project=web");
    expect(screen.queryByRole("link", { name: /New monitor/ })).toBeNull(); // no manage permission
  });

  it("shows server validation next to the fields of the monitor form", async () => {
    const calls = mockApi({
      [`POST ${API}/monitors`]: { status: 422, body: { error: { code: "invalid", message: "Some fields are invalid.", fields: { "config.url": "must be a public address" } } } },
    });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    await userEvent.type(await screen.findByLabelText("Name"), "Intranet");
    await userEvent.type(screen.getByLabelText(/URL/), "http://10.0.0.1/");
    await userEvent.click(screen.getByRole("button", { name: "Create monitor" }));
    expect(await screen.findByText("must be a public address")).toBeTruthy();
    const body = calls.find((c) => c.method === "POST")?.body as { project: string; type: string; config: { url: string } };
    expect(body).toMatchObject({ project: "web", type: "http", config: { url: "http://10.0.0.1/" } });
  });

  it("renders a public status page without the dashboard", async () => {
    const page: PublicPage = {
      title: "Acme status",
      description: "",
      logoUrl: "",
      status: "partial_outage",
      groups: [{ name: "API", monitors: [{ name: "Public API", status: "down", uptime90: 99.1, days: days.map((d) => ({ day: d.day, uptime: d.uptime })) }] }],
      posts: [{ id: "p", title: "Errors on the API", impact: "major", createdAt: "2026-11-22T10:00:00Z", resolvedAt: null, updates: [{ status: "investigating", body: "Looking into it.", createdAt: "2026-11-22T10:00:00Z" }] }],
      maintenance: [],
      generatedAt: "2026-11-22T10:06:00Z",
    };
    mockApi({ "GET /api/v1/uptime/public/status-pages/acme": { body: page } });
    open("/status/acme");
    expect(await screen.findByText("Partial outage")).toBeTruthy();
    expect(screen.getByText("Public API")).toBeTruthy();
    expect(screen.getByText("Looking into it.")).toBeTruthy();
    expect(screen.getByText("99.10% uptime")).toBeTruthy();
  });

  it("builds Copy for AI text without header values", () => {
    const text = monitorMarkdown(monitor, undefined, [{ checkedAt: "2026-11-22T10:05:00Z", status: "down", responseMs: 120, message: "boom" }], []);
    expect(text).toContain("# Uptime monitor: API health");
    expect(text).toContain("Authorization (values withheld)");
    expect(text).toContain("| 2026-11-22T10:05:00Z | down | 120 ms | boom |");
  });
});
