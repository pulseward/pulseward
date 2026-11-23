# Pulseward

Self-hosted developer operations platform: error tracking, observability, application security and uptime monitoring in one Go binary on PostgreSQL.

Status: phase 0 (foundation). Architecture and conventions: [AGENTS.md](AGENTS.md).

## Self-hosting with Docker Compose

Requirements: Docker with Compose v2. Nothing to configure for a local try-out. From the repository root, run:

```sh
docker compose up -d --build --wait
```

The first build takes a few minutes. Then open <http://localhost:8080/setup> to create the first administrator. Compose builds the dashboard and server, starts PostgreSQL 18, and generates the database password and application encryption key on first use. Pulseward applies its migrations at startup. To update, pull the new source and run the same Compose command again.

For a public installation, set `PULSEWARD_BASE_URL=https://pulseward.example.com` in the environment or Compose file and point your HTTPS reverse proxy at the loopback port (default 8080, configurable with `PULSEWARD_PORT`). Complete setup before opening access to others. OTLP/gRPC requires HTTP/2 forwarding (h2c) from the proxy.

Keep the Compose project name stable and back up PostgreSQL together with the `app-data` and `db-auth` volumes. The application encryption key is required to read stored secrets after restoring a database.

To build on a host with only the Compose file, copy `compose.yaml` there and run `PULSEWARD_BUILD_CONTEXT='https://your-git-host/owner/pulseward.git#release-tag' docker compose up -d --build --wait`. Use a Git URL and revision accessible to the builder that contains the Dockerfile.

Once the image is published on Docker Hub, copy only `compose.yaml` to the host, replace the `build:` line with `image: pulseward/pulseward:<version>`, and run `docker compose up -d --wait`.

## Development

Requirements: Go 1.27, Node 24, pnpm 12, Docker. The UI uses [`@a31labs/rax`](https://github.com/a31labs/rax), packed into `third_party/` until it is published.

```sh
docker compose -f compose.dev.yml up -d   # optional: Postgres on localhost:5433
cp .env.example .env && set -a && . ./.env && set +a
pnpm install
pnpm run server:dev                  # API on :8080
pnpm run dev                         # dashboard on :5173
pnpm run check                       # lint, typecheck, tests, build
```
