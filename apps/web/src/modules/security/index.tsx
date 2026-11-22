import { ShieldCheck } from "lucide-react";
import type { ModuleDef } from "@/kernel/module";

// Pages load on first visit, so a module adds nothing to the initial bundle.
const placeholder = (title: string) => ({
  lazy: async () => {
    const { Placeholder } = await import("./pages");
    return { element: <Placeholder title={title} /> };
  },
});

export const security: ModuleDef = {
  id: "security",
  label: "Security",
  description: "Attack detection and response through the Pulseward security SDK.",
  icon: ShieldCheck,
  viewPermission: "security.overview.view",
  nav: [
    { label: "Overview", path: "" },
    { label: "Events", path: "events" },
    { label: "Detections", path: "detections" },
    { label: "Findings", path: "findings" },
    { label: "Actions", path: "actions" },
    { label: "Policies", path: "policies" },
    { label: "Integrations", path: "integrations" },
  ],
  ingest: {},
  routes: [
    { index: true, lazy: async () => ({ Component: (await import("./pages")).Home }) },
    { path: "events", ...placeholder("Events") },
    { path: "detections", ...placeholder("Detections") },
    { path: "findings", ...placeholder("Findings") },
    { path: "actions", ...placeholder("Actions") },
    { path: "policies", ...placeholder("Policies") },
    { path: "integrations", ...placeholder("Integrations") },
  ],
};
