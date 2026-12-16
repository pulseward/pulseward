// SPDX-License-Identifier: AGPL-3.0-only

import { lazy } from "react";
import { BellRing, Globe, Plug, Radio, Siren, Wrench } from "lucide-react";
import { api, orgPath, projectPath, withQuery } from "@/kernel/api";
import type { ModuleDef } from "@/kernel/module";
import type { Counts, Incident } from "./types";

export const uptime: ModuleDef = {
  id: "uptime",
  label: "Uptime",
  description: "Monitors, heartbeats and public status pages.",
  icon: Radio,
  viewPermission: "uptime.overview.view",
  orgWide: true,
  nav: [
    { label: "Monitors", path: "", icon: Radio },
    { label: "Incidents", path: "incidents", icon: Siren },
    { label: "Status pages", path: "status-pages", icon: Globe },
    { label: "Maintenance", path: "maintenance", icon: Wrench },
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "uptime.settings.manage", settings: true },
    { label: "Connect", path: "connect", icon: Plug },
  ],
  summary: async (org, signal, project) => {
    const r = await api<{ counts: Counts }>(`${orgPath(org)}/uptime/monitors?${new URLSearchParams({ status: "down", ...(project ? { project } : {}) })}`, { signal });
    const c = r.counts;
    return {
      setUp: c.up + c.down + c.degraded + c.pending + c.paused > 0, // any monitor
      items: [
        { label: "down", value: c.down, path: "?status=down", tone: "danger" },
        { label: "degraded", value: c.degraded, path: "?status=degraded", tone: "warn" },
        { label: "up", value: c.up, path: "?status=up", tone: "ok" },
      ],
    };
  },
  // Short IDs (<PROJECT>-INC-<n>) of visible projects open the incident.
  lookup: (q, projects) => {
    const m = /^([a-z0-9][a-z0-9-]*)-inc-([1-9]\d*)$/i.exec(q);
    return m && projects.includes(m[1]!.toLowerCase()) ? [{ label: q.toUpperCase(), hint: "Incident", path: `incidents/${q.toUpperCase()}` }] : [];
  },
  inbox: async (org, signal, { mine, project }) => {
    const assignee = mine ? "me" : null;
    // Acknowledged incidents are taken care of: not open work.
    const r = await api<{ incidents: Incident[]; nextCursor?: string | null }>(withQuery(`${orgPath(org)}/uptime/incidents`, { status: "open", ack: "false", assignee, project }), {
      signal,
    });
    return {
      ...(r.nextCursor ? { more: true } : { total: r.incidents.length }),
      items: r.incidents.slice(0, 10).map((i) => ({
        id: i.id,
        title: `${i.monitorName} ${i.kind}`,
        detail: i.cause,
        project: i.project,
        label: i.kind === "down" ? "Down" : "Degraded",
        tone: i.kind === "down" ? "danger" : "warn",
        since: i.startedAt,
        path: `incidents/${i.shortId}`,
        assignee: i.assignee,
      })),
      links: [
        {
          label: mine ? "All unacknowledged open incidents assigned to me" : "All unacknowledged open incidents",
          path: withQuery("incidents", { status: "open", ack: "false", assignee }),
        },
      ],
    };
  },
  SummaryView: lazy(async () => ({ default: (await import("./summary-view")).MonitorsSummary })),
  // Heartbeats can also be pinged with an uptime ingest key (see the monitor's push URL panel).
  ingest: {
    connection: (key, origin) => [
      { label: "Push URL (append the monitor ID)", value: `${origin}/ingest/uptime/v1/heartbeat/` },
      { label: "Header", value: `Authorization: Bearer ${key}` },
    ],
  },
  channelDefaults: {
    label: "Use for Uptime's default alerts",
    hint: "Adds it to the organization's default Uptime channels: every monitor on default channels uses it at once, except in projects with their own Uptime alert rule.",
    permission: "uptime.defaults.manage",
    // ponytail: read-modify-write; two admins adding channels in the same second can drop one (shows on Uptime > Alerts).
    apply: async (org, channelId) => {
      const path = `${orgPath(org)}/uptime/alerts/default`;
      const { rule } = await api<{ rule: { channelIds: string[]; onDegraded: boolean; onRecovery: boolean; remindMinutes: number } }>(path);
      if (rule.channelIds.includes(channelId)) return;
      await api(path, { method: "PUT", body: { ...rule, channelIds: [...rule.channelIds, channelId] } });
    },
  },
  alerts: {
    permission: "uptime.settings.manage",
    recommended: "Down, degraded and recovered monitors (the project's alert rule)",
    // Monitors on default channels follow the project's rule, or without one the org's default rule.
    has: async (org, project) => {
      type Rule = { rule: { channelIds: string[]; updatedAt: string | null } };
      const own = (await api<Rule>(`${projectPath(org, project)}/uptime/alerts`)).rule;
      if (own.updatedAt) return own.channelIds.length > 0;
      try {
        return (await api<Rule>(`${orgPath(org)}/uptime/alerts/default`)).rule.channelIds.length > 0;
      } catch {
        return false; // the org default needs uptime.defaults.manage
      }
    },
    create: async (org, project, channels) => {
      await api(`${projectPath(org, project)}/uptime/alerts`, { method: "PUT", body: { channelIds: channels, onDegraded: true, onRecovery: true, remindMinutes: 0 } });
    },
  },
  setupPrompt: async (origin) => (await import("./connect")).integrationPrompt(origin),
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
    { path: "connect", lazy: async () => ({ Component: (await import("./connect")).ConnectPage }) },
  ],
  // Public, outside the dashboard (no sign-in): status pages. "status" is a reserved org slug.
  // Child routes of a status page also work on its custom domain ("/history"; the server lists them in kernel.CustomHost.Paths).
  publicRoutes: [
    {
      path: "status/:slug",
      children: [
        { index: true, lazy: async () => ({ Component: (await import("./public")).PublicStatusPage }) },
        { path: "history", lazy: async () => ({ Component: (await import("./public")).PublicHistoryPage }) },
      ],
    },
  ],
};
