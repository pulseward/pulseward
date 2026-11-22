import { Bug } from "lucide-react";
import type { ModuleDef } from "@/kernel/module";

// Pages load on first visit, so a module adds nothing to the initial bundle.
const placeholder = (title: string) => ({
  lazy: async () => {
    const { Placeholder } = await import("./pages");
    return { element: <Placeholder title={title} /> };
  },
});

export const errors: ModuleDef = {
  id: "errors",
  label: "Errors",
  description: "Error tracking for your apps, using the official Sentry SDKs.",
  icon: Bug,
  viewPermission: "errors.overview.view",
  nav: [
    { label: "Overview", path: "" },
    { label: "Issues", path: "issues" },
    { label: "Events", path: "events" },
    { label: "Releases", path: "releases" },
    { label: "Settings", path: "settings", permission: "errors.settings.manage" },
  ],
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./pages")).Home }) },
    { path: "issues", ...placeholder("Issues") },
    { path: "events", ...placeholder("Events") },
    { path: "releases", ...placeholder("Releases") },
    { path: "settings", ...placeholder("Settings") },
  ],
};
