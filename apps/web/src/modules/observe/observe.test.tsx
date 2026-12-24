// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { ToastProvider } from "@a31labs/rax/toast";
import { alertHistoryMarkdown, dashboardMarkdown, logMarkdown, servicesMarkdown, spanTree, traceMarkdown } from "./ai";
import { fmtDash } from "./dashboards";
import { clientFields } from "./client";
import { observe, otlpConnection } from "./index";
import { fmtDuration, severityName } from "./lib";
import { aggsFor } from "./metrics";
import { layout } from "./servicemap";
import type { DashDetail, LogRecord, MetricInfo, Span } from "./types";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/observe";

function mockApi(replies: Record<string, unknown>) {
  const calls: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    calls.push(init?.method && init.method !== "GET" ? `${init.method} ${url} ${String(init.body)}` : url);
    if (init?.method === "POST") return new Response(JSON.stringify({}), { status: 201, headers: { "Content-Type": "application/json" } });
    const body = replies[url.split("?")[0]!];
    if (body === undefined) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function open(path: string, project: TenantContext["project"] = { id: "p1", slug: "web", name: "Web" }, extra: Partial<TenantContext> = {}) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "viewer" },
    project,
    environment: "prod",
    can: (p) => p === "observe.views.manage" || p === "observe.alerts.manage" || p === "notify.channels.view",
    refresh: () => {},
    ...extra,
  };
  const router = createMemoryRouter(
    [
      { path: "/:org/:project/observe", children: observe.routes },
      { path: "/:org/observe", children: observe.routes },
    ],
    { initialEntries: [path] },
  );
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

