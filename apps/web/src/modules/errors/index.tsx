// SPDX-License-Identifier: AGPL-3.0-only

import { lazy } from "react";
import { Navigate } from "react-router";
import { BellRing, Bug, CircleAlert, EyeOff, FileCode, Filter, FolderGit2, LayoutDashboard, List, ListChecks, MessageSquareText, Plug, Tag } from "lucide-react";
import { api, orgPath, withQuery } from "@/kernel/api";
import { capitalize } from "@/kernel/format";
import type { InboxItem, ModuleDef } from "@/kernel/module";
import type { Issue, Overview } from "./types";

// Entity page sections load with their page.
const entities = () => import("./entities");

export const errors: ModuleDef = {
  id: "errors",
  label: "Errors",
  description: "Error tracking with the official Sentry SDKs.",
  icon: Bug,
  viewPermission: "errors.overview.view",
  orgWide: true,
  nav: [
    { label: "Overview", path: "", icon: LayoutDashboard },
    { label: "Issues", path: "issues", icon: CircleAlert },
    { label: "Events", path: "events", icon: List },
    { label: "Releases", path: "releases", icon: Tag },
    { label: "Feedback", path: "feedback", icon: MessageSquareText },
    // Org-wide alert rules with a project filter of their own.
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "errors.settings.manage", settings: true },
    // Per-project configuration (Project API routes).
    { label: "Source maps", path: "sourcemaps", icon: FileCode, permission: "errors.settings.manage", project: true, settings: true },
    { label: "Inbound filters", path: "filters", icon: Filter, permission: "errors.settings.manage", project: true, settings: true },
    { label: "Privacy", path: "privacy", icon: EyeOff, permission: "errors.settings.manage", project: true, settings: true },
    { label: "Issue rules", path: "rules", icon: ListChecks, permission: "errors.settings.manage", project: true, settings: true },
    { label: "Repository", path: "repository", icon: FolderGit2, permission: "errors.settings.manage", project: true, settings: true },
    { label: "Connect", path: "connect", icon: Plug },
  ],
  summary: async (org, signal, project) => {
    const o = await api<Overview>(`${orgPath(org)}/errors/overview?${new URLSearchParams(project ? { project } : {})}`, { signal });
    return {
      setUp: o.setUp,
      items: [
        { label: "unresolved", value: o.unresolved, path: "issues" }, // the issue list defaults to unresolved
        { label: "events (24 h)", value: o.events24h, path: "events", trend: o.hourly.map((b) => b.count), trendStart: o.hourly[0]?.t, trendStep: 3600 },
      ],
    };
  },
  // Open = regressed or new in the last 24 hours (escalating is an alert trigger, not a stored state).
  inbox: async (org, signal, { mine, project }) => {
    const list = (q: string) => api<{ issues: Issue[]; total?: number }>(withQuery(`${orgPath(org)}/errors/issues`, { status: "unresolved", q, limit: 10, project }), { signal });
    const item = (i: Issue, label: string, tone: InboxItem["tone"]): InboxItem => ({
      id: i.id,
      title: i.title,
      detail: i.culprit,
      project: i.project,
      label,
      tone,
      since: i.lastSeen,
      path: `issues/${i.project.toUpperCase()}-${i.number}`,
      assignee: i.assignee,
    });
    const count = (n: number | undefined) => (n === undefined ? "All" : n > 10000 ? "10000+" : String(n));
    if (mine) {
      const r = await list("assigned:me");
      const tone = (l: Issue["level"]): InboxItem["tone"] => (l === "fatal" || l === "error" ? "danger" : l === "warning" ? "warn" : "info");
      return { items: r.issues.map((i) => item(i, capitalize(i.level), tone(i.level))), total: r.total, links: [{ label: `${count(r.total)} unresolved issues assigned to me`, path: "issues?q=assigned%3Ame" }] };
    }
    const [reg, fresh] = await Promise.all([list("is:regressed"), list("age:-24h")]);
    const seen = new Set(reg.issues.map((i) => i.id));
    return {
      items: [...reg.issues.map((i) => item(i, "Regressed", "danger")), ...fresh.issues.filter((i) => !seen.has(i.id)).map((i) => item(i, "New", "warn"))],
      more: (reg.total ?? 0) > reg.issues.length || (fresh.total ?? 0) > fresh.issues.length,
      links: [
        { label: `${count(reg.total)} regressed`, path: "issues?q=is%3Aregressed" },
        { label: `${count(fresh.total)} new in the last 24 hours`, path: "issues?q=age%3A-24h" },
      ],
    };
  },
  // A short ID (WEB-42) of a project the user may see opens its issue.
  lookup: (q, projects) => {
    const m = /^([a-z0-9][a-z0-9-]*)-([1-9]\d*)$/i.exec(q);
    return m && projects.includes(m[1]!.toLowerCase()) ? [{ label: q.toUpperCase(), hint: "Issue", path: `issues/${q.toUpperCase()}` }] : [];
  },
  entities: {
    ip: { Section: lazy(() => entities().then((m) => ({ default: m.IpSection }))), markdown: async (ctx) => (await entities()).ipMarkdown(ctx) },
    user: { Section: lazy(() => entities().then((m) => ({ default: m.UserSection }))), markdown: async (ctx) => (await entities()).userMarkdown(ctx) },
  },
  // The Sentry SDK derives the ingest URL from the DSN: <origin>/ingest/errors/api/<id>/envelope/.
  // The key alone identifies the project; the trailing project ID only has to be numeric.
  ingest: {
    connection: (key, origin) => [{ label: "DSN", value: `${origin.replace("://", `://${key}@`)}/ingest/errors/1` }],
    env: async (key, origin) => {
      const c = await import("./connect");
      return c.envFile(c.dsnFor(key, origin));
    },
    upload: {
      label: "source maps",
      env: async (key, origin, { org, project }) => (await import("./connect")).uploadEnv(origin, key, org, project),
      // sentry-cli and the Sentry bundler plugins append /api/0/... to SENTRY_URL (served at the root).
      connection: (key, origin) => [
        { label: "SENTRY_URL", value: origin },
        { label: "SENTRY_AUTH_TOKEN", value: key },
      ],
    },
  },
  alerts: {
    permission: "errors.settings.manage",
    recommended: "New issues and regressions",
    // Rules are org-wide with a project filter: one for every project (empty) or naming this one counts.
    has: async (org, project) =>
      (await api<{ rules: { projects: string[] }[] }>(`${orgPath(org)}/errors/alerts/rules`)).rules.some((r) => r.projects.length === 0 || r.projects.includes(project)),
    create: async (org, project, channels) => {
      await api(`${orgPath(org)}/errors/alerts/rules`, {
        method: "POST",
        body: { name: `New issues and regressions (${project})`, enabled: true, projects: [project], triggers: [{ type: "new_issue" }, { type: "regression" }], filters: {}, channels },
      });
    },
  },
  setupPrompt: async (origin) => (await import("./connect")).integrationPrompt(origin),
  // Pages load on first visit, so a module adds nothing to the initial bundle.
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./overview")).OverviewPage }) },
    { path: "issues", lazy: async () => ({ Component: (await import("./issues")).IssuesPage }) },
    // :issue is the short ID (WEB-42).
    { path: "issues/:issue", lazy: async () => ({ Component: (await import("./issue")).IssuePage }) },
    { path: "events", lazy: async () => ({ Component: (await import("./lists")).EventsPage }) },
    { path: "releases", lazy: async () => ({ Component: (await import("./lists")).ReleasesPage }) },
    { path: "connect", lazy: async () => ({ Component: (await import("./connect")).ConnectPage }) },
    { path: "releases/:version", lazy: async () => ({ Component: (await import("./release")).ReleasePage }) },
    { path: "feedback", lazy: async () => ({ Component: (await import("./feedback")).FeedbackPage }) },
    { path: "alerts", lazy: async () => ({ Component: (await import("./alerts")).AlertsPage }) },
    { path: "sourcemaps", lazy: async () => ({ Component: (await import("./sourcemaps")).SourceMapsPage }) },
    { path: "filters", lazy: async () => ({ Component: (await import("./filters")).FiltersPage }) },
    { path: "privacy", lazy: async () => ({ Component: (await import("./privacy")).PrivacyPage }) },
    { path: "rules", lazy: async () => ({ Component: (await import("./rules")).IssueRulesPage }) },
    { path: "repository", lazy: async () => ({ Component: (await import("./repository")).RepositoryPage }) },
    // The former per-project settings page only held what Connect shows (DSN, SDK setup).
    { path: "settings", element: <Navigate to="../connect" replace /> },
  ],
};
