<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/lockup-horizontal-dark.svg">
    <img src="docs/brand/lockup-horizontal-light.svg" alt="Pulseward" height="64">
  </picture>
</h1>

<p align="center">
  <strong>Errors, observability, app security and uptime in one self-hosted binary.</strong><br>
  One Go process, one PostgreSQL database, the SDKs you already use.
</p>

<p align="center">
  <a href="https://github.com/pulseward/pulseward/actions/workflows/ci.yml"><img src="https://github.com/pulseward/pulseward/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://hub.docker.com/r/pulseward/pulseward"><img src="https://img.shields.io/docker/pulls/pulseward/pulseward" alt="Docker pulls"></a>
  <a href="https://www.npmjs.com/package/@pulseward/security"><img src="https://img.shields.io/npm/v/@pulseward/security?label=%40pulseward%2Fsecurity" alt="npm version of @pulseward/security"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue" alt="License: AGPL-3.0-only"></a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/01-org-overview-dark.webp">
    <img src="docs/images/01-org-overview-light.webp" alt="Pulseward organization overview with Errors, Observe, Security and Uptime panels" width="100%">
  </picture>
</p>

Pulseward is a self-hosted developer operations platform. It brings error tracking, logs and traces, uptime monitoring and attack detection into one dashboard that shares organizations, projects, permissions, alert channels and an audit log.

Your apps keep the official SDKs: point the **Sentry SDK** DSN and the **OpenTelemetry** exporter at Pulseward and you are done. No proprietary agent, no lock-in, and nothing beyond PostgreSQL to run: no Redis, Kafka or ClickHouse.

> Status: 0.x. Expect breaking changes between minor versions (they are listed in the [changelog](CHANGELOG.md)); database migrations are forward-only. Website: <https://pulseward.dev>, docs: <https://pulseward.dev/docs/> (source in [`docs/`](docs/index.md)).

## Products

| | |
|---|---|
| **Errors** | Sentry protocol ingest with the official Sentry SDKs: issues with short IDs, releases, source maps (sentry-cli works), regressions, assignees, comments and rich alert rules (new issue, regression, frequency, spikes, users affected). |
| **Observe** | OTLP backend for logs, traces and metrics over HTTP and gRPC, plus Loki, Elasticsearch `_bulk`, Prometheus remote write and JSON logs. Explore with facets, saved views, live tail, a service map and query alerts. |
| **Security** | Attack detection and response for your apps. The `@pulseward/security` SDK for Node.js (adapters for Next.js, Express, Fastify and Hono) detects and blocks locally (brute force, credential stuffing, probing, scanners, API hammering; other stacks post events over HTTP) and reports to the platform, which correlates across projects and pushes block policies back. |
| **Uptime** | HTTP, TCP, ping, DNS, TLS, gRPC, WebSocket, SMTP, Postgres, MySQL, Redis, content change and heartbeat monitors, incidents, maintenance windows, badges, Prometheus metrics and public status pages (custom domains with automatic certificates through the optional Caddy profile, email subscribers, Atom feed). Imports Uptime Kuma backups (monitors and notifications where they map; skipped ones are listed); Uptime Kuma push URLs work. |

<details>
<summary>More screenshots: Errors, Observe, Security, Uptime</summary>

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/07-errors-stack-trace-dark.webp">
    <img src="docs/images/07-errors-stack-trace-light.webp" alt="Errors issue with the stack trace, source context, releases and tag breakdown" width="100%">
  </picture>
</p>
<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/10-observe-logs-dark.webp">
    <img src="docs/images/10-observe-logs-light.webp" alt="Observe logs with a severity histogram, filters and log records" width="100%">
  </picture>
</p>
<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/18-security-overview-dark.webp">
    <img src="docs/images/18-security-overview-light.webp" alt="Security overview with event volume, failed sign-ins, blocks and open findings" width="100%">
  </picture>
</p>
<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/23-uptime-monitors-dark.webp">
    <img src="docs/images/23-uptime-monitors-light.webp" alt="Uptime monitors list with heartbeat bars, uptime and response times" width="100%">
  </picture>
</p>

</details>

## Highlights

- **One binary, one database.** The Go server embeds the dashboard and runs on PostgreSQL 19. Day-partitioned tables keep retention cheap.
- **Open protocols in.** Sentry and OpenTelemetry SDKs as they are; only the DSN or endpoint changes.
- **Org-wide views.** Every product shows the whole organization with projects as a filter, and shared entity pages for an IP or an end user across products.
- **Alerts everywhere, defined once.** Slack, Discord, Teams, Google Chat, email, PagerDuty, ntfy, Telegram, push notifications to phones and browsers, Alphorn and signed generic webhooks, or a coding agent that opens a pull request (Claude Code, Grok Build, Codex and Gemini through GitHub Actions), with retries and a delivery log.
- **Secure by default.** Roles plus fine-grained grants, passkeys, 2FA, OAuth/OIDC sign-in, org sign-in policies, scoped API tokens, an audit log and an SSRF guard on every outbound check.
- **AI-ready.** Every product has a copyable integration prompt for your coding assistant, and an MCP endpoint lets the assistant create projects, keys, monitors and alert rules for you.

## Built with rax

