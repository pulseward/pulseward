// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { uptime } from "./index";
import { monitorMarkdown } from "./ai";
import { HeartbeatBar } from "./lib";
import { filterMonitors, sections } from "./monitors";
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
  description: "",
  type: "http",
  target: "https://api.example/health",
  config: { url: "https://api.example/health", keyword: "ok" },
  headers: [{ name: "Authorization", set: true }],
  secrets: {},
  parentId: null,
  tags: [{ name: "prod", color: "#2563eb" }],
  interval: 60,
  timeout: 10,
  retries: 1,
  retryInterval: 0,
  resendEvery: 0,
  upsideDown: false,
  notifyMode: "default",
  channelIds: [],
  paused: false,
  status: "down",
  statusSince: "2026-11-22T10:00:00Z",
  inMaintenance: false,
  lastCheckAt: "2026-11-22T10:05:00Z",
  lastResponseMs: 120,
  lastMessage: 'Keyword "ok" not found in the response',
  tlsExpiresAt: null,
  tlsInfo: null,
  lastPingAt: null,
  nextCheckAt: "2026-11-22T10:06:00Z",
  createdAt: "2026-11-20T10:00:00Z",
  updatedAt: "2026-11-20T10:00:00Z",
  uptime24h: 97.5,
  days,
  beats: [
    { t: "2026-11-22T10:03:00Z", s: "up", ms: 100 },
    { t: "2026-11-22T10:04:00Z", s: "degraded", ms: 900, msg: "slow" },
    { t: "2026-11-22T10:05:00Z", s: "down", ms: null, msg: "boom" },
  ],
};
const upMonitor: Monitor = { ...monitor, id: "0195f000-0000-7000-8000-000000000002", name: "Docs", status: "up", tags: [], uptime24h: 100, lastMessage: "" };
const counts = { up: 4, down: 1, degraded: 0, pending: 0, paused: 2, maintenance: 0 };

