import { BellRing, Bug, CircleAlert, LayoutDashboard, List, Settings, Tag } from "lucide-react";
import type { ModuleDef } from "@/kernel/module";

export const errors: ModuleDef = {
  id: "errors",
  label: "Errors",
  description: "Error tracking for your apps, using the official Sentry SDKs.",
  icon: Bug,
  viewPermission: "errors.overview.view",
  nav: [
    { label: "Overview", path: "", icon: LayoutDashboard },
    { label: "Issues", path: "issues", icon: CircleAlert },
    { label: "Events", path: "events", icon: List },
    { label: "Releases", path: "releases", icon: Tag },
    { label: "Alerts", path: "alerts", icon: BellRing, permission: "errors.settings.manage" },
    { label: "Settings", path: "settings", icon: Settings, permission: "errors.settings.manage" },
  ],
  // The Sentry SDK derives the ingest URL from the DSN: <origin>/ingest/errors/api/<id>/envelope/.
  // The key alone identifies the project; the trailing project ID only has to be numeric.
  ingest: {
    connection: (key, origin) => [{ label: "DSN", value: `${origin.replace("://", `://${key}@`)}/ingest/errors/1` }],
    upload: { label: "source maps" },
  },
  // Pages load on first visit, so a module adds nothing to the initial bundle.
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./overview")).OverviewPage }) },
    { path: "issues", lazy: async () => ({ Component: (await import("./issues")).IssuesPage }) },
    { path: "issues/:number", lazy: async () => ({ Component: (await import("./issue")).IssuePage }) },
    { path: "events", lazy: async () => ({ Component: (await import("./lists")).EventsPage }) },
    { path: "releases", lazy: async () => ({ Component: (await import("./lists")).ReleasesPage }) },
    { path: "alerts", lazy: async () => ({ Component: (await import("./alerts")).AlertsPage }) },
    { path: "settings", lazy: async () => ({ Component: (await import("./settings")).SettingsPage }) },
  ],
};
