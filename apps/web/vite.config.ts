import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath } from "node:url";

const server = process.env.PULSEWARD_API ?? "http://localhost:8080"; // the Go server (pnpm run server:dev)

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  // The Go server embeds this build (apps/server/internal/webui).
  build: { outDir: "../server/internal/webui/dist", emptyOutDir: true },
  server: { proxy: { "/api": server, "/ingest": server, "/healthz": server, "/readyz": server } },
});
