import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath } from "node:url";

// The Go server (pnpm run server:dev); follows PULSEWARD_ADDR when the .env is exported.
const server =
  process.env.PULSEWARD_API ?? `http://localhost:${(process.env.PULSEWARD_ADDR || ":8080").split(":").pop()}`;

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  // The Go server embeds this build (apps/server/internal/webui).
  build: { outDir: "../server/internal/webui/dist", emptyOutDir: true },
  // host: true listens on IPv4 and IPv6 like the Go server; plain "localhost" binds only ::1 on some systems.
  server: { host: true, port: Number(process.env.PULSEWARD_DEV_PORT) || 5173, strictPort: true, proxy: { "/api": server, "/ingest": server, "/healthz": server, "/readyz": server } },
});