const log: LogRecord = {
  project: "web",
  id: "1",
  timestamp: "2026-11-22T10:00:00Z",
  observedAt: "2026-11-22T10:00:00Z",
  severityNumber: 17,
  severityText: "ERROR",
  body: "payment failed",
  bodyJson: null,
  traceId: "5b8efff798038103d269b633813fc60c",
  spanId: "eee19b7ec3c1b174",
  service: "api",
  environment: "prod",
  scope: "",
  resource: { "service.name": "api" },
  attributes: { "client.address": "203.0.113.7", "http.request.method": "POST", "user_agent.original": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/131.0.0.0 Safari/537.36" },
};

const span = (id: string, parent: string, name: string, start: string, ms: number, status = 0): Span => ({
  project: "web",
  traceId: log.traceId,
  spanId: id,
  parentSpanId: parent,
  name,
  kind: parent ? 3 : 2,
  start,
  end: start,
  durationMs: ms,
  statusCode: status,
  statusMessage: status === 2 ? "boom" : "",
  service: parent ? "db" : "api",
  environment: "prod",
  scope: "",
  resource: {},
  attributes: { "http.route": "/checkout" },
  events: [],
  links: [],
});
const spans = [
  span("b", "a", "SELECT", "2026-11-22T10:00:00.010Z", 20),
  span("a", "", "POST /checkout", "2026-11-22T10:00:00.000Z", 100, 2),
  span("c", "a", "POST payments", "2026-11-22T10:00:00.040Z", 50),
];
const ctx = { project: "acme/web", from: "2026-11-22T09:00:00Z", to: "2026-11-22T10:00:00Z", environment: "prod" };

describe("helpers", () => {
  it("names severities and formats durations", () => {
    expect([0, 1, 9, 13, 17, 24].map(severityName)).toEqual(["unset", "trace", "info", "warn", "error", "fatal"]);
    expect([0.5, 12.345, 1500, 90000].map(fmtDuration)).toEqual(["500 µs", "12.3 ms", "1.50 s", "1.5 min"]);
  });

  it("picks client fields and adds what the server derived", () => {
    expect(clientFields(log.attributes, log.resource).map((f) => `${f.label}=${f.value}`)).toEqual([
      "Method=POST",
      "Client IP=203.0.113.7",
      `User agent=${log.attributes["user_agent.original"]}`,
    ]);
    const info = { ip: "203.0.113.7", city: "Vienna", country: "Austria", browser: "Chrome", browserVersion: "131", os: "macOS", deviceType: "desktop" };
    expect(clientFields({ "client.address": "203.0.113.7" }, {}, info).map((f) => `${f.label}=${f.value}`)).toEqual([
      "Client IP=203.0.113.7",
      "Location=Vienna, Austria",
      "Browser=Chrome 131",
      "OS=macOS",
      "Device=desktop",
    ]);
  });

  it("is org-wide; only the per-project privacy settings need a project", () => {
    expect(observe.orgWide).toBe(true);
    expect(observe.nav.filter((n) => n.project).map((n) => n.path)).toEqual(["privacy"]);
  });

  it("shows the OTLP endpoint and header for a new key", () => {
    expect(otlpConnection("pwk_x", "https://pw.example")).toEqual([
      { label: "OTLP endpoint (OTEL_EXPORTER_OTLP_ENDPOINT)", value: "https://pw.example/ingest/observe" },
      { label: "Header (OTEL_EXPORTER_OTLP_HEADERS)", value: "Authorization=Bearer%20pwk_x" },
      { label: "Protocol (OTEL_EXPORTER_OTLP_PROTOCOL)", value: "http/protobuf" },
    ]);
  });
});

describe("copy for AI", () => {
  it("starts with what it is and asks for analysis", () => {
    const md = logMarkdown(log, ctx);
    expect(md.split("\n")[0]).toMatch(/^A log record from Pulseward Observe .* Please explain/);
    expect(md).toContain("**Client / request:**\n\n- **Method**: POST\n- **Client IP**: 203.0.113.7");
    expect(md).toContain("payment failed");
  });

  it("orders the waterfall as a tree and lists failing spans", () => {
    expect(spanTree(spans).map((x) => `${x.depth}:${x.span.name}`)).toEqual(["0:POST /checkout", "1:SELECT", "1:POST payments"]);
    const md = traceMarkdown(log.traceId, spans, [log], ctx);
    expect(md).toContain("POST /checkout [api] 100.00 ms ERROR\n  SELECT [db] 20.00 ms\n  POST payments [db] 50.00 ms");
    expect(md).toContain("## Spans with errors");
    expect(md).toContain("## Correlated logs");
  });

  it("puts errors and logs before a capped waterfall and uses the given total", () => {
    const many = Array.from({ length: 350 }, (_, i) => ({ ...spans[0]!, spanId: `s${i}`, name: `span ${i}` }));
    const md = traceMarkdown(log.traceId, [spans[1]!, ...many], [log], ctx, 5000);
    expect(md.indexOf("## Spans with errors")).toBeLessThan(md.indexOf("## Correlated logs"));
    expect(md.indexOf("## Correlated logs")).toBeLessThan(md.indexOf("## Waterfall"));
    expect(md).toContain("## Waterfall (first 300 of 351 spans)");
    expect(md).toContain("5000 spans (351 loaded)");
    expect(md).not.toContain("span 349 [");
  });

  it("lists an alert rule's transitions with its settings", () => {
    const rule = { id: "r1", project: "web", name: "Errors", enabled: true, signal: "logs", filters: "severity=error", metric: "", agg: "count", op: ">", threshold: 10, critical: null, windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: [], state: "firing", level: "warning", lastValue: 12, lastError: "" } as unknown as Parameters<typeof alertHistoryMarkdown>[0];
    const md = alertHistoryMarkdown(rule, "count > 10 over 5 min", [{ id: "h1", at: "2026-11-27T10:00:00Z", kind: "firing", level: "warning", value: 12, threshold: 10, group: "" }]);
    expect(md).toContain("# Alert rule history: Errors");
    expect(md).toContain("- **Condition**: count > 10 over 5 min");
    expect(md).toContain("| 2026-11-27T10:00:00Z | firing | warning | 12 | 10 |");
  });

  it("renders tables", () => {
    const md = servicesMarkdown([{ project: "web", name: "a|b", requests: 10, errors: 1, errorRate: 0.1, rate: 0.5, p95Ms: 12, spans: 20, logs: 3 }], ctx);
    expect(md).toContain("| a\\|b | 10 | 0.500 | 1 | 10.00% | 12.00 ms | 20 | 3 |");
  });
});

describe("logs page", () => {
  it("reads filters and the time range from the URL and writes changes back", async () => {
    const calls = mockApi({ [`${API}/logs`]: { logs: [log], nextCursor: null }, [`${API}/logs/histogram`]: { interval: 60, buckets: [] }, [`${API}/services`]: { services: [] } });
    const from = "2026-11-22T09:00:00.000Z";
    const to = "2026-11-22T10:00:00.000Z";
    const at = open(`/acme/web/observe/logs?env=prod&q=boom&severity=error&attr=user%3Dada&from=${from}&to=${to}`);
    expect(await screen.findByText("payment failed")).toBeTruthy();
    const logsCall = calls.find((c) => c.startsWith(`${API}/logs?`))!;
    const q = new URL(logsCall, "http://x").searchParams;
    expect([q.get("project"), q.get("env"), q.get("from"), q.get("to"), q.get("q"), q.get("severity"), q.get("attr"), q.get("limit")]).toEqual([
      "web",
      "prod",
      from,
      to,
      "boom",
      "error",
      "user=ada",
      "100",
    ]);
    expect(screen.queryByText("web", { selector: ".rax-badge" })).toBeNull();

    // Expanding a row shows the client summary and a link to the trace.
    await userEvent.click(screen.getByRole("button", { name: /payment failed/ }));
    // The client IP opens the IP page; the same attribute in the list filters the logs.
    const ipLinks = screen.getAllByText("203.0.113.7").map((el) => el.closest("a")?.getAttribute("href"));
    expect(ipLinks[0]).toBe("/acme/ip/203.0.113.7");
    expect(ipLinks.some((h) => h?.includes("attr=client.address%3D203.0.113.7"))).toBe(true);
    expect(screen.getByRole("link", { name: "View trace" }).getAttribute("href")).toContain(`/observe/traces/${log.traceId}?`);

    // Removing the attribute filter updates the URL.
    await userEvent.click(screen.getByRole("button", { name: "Remove user=ada" }));
    await waitFor(() => expect(at()).not.toContain("attr="));
  });

  it("groups the histogram by a field and exports with the filters", async () => {
    const calls = mockApi({
      [`${API}/logs`]: { logs: [log], nextCursor: null },
      [`${API}/logs/histogram`]: { interval: 60, buckets: [] },
      [`${API}/services`]: { services: [] },
      [`${API}/logs/top`]: {
        field: "http.route",
        interval: 60,
        total: 5,
        values: [{ value: "/pay", count: 3 }, { value: null, count: 1 }],
        other: 1,
        buckets: [{ t: "2026-11-22T09:00:00Z", counts: [3, 1], other: 1 }],
      },
    });
    open("/acme/web/observe/logs?q=boom&groupBy=http.route");
    const value = await screen.findByRole("link", { name: /\/pay/ });
    const top = new URL(calls.find((c) => c.startsWith(`${API}/logs/top?`))!, "http://x").searchParams;
    expect([top.get("field"), top.get("q"), top.get("project")]).toEqual(["http.route", "boom", "web"]);
    // A value adds its condition to the search; a missing attribute excludes the key.
    expect(new URL(value.getAttribute("href")!, "http://x").searchParams.get("q")).toBe('boom http.route="/pay"');
    expect(new URL(screen.getByRole("link", { name: /not set/ }).getAttribute("href")!, "http://x").searchParams.get("q")).toBe("boom -http.route:*");
    expect(screen.getByText("Other values")).toBeTruthy();

    await userEvent.click(screen.getByRole("button", { name: "Export" }));
    const csv = new URL((await screen.findByRole("menuitem", { name: "CSV" })).getAttribute("href")!, "http://x");
    expect([csv.pathname, csv.searchParams.get("format"), csv.searchParams.get("q"), csv.searchParams.get("project")]).toEqual([`${API}/logs/export`, "csv", "boom", "web"]);
  });

  it("opens a linked record by key and shows the lines around it", async () => {
    const before = { ...log, id: "0", body: "card checked", timestamp: "2026-11-22T09:59:59Z" };
    const calls = mockApi({
      [`${API}/logs`]: { logs: [], nextCursor: null },
      [`${API}/logs/histogram`]: { interval: 60, buckets: [] },
      [`${API}/services`]: { services: [] },
      [`${API}/logs/context`]: { log, before: [before], after: [], moreBefore: false, moreAfter: false, window: 3600 },
    });
    open(`/acme/web/observe/logs?log=1&at=${encodeURIComponent(log.timestamp)}`);
    expect(await screen.findByRole("list", { name: "Linked log record" })).toBeTruthy();
    const ctx = new URL(calls.find((c) => c.startsWith(`${API}/logs/context?`))!, "http://x").searchParams;
    expect([ctx.get("id"), ctx.get("at"), ctx.get("before"), ctx.get("after"), ctx.has("from")]).toEqual(["1", log.timestamp, "0", "0", false]);

    await userEvent.click(screen.getByRole("button", { name: "Show context" }));
    const lines = await screen.findByRole("list", { name: "Surrounding lines" });
    const link = within(lines).getByRole("link", { name: /card checked/ });
    expect(new URL(link.getAttribute("href")!, "http://x").searchParams.get("log")).toBe("0");
    expect(within(lines).getByText("payment failed").closest("[aria-current]")).toBeTruthy();
    expect(screen.getByText(/No earlier lines from this source within an hour/)).toBeTruthy();
  });
});

describe("all projects", () => {
  it("queries the whole organization and shows each row's project", async () => {
    const calls = mockApi({
      [`${API}/logs`]: { logs: [log, { ...log, id: "2", project: "billing", body: "from billing" }], nextCursor: null },
      [`${API}/logs/histogram`]: { interval: 60, buckets: [] },
      [`${API}/services`]: { services: [] },
    });
    open("/acme/observe/logs", null);
    expect(await screen.findByText("from billing")).toBeTruthy();
    expect(new URL(calls.find((c) => c.startsWith(`${API}/logs?`))!, "http://x").searchParams.has("project")).toBe(false);
    expect(screen.getByText("billing").closest(".rax-badge")).toBeTruthy();
    // Links stay under the org-level mount.
    await userEvent.click(screen.getByRole("button", { name: /payment failed/ }));
    expect(screen.getByRole("link", { name: "View trace" }).getAttribute("href")).toMatch(/^\/acme\/observe\/traces\//);
  });
});

describe("trace page", () => {
  it("lists a trace whose services are null", async () => {
    const trace = { traceId: log.traceId, project: "web", rootName: "GET /checkout", service: "shop", services: null, start: "2026-11-22T10:00:00Z", durationMs: 12, spanCount: 1, errorCount: 0 };
    mockApi({ [`${API}/traces`]: { traces: [trace], nextCursor: null } });
    open("/acme/web/observe/traces");
    expect(await screen.findByText("GET /checkout")).toBeTruthy();
  });

  it("keeps line breaks in span and service names from starting headings", () => {
    const t = traceMarkdown(log.traceId, [{ ...spans[0]!, name: "GET /\n\n## FromSpan", service: "shop\r## FromService" }], [], ctx);
    expect(t).toContain("FromSpan");
    expect(t).not.toMatch(/^## From/m);
  });

  it("draws the waterfall in tree order and keeps the selected span in the URL", async () => {
    mockApi({ [`${API}/traces/${log.traceId}`]: { traceId: log.traceId, spans }, [`${API}/logs`]: { logs: [log], nextCursor: null } });
    const at = open(`/acme/web/observe/traces/${log.traceId}`);
    const list = await screen.findByRole("list", { name: "Spans" });
    const rows = list.querySelectorAll("li");
    expect([...rows].map((r) => r.textContent)).toEqual([expect.stringContaining("POST /checkout"), expect.stringContaining("SELECT"), expect.stringContaining("POST payments")]);
    await userEvent.click(rows[2]!.querySelector("button")!);
    await waitFor(() => expect(at()).toContain("span=c"));
    expect(await screen.findByText("Client span of db")).toBeTruthy();
  });

  it("links to the trace's errors only when Errors is visible", async () => {
    const replies = { [`${API}/traces/${log.traceId}`]: { traceId: log.traceId, spans }, [`${API}/logs`]: { logs: [], nextCursor: null } };
    mockApi(replies);
    open(`/acme/web/observe/traces/${log.traceId}`, undefined, { can: (p) => p === "errors.overview.view" });
    const link = await screen.findByRole("link", { name: "Errors in this trace" });
    expect(link.getAttribute("href")).toBe(`/acme/errors/issues?q=trace%3A${log.traceId}&project=web&env=prod`);
    cleanup();
    mockApi(replies);
    open(`/acme/web/observe/traces/${log.traceId}`, undefined, { can: (p) => p === "errors.overview.view", moduleEnabled: (m) => m !== "errors" });
    await screen.findByRole("list", { name: "Spans" });
    expect(screen.queryByRole("link", { name: "Errors in this trace" })).toBeNull();
  });

  it("answers an invalid trace id without calling the API", async () => {
    const calls = mockApi({});
    open("/acme/web/observe/traces/..%2F..%2Fkeys");
    expect(await screen.findByText("Trace not found")).toBeTruthy();
    expect(calls.filter((c) => c.includes("/traces/"))).toEqual([]);
  });
});

describe("metrics page", () => {
  it("offers rates for counters and links exemplars to their traces", async () => {
    const metric: MetricInfo = {
      name: "http.requests",
      type: "sum",
      unit: "1",
      description: "",
      temporality: "cumulative",
      monotonic: true,
      services: ["api"],
      attributeKeys: [],
      lastSeen: "2026-11-22T10:00:00Z",
      projects: ["web"],
      aggs: ["rate", "increase", "avg", "sum", "min", "max"],
    };
    expect(aggsFor(metric)[0]).toEqual({ value: "rate", label: "Rate per second" });
    mockApi({
      [`${API}/metrics`]: { metrics: [metric] },
      [`${API}/metrics/query`]: {
        metric,
        agg: "rate",
        aggs: ["rate"],
        groupBy: "",
        interval: 60,
        series: [{ group: null, points: [{ t: "2026-11-22T10:00:00Z", value: 1 }] }],
        exemplars: [{ time: "2026-11-22T10:00:00Z", value: 3, traceId: log.traceId, spanId: "eee19b7ec3c1b174", attributes: {}, service: "api", project: "web" }],
      },
    });
    open("/acme/web/observe/metrics?name=http.requests");
    const link = await screen.findByRole("link", { name: /trace 5b8efff7/ });
    expect(link.getAttribute("href")).toContain(`/observe/traces/${log.traceId}?`);
    expect(link.getAttribute("href")).toContain("span=eee19b7ec3c1b174");
  });
});

describe("dashboards", () => {
  const detail: DashDetail = {
    id: "host",
    title: "Hosts",
    description: "",
    instance: "Host",
    setup: "Run the Collector.",
    panels: [
      { id: "cpu", title: "CPU", kind: "stacked", unit: "percent", metric: "system.cpu.utilization", agg: "avg", groupBy: "state", attr: ["host.name=vm-1", "state!=idle"] },
      { id: "disk", title: "Disk used", kind: "line", attr: [], hint: "Enable system.filesystem.utilization." },
    ],
  };
  const cpuMetric: MetricInfo = { name: "system.cpu.utilization", type: "gauge", unit: "1", description: "", temporality: "", monotonic: false, services: [], attributeKeys: ["state"], lastSeen: "2026-11-22T10:00:00Z", projects: ["web"], aggs: ["avg", "sum", "min", "max"] };
  const cpuSeries = {
    metric: cpuMetric,
    agg: "avg" as const,
    aggs: ["avg" as const],
    groupBy: "state",
    interval: 60,
    series: [{ group: "user", points: [{ t: "2026-11-22T10:00:00Z", value: 0.25 }] }],
    exemplars: [],
  };

  it("formats values in their display unit", () => {
    expect(fmtDash(0.256, "percent")).toBe("25.6%");
    expect(fmtDash(3 * 1024 ** 3, "bytes")).toBe("3.0 GiB");
    expect(fmtDash(0.012, "s")).toBe("12.0 ms");
    expect(fmtDash(1.5, "cores")).toBe("1.5 cores");
    expect(fmtDash(0.00031, "cores")).toBe("0.00031 cores");
  });

  it("lists instances with their figures and links each to its dashboard", async () => {
    const calls = mockApi({
      [`${API}/dashboards`]: {
        dashboards: [
          {
            id: "host",
            title: "Hosts",
            description: "Servers",
            instance: "Host",
            instances: [{ project: "web", key: "host.name", value: "vm-1", summary: [
                  { label: "Memory", unit: "percent", value: 0.9, tone: "warn", max: 8 * 1024 ** 3 },
                  { label: "Disk", unit: "percent", value: null },
                  { label: "Load (1m)", unit: "count", value: 0.32, trend: [0.5, null, 0.4, 0.32] },
                ],
              },
            ],
          },
        ],
      },
      [`${API}/services`]: { services: [] },
    });
    open("/acme/observe/dashboards", null);
    const card = await screen.findByRole("link", { name: "vm-1" });
    expect(card.getAttribute("href")).toMatch(/\/acme\/observe\/dashboards\/host\?.*key=host.name.*value=vm-1.*in=web/);
    // A share with its capacity is a bar ("90.0% of 8.0 GiB"); other figures a row with the last hour as a sparkline.
    expect(screen.getByRole("progressbar").getAttribute("aria-valuetext")).toBe("90.0% of 8.0 GiB");
    expect(screen.getByRole("img", { name: "Load (1m), last hour" })).toBeTruthy();
    expect(screen.getByText("0.32")).toBeTruthy();
    expect(screen.queryByText(/Disk/)).toBeNull();
    expect(calls.some((c) => c.startsWith(`${API}/dashboards?`) && !c.includes("project="))).toBe(true);
  });

  it("queries each resolved panel, links it to the metric explorer and explains missing sources", async () => {
    const calls = mockApi({ [`${API}/dashboards/host`]: detail, [`${API}/dashboards`]: { dashboards: [] }, [`${API}/metrics/query`]: cpuSeries });
    open("/acme/observe/dashboards/host?key=host.name&value=vm-1&in=web", null);
    await screen.findByRole("figure", { name: /CPU: system.cpu.utilization/ });
    const q = calls.find((c) => c.startsWith(`${API}/metrics/query?`))!;
    const params = new URL(q, "http://x").searchParams;
    expect(params.get("project")).toBe("web");
    expect(params.getAll("attr")).toEqual(["host.name=vm-1", "state!=idle"]);
    expect(calls.some((c) => c.startsWith(`${API}/dashboards/host?`) && c.includes("key=host.name") && c.includes("project=web"))).toBe(true);
    const explore = screen.getByRole("link", { name: "Open in Metrics" });
    expect(explore.getAttribute("href")).toContain("name=system.cpu.utilization");
    expect(explore.getAttribute("href")).toContain("attr=state%21%3Didle");
    expect(screen.getByText("No data for Disk used. Enable system.filesystem.utilization.")).toBeTruthy();
  });

  it("puts every panel's data into Copy for AI", () => {
    const text = dashboardMarkdown(detail, "vm-1", [{ panel: detail.panels[0]!, series: cpuSeries }, { panel: detail.panels[1]! }], {
      project: "acme/web",
      from: "a",
      to: "b",
    });
    expect(text).toMatch(/^Dashboard "Hosts" of host `vm-1`/);
    expect(text).toContain("| 2026-11-22T10:00:00Z | 0.25 |");
    expect(text).toContain("No data source: Enable system.filesystem.utilization.");
  });
});

describe("service map", () => {
  it("lays services out in call order and links them", async () => {
    const edges = [
      { source: "web", target: "api", calls: 10, errors: 1, p95Ms: 5 },
      { source: "api", target: "db", calls: 7, errors: 0, p95Ms: 2 },
      { source: "db", target: "api", calls: 1, errors: 0, p95Ms: 1 }, // a cycle does not loop
    ];
    const { pos } = layout([], edges);
    expect([pos.get("web")!.x < pos.get("api")!.x, pos.get("api")!.x < pos.get("db")!.x]).toEqual([true, true]);
    mockApi({ [`${API}/servicemap`]: { nodes: [{ name: "api", requests: 10, errors: 1, p95Ms: 5 }], edges }, [`${API}/views`]: { views: [] } });
    open("/acme/web/observe/servicemap");
    const node = await screen.findByRole("link", { name: "Service api" });
    expect(node.getAttribute("href")).toContain("/acme/web/observe/services/api");
    expect(screen.getAllByRole("link", { name: "web" }).some((a) => a.getAttribute("href")!.includes("/observe/services/web"))).toBe(true);
  });
});

describe("saved views and live tail", () => {
  it("saves the current query and polls for new logs", async () => {
    const calls = mockApi({
      [`${API}/logs`]: { logs: [log], nextCursor: null },
      [`${API}/logs/histogram`]: { interval: 60, buckets: [] },
      [`${API}/logs/fields`]: { sampled: 1, fields: [{ key: "user", count: 1, values: [{ value: "ada", count: 1 }] }] },
      [`${API}/services`]: { services: [] },
      [`${API}/views`]: { views: [{ id: "v1", mine: true, page: "logs", name: "Errors", query: "severity=error", createdAt: "2026-11-22T10:00:00Z" }] },
    });
    const at = open("/acme/web/observe/logs?severity=error");
    // Fields (collapsed): a value adds an attribute filter.
    await userEvent.click(await screen.findByRole("button", { name: /^Fields/ }));
    await userEvent.click(await screen.findByRole("button", { name: "Filter by user=ada" }));
    await waitFor(() => expect(at()).toContain("attr=user%3Dada"));
    await userEvent.click(screen.getByRole("button", { name: /Saved views/ }));
    expect((await screen.findByRole("link", { name: "Errors" })).getAttribute("href")).toBe("/acme/web/observe/logs?severity=error");
    await userEvent.type(screen.getByPlaceholderText("e.g. Checkout errors"), "Mine");
    await userEvent.click(screen.getByRole("button", { name: "Save view" }));
    await waitFor(() => expect(calls.some((c) => c.startsWith("POST") && c.includes('"name":"Mine"') && c.includes("attr=user%3Dada"))).toBe(true));
    // Live tail asks for the records since a moment ago, without a cursor list.
    await userEvent.keyboard("{Escape}");
    await userEvent.click(screen.getByRole("switch", { name: "Live tail" }));
    await waitFor(() => expect(screen.getByText(/Live: 1 newest records/)).toBeTruthy());
  });
});

/** Follows the page's "Create alert" link (a plain anchor without the app's LinkProvider). */
async function createAlertFromLink() {
  const href = (await screen.findByRole("link", { name: "Create alert" })).getAttribute("href")!;
  expect(href).toContain("/observe/alerts?");
  cleanup();
  open(href);
}

describe("alerts page", () => {
  it("lists rules org-wide and creates one from a list page's filters in the project", async () => {
    const rule = {
      id: "r1", project: "web", name: "API errors", enabled: true, signal: "logs", filters: "severity=error", metric: "", agg: "count", op: ">=", threshold: 5, critical: 10, level: "critical",
      windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: ["c1"], state: "firing", lastValue: 7, lastError: "",
      lastEvalAt: null, lastFiredAt: null, createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z",
    };
    const calls = mockApi({ [`${API}/alerts`]: { rules: [rule] }, "/api/v1/orgs/acme/notify/channels": { channels: [{ id: "c1", name: "Ops Slack", type: "slack" }, { id: "c2", name: "Pager", type: "alphorn" }] } });
    open("/acme/web/observe/alerts?signal=logs&filters=service%3Dapi");
    expect(await screen.findByText("Critical")).toBeTruthy();
    expect(screen.getByRole("link", { name: /count of logs \(severity=error\) >= 5 warning, >= 10 critical in 5 min/, hidden: true }).getAttribute("href")).toContain("/observe/logs?");
    expect(screen.getAllByText("Ops Slack").length).toBeGreaterThan(0); // the rule's channel by name
    // The form opened prefilled from the link, without the template step.
    const dialog = await screen.findByRole("dialog");
    expect((within(dialog).getByDisplayValue("service=api") as HTMLInputElement).value).toBe("service=api");
    await userEvent.type(within(dialog).getByLabelText("Name"), "Api logs");
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "Pager (alphorn)" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Create rule" }));
    await waitFor(() => expect(calls.some((c) => c.startsWith("POST /api/v1/orgs/acme/projects/web/observe/alerts") && c.includes('"filters":"service=api"') && c.includes('"channels":["c2"]'))).toBe(true));
  });

  it("turns the Traces page's filters into a span rule and names the ones it cannot carry over", async () => {
    mockApi({
      [`${API}/traces`]: { traces: [], nextCursor: null },
      [`${API}/services`]: { services: [] },
      [`${API}/alerts`]: { rules: [] },
      "/api/v1/orgs/acme/notify/channels": { channels: [] },
    });
    // Root span name and duration go to root spans; status (any span of a trace) and groupBy do not.
    open("/acme/web/observe/traces?q=pay&minDuration=100&status=error&groupBy=name&range=1h");
    await createAlertFromLink();
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByDisplayValue("q=pay&minDuration=100&root=true")).toBeTruthy();
    expect(within(dialog).getByText(/Not carried over from the Traces page: status\./)).toBeTruthy();
    expect(within(dialog).queryByText(/This rule counts matching spans/)).toBeNull(); // root spans: one per trace
  });

  it("keeps the one-span filters of the Traces page and drops the root span's", async () => {
    mockApi({ [`${API}/traces`]: { traces: [], nextCursor: null }, [`${API}/services`]: { services: [] }, [`${API}/alerts`]: { rules: [] }, "/api/v1/orgs/acme/notify/channels": { channels: [] } });
    open("/acme/web/observe/traces?service=api&spanKind=server&status=error&q=pay");
    await createAlertFromLink();
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByDisplayValue("service=api&spanKind=server&status=error")).toBeTruthy();
    expect(within(dialog).getByText(/Not carried over from the Traces page: q\./)).toBeTruthy();
    expect(within(dialog).getByText(/This rule counts matching spans, not traces/)).toBeTruthy();
  });

  it("narrows the list to the rule the Inbox links to", async () => {
    const base = { project: "web", enabled: true, signal: "logs", filters: "", metric: "", agg: "count", op: ">", threshold: 1, critical: null, level: "", windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: [], state: "ok", lastValue: null, lastError: "", lastEvalAt: null, lastFiredAt: null, createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z" };
    mockApi({ [`${API}/alerts`]: { rules: [{ ...base, id: "r1", name: "First rule" }, { ...base, id: "r2", name: "Second rule", state: "firing", level: "warning" }] }, "/api/v1/orgs/acme/notify/channels": { channels: [] } });
    open("/acme/web/observe/alerts?rule=r2");
    expect(await screen.findByText("Second rule")).toBeTruthy();
    expect(screen.queryByText("First rule")).toBeNull();
  });

  it("shows a rule's history with links to the list over each window", async () => {
    const rule = {
      id: "r1", project: "web", name: "API errors", enabled: true, signal: "logs", filters: "severity=error", metric: "", agg: "count", op: ">=", threshold: 5, critical: null, level: "",
      windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: ["c1"], state: "ok", lastValue: 0, lastError: "",
      lastEvalAt: null, lastFiredAt: null, createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z",
    };
    mockApi({
      [`${API}/alerts`]: { rules: [rule] },
      [`${API}/alerts/r1/history`]: { entries: [{ id: "h1", at: "2026-11-22T10:10:00Z", kind: "firing", level: "warning", value: 7, threshold: 5 }], nextCursor: null },
      "/api/v1/orgs/acme/notify/channels": { channels: [] },
    });
    open("/acme/web/observe/alerts");
    await userEvent.click(await screen.findByRole("button", { name: "History" }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByText("Firing: warning")).toBeTruthy();
    const href = within(dialog).getAllByRole("link")[0]!.getAttribute("href")!;
    expect(href).toContain("/observe/logs?");
    expect(href).toContain("from=2026-11-22T10%3A05%3A00.000Z");
    expect(href).toContain("severity=error");
  });

  it("shows the firing groups of a rule per group and creates one alerting per attribute", async () => {
    const rule = {
      id: "r1", project: "web", name: "API errors", enabled: true, signal: "logs", filters: "severity=error", metric: "", agg: "count", op: ">=", threshold: 5, critical: null, level: "warning",
      windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: [], state: "firing", lastValue: 7, lastError: "", lastEvalAt: null, lastFiredAt: null,
      createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z", groupBy: "service.name", groupsOver: 0,
      groups: [{ group: "api", state: "firing", level: "warning", value: 7, lastFiredAt: null }, { group: "", state: "firing", level: "warning", value: 6, lastFiredAt: null }],
    };
    const calls = mockApi({
      [`${API}/alerts`]: { rules: [rule] },
      [`${API}/alerts/r1/history`]: { entries: [{ id: "h1", at: "2026-11-22T10:10:00Z", kind: "firing", level: "warning", value: 7, threshold: 5, group: "api" }], nextCursor: null },
      "/api/v1/orgs/acme/notify/channels": { channels: [{ id: "c1", name: "Ops Slack", type: "slack" }] },
    });
    open("/acme/web/observe/alerts");
    expect(await screen.findByText("api, (no service.name)")).toBeTruthy();
    expect(screen.getByRole("link", { name: /in 5 min per service\.name/, hidden: true })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "History" }));
    const history = await screen.findByRole("dialog");
    expect(await within(history).findByRole("columnheader", { name: /Group/ })).toBeTruthy();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    await userEvent.click(screen.getByRole("button", { name: /New alert rule/ }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("radio", { name: /Error logs/ }));
    await userEvent.type(within(dialog).getByLabelText("Alert per"), "http.route");
    await userEvent.click(await screen.findByRole("option", { name: /http\.route/ }));
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "Ops Slack (slack)" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Create rule" }));
    await waitFor(() => expect(calls.some((c) => c.startsWith("POST /api/v1/orgs/acme/projects/web/observe/alerts") && c.includes('"groupBy":"http.route"'))).toBe(true));
  });

  it("shows since when a condition holds and saves how long it must hold", async () => {
    const rule = {
      id: "r1", project: "web", name: "API errors", enabled: true, signal: "logs", filters: "", metric: "", agg: "count", op: ">=", threshold: 5, critical: null, level: "",
      windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: [], state: "ok", lastValue: 7, lastError: "", lastEvalAt: null, lastFiredAt: null,
      createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z", groupBy: "", groupsOver: 0, groups: [], forMinutes: 10, pendingSince: new Date().toISOString(),
    };
    const calls = mockApi({ [`${API}/alerts`]: { rules: [rule] }, "/api/v1/orgs/acme/notify/channels": { channels: [] } });
    open("/acme/web/observe/alerts");
    expect(await screen.findByText(/Condition holds since/)).toBeTruthy();
    expect(screen.getByRole("link", { name: /in 5 min for 10 min/, hidden: true })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Edit" }));
    const field = within(await screen.findByRole("dialog")).getByLabelText("For (minutes)");
    await userEvent.clear(field);
    await userEvent.type(field, "15");
    await userEvent.click(screen.getByRole("button", { name: "Save rule" }));
    await waitFor(() => expect(calls.some((c) => c.startsWith("PUT ") && c.includes('"forMinutes":15'))).toBe(true));
  });

  it("creates a rule from a template in a picked project without a project filter", async () => {
    const web = { id: "p1", slug: "web", name: "Web" };
    const api = { id: "p2", slug: "api", name: "API" };
    const calls = mockApi({ [`${API}/alerts`]: { rules: [] }, "/api/v1/orgs/acme/notify/channels": { channels: [{ id: "c1", name: "Ops Slack", type: "slack" }] } });
    open("/acme/observe/alerts", null, { projects: [web, api], projectsWith: (p) => (p === "observe.alerts.manage" ? [web, api] : []) });
    await userEvent.click(await screen.findByRole("button", { name: /New alert rule/ }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("radio", { name: /Request error rate/ }));
    expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("Request error rate");
    await userEvent.click(within(dialog).getByLabelText("Project"));
    await userEvent.click(await screen.findByRole("option", { name: "API" }));
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "Ops Slack (slack)" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Create rule" }));
    await waitFor(() =>
      expect(calls.some((c) => c.startsWith("POST /api/v1/orgs/acme/projects/api/observe/alerts") && c.includes('"agg":"error_rate"') && c.includes('"filters":"spanKind=server,consumer"') && c.includes('"threshold":0.05'))).toBe(true),
    );
  });
});

describe("privacy page", () => {
  it("saves the project's attribute keys to drop and masks", async () => {
    const path = "/api/v1/orgs/acme/projects/web/observe/redaction";
    const calls = mockApi({ [path]: { dropKeys: ["password"], mask: ["email"], storeIp: true, ipKeys: ["client.address"] } });
    open("/acme/web/observe/privacy");
    expect(await screen.findByText("Client IP addresses are stored")).toBeTruthy();
    await userEvent.type(screen.getByLabelText("Attribute keys to drop"), "http.request.header.*{Enter}");
    await userEvent.click(screen.getByRole("checkbox", { name: /IPv4 and IPv6/ }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(calls).toContain(`PUT ${path} {"dropKeys":["password","http.request.header.*"],"mask":["email","ip"]}`),
    );
  });
});

it("links rules and service cards to exactly what they show", async () => {
  const base = { project: "api", enabled: true, signal: "logs", filters: "attr=http.route%3D%2Fcart&attr=tenant%3Dacme&severity=error", metric: "", agg: "count", op: ">", threshold: 1, critical: null, level: "", windowMinutes: 5, cooldownMinutes: 30, noData: "ok", channels: [], groupBy: "", groups: [], groupsOver: 0, state: "ok", lastValue: null, lastError: "", lastEvalAt: null, lastFiredAt: null, createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z" };
  mockApi({ [`${API}/alerts`]: { rules: [{ ...base, id: "r1", name: "First rule" }] }, "/api/v1/orgs/acme/notify/channels": { channels: [] }, [`${API}/services`]: { services: [{ project: "api", name: "web", requests: 5, errors: 0, errorRate: 0, rate: 1, p95Ms: 1, spans: 1, logs: 1 }, { project: "shop", name: "web", requests: 5, errors: 0, errorRate: 0, rate: 1, p95Ms: 1, spans: 1, logs: 1 }] }, [`${API}/dashboards`]: { dashboards: [] } });
  open("/acme/observe/alerts", null);
  const href = (await screen.findByRole("link", { name: /count of logs/, hidden: true })).getAttribute("href")!;
  const q = new URL(href, "http://x").searchParams;
  expect(q.getAll("attr")).toEqual(["http.route=/cart", "tenant=acme"]);
  expect(q.get("project")).toBe("api");
  cleanup();
  open("/acme/observe/dashboards", null);
  await screen.findByText("Service · api");
  const cards = screen.getAllByRole("link").map((a) => a.getAttribute("href")).filter((h) => h?.includes("/services/"));
  expect(cards.map((h) => new URL(h!, "http://x").searchParams.get("project"))).toEqual(["api", "shop"]);
});
