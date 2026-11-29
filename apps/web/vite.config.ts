// SPDX-License-Identifier: AGPL-3.0-only

/// <reference types="vitest/config" />
import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath } from "node:url";
import { existsSync, readdirSync, readFileSync } from "node:fs";

// The Go server (pnpm run server:dev); follows PULSEWARD_ADDR when the .env is exported.
const server =
  process.env.PULSEWARD_API ?? `http://localhost:${(process.env.PULSEWARD_ADDR || ":8080").split(":").pop()}`;

// The integration prompts also go into the build as prompts/<module>.md: the Go server's MCP endpoint
// (core/mcp) hands them to AI assistants. Security's ships with its SDK.
function integrationPrompts(): Plugin {
  const modules = new URL("./src/modules/", import.meta.url);
  const files: Record<string, URL> = { security: new URL("../../packages/security-sdk/INTEGRATION_PROMPT.md", import.meta.url) };
  for (const id of readdirSync(modules)) {
    const f = new URL(`${id}/INTEGRATION_PROMPT.md`, modules);
    if (existsSync(f)) files[id] = f;
  }
  return {
    name: "integration-prompts",
    generateBundle() {
      for (const [id, f] of Object.entries(files)) this.emitFile({ type: "asset", fileName: `prompts/${id}.md`, source: readFileSync(f, "utf8") });
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), integrationPrompts()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  // The Go server embeds this build (apps/server/internal/webui).
  build: { outDir: "../server/internal/webui/dist", emptyOutDir: true },
  // host: true listens on IPv4 and IPv6 like the Go server; plain "localhost" binds only ::1 on some systems.
  server: { host: true, port: Number(process.env.PULSEWARD_DEV_PORT) || 5173, strictPort: true, proxy: { "/api": server, "/ingest": server, "/healthz": server, "/readyz": server } },
  // Above the tests' asyncUtilTimeout (5 s): a page test waits for its lazy route and data, which under
  // the full parallel run took longer than vitest's default 5 s test timeout and failed at random.
  // Half the cores: one worker per core starved the page tests' waits (asyncUtilTimeout) as soon as
  // anything else ran on the machine.
  test: { testTimeout: 15_000, maxWorkers: "50%" },
});
