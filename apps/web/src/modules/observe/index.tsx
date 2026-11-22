import { Activity } from "lucide-react";
import type { ModuleDef } from "@/kernel/module";

// Pages load on first visit, so a module adds nothing to the initial bundle.
const placeholder = (title: string) => ({
  lazy: async () => {
    const { Placeholder } = await import("./pages");
    return { element: <Placeholder title={title} /> };
  },
});

export const observe: ModuleDef = {
  id: "observe",
  label: "Observe",
  description: "Logs, traces and metrics over OpenTelemetry (OTLP).",
  icon: Activity,
  viewPermission: "observe.overview.view",
  nav: [
    { label: "Overview", path: "" },
    { label: "Logs", path: "logs" },
    { label: "Traces", path: "traces" },
    { label: "Metrics", path: "metrics" },
    { label: "Dashboards", path: "dashboards" },
    { label: "Services", path: "services" },
  ],
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./pages")).Home }) },
    { path: "logs", ...placeholder("Logs") },
    { path: "traces", ...placeholder("Traces") },
    { path: "metrics", ...placeholder("Metrics") },
    { path: "dashboards", ...placeholder("Dashboards") },
    { path: "services", ...placeholder("Services") },
  ],
};