describe("uptime", () => {
  it("filters the list by status, search and grouping, all in the URL", async () => {
    const calls = mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [monitor, upMonitor], counts } } });
    const location = open("/acme/uptime");
    expect(await screen.findByText("API health")).toBeTruthy();
    expect(screen.getByText("Docs")).toBeTruthy();
    expect(calls[0]?.url).toBe(`${API}/monitors`);
    await userEvent.click(screen.getByRole("combobox", { name: "Status" }));
    await userEvent.click(await screen.findByRole("option", { name: "Down (1)" }));
    await waitFor(() => expect(location()).toBe("/acme/uptime?status=down"));
    expect(screen.queryByText("Docs")).toBeNull();
    expect(screen.getByText("API health")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "prod" }));
    await waitFor(() => expect(location()).toContain("tag=prod"));
    expect(screen.getByText("1 of 2 monitors shown.")).toBeTruthy();
  });

  it("shows numbered setup steps while there are no monitors", async () => {
    mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [], counts: { ...counts, up: 0, down: 0, paused: 0 } } } });
    open("/acme/uptime");
    expect(await screen.findByText("Add a monitor")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Create a monitor" }).getAttribute("href")).toBe("/acme/uptime/monitors/new");
    expect(screen.getByText("Choose who gets alerted")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Alerts" })).toBeNull(); // no uptime.settings.manage
  });

  it("sends the project filter and keeps it in links", async () => {
    const calls = mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [monitor], counts } } });
    open("/acme/uptime?project=web", [], { id: "p1", slug: "web", name: "Web" });
    expect(await screen.findByText("API health")).toBeTruthy();
    expect(calls[0]?.url).toContain("project=web");
    expect(screen.getByRole("link", { name: "API health" }).getAttribute("href")).toBe(`/acme/uptime/monitors/${monitor.id}?project=web`);
    expect(screen.queryByRole("link", { name: /New monitor/ })).toBeNull(); // no manage permission
  });

  it("draws one bar per check with time, latency and message", () => {
    render(<HeartbeatBar beats={monitor.beats!} slots={5} label="API" />);
    const img = screen.getByRole("img");
    expect(img.getAttribute("aria-label")).toBe("API: last 3 checks, 1 down, 1 degraded");
    const bars = img.querySelectorAll("[data-status]");
    expect(bars).toHaveLength(3);
    expect(bars[2]?.getAttribute("title")).toContain("down");
    expect(bars[2]?.getAttribute("title")).toContain("boom");
    expect(bars[1]?.getAttribute("title")).toContain("900 ms");
    expect(img.children).toHaveLength(5); // padded to the slots
  });

  it("groups monitors by their group, keeping filtered children", () => {
    const group: Monitor = { ...upMonitor, id: "g", name: "API group", type: "group", tags: [] };
    const child = { ...monitor, parentId: "g" };
    const f = { q: "", status: [], type: "", tags: [], group: "group", sort: "status" };
    const s = sections([group, child, upMonitor], filterMonitors([group, child, upMonitor], f), f);
    expect(s.map((x) => [x.title, x.rows.map((r) => r.name)])).toEqual([
      ["API group", ["API health"]],
      ["Not in a group", ["Docs"]],
    ]);
    const down = { ...f, status: ["down"] };
    expect(sections([group, child, upMonitor], filterMonitors([group, child, upMonitor], down), down).map((x) => x.title)).toEqual(["API group"]);
  });

  it("shows only the fields of the chosen type in the form sections", async () => {
    mockApi({ "GET /api/v1/orgs/acme/notify/channels": { body: { channels: [{ id: "c1", name: "Ops Slack", type: "slack" }] } } });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    expect(await screen.findByLabelText(/URL/)).toBeTruthy();
    expect(screen.getByRole("heading", { name: "HTTP(S) options" })).toBeTruthy();
    await userEvent.click(screen.getByRole("radio", { name: /Redis/ }));
    expect(screen.queryByLabelText(/URL/)).toBeNull();
    expect(screen.getByLabelText(/Connection string/)).toBeTruthy();
    await userEvent.click(screen.getByRole("radio", { name: /^Heartbeat \/ push/ }));
    expect(screen.getByLabelText(/Grace period/)).toBeTruthy();
    expect(screen.queryByLabelText(/^Timeout/)).toBeNull();
    expect(screen.queryByRole("button", { name: /Test now/ })).toBeNull();
    await userEvent.click(screen.getByRole("radio", { name: /^Group/ }));
    expect(screen.queryByRole("heading", { name: "Advanced" })).toBeNull();
  });

  it("shows server validation next to the fields of the monitor form", async () => {
    const calls = mockApi({
      [`POST ${API}/monitors`]: { status: 422, body: { error: { code: "invalid", message: "Some fields are invalid.", fields: { "config.url": "must be a public address" } } } },
    });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    await userEvent.type(await screen.findByLabelText("Name"), "Intranet");
    await userEvent.type(screen.getByLabelText(/^URL/), "http://10.0.0.1/");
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
      footer: "Questions? support@acme.example",
      status: "partial_outage",
      groups: [{ name: "API", monitors: [{ name: "Public API", status: "down", uptime90: 99.1, certDays: 30, days: days.map((d) => ({ day: d.day, uptime: d.uptime })) }] }],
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
    expect(screen.getByText("certificate 30 days")).toBeTruthy();
    expect(screen.getByText("Questions? support@acme.example")).toBeTruthy();
  });

  it("builds Copy for AI text without header values", () => {
    const text = monitorMarkdown(monitor, undefined, [{ checkedAt: "2026-11-22T10:05:00Z", status: "down", responseMs: 120, message: "boom" }], []);
    expect(text).toContain("# Uptime monitor: API health");
    expect(text).toContain("Authorization (values withheld)");
    expect(text).toContain("| 2026-11-22T10:05:00Z | down | 120 ms | boom |");
  });
});
