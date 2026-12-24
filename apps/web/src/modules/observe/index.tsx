// SPDX-License-Identifier: AGPL-3.0-only

import { lazy, Suspense } from "react";
import { Activity, BellRing, Boxes, ChartLine, EyeOff, LayoutDashboard, LayoutGrid, Network, Plug, ScrollText, Waypoints } from "lucide-react";
import { api, orgPath, projectPath } from "@/kernel/api";
import type { ModuleDef } from "@/kernel/module";
import type { AlertRule, Overview as OverviewData } from "./types";

/** OTLP/HTTP exporter settings for a key: the SDKs append /v1/{traces,metrics,logs} to the endpoint. */
export const otlpConnection = (key: string, origin: string) => [
  { label: "OTLP endpoint (OTEL_EXPORTER_OTLP_ENDPOINT)", value: `${origin}/ingest/observe` },
  { label: "Header (OTEL_EXPORTER_OTLP_HEADERS)", value: `Authorization=Bearer%20${key}` },
  { label: "Protocol (OTEL_EXPORTER_OTLP_PROTOCOL)", value: "http/protobuf" },
];

// Entity page sections load with their page.
const entities = () => import("./entities");

// The home page renders through React.lazy so landing on /observe commits at once and the charts
// chunk (recharts) loads while the page suspends.
const Overview = lazy(() => import("./overview").then((m) => ({ default: m.OverviewPage })));

export const observe: ModuleDef = {
  id: "observe",
  label: "Observe",
  description: "Logs, traces and metrics over OpenTelemetry.",
  icon: Activity,
  viewPermission: "observe.overview.view",
  // Every page works across projects; Connect asks for a project only to link to its keys. Alert rules are listed
  // org-wide; creating one needs a project (the page asks for it).
  orgWide: true,
  nav: [
    { label: "Overview", path: "", icon: LayoutDashboard },
    { label: "Dashboards", path: "dashboards", icon: LayoutGrid },
    { label: "Logs", path: "logs", icon: ScrollText },
    { label: "Traces", path: "traces", icon: Waypoints },
    { label: "Metrics", path: "metrics", icon: ChartLine },
    { label: "Services", path: "services", icon: Boxes },
    { label: "Service map", path: "servicemap", icon: Network },
    { label: "Alerts", path: "alerts", icon: BellRing, settings: true },
    { label: "Privacy", path: "privacy", icon: EyeOff, permission: "observe.settings.manage", project: true, settings: true },
    { label: "Connect", path: "connect", icon: Plug },
  ],
  summary: async (org, signal, project) => {
    const from = new Date(Date.now() - 24 * 3600e3).toISOString();
    const o = await api<OverviewData>(`${orgPath(org)}/observe/overview?${new URLSearchParams({ from, ...(project ? { project } : {}) })}`, { signal });
    return {
      setUp: o.setUp,
      items: [
        { label: "logs (24 h)", value: o.logCount, path: "logs?range=24h", trend: o.logs.map((b) => b.count), trendStart: o.logs[0]?.t, trendStep: o.interval },
        { label: "spans (24 h)", value: o.spanCount, path: "traces?range=24h", trend: o.spans.map((b) => b.count), trendStart: o.spans[0]?.t, trendStep: o.interval },
        { label: "failed spans (24 h)", value: o.errorSpans, path: "traces?range=24h&status=error", tone: "danger" },
      ],
    };
  },
  // Firing alert rules (and those alerting on missing data); nobody is assigned to them.
  inbox: async (org, signal, { mine, project }) => {
    if (mine) return null;
    const r = await api<{ rules: AlertRule[] }>(`${orgPath(org)}/observe/alerts?${new URLSearchParams(project ? { project } : {})}`, { signal });
    const open = r.rules.filter((a) => a.enabled && (a.state === "firing" || a.state === "no_data"));
    return {
      total: open.length,
      items: open
        .slice(0, 10)
        .map((a) => ({
          id: a.id,
          title: a.name,
          detail: a.state === "no_data" ? "No data" : `${a.signal}: value ${a.lastValue?.toLocaleString(undefined, { maximumFractionDigits: 3 }) ?? "–"}`,
          project: a.project,
          label: a.state === "no_data" ? "No data" : a.level === "critical" ? "Critical" : "Warning",
          tone: a.level === "critical" ? "danger" : "warn",
          since: a.lastFiredAt ?? a.updatedAt,
          path: `alerts?rule=${a.id}`,
        })),
      links: [{ label: "All alert rules", path: "alerts" }],
    };
  },
  ingest: { connection: otlpConnection, env: async (key, origin) => (await import("./connect")).snippets(`${origin}/ingest/observe`, key).env },
  alerts: {
    permission: "observe.alerts.manage",
    recommended: "Request error rate above 5% over 5 minutes (server and consumer spans of every service, as on Services)",
    has: async (org, project) => (await api<{ rules: unknown[] }>(`${orgPath(org)}/observe/alerts?project=${encodeURIComponent(project)}`)).rules.length > 0,
    create: async (org, project, channels) => {
      await api(`${projectPath(org, project)}/observe/alerts`, {
        method: "POST",
        // spanKind as lib.tsx REQUEST_KINDS (not imported: this file stays out of the page chunks).
        body: { name: "Request error rate above 5%", enabled: true, signal: "spans", filters: "spanKind=server,consumer", agg: "error_rate", op: ">", threshold: 0.05, windowMinutes: 5, cooldownMinutes: 60, channels },
      });
    },
  },
  setupPrompt: async (origin) => (await import("./connect")).integrationPrompt(origin),
  lookup: (q) => (/^[0-9a-f]{32}$/i.test(q) ? [{ label: q.toLowerCase(), hint: "Trace", path: `traces/${q.toLowerCase()}` }] : []),
  entities: {
    ip: { Section: lazy(() => entities().then((m) => ({ default: m.IpSection }))), markdown: async (ctx) => (await entities()).ipMarkdown(ctx) },
    user: { Section: lazy(() => entities().then((m) => ({ default: m.UserSection }))), markdown: async (ctx) => (await entities()).userMarkdown(ctx) },
  },
  // Pages load on first visit, so a module adds nothing to the initial bundle.
  routes: [
    {
      index: true,
      element: (
        <Suspense fallback={null}>
          <Overview />
        </Suspense>
      ),
    },
    { path: "dashboards", lazy: async () => ({ Component: (await import("./dashboards")).DashboardsPage }) },
    { path: "dashboards/:id", lazy: async () => ({ Component: (await import("./dashboards")).DashboardPage }) },
    { path: "logs", lazy: async () => ({ Component: (await import("./logs")).LogsPage }) },
    { path: "traces", lazy: async () => ({ Component: (await import("./traces")).TracesPage }) },
    { path: "traces/:traceId", lazy: async () => ({ Component: (await import("./trace")).TracePage }) },
    { path: "metrics", lazy: async () => ({ Component: (await import("./metrics")).MetricsPage }) },
    { path: "services", lazy: async () => ({ Component: (await import("./services")).ServicesPage }) },
    { path: "services/:name", lazy: async () => ({ Component: (await import("./services")).ServicePage }) },
    { path: "servicemap", lazy: async () => ({ Component: (await import("./servicemap")).ServiceMapPage }) },
    { path: "alerts", lazy: async () => ({ Component: (await import("./alerts")).AlertsPage }) },
    { path: "privacy", lazy: async () => ({ Component: (await import("./privacy")).PrivacyPage }) },
    { path: "connect", lazy: async () => ({ Component: (await import("./connect")).ConnectPage }) },
  ],
};
