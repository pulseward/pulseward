// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { uptime } from "./index";
import { changesMarkdown, incidentMarkdown, monitorMarkdown, statusPostMarkdown } from "./ai";
import { HeartbeatBar, UptimeBars } from "./lib";
import { contentChecks } from "./monitor";
import { filterMonitors, sections } from "./monitors";
import { pushEnv } from "./import";
import { MonitorsSummary, summarySections } from "./summary-view";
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

function open(path: string, permissions: string[] = ["uptime.monitors.manage", "uptime.statuspages.manage"], project: TenantContext["project"] = null, canIn?: TenantContext["canIn"]) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project,
    environment: null,
    can: (p) => permissions.includes(p),
    canIn,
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
  it("does not offer to replace a metrics token whose state failed to load", async () => {
    const P = "/api/v1/orgs/acme/projects/web/uptime";
    const calls = mockApi({ [`GET ${P}/metrics-token`]: { status: 500, body: { error: { code: "internal", message: "boom" } } }, [`POST ${P}/metrics-token`]: { status: 201, body: { secret: "pwm_new", prefix: "pwm_new" } } });
    open("/acme/uptime/alerts", ["uptime.settings.manage"], { id: "p1", slug: "web", name: "Web" });
    expect(await screen.findByText("boom")).toBeTruthy();
    expect(screen.queryByText(/No token yet/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Create token" }));
    expect(calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it("keeps a heartbeat's grace period of 0 when its name changes", async () => {
    const path = `${API}/monitors/${monitor.id}`;
    const job: Monitor = { ...monitor, type: "heartbeat", target: "", config: {}, headers: [] };
    const calls = mockApi({ [`GET ${path}`]: { body: { monitor: job } }, [`PUT ${path}`]: { body: { monitor: job } }, [`GET ${API}/monitors`]: { body: { monitors: [], counts } } });
    open(`/acme/uptime/monitors/${monitor.id}/edit`);
    await userEvent.type(await screen.findByDisplayValue("API health"), "2");
    await userEvent.click(screen.getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toMatchObject({ config: { graceSeconds: 0 } }));
  });

  it("moves between monitors with the arrow keys from anywhere on the page, x selects", async () => {
    mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [monitor, upMonitor], counts } } });
    open("/acme/uptime");
    const first = await screen.findByRole("link", { name: "API health" });
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(first);
    await userEvent.keyboard("{ArrowDown}x");
    expect(document.activeElement).toBe(screen.getByRole("link", { name: "Docs" }));
    expect(screen.getByRole("checkbox", { name: "Select Docs" }).getAttribute("aria-checked")).toBe("true");
    // Typing in the search field stays typing.
    await userEvent.type(screen.getByRole("searchbox"), "x{ArrowDown}");
    expect(document.activeElement).toBe(screen.getByRole("searchbox"));
  });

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

  it("shows example rows behind the setup while there are no monitors", async () => {
    mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [], counts: { ...counts, up: 0, down: 0, paused: 0 } } } });
    open("/acme/uptime");
    expect(await screen.findByText("No monitors yet")).toBeTruthy();
    expect(screen.getByRole("link", { name: /Start setup/ }).getAttribute("href")).toBe("/acme/uptime/connect");
    expect(screen.queryByRole("link", { name: "Website" })).toBeNull(); // the example rows are inert and hidden from assistive tech
    expect(screen.getByText("Website")).toBeTruthy();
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
    const bars = img.querySelectorAll("[title]");
    expect(bars).toHaveLength(3);
    expect(bars[2]?.getAttribute("title")).toContain("down");
    expect(bars[2]?.getAttribute("title")).toContain("boom");
    expect(bars[1]?.getAttribute("title")).toContain("900 ms");
    expect(img.children).toHaveLength(5); // padded to the slots
  });

  it("groups monitors by their group, keeping filtered children", () => {
    const group: Monitor = { ...upMonitor, id: "g", name: "API group", type: "group", tags: [] };
    const child = { ...monitor, parentId: "g" };
    const f = { q: "", status: [], type: "", tags: [], group: "group", sort: "status", tls: "" };
    const s = sections([group, child, upMonitor], filterMonitors([group, child, upMonitor], f), f);
    expect(s.map((x) => [x.title, x.rows.map((r) => r.name)])).toEqual([
      ["Not in a group", ["Docs"]],
      ["API group", ["API health"]],
    ]);
    // Unfiltered: per project, ungrouped first, then "<project> - <group>".
    const other = { ...upMonitor, id: "o", name: "Shop", project: "shop" };
    const all = [group, child, upMonitor, other];
    const names = (slug: string) => ({ web: "Web", shop: "Another" })[slug] ?? slug;
    expect(sections(all, filterMonitors(all, f), f, names).map((x) => [x.title, x.rows.map((r) => r.name)])).toEqual([
      ["Another", ["Shop"]],
      ["Web", ["Docs"]],
      ["Web - API group", ["API health"]],
    ]);
    const down = { ...f, status: ["down"] };
    expect(sections([group, child, upMonitor], filterMonitors([group, child, upMonitor], down), down).map((x) => x.title)).toEqual(["API group"]);
  });

  it("filters monitors by their TLS findings", () => {
    const notice: Monitor = { ...upMonitor, id: "n", name: "Notice", tlsFindings: [{ level: "notice", code: "weak_key", message: "weak" }] };
    const problem: Monitor = { ...upMonitor, id: "p", name: "Problem", tlsFindings: [{ level: "problem", code: "expiring", message: "soon" }] };
    const all = [upMonitor, notice, problem];
    const f = { q: "", status: [], type: "", tags: [], group: "group", sort: "status", tls: "" };
    expect(filterMonitors(all, f).map((m) => m.name)).toEqual(["Docs", "Notice", "Problem"]);
    expect(filterMonitors(all, { ...f, tls: "problems" }).map((m) => m.name)).toEqual(["Problem"]);
    expect(filterMonitors(all, { ...f, tls: "any" }).map((m) => m.name)).toEqual(["Notice", "Problem"]);
  });

  it("clears the selection when the TLS filter changes", async () => {
    const weak: Monitor = { ...monitor, tlsFindings: [{ level: "problem", code: "expiring", message: "soon" }] };
    mockApi({ [`GET ${API}/monitors`]: { body: { monitors: [weak, upMonitor], counts } } });
    open("/acme/uptime");
    await userEvent.click(await screen.findByRole("checkbox", { name: "Select Docs" }));
    await userEvent.click(screen.getByRole("combobox", { name: "TLS" }));
    await userEvent.click(await screen.findByRole("option", { name: "TLS problems (1)" }));
    await waitFor(() => expect(screen.queryByRole("link", { name: "Docs" })).toBeNull());
    await userEvent.click(screen.getByRole("combobox", { name: "TLS" }));
    await userEvent.click(await screen.findByRole("option", { name: "All TLS states" }));
    expect((await screen.findByRole("checkbox", { name: "Select Docs" })).getAttribute("aria-checked")).toBe("false");
  });

  it("names TLS findings in Copy for AI", () => {
    const m: Monitor = { ...monitor, tlsFindings: [{ level: "notice", code: "weak_key", message: "RSA 2048 is deprecated." }] };
    const text = monitorMarkdown(m, undefined, [], []);
    expect(text).toContain("TLS findings");
    expect(text).toContain("RSA 2048 is deprecated.");
    expect(monitorMarkdown(monitor, undefined, [], [])).not.toContain("TLS findings");
  });

  const pickType = async (name: RegExp) => {
    await userEvent.click(await screen.findByRole("combobox", { name: "Type" }));
    await userEvent.click(await screen.findByRole("option", { name }));
  };

  it("shows only the fields of the chosen type in the form sections", async () => {
    mockApi({ "GET /api/v1/orgs/acme/notify/channels": { body: { channels: [{ id: "c1", name: "Ops Slack", type: "slack" }] } } });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    expect(await screen.findByLabelText(/URL/)).toBeTruthy();
    expect(screen.getByRole("heading", { name: "HTTP(S) options" })).toBeTruthy();
    await pickType(/Redis/);
    expect(screen.queryByLabelText(/URL/)).toBeNull();
    expect(screen.getByLabelText(/Connection string/)).toBeTruthy();
    await pickType(/^Heartbeat \/ push/);
    expect(screen.getByLabelText(/Grace period/)).toBeTruthy();
    expect(screen.queryByLabelText(/^Timeout/)).toBeNull();
    expect(screen.queryByRole("button", { name: /Test now/ })).toBeNull();
    await pickType(/^Group/);
    expect(screen.queryByRole("heading", { name: "Advanced" })).toBeNull();
  });

  it("debounces the heartbeat cron preview while typing", async () => {
    const calls = mockApi({ [`GET ${API}/cron/next`]: { body: { next: ["2026-12-01T03:05:00Z"] } } });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    await pickType(/^Heartbeat \/ push/);
    await userEvent.click(screen.getByText("Cron schedule"));
    await userEvent.click(await screen.findByRole("combobox", { name: "Repeat" }));
    await userEvent.click(await screen.findByRole("option", { name: "Cron expression" }));
    const preview = () => calls.filter((c) => c.url.includes("/cron/next")).map((c) => new URL(c.url, "http://x").searchParams.get("cron"));
    await waitFor(() => expect(preview()).toEqual(["0 3 * * *"])); // the form's default
    const input = await screen.findByLabelText(/^Cron expression/);
    await userEvent.clear(input);
    await userEvent.type(input, "*/5 * * * *");
    await waitFor(() => expect(preview()).toEqual(["0 3 * * *", "*/5 * * * *"])); // one request after typing, none per keystroke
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

  it("returns to the monitor list after creating a monitor", async () => {
    mockApi({ [`POST ${API}/monitors`]: { body: { monitor } }, [`GET ${API}/monitors`]: { body: { monitors: [monitor] } } });
    const location = open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    await userEvent.type(await screen.findByLabelText("Name"), "Site");
    await userEvent.type(screen.getByLabelText(/^URL/), "https://example.com/");
    await userEvent.click(screen.getByRole("button", { name: "Create monitor" }));
    await waitFor(() => expect(location().split("?")[0]).toBe("/acme/uptime"));
  });

  it("creates a group from the Group select and puts the monitor in it", async () => {
    const group: Monitor = { ...monitor, id: "0195f000-0000-7000-8000-0000000000aa", name: "Backend", type: "group" };
    const calls = mockApi({ [`POST ${API}/monitors`]: { body: { monitor: group } }, [`GET ${API}/monitors`]: { body: { monitors: [] } } });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    await userEvent.click(await screen.findByRole("button", { name: /^Details/ }));
    await userEvent.click(await screen.findByRole("combobox", { name: "Group" }));
    await userEvent.click(await screen.findByRole("option", { name: "+ Add new group" }));
    await userEvent.type(await screen.findByLabelText("Name", { selector: "#new-group input" }), "Backend");
    await userEvent.click(screen.getByRole("button", { name: "Create group" }));
    await waitFor(() => expect(screen.getByRole("combobox", { name: "Group" }).textContent).toContain("Backend"));
    expect(calls.find((c) => c.method === "POST")?.body).toMatchObject({ project: "web", name: "Backend", type: "group" });
  });

  it("keeps optional settings collapsed and opens the section of a server field error", async () => {
    mockApi({ [`POST ${API}/monitors`]: { status: 422, body: { error: { code: "invalid", message: "Some fields are invalid.", fields: { interval: "must be between 20 and 86400 seconds" } } } } });
    open("/acme/uptime/monitors/new", ["uptime.monitors.manage"], { id: "p1", slug: "web", name: "Web" });
    await pickType(/^Content change/);
    expect(screen.getByLabelText(/^Ignore/)).toBeTruthy();
    expect(screen.queryByLabelText(/^Keyword/)).toBeNull();
    expect(screen.queryByLabelText(/^Interval/)).toBeNull();
    await userEvent.type(screen.getByLabelText("Name"), "Pricing");
    await userEvent.type(screen.getByLabelText(/^URL/), "https://example.com/pricing");
    await userEvent.click(screen.getByRole("button", { name: "Create monitor" }));
    expect(await screen.findByText("must be between 20 and 86400 seconds")).toBeTruthy();
    expect(screen.getByLabelText(/^Interval/)).toBeTruthy();
  });

  it("shows each monitor on the overview, and squares with the problems named when there are many", async () => {
    const many = Array.from({ length: 8 }, (_, i): Monitor => ({ ...monitor, id: `m${i}`, name: `Site ${i}`, status: i === 5 ? "down" : "up", beats: [] }));
    const show = (list: Monitor[]) => {
      mockApi({ [`GET ${API}/monitors`]: { body: { monitors: list } } });
      const router = createMemoryRouter([{ path: "*", element: <MonitorsSummary org="acme" project={null} /> }]);
      render(<RouterProvider router={router} />);
    };
    show(many.slice(0, 2));
    expect(await screen.findByRole("link", { name: "Site 0" })).toBeTruthy();
    expect(screen.getByRole("img", { name: /Site 1: last 0 checks/ })).toBeTruthy();
    cleanup();
    show(many);
    expect(await screen.findByRole("list", { name: "web: monitors by status" })).toBeTruthy();
    expect(screen.getAllByRole("link", { name: /^Site \d: / })[0]!.getAttribute("aria-label")).toBe("Site 5: down"); // problems first
    expect(screen.getByRole("link", { name: "Site 5" }).getAttribute("href")).toBe("/acme/uptime/monitors/m5?project=web");
  });

  it("splits the overview's monitors into project and project - group sections", () => {
    const group: Monitor = { ...monitor, id: "g", name: "Edge", type: "group" };
    const m = (id: string, project: string, parentId: string | null): Monitor => ({ ...monitor, id, name: id, project, parentId });
    const all = [group, m("b", "web", "g"), m("a", "web", null), m("c", "api", null)];
    const names = (slug: string) => ({ web: "My project", api: "Another" })[slug] ?? slug;
    expect(summarySections(all, false, names).map((s) => [s.title, s.rows.map((r) => r.id)])).toEqual([
      ["Another", ["c"]],
      ["My project", ["a"]],
      ["My project - Edge", ["b"]],
    ]);
    expect(summarySections(all.slice(0, 3), true, names).map((s) => s.title)).toEqual(["", "Edge"]);
  });

  it("refreshes the incidents with the monitor, and shows a group's load error", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const replies: Record<string, Reply> = {
      [`GET ${API}/monitors/${monitor.id}`]: { body: { monitor: { ...monitor, type: "group" }, stats: null } },
      [`GET ${API}/monitors`]: { status: 503, body: { error: { code: "unavailable", message: "Service unavailable" } } },
      [`GET ${API}/incidents`]: { body: { incidents: [], nextCursor: null } },
    };
    const calls = mockApi(replies);
    open(`/acme/uptime/monitors/${monitor.id}`);
    expect(await screen.findByText("Could not load the monitors")).toBeTruthy();
    expect(screen.queryByText(/No monitors yet/)).toBeNull();
    const asked = () => calls.filter((c) => c.url.startsWith(`${API}/incidents`)).length;
    const before = asked();
    await vi.advanceTimersByTimeAsync(16_000);
    await waitFor(() => expect(asked()).toBeGreaterThan(before));
    vi.useRealTimers();
  });

  it("offers monitor actions only where the monitor's project allows them", async () => {
    mockApi({ [`GET ${API}/monitors/${monitor.id}`]: { body: { monitor, stats: null } } });
    // Held in project "api" only: the unfiltered view's can() says yes, the monitor of "web" says no.
    open(`/acme/uptime/monitors/${monitor.id}`, ["uptime.monitors.manage"], null, (project, p) => project === "api" && p === "uptime.monitors.manage");
    expect(await screen.findByRole("heading", { name: "API health" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Edit/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Delete/ })).toBeNull();
  });

  it("acknowledges an open incident, and the inbox leaves acknowledged incidents out", async () => {
    const id = "0195f000-0000-7000-8000-0000000000a1";
    const incident = {
      id,
      shortId: "WEB-INC-1",
      project: "web",
      monitorId: monitor.id,
      monitorName: "API health",
      monitorType: "http" as const,
      kind: "down" as const,
      cause: "HTTP 503",
      startedAt: "2026-11-27T10:00:00Z",
      resolvedAt: null as string | null,
      durationSeconds: 60,
      assignee: null,
      acknowledgedAt: null as string | null,
      acknowledgedBy: null as { id: string; name: string } | null,
    };
    const acked = { ...incident, acknowledgedAt: "2026-11-27T10:02:00Z", acknowledgedBy: { id: "u1", name: "Ada" } };
    const calls = mockApi({
      [`GET ${API}/incidents/WEB-INC-1`]: { body: { incident, timeline: [] } },
      [`PATCH ${API}/incidents/${id}`]: { body: { incident: acked } },
      [`GET ${API}/incidents`]: { body: { incidents: [], open: 0, nextCursor: null } },
    });
    open("/acme/uptime/incidents/WEB-INC-1", ["uptime.monitors.view", "uptime.incidents.manage"], null, () => true); // loads by short ID, PATCHes the UUID
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ acknowledged: true }));
    expect(incidentMarkdown(acked, [])).toContain("by Ada (reminders stopped)");
    const closed = incidentMarkdown({ ...acked, resolvedAt: "2026-11-27T11:00:00Z" }, []);
    expect(closed).toContain("by Ada");
    expect(closed).not.toContain("reminders stopped");
    // A multi-line cause (a job's log tail) keeps its lines in a code block instead of a flattened list item.
    const cause = "restic backup failed - FAILED jobs: db\nFatal: unable to save snapshot";
    const multi = incidentMarkdown({ ...incident, cause }, [{ time: incident.startedAt, type: "started", title: "Monitor down", status: "down", message: cause }]);
    expect(multi).toContain("```\n" + cause + "\n```");
    expect(multi).toContain("**Cause**: see below");
    expect(multi).toContain("| the cause above |");

    await uptime.inbox!("acme", new AbortController().signal, { mine: false });
    expect(calls.some((c) => c.url.includes("/incidents?") && c.url.includes("ack=false") && c.url.includes("status=open"))).toBe(true);
  });

  it("offers no assignment on a resolved incident", async () => {
    const id = "0190a000-0000-7000-8000-0000000000aa";
    const incident = { id, project: "web", monitorId: monitor.id, monitorName: "API health", monitorType: "http", kind: "down", cause: "HTTP 503",
      startedAt: "2026-11-27T10:00:00Z", resolvedAt: "2026-11-27T11:00:00Z", durationSeconds: 3600, assignee: { id: "u1", name: "Ada" }, acknowledgedAt: null, acknowledgedBy: null };
    mockApi({ [`GET ${API}/incidents/${id}`]: { body: { incident, timeline: [] } } });
    open(`/acme/uptime/incidents/${id}`, ["uptime.monitors.view", "uptime.incidents.manage"], null, () => true);
    expect(await screen.findByRole("heading", { name: "API health down" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Assign to me" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Unassign" })).toBeNull();
  });

  it("tells a failed load from a missing monitor", async () => {
    mockApi({ [`GET ${API}/monitors/${monitor.id}`]: { status: 500, body: { error: { code: "internal", message: "Internal error" } } } });
    open(`/acme/uptime/monitors/${monitor.id}`);
    expect(await screen.findByText("Could not load the monitor")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.queryByText("Monitor not found")).toBeNull();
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
      subscribe: true,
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
    expect(screen.getByRole("button", { name: "Subscribe" })).toBeTruthy();
    expect(screen.getByText("Atom feed of incidents")).toBeTruthy();
  });

  it("picks a day of the uptime bars by keyboard", async () => {
    render(<UptimeBars days={[{ day: "2026-10-01", uptime: 100 }, { day: "2026-10-02", uptime: null }]} label="API" />);
    screen.getByRole("slider").focus();
    await userEvent.keyboard("{ArrowLeft}");
    expect(screen.getByText("2026-10-02: no data")).toBeTruthy();
    await userEvent.keyboard("{ArrowLeft}");
    expect(screen.getByText("2026-10-01: 100.00%")).toBeTruthy();
  });

  it("says not found on a public page only for a 404", async () => {
    mockApi({
      "GET /api/v1/uptime/public/status-pages/acme": { status: 503, body: { error: { code: "unavailable", message: "Service unavailable" } } },
      "GET /api/v1/uptime/public/status-pages/acme/history": { status: 503, body: { error: { code: "unavailable", message: "Service unavailable" } } },
    });
    open("/status/acme");
    expect(await screen.findByText(/Could not load this status page, retrying/)).toBeTruthy();
    expect(screen.queryByText("Status page not found")).toBeNull();
    cleanup();
    open("/status/acme/history");
    expect(await screen.findByText("Could not load the incident history")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    cleanup();
    open("/status/gone");
    expect(await screen.findByText("Status page not found")).toBeTruthy();
  });

  it("serves only the status page at / on a custom domain, with subscription links", async () => {
    const meta = document.createElement("meta");
    meta.name = "pulseward-page";
    meta.content = "/status/acme";
    document.head.append(meta);
    vi.resetModules();
    const { routes } = await import("@/app");
    meta.remove();
    const page: PublicPage = { title: "Acme status", description: "", logoUrl: "", footer: "", status: "operational", groups: [], posts: [], maintenance: [], subscribe: false, generatedAt: "2026-11-22T10:06:00Z" };
    const old = { id: "o", title: "Old outage", impact: "major", createdAt: "2026-01-02T10:00:00Z", resolvedAt: "2026-01-02T12:00:00Z", updates: [{ status: "resolved", body: "Fixed long ago.", createdAt: "2026-01-02T12:00:00Z" }] };
    const calls = mockApi({
      "GET /api/v1/uptime/public/status-pages/acme": { body: page },
      "POST /api/v1/uptime/public/status-subscriptions/confirm": { body: { title: "Acme status" } },
      "GET /api/v1/uptime/public/status-pages/acme/history": { body: { title: "Acme status", logoUrl: "", posts: [old], nextCursor: "c1" } },
    });
    const router = createMemoryRouter(routes, { initialEntries: ["/login"] });
    render(
      <ToastProvider>
        <RouterProvider router={router} />
      </ToastProvider>,
    );
    expect(await screen.findByText("All systems operational")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/");
    await router.navigate("/?confirm=tok");
    expect(await screen.findByText(/Subscription confirmed/)).toBeTruthy();
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({ token: "tok" });
    // The incident history keeps its pretty URL on the domain.
    await userEvent.click(screen.getByRole("link", { name: "Past incidents" }));
    expect(await screen.findByText("Fixed long ago.")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/history");
    expect(screen.getByRole("button", { name: "Show older incidents" })).toBeTruthy();
    await userEvent.click(screen.getByRole("link", { name: "Back to the current status" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/"));
  });

  it("shows a keyword check with its last outcome", () => {
    expect(contentChecks(monitor)).toEqual([{ label: 'Keyword "ok" not found', tone: "danger" }]);
    expect(contentChecks(upMonitor)).toEqual([{ label: 'Keyword "ok" found', tone: "ok" }]);
    expect(contentChecks({ ...upMonitor, config: { keyword: "error", keywordAbsent: true } })).toEqual([{ label: 'Keyword "error" not found', tone: "ok" }]);
    // Down for another reason: the body was never checked.
    expect(contentChecks({ ...monitor, lastMessage: "HTTP 500 (expected 200-299)" })).toEqual([{ label: 'Keyword "ok" expected', tone: "neutral" }]);
    expect(contentChecks({ ...upMonitor, config: { jsonPath: "status", jsonExpected: "ok" } })).toEqual([{ label: 'JSON status == "ok" ok', tone: "ok" }]);
    expect(contentChecks({ ...upMonitor, config: {} })).toEqual([]);
  });

  it("builds Copy for AI text without header values", () => {
    const text = monitorMarkdown(monitor, undefined, [{ checkedAt: "2026-11-22T10:05:00Z", status: "down", responseMs: 120, message: "boom" }], []);
    expect(text).toContain("# Uptime monitor: API health");
    expect(text).toContain("Authorization (values withheld)");
    expect(text).toContain("| 2026-11-22T10:05:00Z | down | 120 ms | boom |");
  });

  it("names the JSON operator and a heartbeat's pings in Copy for AI", () => {
    const json = { ...monitor, config: { ...monitor.config, jsonPath: "count", jsonOp: ">=", jsonExpected: "3" } };
    expect(monitorMarkdown(json, undefined, [], [])).toContain('count >= "3"');
    const hb = { ...monitor, type: "heartbeat" as const };
    const ping = { receivedAt: "2026-11-22T10:00:00Z", kind: "fail" as const, exitCode: 2, durationMs: 1500, message: "disk full", body: "", method: "POST" };
    expect(monitorMarkdown(hb, undefined, [], [], [ping])).toContain("| 2026-11-22T10:00:00Z | fail | 2 | 1,500 ms | disk full |");
  });

  it("lists imported heartbeats' push URLs as .env lines", () => {
    const env = pushEnv(
      [
        { id: "a", name: "Nightly backup", type: "heartbeat", paused: false, pushPath: "/api/v1/uptime/heartbeat/t1", pushUrl: "https://pw.example/api/v1/uptime/heartbeat/t1" },
        { id: "b", name: "db", type: "heartbeat", paused: false, pushPath: "/api/v1/uptime/heartbeat/t2" },
        { id: "c", name: "site", type: "http", paused: false },
      ],
      "https://here.example",
    );
    expect(env).toBe("PULSEWARD_HEARTBEAT_NIGHTLY_BACKUP=https://pw.example/api/v1/uptime/heartbeat/t1\nPULSEWARD_HEARTBEAT_DB=https://here.example/api/v1/uptime/heartbeat/t2");
  });

  it("builds the content changes text with the diffs", () => {
    const text = changesMarkdown({ name: "Pricing", project: "web", target: "https://example.com/pricing" }, [
      { id: "c1", detectedAt: "2026-11-27T10:00:00Z", added: 1, removed: 1, diff: "-old price\n+new price", sizeBytes: 100 },
    ]);
    expect(text).toContain("- **URL**: https://example.com/pricing");
    expect(text).toContain("## 2026-11-27T10:00:00Z: 1 added, 1 removed");
    expect(text).toContain("-old price\n+new price");
  });

  it("drafts a status post from the page's open incidents only, by display name", () => {
    const page = { title: "Acme status", monitors: [{ monitorId: "m1", displayName: "Website", group: "" }] };
    const incident = { id: "i1", shortId: "WEB-INC-1", project: "web", monitorId: "m1", monitorName: "web-prod-01 http", monitorType: "http" as const, kind: "down" as const, cause: "dial tcp 10.0.0.5:443: refused", startedAt: "2026-11-27T10:00:00Z", resolvedAt: null, durationSeconds: 60, assignee: null, acknowledgedAt: null, acknowledgedBy: null };
    const text = statusPostMarkdown(page, [incident, { ...incident, id: "i2", monitorId: "other" }, { ...incident, id: "i3", resolvedAt: "2026-11-27T10:05:00Z" }], []);
    expect(text).toContain("| Website | down | 2026-11-27T10:00:00Z |");
    expect(text).not.toContain("web-prod-01");
    expect(text.match(/\| Website \| down/g)).toHaveLength(1);
  });
});

it("opens an incident's short ID from the quick menu, only in visible projects", () => {
  expect(uptime.lookup!("my-app-inc-7", ["my-app"])).toEqual([{ label: "MY-APP-INC-7", hint: "Incident", path: "incidents/MY-APP-INC-7" }]);
  expect(uptime.lookup!("WEB-INC-7", ["api"])).toEqual([]);
  expect(uptime.lookup!("WEB-SEC-7", ["web"])).toEqual([]);
});
