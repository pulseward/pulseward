// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { cap, logMarkdown, servicesMarkdown, spanTree, traceMarkdown } from "./ai";
import { clientFields, parseUserAgent } from "./client";
import { observe, otlpConnection } from "./index";
import { fmtDuration, severityName } from "./lib";
import type { LogRecord, Span } from "./types";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/projects/web/observe";

function mockApi(replies: Record<string, unknown>) {
  const calls: string[] = [];
  vi.stubGlobal("fetch", async (url: string) => {
    calls.push(url);
    const body = replies[url.split("?")[0]!];
    if (body === undefined) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function open(path: string) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "viewer" },
    project: { id: "p1", slug: "web", name: "Web" },
    environment: "prod",
    can: () => false,
    refresh: () => {},
  };
  const router = createMemoryRouter([{ path: "/:org/:project/observe", children: observe.routes }], { initialEntries: [path] });
  render(
    <TenantCtx.Provider value={tenant}>
      <RouterProvider router={router} />
    </TenantCtx.Provider>,
  );
  return () => router.state.location.pathname + router.state.location.search;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const log: LogRecord = {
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

  it("picks client fields and parses user agents", () => {
    expect(clientFields(log.attributes, log.resource).map((f) => `${f.label}=${f.value}`)).toEqual([
      "Method=POST",
      "Client IP=203.0.113.7",
      `User agent=${log.attributes["user_agent.original"]}`,
      "Browser=Chrome 131 on macOS",
    ]);
    expect(parseUserAgent("Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 Chrome/120.0 Safari/537.36 Edg/120.0")).toBe("Edge 120 on Windows");
    expect(parseUserAgent("Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Version/17.0 Mobile/15E148 Safari/604.1")).toBe("Safari 17 on iOS");
    expect(parseUserAgent("curl/8.5.0")).toBe("curl 8");
    expect(parseUserAgent("weird")).toBe("");
  });

  it("shows the OTLP endpoint and header for a new key", () => {
    expect(otlpConnection("pwk_x", "https://pw.example")).toEqual([
      { label: "OTLP endpoint (OTEL_EXPORTER_OTLP_ENDPOINT)", value: "https://pw.example/ingest/observe" },
      { label: "Header (OTEL_EXPORTER_OTLP_HEADERS)", value: "Authorization=Bearer pwk_x" },
    ]);
  });
});

describe("copy for AI", () => {
  it("starts with what it is and asks for analysis", () => {
    const md = logMarkdown(log, ctx);
    expect(md.split("\n")[0]).toMatch(/^A log record from Pulseward Observe .* Please explain/);
    expect(md).toContain("**Client / request:** Method: POST; Client IP: 203.0.113.7");
    expect(md).toContain("payment failed");
  });

  it("orders the waterfall as a tree and lists failing spans", () => {
    expect(spanTree(spans).map((x) => `${x.depth}:${x.span.name}`)).toEqual(["0:POST /checkout", "1:SELECT", "1:POST payments"]);
    const md = traceMarkdown(log.traceId, spans, [log], ctx);
    expect(md).toContain("POST /checkout [api] 100.00 ms ERROR\n  SELECT [db] 20.00 ms\n  POST payments [db] 50.00 ms");
    expect(md).toContain("## Spans with errors");
    expect(md).toContain("## Correlated logs");
  });

  it("renders tables and caps the length", () => {
    const md = servicesMarkdown([{ name: "a|b", requests: 10, errors: 1, errorRate: 0.1, rate: 0.5, p95Ms: 12, spans: 20, logs: 3 }], ctx);
    expect(md).toContain("| a\\|b | 10 | 0.500 | 1 | 10.00% | 12.00 ms | 20 | 3 |");
    const long = cap("x".repeat(50_000));
    expect(long.length).toBe(40_000);
    expect(long.endsWith("[Truncated: the rest did not fit.]")).toBe(true);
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
    expect([q.get("env"), q.get("from"), q.get("to"), q.get("q"), q.get("severity"), q.get("attr"), q.get("limit")]).toEqual(["prod", from, to, "boom", "error", "user=ada", "100"]);

    // Expanding a row shows the client summary and a link to the trace.
    await userEvent.click(screen.getByRole("button", { name: /payment failed/ }));
    expect(screen.getAllByText("203.0.113.7")[0]!.closest("a")!.getAttribute("href")).toContain("attr=client.address%3D203.0.113.7");
    expect(screen.getByRole("link", { name: "View trace" }).getAttribute("href")).toContain(`/observe/traces/${log.traceId}?`);

    // Removing the attribute filter updates the URL.
    await userEvent.click(screen.getByRole("button", { name: "Remove filter user=ada" }));
    await waitFor(() => expect(at()).not.toContain("attr="));
  });
});

describe("trace page", () => {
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

  it("answers an invalid trace id without calling the API", async () => {
    const calls = mockApi({});
    open("/acme/web/observe/traces/..%2F..%2Fkeys");
    expect(await screen.findByText("Trace not found")).toBeTruthy();
    expect(calls.filter((c) => c.includes("/traces/"))).toEqual([]);
  });
});