The dashboard is a React 19 SPA built entirely on [**rax**](https://github.com/a31labs/rax) (`@a31labs/rax`), the a31 labs design system: tables, filter bars, charts, drawers, light and dark mode. Layout uses Tailwind CSS v4, icons come from Lucide.

## Self-hosting with Docker Compose

Requirements: Docker with Compose v2. Nothing to configure for a local try-out. Download [`compose.yaml`](compose.yaml) into an empty directory and start it:

```sh
mkdir pulseward && cd pulseward
curl -fsSLO https://raw.githubusercontent.com/pulseward/pulseward/main/compose.yaml
docker compose up -d --wait
```

Then open <http://localhost:8080/setup> to create the first administrator. Compose pulls `pulseward/pulseward:latest` (pin a release with `PULSEWARD_VERSION=X.Y`), starts PostgreSQL 19, and generates the database password and application encryption key on first use. Pulseward applies its migrations at startup. To update, run `docker compose pull pulseward && docker compose up -d --wait`.

Pulseward has no telemetry. It asks GitHub once a day for the latest release and downloads GeoIP databases monthly; both can be turned off, see [outbound requests](docs/operations.md#update-check). Client IP addresses are stored by default, also [configurable](docs/operations/configuration.md).

For a public installation, set `PULSEWARD_BASE_URL=https://pulseward.example.com` in the environment or Compose file and point your HTTPS reverse proxy at the loopback port (default 8080, configurable with `PULSEWARD_PORT`). Complete setup before opening access to others. OTLP/gRPC requires HTTP/2 forwarding (h2c) from the proxy.

Keep the Compose project name stable and back up the database together with the application encryption key (in the `app-data` volume): without the key, stored secrets cannot be read after a restore. Backup, restore, upgrades, retention, health checks and reverse proxy setup are covered in the [operations guide](docs/operations.md).

To build the image from source instead, run `docker compose up -d --build --wait` in a checkout, or on a host with only the Compose file `PULSEWARD_BUILD_CONTEXT='https://github.com/pulseward/pulseward.git#vX.Y.Z' docker compose up -d --build --wait`.

All settings are environment variables, documented in [`.env.example`](.env.example).

Email is optional: enter your provider's SMTP server under Account > Instance admin (Resend, Brevo, Postmark, Amazon SES or your own server) and send a test email. For automated rollouts set `PULSEWARD_SMTP_HOST`, `PULSEWARD_SMTP_FROM` and the credentials instead (with Compose, in a `.env` file next to `compose.yaml`); the page is then read-only. Pulseward then emails invitations and password reset links ("Forgot password?") and offers Email notification channels. With email, new accounts verify their address (a link mailed at sign-up, or a sign-in provider that vouches for it) before they can accept invitations. Without email, addresses cannot be verified: do not combine `PULSEWARD_OPEN_SIGNUP=true` with an instance that has no SMTP, or anyone can register someone else's address and accept the invitations sent to it.

## Limits

- No session replay, no profiling.
- No published benchmarks yet. Pulseward is built for small teams: one process on one PostgreSQL database.
- The security SDK runs in Node.js-compatible runtimes (Node.js, Next.js, Bun, Deno, Workers through Hono); other stacks send events over HTTP.

## API and AI assistants (MCP)

What you do inside an organization and its projects is also available over the HTTP API (`/api/v1/...`) with a personal API token (your own account, API tokens and notifications, creating organizations and the instance administration need a signed-in browser session). Create one in Account > API tokens, choose its access (full, read only or per area), optionally one organization and an expiry, and send it as `Authorization: Bearer pwt_...`. A token acts as you and can never do more than your account. Account > API reference lists every route and opens an interactive explorer (OpenAPI at `/api/v1/openapi.json`).

The same token connects an AI assistant through the MCP endpoint `<PULSEWARD_BASE_URL>/mcp` (Streamable HTTP). With Claude Code:

```sh
claude mcp add --transport http pulseward https://pulseward.example.com/mcp --header "Authorization: Bearer pwt_..."
```

Then ask the assistant in your app's repository to "set up Pulseward for this app": it reads the integration guides, creates the project, API keys, uptime monitors and alert rules, and wires the app.

## Development

Requirements: Go 1.27, Node 24, pnpm 12, Docker (or your own PostgreSQL 19). Setup, tests and conventions are in [CONTRIBUTING.md](CONTRIBUTING.md); the short version:

```sh
docker compose -f compose.dev.yaml up -d   # optional: Postgres on localhost:5433
cp .env.example .env
pnpm install
pnpm run dev:all                     # API on :8080, dashboard on :5173
pnpm run check                       # lint, typecheck, tests, build
```

| Path | What |
|---|---|
| `apps/server` | Go server: `kernel` (module contract), `core` (auth, tenancy, audit, notify, MCP), `modules` (errors, observe, security, uptime) |
| `apps/web` | React dashboard, embedded into the binary at build time |
| `packages/security-sdk` | `@pulseward/security`, the in-app security SDK (TypeScript, no runtime deps) |

## Contributing

Bug reports, feature ideas and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first, and open an issue before larger changes or new dependencies.

## Community

Questions and ideas go to [GitHub Discussions](https://github.com/pulseward/pulseward/discussions), bugs to [issues](https://github.com/pulseward/pulseward/issues). Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Please report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

Copyright (C) 2026 Armin Reiter. Pulseward (server and dashboard) is licensed under the [GNU Affero General Public License v3.0 only](LICENSE) (SPDX `AGPL-3.0-only`). The security SDK in `packages/security-sdk` is licensed under [MIT](packages/security-sdk/LICENSE) (SPDX `MIT`), so it can be embedded in any application. See [NOTICE](NOTICE). Contributions are accepted under a [CLA](CLA.md).
