import { lazy } from "react";
import { BellRing, Bug, CircleAlert, FileCode, LayoutDashboard, List, MessageSquareText, Plug, Settings, Tag } from "lucide-react";
import { api, orgPath } from "@/kernel/api";
import type { ModuleDef } from "@/kernel/module";
import type { Overview } from "./types";

// Entity page sections load with their page.
const entities = () => import("./entities");

export const errors: ModuleDef = {
  id: "errors",
  label: "Errors",
  description: "Error tracking for your apps, using the official Sentry SDKs.",
  icon: Bug,
  viewPermission: "errors.overview.view",
  orgWide: true,
  nav: [
    { label: "Overview", path: "", icon: LayoutDashboard },
    { label: "Issues", path: "issues", icon: CircleAlert },
    { label: "Events", path: "events", icon: List },
    { label: "Releases", path: "releases", icon: Tag },
    { label: "Feedback", path: "feedback", icon: MessageSquareText },
    { label: "Connect", path: "connect", icon: Plug },
    // Org-wide alert rules with a project filter of their own.
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "errors.settings.manage" },
    // Per-project configuration (Project API routes).
    { label: "Source maps", path: "sourcemaps", icon: FileCode, permission: "errors.settings.manage", project: true },
    { label: "Settings", path: "settings", icon: Settings, permission: "errors.settings.manage", project: true },
  ],
  summary: async (org, signal, project) => {
    const o = await api<Overview>(`${orgPath(org)}/errors/overview?${new URLSearchParams(project ? { project } : {})}`, { signal });
    return [
      { label: "unresolved", value: o.unresolved, path: "issues" }, // the issue list defaults to unresolved
      { label: "events (24 h)", value: o.events24h, path: "events", trend: o.hourly.map((b) => b.count), trendStart: o.hourly[0]?.t, trendStep: 3600 },
    ];
  },
  entities: {
    ip: { Section: lazy(() => entities().then((m) => ({ default: m.IpSection }))), markdown: async (ctx) => (await entities()).ipMarkdown(ctx) },
    user: { Section: lazy(() => entities().then((m) => ({ default: m.UserSection }))), markdown: async (ctx) => (await entities()).userMarkdown(ctx) },
  },
  // The Sentry SDK derives the ingest URL from the DSN: <origin>/ingest/errors/api/<id>/envelope/.
  // The key alone identifies the project; the trailing project ID only has to be numeric.
  ingest: {
    connection: (key, origin) => [{ label: "DSN", value: `${origin.replace("://", `://${key}@`)}/ingest/errors/1` }],
    upload: {
      label: "source maps",
      // sentry-cli and the Sentry bundler plugins append /api/0/... to SENTRY_URL (served at the root).
      connection: (key, origin) => [
        { label: "SENTRY_URL", value: origin },
        { label: "SENTRY_AUTH_TOKEN", value: key },
      ],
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
    { path: "settings", lazy: async () => ({ Component: (await import("./settings")).SettingsPage }) },
  ],
};
