---
title: What is Pulseward
label: What is Pulseward
description: Open source monitoring for your web apps that you host yourself. Install it, connect one app, then add the rest.
order: 0
---

Pulseward is an open source, self-hosted developer operations platform. It puts four products into one dashboard with one login and one set of alerts:

- **[Errors](connect/errors.md)**: error tracking that works with the official Sentry SDKs. Only the DSN changes.
- **[Observe](connect/observe.md)**: logs, traces and metrics over OTLP (HTTP and gRPC), plus Loki push, Elasticsearch `_bulk`, Prometheus remote write and JSON logs.
- **[Security](connect/security.md)**: the `@pulseward/security` SDK detects and blocks brute force, credential stuffing and scanners inside Node.js apps; other stacks send events over HTTP.
- **[Uptime](connect/uptime.md)**: HTTP, TCP, ping, DNS, TLS, gRPC, WebSocket, SMTP, database, content change and heartbeat monitors, incidents and public status pages. Imports Uptime Kuma backups.

All products share organizations, projects, roles, [notification channels](connect/alerts.md) and one audit log. It runs as one Go binary on PostgreSQL: no Redis, Kafka or ClickHouse.

<ul class="start">
  <li><a href="/docs/getting-started/install/"><strong>1. Install with Docker Compose</strong><span>Two containers, nothing else to run</span></a></li>
  <li><a href="/docs/getting-started/first-steps/"><strong>2. Connect your first app</strong><span>Organization, project, keys, Connect page</span></a></li>
</ul>

## Concepts

- **Organization**: holds projects and members. Roles and per-project grants decide who sees what.
- **Project**: one per application. It groups the app's errors, telemetry, security events and monitors, and starts with `production`, `staging` and `development` environments.
- **API keys** (per project and product): ingest keys for apps to send data, upload keys for source maps from CI.
- **Personal API tokens** (per user): for the [HTTP API](reference/api.md) and [MCP](ai/mcp.md).

## Status and limits

Pulseward is 0.x: expect breaking changes between minor versions, and database migrations only go forward. It is built for small teams, not terabytes. There are no published benchmarks yet. Errors has no session replay, profiling or performance monitoring (traces go to Observe). Uptime checks run from your Pulseward server, so from one location.

## Help

- Questions and ideas: [GitHub Discussions](https://github.com/pulseward/pulseward/discussions)
- Bugs: [GitHub issues](https://github.com/pulseward/pulseward/issues)
- Vulnerabilities: [vulnerability disclosure policy](/security-policy/)
