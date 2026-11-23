# Set up Pulseward uptime monitoring for this app

You are working inside an application. Prepare it for Pulseward uptime monitoring. Pulseward checks the app from outside (HTTP, TCP, DNS, TLS, ...), and the app's scheduled jobs report to it with heartbeats. Your job: (1) give the app a health endpoint worth checking, (2) make every scheduled job send heartbeats, (3) write a monitor file the user imports into Pulseward. Work in the steps below, in order, with small, reviewable changes in the code style of this repository.

What Pulseward needs to know:

- Monitors live in Pulseward, not in the app. The user imports your file in Pulseward → Uptime → Monitors → Import (into one project).
- Checks run from the Pulseward server and reach only public addresses: no localhost, private networks or internal service names.
- **Heartbeat (push) monitors**: a job calls its push URL `{{ORIGIN}}/api/v1/uptime/heartbeat/<token>` (GET or POST) when it succeeds. `/start` at the beginning records the run time, `/fail` reports a failure, `/<exit code>` reports an exit status (0 = success), `?msg=` adds a message, a POST body (first 10 KB) is kept with the ping. The monitor goes down when no success arrives by the next expected run plus the grace period. Each monitor gets its token when it is created, so the URLs are only known after the import: the app reads them from env vars.
- Monitor secrets (basic auth passwords, bearer tokens, header values, database connection strings) are write-only in Pulseward: never put them in the file; the user enters them in the monitor's settings.

## 1. Analyse the project (read only)

Write down (you need it for the report):

1. The public URLs of each deployed environment (website, app, API, docs), from deployment configs, env files, docs or `README`. If you cannot find them, ask the user; do not guess hostnames.
2. Existing health or status endpoints (`/health`, `/healthz`, `/api/health`, `/status`, framework health checks) and what they check.
3. Every scheduled or background job: cron entries, platform crons (`vercel.json` crons, Railway/Render cron services, Kubernetes CronJobs, GitHub Actions schedules), in-process schedulers (node-cron, BullMQ repeatable jobs, Celery beat, APScheduler, `time.Ticker` loops), and their schedules and time zones.
4. Other public endpoints whose failure matters: webhooks receivers, OAuth callbacks, public APIs, other ports (SMTP, gRPC, WebSocket).
5. Middleware that would block an anonymous monitor: authentication, rate limiting, bot protection, IP allowlists, security guards.

## 2. Health endpoint

If no suitable endpoint exists, add one (e.g. `GET /api/health`):

- No authentication; excluded from auth middleware, rate limiting and request guards (a monitor polls it every minute).
- Answers `200` with `{"status":"ok"}` when the app can serve requests, `503` with `{"status":"error"}` otherwise. Check only the critical dependencies (the primary database with a cheap `SELECT 1`), each with a short timeout (about 2 s), so the endpoint answers within the monitor's timeout.
- Never return error messages, connection strings, hostnames, versions of dependencies or other internals; no caching (`Cache-Control: no-store`).
- Add a test for both answers.

## 3. Heartbeats for scheduled jobs

For each job from step 1.3:

- One env var per job holding its push URL, e.g. `PULSEWARD_HEARTBEAT_NIGHTLY_BACKUP_URL`, in `.env.example` with a comment ("push URL of the Pulseward heartbeat monitor <name>, shown on the monitor page after import"). Unset = no pings.
- One small shared helper (e.g. `heartbeat(url, "start" | "success" | "fail", message?)`): a request with a 5 s timeout that never throws and never fails or delays the job when Pulseward is unreachable. Send `fail` as a POST with a short error message (no secrets, no personal data).
- Call `start` when the job begins (optional, gives run times), success when it completes, `fail` in its error path. For a shell cron line, `&& curl -fsS -m 10 --retry 3 "$URL" > /dev/null` after the command also works.
- Tests for the helper: it does nothing without a URL and swallows network errors.

## 4. The monitor file

Write `pulseward-monitors.json` at the repository root (it holds no secrets, so it can be committed if the user wants). Format:

```json
{
  "format": "pulseward-uptime",
  "version": 1,
  "monitors": [
    { "name": "My App", "type": "group" },
    { "name": "Website", "type": "http", "group": "My App", "tags": ["my-app"], "interval": 60, "timeout": 10, "retries": 1,
      "config": { "url": "https://example.com/", "followRedirects": true, "warnDays": 14 } },
    { "name": "API health", "type": "http", "group": "My App", "tags": ["my-app"], "interval": 60, "timeout": 10, "retries": 1,
      "config": { "url": "https://example.com/api/health", "jsonPath": "status", "jsonOp": "==", "jsonExpected": "ok", "maxResponseMs": 2000 } },
    { "name": "Nightly backup", "type": "heartbeat", "group": "My App", "tags": ["my-app"],
      "config": { "cron": "0 3 * * *", "timezone": "Europe/Vienna", "graceSeconds": 900 } }
  ]
}
```

Rules:

- One `group` per app (or per environment if there are several), children name it in `group`.
- `http`: `config.url`, optional `method`, `statusCodes` (e.g. `["200-299"]`, the default), `keyword` (+ `keywordIgnoreCase`, `keywordAbsent`), `jsonPath` + `jsonOp` (`== != < <= > >= contains`) + `jsonExpected`, `maxResponseMs` (slower = degraded), `followRedirects`, `warnDays` (certificate expiry warning). Every HTTPS check also watches the certificate, so no separate `tls` monitor is needed.
- Other types where step 1.4 found something public: `tcp` (`host`, `port`), `dns` (`host`, `recordType`, `expected`), `tls` (`host`, `port`, `warnDays`), `grpc` (`host`, `port`, `service`, `tls`), `websocket` (`url`), `smtp` (`host`, `port`, `security`: `starttls`, `tls` or `none`). Databases are rarely public: leave them out and mention them in the report.
- `heartbeat`: `config.cron` + `timezone` (IANA name) matching the job's schedule, or `interval` in seconds (at least 60) for jobs without a fixed schedule; `graceSeconds` = the job's usual run time plus a margin.
- `interval` 20 to 86400 seconds (60 is a good default), `timeout` 1 to 30 and at most the interval, `retries` 0 to 10 (failed checks before the monitor counts as down).
- Names are unique and say what is checked. Only monitors for URLs you found or the user confirmed.

## 5. Verify

Run the app's lint, typecheck, tests and build; all must pass with no heartbeat URLs set.

## 6. Report

Finish with:

1. Files changed or added.
2. The health endpoint: path, what it checks, how it answers.
3. A table of the jobs: name, schedule, file, env var, where start/success/fail are sent.
4. The monitors in the file and why each one is there.
5. Next steps for the user: import `pulseward-monitors.json` in Pulseward → Uptime → Monitors → Import, copy each heartbeat monitor's push URL from its page into the matching env var of each environment, enter monitor secrets in Pulseward where needed, and optionally set up alert channels and a status page in Pulseward.
6. Open questions and risks (URLs you could not confirm, middleware that may block monitors, jobs you could not wire).
