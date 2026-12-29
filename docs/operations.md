# Operations

Running a Pulseward installation: backups, restores, upgrades, disk usage, PostgreSQL tuning, health checks and reverse proxies. Commands assume the Docker Compose setup from the README (`compose.yaml`, project name `pulseward-host`) and are run from the directory that holds `compose.yaml`.

## What holds state

| What | Where (Compose) | Back up? |
| --- | --- | --- |
| PostgreSQL database `pulseward` (user `pulseward`) | volume `pulseward-host_pgdata` | yes, with `pg_dump` |
| `PULSEWARD_SECRET_KEY` | file `/var/lib/pulseward/secret-key` in volume `pulseward-host_app-data`, generated on first start (unless you set the variable yourself) | **yes**, once and after any change |
| Database password | volume `pulseward-host_db-auth`, generated on first start | no: a dump carries no role passwords, a fresh install generates a new one |
| GeoIP databases | `/var/lib/pulseward/geoip` (downloaded), or the files of `PULSEWARD_GEOIP_DB` | optional, re-downloadable |
| Your configuration (environment, Compose overrides) | your files | yes |

The secret key encrypts two-factor secrets, notification channel URLs and secrets, uptime monitor credentials and header values, the SMTP password entered in the dashboard and the archives' S3 secret keys, and keys the IP hashes of security events. A database restored without its key works, but every one of those secrets is unreadable: users must set up 2FA again, channels, monitor credentials, the SMTP password and archive keys must be re-entered, push notifications turned on again on every device. Keep a copy of the key apart from the database dumps (for example in a password manager).

## Backup

Database (custom format, compressed, consistent while the app runs):

```sh
docker compose exec -T postgres pg_dump -U pulseward -d pulseward -Fc > pulseward-$(date +%F).dump
```

Secret key (once; it never changes unless you change it):

```sh
docker compose exec -T pulseward cat /var/lib/pulseward/secret-key > pulseward-secret-key
chmod 600 pulseward-secret-key
```

How often: daily is a good default, from cron on the host, keeping for example 7 daily and 4 weekly dumps off the host. Always take one right before an upgrade. Telemetry tables (Observe) dominate the size; if dumps get large, the retention settings below are the lever.

## Restore

Into the existing installation (replaces all data):

```sh
docker compose stop pulseward
docker compose exec -T postgres dropdb -U pulseward --force pulseward
docker compose exec -T postgres createdb -U pulseward pulseward
docker compose exec -T postgres pg_restore -U pulseward -d pulseward --no-owner --exit-on-error < pulseward-2026-01-31.dump
docker compose up -d --wait
```

Into a fresh Compose install (new host, or after losing the volumes): restore the key before the app's first start, so the entrypoint keeps it instead of generating a new one.

```sh
docker compose up -d --wait postgres
docker compose run --rm --no-deps -T --entrypoint sh pulseward -c 'umask 077; cat > /var/lib/pulseward/secret-key' < pulseward-secret-key
docker compose exec -T postgres pg_restore -U pulseward -d pulseward --no-owner --exit-on-error < pulseward-2026-01-31.dump
docker compose up -d --wait
```

If the app was already started on the fresh install, run the `secret-key` command above (it overwrites the generated key), then the steps of the existing-installation restore.

Restore with the same Pulseward version that made the dump, or a newer one (it migrates on start), never an older one.

### Restore test

A backup you never restored is a hope. Every few months, restore into a throwaway Compose project on another port and sign in:

```sh
export COMPOSE_PROJECT_NAME=pulseward-restore-test PULSEWARD_PORT=8099
# run the fresh-install restore steps above; before the last one (`up`), stop the copy from alerting people,
# checking your services a second time and overwriting files in your archive:
docker compose exec -T postgres psql -U pulseward -d pulseward <<'SQL'
UPDATE notify.channels SET enabled = false;
UPDATE mail.outbox SET status = 'failed' WHERE status = 'pending';
UPDATE uptime.monitors SET paused = true;
DELETE FROM archive.targets;
SQL
# then the last step, and:
curl -fsS http://127.0.0.1:8099/readyz && echo ready
# sign in at http://127.0.0.1:8099 and open a notification channel or a monitor with credentials:
# if they load, the key matches the dump
docker compose down -v
unset COMPOSE_PROJECT_NAME PULSEWARD_PORT
```

