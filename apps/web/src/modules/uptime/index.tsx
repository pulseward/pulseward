import { BellRing, Globe, HeartPulse, Radar, Radio, Siren, Wrench } from "lucide-react";
import { api, orgPath } from "@/kernel/api";
import type { ModuleDef } from "@/kernel/module";
import type { Counts } from "./types";

export const uptime: ModuleDef = {
  id: "uptime",
  label: "Uptime",
  description: "HTTP, TCP, DNS and TLS monitors, heartbeats and public status pages.",
  icon: Radar,
  viewPermission: "uptime.overview.view",
  orgWide: true,
  nav: [
    { label: "Monitors", path: "", icon: Radio },
    { label: "Heartbeats", path: "heartbeats", icon: HeartPulse },
    { label: "Incidents", path: "incidents", icon: Siren },
    { label: "Status pages", path: "status-pages", icon: Globe },
    { label: "Maintenance", path: "maintenance", icon: Wrench },
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "uptime.settings.manage", project: true },
  ],
  summary: async (org, signal, project) => {
    const r = await api<{ counts: Counts }>(`${orgPath(org)}/uptime/monitors?${new URLSearchParams({ status: "down", ...(project ? { project } : {}) })}`, { signal });
    const c = r.counts;
    return [
      { label: "down", value: c.down, path: "?status=down", tone: "danger" },
      { label: "degraded", value: c.degraded, path: "?status=degraded", tone: "danger" },
      { label: "up", value: c.up, path: "?status=up" },
    ];
  },
  // Heartbeats can also be pinged with an uptime ingest key (see the monitor's push URL panel).
  ingest: {
    connection: (key, origin) => [
      { label: "Heartbeat URL (append the monitor ID)", value: `${origin}/ingest/uptime/v1/heartbeat/` },
      { label: "Header", value: `Authorization: Bearer ${key}` },
    ],
  },
  // Pages load on first visit, so a module adds nothing to the initial bundle.
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./monitors")).MonitorsPage }) },
    { path: "heartbeats", lazy: async () => ({ Component: (await import("./monitors")).HeartbeatsPage }) },
    { path: "monitors/new", lazy: async () => ({ Component: (await import("./form")).MonitorFormPage }) },
    { path: "monitors/:id", lazy: async () => ({ Component: (await import("./monitor")).MonitorPage }) },
    { path: "monitors/:id/edit", lazy: async () => ({ Component: (await import("./form")).MonitorFormPage }) },
    { path: "incidents", lazy: async () => ({ Component: (await import("./incidents")).IncidentsPage }) },
    { path: "incidents/:id", lazy: async () => ({ Component: (await import("./incidents")).IncidentPage }) },
    { path: "status-pages", lazy: async () => ({ Component: (await import("./statuspages")).StatusPagesPage }) },
    { path: "status-pages/:id", lazy: async () => ({ Component: (await import("./statuspages")).StatusPageEditorPage }) },
    { path: "status-pages/:id/preview", lazy: async () => ({ Component: (await import("./statuspages")).StatusPagePreviewPage }) },
    { path: "maintenance", lazy: async () => ({ Component: (await import("./maintenance")).MaintenancePage }) },
    { path: "alerts", lazy: async () => ({ Component: (await import("./alerts")).AlertsPage }) },
  ],
  // Public, outside the dashboard (no sign-in): status pages. "status" is a reserved org slug.
  publicRoutes: [{ path: "status/:slug", lazy: async () => ({ Component: (await import("./public")).PublicStatusPage }) }],
};
