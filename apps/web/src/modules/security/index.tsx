// SPDX-License-Identifier: AGPL-3.0-only

import { lazy } from "react";
import { Ban, BellRing, FileLock, LayoutDashboard, List, Plug, ShieldCheck, TriangleAlert } from "lucide-react";
import { api, orgPath, projectPath, withQuery } from "@/kernel/api";
import { capitalize } from "@/kernel/format";
import type { InboxItem, ModuleDef } from "@/kernel/module";
import type { Finding, Overview } from "./types";

// Entity page sections load with their page.
const entities = () => import("./entities");

export const security: ModuleDef = {
  id: "security",
  label: "Security",
  description: "Attack detection and response in your apps.",
  icon: ShieldCheck,
  viewPermission: "security.overview.view",
  orgWide: true,
  nav: [
    { label: "Overview", path: "", icon: LayoutDashboard },
    { label: "Findings", path: "findings", icon: TriangleAlert },
    { label: "Events", path: "events", icon: List },
    { label: "Actions", path: "actions", icon: Ban },
    // Per-project configuration (Project API routes).
    { label: "Policy", path: "policies", icon: FileLock, project: true, settings: true },
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "security.alerts.manage", project: true, settings: true },
    { label: "Connect", path: "connect", icon: Plug },
  ],
  summary: async (org, signal, project) => {
    const o = await api<Overview>(`${orgPath(org)}/security/overview?${new URLSearchParams(project ? { project } : {})}`, { signal });
    return {
      setUp: o.setUp,
      items: [
        { label: "open findings", value: o.totals.openFindings, path: "findings", tone: "danger" },
        { label: "events (24 h)", value: o.totals.events, path: "events", trend: o.volume.map((b) => b.total), trendStart: o.volume[0]?.t, trendStep: o.interval },
        { label: "failed sign-ins (24 h)", value: o.totals.failedAuth, path: "events?type=auth.*,api.key.invalid&outcome=failed", trend: o.volume.map((b) => b.failed), trendStart: o.volume[0]?.t, trendStep: o.interval },
      ],
    };
  },
  // Open = open high and critical findings; mine = active (open or acknowledged) and assigned to me.
  // Short IDs (<PROJECT>-SEC-<n>) of visible projects open the finding.
  lookup: (q, projects) => {
    const m = /^([a-z0-9][a-z0-9-]*)-sec-([1-9]\d*)$/i.exec(q);
    return m && projects.includes(m[1]!.toLowerCase()) ? [{ label: q.toUpperCase(), hint: "Finding", path: `findings/${q.toUpperCase()}` }] : [];
  },
  inbox: async (org, signal, { mine, project }) => {
    const list = (q: Record<string, string>) =>
      api<{ findings: Finding[]; nextCursor?: string | null }>(withQuery(`${orgPath(org)}/security/findings`, { ...q, limit: "10", project }), { signal });
    const item = (f: Finding): InboxItem => ({
      id: f.id,
      title: f.title,
      detail: f.rule,
      project: f.project,
      label: capitalize(f.severity),
      tone: f.severity === "critical" ? "danger" : f.severity === "high" ? "warn" : "info",
      since: f.lastSeen,
      path: `findings/${f.shortId}`,
      assignee: f.assignee,
    });
    if (mine) {
      const r = await list({ status: "active", assignee: "me" });
      return { items: r.findings.map(item), more: !!r.nextCursor, links: [{ label: "All active findings assigned to me", path: "findings?status=active&assignee=me" }] };
    }
    const [critical, high] = await Promise.all([list({ status: "open", severity: "critical" }), list({ status: "open", severity: "high" })]);
    const all = [...critical.findings, ...high.findings];
    return {
      items: all.slice(0, 10).map(item),
      more: all.length > 10 || !!critical.nextCursor || !!high.nextCursor,
      links: [
        { label: "Open critical findings", path: "findings?status=open&severity=critical" },
        { label: "Open high findings", path: "findings?status=open&severity=high" },
      ],
    };
  },
  entities: {
    ip: { Section: lazy(() => entities().then((m) => ({ default: m.IpSection }))), markdown: async (ctx) => (await entities()).ipMarkdown(ctx) },
    user: { Section: lazy(() => entities().then((m) => ({ default: m.UserSection }))), markdown: async (ctx) => (await entities()).userMarkdown(ctx) },
  },
  // The SDK takes the endpoint and the key separately (PULSEWARD_SECURITY_ENDPOINT / _KEY).
  ingest: {
    connection: (key, origin) => [
      { label: "PULSEWARD_SECURITY_ENDPOINT", value: `${origin}/ingest/security` },
      { label: "PULSEWARD_SECURITY_KEY", value: key },
    ],
    env: async (key, origin) => (await import("./connect")).snippets(`${origin}/ingest/security`, key).env,
  },
  alerts: {
    permission: "security.alerts.manage",
    recommended: "High and critical findings, when opened or escalated",
    has: async (org, project) => (await api<{ rules: unknown[] }>(`${projectPath(org, project)}/security/alerts/rules`)).rules.length > 0,
    create: async (org, project, channels) => {
      await api(`${projectPath(org, project)}/security/alerts/rules`, {
        method: "POST",
        body: { name: "High severity findings", enabled: true, minSeverity: "high", events: ["finding.opened", "finding.escalated"], channels },
      });
    },
  },
  setupPrompt: async (origin) => (await import("./connect")).integrationPrompt(`${origin}/ingest/security`),
  // Pages load on first visit, so a module adds nothing to the initial bundle.
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./overview")).OverviewPage }) },
    { path: "findings", lazy: async () => ({ Component: (await import("./findings")).FindingsPage }) },
    { path: "findings/:id", lazy: async () => ({ Component: (await import("./findings")).FindingPage }) },
    { path: "events", lazy: async () => ({ Component: (await import("./events")).EventsPage }) },
    { path: "actions", lazy: async () => ({ Component: (await import("./actions")).ActionsPage }) },
    { path: "policies", lazy: async () => ({ Component: (await import("./policies")).PoliciesPage }) },
    { path: "alerts", lazy: async () => ({ Component: (await import("./alerts")).AlertsPage }) },
    { path: "ips/:ip", lazy: async () => ({ Component: (await import("./profiles")).IpPage }) },
    { path: "accounts/:account", lazy: async () => ({ Component: (await import("./profiles")).AccountPage }) },
    { path: "connect", lazy: async () => ({ Component: (await import("./connect")).ConnectPage }) },
  ],
};
