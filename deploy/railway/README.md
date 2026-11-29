# Railway template

How the Railway one-click template is built. It mirrors `compose.yaml`: the published image plus PostgreSQL, no build. A template is created from a configured project (`railway templates create --project <id>`, or Project settings > Generate template in the dashboard) and published from there; nothing in this folder is read by Railway.

## Services

### `Postgres`

- Source: Docker image `postgres:19`. Do not use Railway's database template unless its major version is at least 18 (Pulseward uses the built-in `uuidv7()`).
- Volume mounted at `/var/lib/postgresql` (Postgres 18+ keeps its data in `<major>/docker` below it).
- Variables:

  | Variable | Value |
  |---|---|
  | `POSTGRES_USER` | `pulseward` |
  | `POSTGRES_DB` | `pulseward` |
  | `POSTGRES_PASSWORD` | `${{secret(32)}}` |

- No public domain and no TCP proxy: only the app reaches it, over the private network.

### `Pulseward`

- Source: Docker image `pulseward/pulseward:latest` (or a release line such as `0.6` to stay on its patch releases).
- Volume mounted at `/var/lib/pulseward`. On first start the entrypoint generates `PULSEWARD_SECRET_KEY` into it (as with `compose.yaml`); the GeoIP databases are kept there too. Losing the volume makes stored secrets (2FA, channel URLs, monitor credentials) unreadable, so say so in the template description.
- Public domain (Railway-generated or custom), target port `8080`.
- Healthcheck path `/readyz`.
- Variables:

  | Variable | Value |
  |---|---|
  | `DATABASE_URL` | `postgres://pulseward:${{Postgres.POSTGRES_PASSWORD}}@${{Postgres.RAILWAY_PRIVATE_DOMAIN}}:5432/pulseward` |
  | `PULSEWARD_BASE_URL` | `https://${{RAILWAY_PUBLIC_DOMAIN}}` |
  | `PULSEWARD_TRUST_PROXY` | `true` (Railway's edge terminates TLS and sets `X-Forwarded-*`) |
  | `RAILWAY_RUN_UID` | `0` (Railway mounts volumes owned by root; the image runs as UID 10001 and could not write the key otherwise) |

  Optional, offered as empty template variables: the `PULSEWARD_SMTP_*` variables (or set SMTP later on the admin page) and `PULSEWARD_SECURITY_CONTACT`. Everything else is in [docs/operations/configuration.md](../../docs/operations/configuration.md).

## Limits to name in the template description

- OTLP/gRPC needs HTTP/2 to the backend, which Railway's proxy does not forward: apps send OTLP over HTTP (`/ingest/observe`), which every OpenTelemetry SDK and the Collector support.
- Status pages on custom domains: each domain is added to the service by hand in Railway (it issues the certificate); the bundled Caddy with on-demand certificates is a `compose.yaml` feature.
- Ping monitors need `net.ipv4.ping_group_range` to include the container's group, which Railway may not allow: they then report down with a clear message; use TCP or HTTP monitors.

## Test before publishing

1. Deploy the template into a fresh project; both services become healthy.
2. `https://<domain>/setup` opens; create the first account.
3. Restart the Pulseward service: you stay signed in and a saved notification channel still opens (the key survived in the volume).
4. Send a test error with a Sentry SDK and a test log over OTLP/HTTP; both show up.
