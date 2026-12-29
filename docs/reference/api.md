---
title: HTTP API and tokens
label: API and tokens
description: Work with your organizations and projects over the HTTP API with a personal API token. Your instance serves the reference and OpenAPI.
order: 10
---

The dashboard uses the HTTP API under `/api/v1/...`. JSON in, JSON out. A personal API token opens what belongs to an organization and its projects; your own account, API tokens and notifications, creating organizations and the instance administration need a signed-in browser session.

## Personal API tokens

Create one under **Account > API tokens**:

- **Access**: the presets **AI assistant** (the default: App setup plus Triage), **App setup** (an assistant setting up an app: projects, keys, channels, monitors, alert rules; no security actions, Security policy changes, members or deletes), **Triage** (read everything; resolve and comment on issues, triage findings, assign incidents), **Security agent** (read everything; comment on security findings and, where the project allows it, block their IP or account for up to 24 hours), **Read only** and **Full access**, or **Custom**: per area plus single permissions. Scopes are permission patterns such as `*.*.view`, `uptime.*` or `tenancy.keys.manage`.
- Optionally restricted to **one organization**, and an **expiry**.
- A token acts as you and can never do more than your account. Changing or resetting your password revokes all your tokens.

```sh
curl -fsS https://pulseward.example.com/api/v1/orgs \
  -H "Authorization: Bearer pwt_..."
```

Tokens are managed only in a signed-in session, so a token can never create another token.

## Reference and OpenAPI

- **Account > API reference** in your instance lists every route and opens an interactive explorer.
- OpenAPI: `https://pulseward.example.com/api/v1/openapi.json` (needs a session or a token).

Conventions:

- `{org}` and `{project}` in paths are slugs. Org-wide product routes (`/orgs/{org}/<product>/...`) cover every project you may see; `?project=<slug>` narrows them.
- Errors look like `{"error": {"code", "message", "fields"}}`. `422` means invalid fields, `404` means missing or not permitted (the same answer on purpose), `409` a conflict.
- Issues, Security findings and Uptime incidents have short IDs: `WEB-42`, `WEB-SEC-12`, `WEB-INC-7` (project and number). Issue routes take the short ID; the routes of a single finding or incident take the short ID or the UUID.
- Secrets you send (channel URLs, monitor passwords) are write-only: responses only say whether one is set.

## API keys (ingest and upload)

Apps do not use personal tokens. They send data with per-project keys: an **ingest** key per product (Errors DSN, Observe, Security, Uptime) and an **upload** key for source maps from CI. Create them under **Project settings > API keys** or on the Connect pages.

## Ingest endpoints

| Product | Endpoint |
|---|---|
| Errors | DSN `https://<key>@pulseward.example.com/ingest/errors/1` |
| Observe | `/ingest/observe` (OTLP/HTTP), gRPC on the server address, plus [shipper endpoints](../connect/observe.md#log-shippers-and-prometheus) |
| Security | `/ingest/security` (`/v1/events`, `/v1/policy`) |
| Uptime heartbeats | `/api/v1/uptime/heartbeat/<token>` |

## Health endpoints

- `GET /healthz`: 200 while the process serves HTTP (liveness).
- `GET /readyz`: 200 when the database answers within 2 seconds, else 503 (readiness).

Both are unauthenticated.

## Security policy

Report vulnerabilities in Pulseward privately: see the [vulnerability disclosure policy](/security-policy/).
