# Pulseward

**Errors, observability, app security and uptime in one self-hosted binary.** One Go process, one PostgreSQL database, the SDKs you already use.

![Pulseward organization overview with Errors, Observe, Security and Uptime panels](https://raw.githubusercontent.com/pulseward/.github/main/profile/images/01-org-overview-light.webp)

- **Errors**: works with the official Sentry SDKs (only the DSN points at Pulseward): issues, releases, source maps, regressions, alert rules.
- **Observe**: OTLP backend for logs, traces and metrics (HTTP and gRPC), plus Loki, Elasticsearch `_bulk`, Prometheus remote write and JSON logs.
- **Security**: attack detection and response with the `@pulseward/security` SDK for Node.js, or events over HTTP from any stack.
- **Uptime**: HTTP, TCP, ping, DNS, TLS, gRPC, database and heartbeat monitors, incidents and public status pages. Imports Uptime Kuma backups; Uptime Kuma push URLs work.

Nothing else to run: no Redis, Kafka or ClickHouse.

## Tags

| Tag | What |
|---|---|
| `latest` | the newest release |
| `X.Y` | the newest patch of a release line (e.g. `0.6`), recommended for production |
| `X.Y.Z` | one exact release |

Images for `linux/amd64` and `linux/arm64`. The same tags are on `ghcr.io/pulseward/pulseward`.

## Quick start with Docker Compose

Save the file below as `compose.yaml` in an empty directory and start it:

```sh
docker compose up -d --wait
```

Open <http://localhost:8080/setup> and create the first administrator. Compose starts PostgreSQL 19 and generates the database password and the encryption key on first start; Pulseward applies its migrations at startup.

```yaml
{{COMPOSE}}
```

Update: `docker compose pull pulseward && docker compose up -d --wait`.

For a public installation set `PULSEWARD_BASE_URL=https://pulseward.example.com` (in a `.env` file next to `compose.yaml`) and point your HTTPS reverse proxy at `127.0.0.1:8080`, or start the bundled Caddy with `docker compose --profile caddy up -d --wait` and `PULSEWARD_TRUST_PROXY=true`.

## Running the image on its own

With a PostgreSQL 19 database you already have:

```sh
docker run -d --name pulseward -p 8080:8080 \
  -e DATABASE_URL='postgres://pulseward:secret@db.example.com:5432/pulseward' \
  -e PULSEWARD_BASE_URL='https://pulseward.example.com' \
  -v pulseward-data:/var/lib/pulseward \
  pulseward/pulseward:latest
```

| | |
|---|---|
| Port | `8080` (HTTP/1.1 and cleartext HTTP/2 for OTLP/gRPC) |
| Volume | `/var/lib/pulseward`: the generated `PULSEWARD_SECRET_KEY` (when you do not set one) and GeoIP databases |
| Health | `/healthz` (live), `/readyz` (ready, checks the database) |
| User | runs as `10001:10001` |

**Back up the secret key with the database.** Without `PULSEWARD_SECRET_KEY` (or the volume that holds it) stored secrets such as 2FA, notification URLs and monitor credentials cannot be read after a restore.

## Configuration

Everything is set by environment variables. The most common:

| Variable | Default | What |
|---|---|---|
| `DATABASE_URL` | | PostgreSQL connection URL (required) |
| `PULSEWARD_BASE_URL` | `http://localhost:8080` | public URL of the dashboard, used in links, DSNs and emails |
| `PULSEWARD_SECRET_KEY` | generated into the volume | key for encrypted secrets |
| `PULSEWARD_TRUST_PROXY` | `false` | `true` behind one reverse proxy (client IPs from `X-Forwarded-For`), or the number of proxies, e.g. `2` with Cloudflare in front |
| `PULSEWARD_OPEN_SIGNUP` | `false` | allow anyone to register |
| `PULSEWARD_SMTP_HOST`, `_PORT`, `_USERNAME`, `_PASSWORD`, `_FROM`, `_TLS` | | email; can also be set on the admin page instead |
| `PULSEWARD_ERRORS_RETENTION_DAYS` | `90` | also `_OBSERVE_` (14), `_UPTIME_` (30), `_SECURITY_` (30) |
| `PULSEWARD_UPDATE_CHECK` | `true` | daily check for a newer release (sends only the version) |

OAuth/OIDC sign-in, rate limits, privacy switches and every other variable are listed in [`.env.example`](https://github.com/pulseward/pulseward/blob/main/.env.example).

## Links

- Source and full documentation: <https://github.com/pulseward/pulseward>
- Website: <https://pulseward.dev>
- Security SDK: [`@pulseward/security`](https://www.npmjs.com/package/@pulseward/security)

License: AGPL-3.0-only (server and dashboard), MIT (security SDK).
