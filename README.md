# Pulseward

Self-hosted developer operations platform: error tracking, observability, application security and uptime monitoring in one Go binary on PostgreSQL.

Status: phase 0 (foundation). Architecture and conventions: [AGENTS.md](AGENTS.md).

## Development

Requirements: Go 1.27, Node 24, pnpm 12, Docker. The UI uses [`@a31labs/rax`](https://github.com/a31labs/rax), linked from a checkout at `../rax` until it is published.

```sh
docker compose up -d                 # optional: Postgres on localhost:5433
cp .env.example .env && set -a && . ./.env && set +a
pnpm install
pnpm run server:dev                  # API on :8080
pnpm run dev                         # dashboard on :5173
pnpm run check                       # lint, typecheck, tests, build
```