## Upgrade

Migrations run on every start and are forward-only: there is no downgrade.

1. Read the release notes ([CHANGELOG.md](../CHANGELOG.md)).
2. Back up the database (see above).
3. Update:
   - Published image (the default): set `PULSEWARD_VERSION` to the new release (for example `PULSEWARD_VERSION=0.2` in the `.env` next to `compose.yaml`) or keep a moving tag (`X.Y`, `latest`), then `docker compose pull pulseward && docker compose up -d --wait`.
   - Built from source: `git pull` (or check out the release tag), then `docker compose up -d --build --wait`.
4. Check the version: `docker compose exec pulseward pulseward version` (signed-in users also get it from `GET /api/v1/version`; instance admins see it under Account > Instance admin).

### Update check

Pulseward has no telemetry. The one outbound request to the Pulseward project is the update check: once a day (first a few minutes after start) the server sends `GET https://api.github.com/repos/pulseward/pulseward/releases/latest` with the header `User-Agent: pulseward/<version>` and nothing else (no instance ID, no query, no cookies, no usage data). When a newer release exists, instance admins see "Update" next to the version in the sidebar and a notice under Account > Instance admin. Development builds (no release version) never ask. Turn it off with `PULSEWARD_UPDATE_CHECK=false` (with Compose in a [`compose.override.yaml`](operations/configuration.md)); the startup log says whether it is on.

### Other outbound requests

Besides the update check, the server only downloads public data it needs, never sending anything about your instance beyond `User-Agent: pulseward/<version>`:

