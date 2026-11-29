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
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "security.settings.manage", project: true, settings: true },
    { label: "Connect", path: "connect", icon: Plug },
  ],
  summary: async (org, signal, project) => {
    const o = await api<Overview>(`${orgPath(org)}/security/overview?${new URLSearchParams(project ? { project } : {})}`, { signal });
    return {
      setUp: o.setUp,
      items: [
        { label: "open findings", value: o.totals.openFindings, path: "findings", tone: "danger" },
        { label: "events (24 h)", value: o.totals.events, path: "events", trend: o.volume.map((b) => b.total), trendStart: o.volume[0]?.t, trendStep: o.interval },
        { label: "failed sign-ins (24 h)", value: o.totals.failedAuth, path: "events?outcome=failed", trend: o.volume.map((b) => b.failed), trendStart: o.volume[0]?.t, trendStep: o.interval },
      ],
    };
  },
  // Open = open high and critical findings; mine = active (open or acknowledged) and assigned to me.
  inbox: async (org, signal, { mine, project }) => {
    const list = (q: Record<string, string>) => api<{ findings: Finding[] }>(withQuery(`${orgPath(org)}/security/findings`, { ...q, project }), { signal }).then((r) => r.findings);
    const item = (f: Finding): InboxItem => ({
      id: f.id,
      title: f.title,
      detail: f.rule,
      project: f.project,
      label: capitalize(f.severity),
      tone: f.severity === "critical" ? "danger" : f.severity === "high" ? "warn" : "info",
      since: f.lastSeen,
      path: `findings/${f.id}`,
      assignee: f.assignee,
    });
    if (mine) return { items: (await list({ status: "active", assignee: "me" })).slice(0, 10).map(item), links: [{ label: "All active findings assigned to me", path: "findings?status=active&assignee=me" }] };
    const [critical, high] = await Promise.all([list({ status: "open", severity: "critical" }), list({ status: "open", severity: "high" })]);
    return {
      items: [...critical, ...high].slice(0, 10).map(item),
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
    permission: "security.settings.manage",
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
