---
title: Uptime monitors
label: Uptime monitors
description: Monitors check your apps from the Pulseward server, scheduled jobs report with heartbeats. Import a monitor file or an Uptime Kuma backup.
order: 40
---

Uptime needs nothing in your app. Monitors live in Pulseward and check from outside; scheduled jobs call a heartbeat URL.

## Monitor types

HTTP, TCP, ping, DNS, TLS, gRPC (health check), WebSocket, SMTP, PostgreSQL, MySQL, Redis, content change and heartbeat, plus groups. Every HTTPS check also watches the certificate (validity, host name, expiry). It also flags TLS setups that are no longer current (RSA keys under 3072 bits, versions below TLS 1.3, a key exchange that is not post-quantum) on the monitor's certificate panel; the monitor list filters by them.

Checks run from the Pulseward server, so from one location, and reach only public addresses. To monitor private, loopback and CGNAT addresses of a self-hosted network, set `PULSEWARD_UPTIME_ALLOW_PRIVATE=true` (with Compose in a [`compose.override.yaml`](../operations/configuration.md); anyone who may create monitors can then probe your internal network; link-local and cloud metadata addresses stay blocked).

Create monitors under **Uptime > Monitors**. Incidents, maintenance windows, badges and public status pages (on your own domain, with the [Caddy profile](../getting-started/public-install.md#option-1-the-bundled-caddy) for automatic certificates) build on them. The host of `PULSEWARD_BASE_URL` cannot become a status page's domain; when more names point at the instance, whoever may manage status pages can claim those, so point only the names you want there.

An open incident can be assigned (display only; a resolved incident can no longer be assigned or unassigned) and acknowledged: **Acknowledge** on the incident page stops its reminders (the rule's "remind every" and a monitor's "resend every N down checks") until the incident is resolved; **Unacknowledge** resumes them. The recovery notice is still sent, and a new incident starts unacknowledged. The Inbox lists only unacknowledged open incidents; the Incidents list filters by both. Members can comment on an incident (Markdown) to record what happened and what was done; the assignee and anyone mentioned with `@name` are notified.

A published status page is visible to everyone with the link unless you restrict it under **Who can see it**: to **visitors with the password** (one password per page, remembered by the browser for 30 days; a new password locks everyone out again; 20 attempts per address and 300 per page in 15 minutes; needs `PULSEWARD_SECRET_KEY`) or to **members only** (signed-in users who may see Uptime in the page's project; not on a custom domain and without email updates). The restriction covers the page, its incident history and its feed. People who subscribed before you set a password keep getting mails: remove them in the editor's subscriber list. Badges belong to a monitor, not to a page, and stay public.

Status page posts and their updates can be corrected afterwards (the correction mails nobody). Subscribers of a published page get a mail when a scheduled or recurring maintenance window is created for one of its monitors (title and times only). Posts, post updates and maintenance announcements mail a page's subscribers at most 10 times per hour (per server instance); beyond that the post is saved and shown on the page, but not mailed.

## Heartbeats

A heartbeat monitor goes down when no success arrives by the next expected run (cron expression and time zone, or an interval) plus a grace period. The push URL alone is enough to report a status, so only members who may manage the monitor see it. Each monitor gets its push URL when it is created:

```sh
# at the end of a cron job
0 3 * * * /usr/local/bin/backup.sh && curl -fsS -m 10 --retry 3 "$PULSEWARD_HEARTBEAT_URL" > /dev/null
```

| Call | Means |
|---|---|
| `GET` or `POST /api/v1/uptime/heartbeat/<token>` | success |
| `.../<token>/start` | the run started (records run time) |
| `.../<token>/fail` | failure |
| `.../<token>/<exit code>` | exit status, `0` is success |
| `?msg=...` | adds a message; a POST body (first 10 KB) is kept with the ping |

## Import a monitor file

**Uptime > Monitors > Import** takes a Pulseward export or a monitor file into one project. The [integration prompt](../ai/integration-prompts.md) has a coding assistant write one for your app:

```json
{
  "format": "pulseward-uptime",
  "version": 1,
  "monitors": [
    { "name": "My App", "type": "group" },
    { "name": "Website", "type": "http", "group": "My App", "interval": 60, "timeout": 10, "retries": 1,
      "config": { "url": "https://example.com/", "warnDays": 14 } },
    { "name": "Nightly backup", "type": "heartbeat", "group": "My App",
      "config": { "cron": "0 3 * * *", "timezone": "Europe/Vienna", "graceSeconds": 900 } }
  ]
}
```

Imports are not deduplicated: importing the same file twice creates every monitor twice. **Dry run** (`?dryRun=true` on `POST /orgs/{org}/uptime/monitors/import`) validates the file and gives the same answer without creating anything. Secrets (basic auth passwords, bearer tokens, header values, client keys, connection strings) are never part of a file: a monitor that needs one is created paused with a note; enter the secret on the monitor's page, then resume it. A `group` that the file does not create is looked up by name in the project. Unknown fields are ignored and reported as notes, all of a monitor's (top level and `config`) in one note. The dialog lists the created monitors and a copyable `.env` block with the push URLs of new heartbeats.

When you create a monitor through the API, `followRedirects` is on unless you send `false` (as in the form); an update without the field keeps the current setting.

## Import from Uptime Kuma

The same Import dialog takes an Uptime Kuma 1.x backup JSON (in Kuma: Settings > Backup > Export). Monitors are imported where they map; webhook, Slack, Discord, Teams and Google Chat notifications become notification channels. Monitors that need a secret are created paused, like in a monitor file; types Pulseward does not have (Docker, MQTT, Kafka, game servers) are skipped and listed.

Imported push monitors keep their Kuma token, so existing jobs only need the new host: `/api/push/<token>?status=up&msg=OK&ping=` keeps working, and the monitor's page shows this URL for such monitors. New monitors get only the Pulseward push URL, which takes the same `?status=up|down&msg=&ping=` parameters.

## Metrics

Prometheus can scrape a project's monitor metrics (Uptime Kuma metric names) from `https://pulseward.example.com/api/v1/uptime/metrics` with a read-only token, sent as a Bearer token or as the Basic auth password. Create the token under **Uptime > Alerts > Prometheus metrics**; push and ingest keys cannot read metrics.

## Alerts

Each project has one uptime alert rule (down, optionally degraded and recovery) to your [channels](alerts.md).
