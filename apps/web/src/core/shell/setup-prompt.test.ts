import { describe, expect, it } from "vitest";
import { modules } from "@/modules";
import { setupPrompt } from "./setup-prompt";

const scope = { origin: "https://pw.example.com", org: { slug: "acme", name: "Acme" }, project: { slug: "web", name: "Web" } };

describe("setupPrompt", () => {
  it("joins every product's prompt with this server's URLs", async () => {
    const text = await setupPrompt(modules, scope);
    for (const m of modules) expect(text).toContain(`: ${m.label}**`);
    expect(text).toContain("https://pw.example.com/acme/web/settings/keys");
    expect(text).toContain("OTEL_EXPORTER_OTLP_ENDPOINT=https://pw.example.com/ingest/observe");
    expect(text).toContain("PULSEWARD_SECURITY_ENDPOINT=https://pw.example.com/ingest/security");
    expect(text).not.toMatch(/\{\{[A-Z]+\}\}/);
  });

  it("leaves out products the user cannot see and names the projects page without a project", async () => {
    const text = await setupPrompt(modules.filter((m) => m.id === "uptime"), { ...scope, project: null });
    expect(text).toContain("Part 1 of 1: Uptime");
    expect(text).not.toContain("Sentry SDK for its platform");
    expect(text).toContain("https://pw.example.com/acme/settings/projects");
  });
});