- GeoIP: DB-IP's free City and ASN Lite databases, monthly (unless `PULSEWARD_GEOIP_DB` names your own files or is `off`).
- Security IP reputation, only while at least one project turned it on (Security > Policy, off by default): once a day `https://check.torproject.org/torbulkexitlist`, `https://www.spamhaus.org/drop/drop_v4.json`, `https://www.spamhaus.org/drop/drop_v6.json` and `https://feodotracker.abuse.ch/downloads/ipblocklist_recommended.txt` (a failed download is retried after an hour, never sooner). Each download is claimed in the database first, so with several instances a list is still fetched at most once an hour; the lists are stored in the database and every instance reads them from there. A download that does not parse as the expected list keeps the previous entries. Spamhaus DROP comes under its own terms, which apply to you as the operator: see [Countries and IP reputation](connect/security.md#countries-and-ip-reputation).

Rollback: stop the app, restore the pre-upgrade dump (existing-installation restore), and start the previous image tag.

PostgreSQL major versions (for example 19 to 20) cannot open an older data volume: dump, start the new major on a new volume, restore. For pipelines that migrate before starting, `docker compose run --rm pulseward migrate` applies the migrations and exits.

## Retention and disk growth

Old data is removed automatically. Observe, Uptime and Security drop whole day partitions, which frees disk at once; the other stores delete rows (space is reused, not returned to the OS).

An instance admin sets the days under Account > Instance admin (Data retention); it applies on every instance within 30 seconds, and older data is deleted within about an hour. A shorter value deletes data for good. The variables below do the same for automated setups: one that is set wins and locks its field. With Compose, set them in a [`compose.override.yaml`](operations/configuration.md): `.env` alone does not reach the container.

| Variable | Default | What |
| --- | --- | --- |
| `PULSEWARD_OBSERVE_RETENTION_DAYS` | 14 | logs, spans, metric points: usually by far the largest |
| `PULSEWARD_OBSERVE_METRICS_RETENTION_DAYS` | 90 | metrics in all: older than the days above, as 5-minute values |
| `PULSEWARD_ERRORS_RETENTION_DAYS` | 90 | error events |
| `PULSEWARD_UPTIME_RETENTION_DAYS` | 30 | raw check results (daily rollups are kept 400 days) |
| `PULSEWARD_SECURITY_RETENTION_DAYS` | 90 | raw security events (findings and their evidence are kept) |
| `PULSEWARD_AUDIT_RETENTION_DAYS` | 365 | audit log (0 keeps it forever) |

Instance admins see the size of the whole database under Account > Instance admin (Database): by product, by its biggest tables, and per day of the data for what is kept in daily partitions (Observe, Security events, Uptime check results; at most the last 90 days). Rising bars mean the database grows faster than before; days past their retention are gone, so that chart is not a history of the total. "Size over time" is: the size per product, recorded every day and kept for a year, from the first day a version that records it runs. The same per product from the command line (each product has its own schema):

```sh
docker compose exec -T postgres psql -U pulseward -d pulseward -c "
  SELECT n.nspname AS schema, pg_size_pretty(sum(pg_total_relation_size(c.oid))) AS size
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind = 'r' AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  GROUP BY 1 ORDER BY sum(pg_total_relation_size(c.oid)) DESC;"
```

Rough planning: disk is about daily ingest volume times retention days, plus room for one extra day and a dump. Ingest is rate limited per project (`PULSEWARD_*_RATE_LIMIT`), which also caps how fast a noisy app can fill the disk. Watch free disk space on the host: PostgreSQL stops accepting writes when the disk is full.

### Metric history

Before Pulseward deletes a day of metric points, it sums them up to one value per series and 5 minutes and keeps those for `PULSEWARD_OBSERVE_METRICS_RETENTION_DAYS`. Metric charts and dashboards read both, so a range of 30 or 90 days works even when Observe keeps a week. Averages, minimum, maximum, rates, counts and percentiles stay available; what happened within 5 minutes, and the exemplars linking to traces, do not.

- Metric points are often the largest part of Observe, so a common setup is few days for Observe and the default 90 for metrics.
- The history starts with the first day deleted after the update to the version that has it.
- When a day cannot be summed up (the server log says why), Observe keeps that day up to two days longer, then deletes it without a history. On a full disk it does not wait.
- An organization's own shorter retention for Observe (below) applies to the history too: it ends after those days, and there is none when they are not more than Observe's.

### Per organization: retention and monthly limits

On the instance admin page (Account > Instance admin, table Organizations) an instance admin can give each organization:

- **A shorter retention** per product, in days. It applies as min(organization value, the instance's retention above): a longer value has no effect. The hourly housekeeping deletes that organization's older rows from the partitions still kept for others (in batches), so the space is reused rather than returned to the OS until the partitions are dropped by the global retention.
- **Monthly limits** (calendar month, UTC): error events, Observe bytes (logs, traces and metrics together, counted as the uncompressed request body) and security events, plus a maximum number of Uptime monitors. Once a monthly limit is reached, ingest answers `429` with the code `quota_exceeded` and `Retry-After` (the time to the next month, at most 15 minutes, so SDKs retry soon after a raised limit) and stores nothing; existing monitors keep running, new ones are refused with `409`. With several instances an organization can overshoot a limit by about 20 seconds of its traffic per instance, since instances share their counts every 10 seconds.
- **Source map storage** per project (Errors), in MiB. Without it each project keeps up to 1024 MiB of uploaded source maps; when a new upload does not fit, the least recently used releases are deleted, each with all its bundles. Releases with an upload in the last 24 hours are never deleted for this; if only those are left, the upload is refused (`413` with the code `quota_exceeded`, or a failed assemble).

Without monthly limits (the default) nothing is refused. Every organization's usage (Organization settings > Usage, admins) is metered either way. Limit changes are recorded in the organization's audit log as `usage.limits.updated`.

Clicking a project there lists the data it stores per product (error events, issues, releases, feedback, source maps, logs, spans, metric points, security events and findings, check results, pings, resolved incidents) with row counts and approximate sizes. A size is estimated from a sample of the project's own rows plus the share of the indexes, and includes what belongs to the kind (the files of source map bundles, the evidence of findings). Expect it to be 5 to 20 % too low, and further off for small tables or where row sizes vary a lot; space already freed inside a table is not part of it. The Usage page also charts what arrived per month, which is not the stored size. Admins can delete one kind, all of it or what is dated before a day (UTC), after typing the project slug. Error events count by the day they arrived. A large delete can take minutes and continues if the page loses the connection; a second delete of the same data is refused until the first is done. Deleting does not lower usage already counted; it is recorded in the audit log as `usage.data.deleted`.

## PostgreSQL tuning for large installations

The bundled PostgreSQL runs with its default settings, which suit small hosts. Under heavy ingest (millions of logs or spans an hour) the defaults force a checkpoint every few seconds and make backends write WAL and data pages themselves, which shows as ingest latency spikes of several seconds. Measured with sustained OTLP load on one host: 14 forced checkpoints in 3 minutes with the defaults, 2 with the settings below, about 20 % more log throughput and p99 latency down from 1.6 s to 0.5 s.

| Setting | Default | Suggested | Costs |
| --- | --- | --- | --- |
| `max_wal_size` | 1GB | 4GB-8GB | disk: WAL can grow to this size between checkpoints |
| `checkpoint_timeout` | 5min | 15min | longer crash recovery |
| `wal_compression` | off | lz4 | a little CPU, less WAL written |
| `wal_buffers` | 4MB (1/32 of `shared_buffers`) | 16MB-64MB | memory, negligible |
| `shared_buffers` | 128MB | about 25 % of RAM (1GB on a 4 GB host) | memory: leave enough for Pulseward and the OS page cache |

The settings live in the data volume, so they survive upgrades. Set them once and restart PostgreSQL (`shared_buffers` and `wal_buffers` take effect only after the restart):

```sh
docker compose exec -T postgres psql -U pulseward -d pulseward -c "ALTER SYSTEM SET max_wal_size = '8GB'" \
  -c "ALTER SYSTEM SET checkpoint_timeout = '15min'" -c "ALTER SYSTEM SET wal_compression = 'lz4'" \
  -c "ALTER SYSTEM SET wal_buffers = '64MB'" -c "ALTER SYSTEM SET shared_buffers = '1GB'"
docker compose restart postgres
```

`ALTER SYSTEM RESET <setting>` and a restart return to the default. Check how often checkpoints are forced with `SELECT num_timed, num_requested FROM pg_stat_checkpointer`: a growing `num_requested` means `max_wal_size` is too small for the write load. On a managed PostgreSQL set the same parameters in the provider's settings.

## Instance admins and account recovery

The first account (created at `/setup`) is the instance admin. Under **Account > Instance admin** an instance admin can make other users admins or take the role back (after a recent sign-in; audited as `auth.user.admin_granted` / `auth.user.admin_revoked`). The last enabled admin can neither be demoted nor disabled, so keep a second admin.

Users manage their own account under **Account**: **Security** manages the password, passkeys and two-factor authentication, **Profile** changes the email address (with SMTP the new address must be confirmed by a link, without it the change applies at once) and deletes the account, **Sessions** signs out all other devices. An account cannot be deleted while it is the only owner of an organization or the last enabled instance admin. Deleting removes the user, sessions, API tokens, memberships and personal notifications; comments stay without a name, and the audit log keeps its entries.

From the server's shell, without signing in (through the image's entrypoint, which loads the generated secret key and database password):

```sh
# make a user an instance admin
docker compose exec pulseward docker-entrypoint.sh admin promote admin@example.com
# print a one-time password reset link (1 hour) and sign out all the account's sessions and API
# tokens; two-factor authentication stays on
docker compose exec pulseward docker-entrypoint.sh admin reset admin@example.com
# the same, and turn the account's two-factor authentication off (removes the authenticator app,
# recovery codes and all passkeys)
docker compose exec pulseward docker-entrypoint.sh admin reset --disable-2fa admin@example.com
```

Outside Docker, run `pulseward admin promote <email>` or `pulseward admin reset [--disable-2fa] <email>` with the server's environment (`DATABASE_URL`, `PULSEWARD_SECRET_KEY`, `PULSEWARD_BASE_URL`). `admin reset` is for an admin who lost the password, also without SMTP: after the reset they sign in with the new password and their second factor (or a recovery code). Passkeys survive a reset. Add `--disable-2fa` only when the user also lost the second factor and has no recovery codes left; it removes the authenticator app, recovery codes and all passkeys, and they set up two-factor authentication again after signing in. Using the link also unlinks the account's sign-in providers, like every reset link. Both commands are audited (`auth.password_reset.created` records `twoFactorDisabled`).

A user who signs in only with a passkey and lost the device gets a reset link ("Forgot password?"; without SMTP from an administrator, under **Account > Instance admin** or with `admin reset`), sets a password, signs in with it and a recovery code, then removes the lost passkey under **Account > Security** and adds a new one. Without recovery codes, use `admin reset --disable-2fa`.

With open sign-up, someone can sign up with an address that is not theirs and add a passkey. A "Forgot password?" reset by the owner of the address signs them out but keeps the passkey, and the address stays unverified. Run `admin reset --disable-2fa` for that address and give the owner the link: it removes the passkey and any linked sign-in providers.

Several instances on one database share the failed password sign-in limits (stored in Postgres); the other rate limits count per instance.

## Health endpoints

- `GET /healthz`: 200 while the process serves HTTP (liveness).
- `GET /readyz`: 200 when the database answers within 2 seconds, else 503 (readiness; the Compose healthcheck uses it).

Both are unauthenticated. Logs are JSON on stdout (`docker compose logs pulseward`); the startup line `listening` carries the version.

## Reverse proxy

Compose publishes the app on `127.0.0.1:8080` only; put an HTTPS reverse proxy in front for anything public.

- Set `PULSEWARD_BASE_URL=https://pulseward.example.com`: links in alerts, DSNs, OAuth callbacks, and `Secure` cookies.
- Set `PULSEWARD_TRUST_PROXY` to the number of proxies in front that append `X-Forwarded-For` (`true` = 1): the client IP is the entry that many places from the right. One reverse proxy (Caddy, nginx, Coolify's Traefik): `true`. Cloudflare in front of it: `2`, and make the origin reachable only through Cloudflare (firewall on Cloudflare's IP ranges, or a Cloudflare Tunnel, which counts as one proxy too), or clients can spoof their IP. Without a proxy leave it `false`. A wrong count shows the proxy's address (too low) or lets clients choose theirs (too high) in rate limits, the audit log and Errors events.
- OTLP/gRPC needs HTTP/2 all the way: the proxy must forward HTTP/2 to the app as cleartext h2c. The app speaks HTTP/1.1 and h2c on the same port. Caddy:

  ```
  pulseward.example.com {
      reverse_proxy h2c://127.0.0.1:8080
  }
  ```

  With nginx, send the gRPC paths (`/opentelemetry.proto.collector.`) with `grpc_pass grpc://127.0.0.1:8080` and the rest with `proxy_pass`. OTLP over HTTP works through any proxy.
- Allow request bodies up to 20 MB (nginx `client_max_body_size 20m`): Sentry envelopes and source map chunks are that large at most.

## Security contact (security.txt)

Set `PULSEWARD_SECURITY_CONTACT` (a `mailto:` or `https:` URI) and optionally `PULSEWARD_SECURITY_POLICY` (https URL) to serve an RFC 9116 `/.well-known/security.txt` for your installation. Without a contact the path answers 404. Vulnerabilities in Pulseward itself go upstream: see [SECURITY.md](../SECURITY.md).
