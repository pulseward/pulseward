import { Globe, HeartPulse, History, Radar, Radio } from "lucide-react";
import type { ModuleDef } from "@/kernel/module";

// Pages load on first visit, so a module adds nothing to the initial bundle.
const placeholder = (title: string) => ({
  lazy: async () => {
    const { Placeholder } = await import("./pages");
    return { element: <Placeholder title={title} /> };
  },
});

export const uptime: ModuleDef = {
  id: "uptime",
  label: "Uptime",
  description: "HTTP monitors, heartbeats and public status pages.",
  icon: Radar,
  viewPermission: "uptime.overview.view",
  nav: [
    { label: "Monitors", path: "", icon: Radio },
    { label: "Heartbeats", path: "heartbeats", icon: HeartPulse },
    { label: "Status pages", path: "status-pages", icon: Globe },
    { label: "History", path: "history", icon: History },
  ],
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./pages")).Home }) },
    { path: "heartbeats", ...placeholder("Heartbeats") },
    { path: "status-pages", ...placeholder("Status pages") },
    { path: "history", ...placeholder("History") },
  ],
};
