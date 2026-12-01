# Set up Pulseward uptime monitoring for this app

You are working inside an application. Prepare it for Pulseward uptime monitoring. Pulseward checks the app from outside (HTTP, TCP, DNS, TLS, ...), and the app's scheduled jobs report to it with heartbeats. Your job: (1) give the app a health endpoint worth checking, (2) make every scheduled job send heartbeats, (3) write a monitor file the user imports into Pulseward. Work in the steps below, in order, with small, reviewable changes in the code style of this repository.

What Pulseward needs to know:

- Monitors live in Pulseward, not in the app. The user imports your file in Pulseward → Uptime → Monitors → Import (into one project).
- Checks run from the Pulseward server and reach only public addresses: no localhost, private networks or internal service names.
- **Heartbeat (push) monitors**: a job calls its push URL `{{ORIGIN}}/api/v1/uptime/heartbeat/<token>` (GET or POST) when it succeeds. `/start` at the beginning records the run time, `/fail` reports a failure, `/<exit code>` reports an exit status (0 = success), `?msg=` adds a message, a POST body (first 10 KB) is kept with the ping. The monitor goes down when no success arrives by the next expected run plus the grace period. Each monitor gets its token when it is created, so the URLs are only known after the import: the app reads them from env vars.
- Monitor secrets (basic auth passwords, bearer tokens, header values, database connection strings) are write-only in Pulseward: never put them in the file; the user enters them in the monitor's settings. A monitor in the file that needs one (e.g. `"authMethod": "bearer"` without the token, a header without a value) is created paused with a note naming the field; it starts once the secret is entered and the monitor resumed.

**Pulseward MCP**: if your client has the Pulseward MCP tools connected (`list_projects`, `api_request`, ...), you can create the monitors yourself instead of sending the user to the dashboard. Find the organization and project with `list_organizations` and `list_projects` (ask if it is unclear which one is this app's), then, after writing the file (step 4), **ask the user** whether you should create the monitors right away, and do each of these only after they agree:

1. **Check what exists**: GET `/orgs/{org}/uptime/monitors?project=<slug>`. Pulseward does not deduplicate imports: importing the file twice creates every monitor twice. If monitors with names from your file exist, import only the missing ones (a copy of the file without the others) and list the existing ones whose settings differ from your file for the user to decide; never delete or overwrite existing monitors.
2. **Validate, then import**: `api_request` POST `/orgs/{org}/uptime/monitors/import?dryRun=true` with body `{"project": "<slug>", "data": <the file's JSON>}` checks the file exactly like an import and stores nothing; fix the file until nothing is skipped that you can fix, then POST the same without `?dryRun=true`. The answer is `{created, monitors, skipped, notes, channels, dryRun}`: `monitors` lists the created ones (`id`, `name`, `type`, `paused`; heartbeats with `pushPath` and `pushUrl`), `skipped` the monitors that were not created (every failing field) and `notes` what was imported only in part (unknown fields, a missing group, a secret to enter), each as `[{name, reason}]`. Import just the fixed monitors again; report the rest. To try one monitor's settings against the real target first, POST `/orgs/{org}/uptime/monitors/test` with that monitor's body plus `"project": "<slug>"` (one check, nothing stored; not for heartbeats and groups).
3. **Push URLs**: each heartbeat's `pushUrl` from the import answer (or `{{ORIGIN}}` + its `pushPath`; later GET `/orgs/{org}/uptime/monitors?project=<slug>&type=heartbeat`). Put them into the app's local, untracked env file (check `.gitignore`) and list them per deployment environment and for each job that lives on a server.
4. **Alert rule**: offer the project's alert rule (channels from GET `/orgs/{org}/notify/channels`; if there are none, the user adds one at {{ORIGIN}}/{org}/settings/notifications; `get_api_reference` has the body).
5. **Secrets**: list the monitors that need a secret the file cannot carry (basic auth password, bearer token, header values, client certificate key, connection string; the import's notes name them and those monitors are paused) and what to enter on each monitor's page in Pulseward (`{{ORIGIN}}/<org>/uptime/monitors/<id>`, the `id` from the import answer), then Resume.

Say what you created (monitor names, the alert rule). Importing needs the permission `uptime.monitors.manage` (role member or above), the alert rule `uptime.settings.manage` (admin). If a call answers 404, the user or the token lacks the permission or scope, or the slug is wrong: say which instead of working around it.

If the tools are not connected, offer once to connect them: the user creates a personal API token at {{ORIGIN}}/account/tokens (restricted to this organization, with an expiry, access preset "App setup", or at least the scopes `*.*.view`, `uptime.monitors.manage`, `uptime.settings.manage`, plus `uptime.statuspages.manage` if you are to create a status page; they must hold these permissions themselves) and adds the MCP server with the snippet shown there in their own terminal or client config, never by pasting the token into this chat, then restarts the client. If they decline, the user imports the file and copies the push URLs themselves (your report's next steps say how), and you still give them the secrets list from point 5.

**Ask concretely.** Whenever the user has to do something, tell them exactly what: the link (with the real organization and project slugs filled in), what to click, what to enter, and what to give back to you. Never just "set it up in Pulseward". What this product needs from the user:

- **To let you create the monitors** (MCP): "1. Open {{ORIGIN}}/account/tokens. 2. Create a token: organization `<org>`, an expiry (e.g. 30 days), access "App setup" (it covers monitors, the alert rule and status pages). 3. Copy the `claude mcp add ...` command shown there (or the JSON for other clients) and run it in your own terminal; do not paste the token here. 4. Restart me and say "connected"."
- **Without MCP, the import**: "1. Open {{ORIGIN}}/`<org>`/uptime?project=`<slug>`. 2. Click Import and choose `pulseward-monitors.json` (project `<slug>`). 3. Tell me what it says (created, skipped with reasons)."
- **Push URLs** (heartbeats): "The import dialog lists the push URLs of the new heartbeats as `.env` lines with a copy button; later, open {{ORIGIN}}/`<org>`/uptime?type=heartbeat&project=`<slug>` and each monitor. Set each as `<ENV_VAR>` in `<deployment's env settings>` for each environment." Offer to put them into the local, untracked env file yourself if the user pastes them here (a push URL can only report heartbeats for its monitor); never into committed files. Without MCP you cannot read them yourself, so ask for them.
- **Monitor secrets**: per monitor, "open {{ORIGIN}}/`<org>`/uptime/monitors/`<id>`, Edit, enter `<field>`, save and Resume" (the link needs the monitor's ID from the import answer or the monitor list; without it, "open {{ORIGIN}}/`<org>`/uptime?project=`<slug>`&q=`<name>`") (basic auth password, bearer token, header value, client certificate key, connection string). Never ask for these values in the chat: they go only into Pulseward.
- **Bot protection or WAF** in front of the app: name the service and the setting (e.g. a Cloudflare WAF custom rule skipping challenges for the Pulseward server's IP, or for the health path), and ask the user for the Pulseward server's public IP if you need it.
- **Alert channel** if the org has none: "Open {{ORIGIN}}/`<org>`/settings/notifications and add a channel (Slack, email, ...), then tell me its name."

## 1. Analyse the project (read only)

Write down (you need it for the report):

1. The public URLs of each deployed environment (website, app, API, docs) and their domains (apex domain and subdomains), from deployment configs, env files, DNS or hosting configs, docs or `README`. If you cannot find them, ask the user; do not guess hostnames.
2. Existing health or status endpoints (`/health`, `/healthz`, `/api/health`, `/status`, framework health checks) and what they check.
3. Every scheduled or background job: cron entries, platform crons (`vercel.json` crons, Railway/Render cron services, Kubernetes CronJobs, GitHub Actions schedules), in-process schedulers (node-cron, BullMQ repeatable jobs, Celery beat, APScheduler, `time.Ticker` loops), and their schedules and time zones.
   Also ask the user about jobs that run on the servers but are not in the repository (database backups from a host crontab, certificate renewal, log rotation, a backup service of the hosting provider with a webhook): they need heartbeats just as much. For a host crontab, the `curl` line from step 3 is enough; list them in the report as something the user adds on the server.
4. Other public endpoints whose failure matters: webhooks receivers, OAuth callbacks, public APIs, other ports (SMTP, gRPC, WebSocket).
5. Middleware or edge services that would block an anonymous monitor: authentication, rate limiting, bot protection (Cloudflare Bot Fight Mode or challenges, a WAF), IP allowlists, security guards (including the Pulseward Security request guard). The checks come from the Pulseward server's public IP, which the user can name; such services need an allowlist entry for it (or a rule skipping the health path), otherwise monitors report outages that do not exist.
6. Servers the repository manages (Docker Compose files for a host, Ansible inventories, Terraform; not platforms such as Vercel or Fly): their public host names or IPs and open ports (SSH is often restricted; ask before monitoring it).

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
    { "name": "DNS example.com", "type": "dns", "group": "My App", "tags": ["my-app"], "interval": 300, "timeout": 10, "retries": 1,
      "config": { "host": "example.com", "recordType": "A" } },
    { "name": "Nightly backup", "type": "heartbeat", "group": "My App", "tags": ["my-app"],
      "config": { "cron": "0 3 * * *", "timezone": "Europe/Vienna", "graceSeconds": 900 } }
  ]
}
```

**Baseline: every app gets these**, per environment you found (production first; staging only if the user wants it):

1. **Uptime**: an `http` monitor for each public entry point (website, app, API base URL), expecting `2xx`; add a `keyword` that only the real page contains (e.g. the product name in the title) when a hosting error page could also answer `200`.
2. **Health**: an `http` monitor for the health endpoint from step 2 with `jsonPath: "status"`, `jsonOp: "=="`, `jsonExpected: "ok"` and `maxResponseMs` (e.g. 2000).
3. **TLS**: `warnDays: 14` on every HTTPS monitor; it then watches the certificate's validity, host name and expiry and reports a changed certificate. Add a `tls` monitor only for a TLS host without an HTTPS monitor (e.g. a mail server or another port).
4. **DNS**: a `dns` monitor per domain the app uses (apex and each subdomain of an entry point), `interval` 300: `recordType` `A` (or `CNAME` for a subdomain pointing to a hosting platform); set `expected` only to a value you found in the DNS or hosting config or the user confirmed, otherwise leave it out (the check then catches a missing record or an expired domain). Add `MX` when the app receives mail on the domain.
5. **Heartbeats**: one `heartbeat` monitor per job from step 3.

Then the extras from step 1.4, and for each server from step 1.6 a `ping` monitor on its public address (it tells a dead machine from a dead app; skip it when the host blocks ICMP) and, only if the user agrees, a `tcp` monitor on a port that must stay reachable. Skip a baseline monitor only with a reason in the report (e.g. no custom domain). Host metrics (CPU, memory, disk) are not uptime checks: they come from Pulseward Observe's OpenTelemetry Collector setup.

Rules:

- One `group` per app (or per environment if there are several), children name it in `group`.
- `http`: `config.url`, optional `method`, `statusCodes` (e.g. `["200-299"]`, the default), `keyword` (+ `keywordIgnoreCase`, `keywordAbsent`), `jsonPath` + `jsonOp` (`== != < <= > >= contains`) + `jsonExpected`, `maxResponseMs` (slower = degraded), `followRedirects` (in this file an absent value means off, so set `true` as in the example; the create API treats absent as on), `warnDays` (certificate expiry warning). Every HTTPS check also watches the certificate, so no separate `tls` monitor is needed.
- `ping`: `config.host` (a public host name or IP). If its first checks fail with a message about ICMP permissions, the Pulseward server lacks `net.ipv4.ping_group_range`: tell the user, or use a `tcp` monitor instead.
- Other types where step 1.4 found something public: `tcp` (`host`, `port`), `dns` (`host`, `recordType`, `expected`), `tls` (`host`, `port`, `warnDays`), `grpc` (`host`, `port`, `service`, `tls`), `websocket` (`url`), `change` (`url`, `ignore` regexes, `jsonPath`: alerts when a page or file such as a terms page or a published config changes), `smtp` (`host`, `port`, `security`: `starttls`, `tls` or `none`). Databases are rarely public: leave them out and mention them in the report.
- `heartbeat`: `config.cron` + `config.timezone` (IANA name) matching the job's schedule, or, for jobs without a fixed schedule, the monitor's top-level `interval` in seconds (at least 60; never inside `config`, where it is ignored and the monitor is skipped), e.g. `{ "name": "Worker: sweep", "type": "heartbeat", "interval": 60, "config": { "graceSeconds": 300 } }`; `config.graceSeconds` = the job's usual run time plus a margin.
- `interval` 20 to 86400 seconds (60 is a good default), `timeout` 1 to 30 and at most the interval, `retries` 0 to 10 (failed checks before the monitor counts as down).
- Names are unique and say what is checked. Only monitors for URLs you found or the user confirmed.

## 5. Verify

Run the app's lint, typecheck, tests and build; all must pass with no heartbeat URLs set.

- **Review before reporting** (never skipped): review your whole diff as a separate pass, through a reviewer subagent without your context if your client has one, else yourself as a reviewer would, against this guide, and fix everything it finds before the report, which lists what was found and fixed. Check: the health endpoint unauthenticated and excluded from auth, rate limits and guards, every job from step 1.3 wired or named, every baseline monitor present per environment, no secrets in `pulseward-monitors.json`, only URLs you found or the user confirmed, no secrets or real keys in committed files, `.env.example` complete and commented, the app starts and its tests pass without the new env vars, nothing sent that this guide forbids (secrets, bodies, personal data the user did not agree to), every step done or named in the report as skipped with a reason.

## 6. Report

Finish with a report. Everything the user still has to do, or has to look up, is in it, nothing only in a file you wrote or an earlier message:

1. Files changed or added, and files written outside the diff by path (an untracked env file with real values).
2. The health endpoint: path, what it checks, how it answers.
3. A table of the jobs: name, schedule, file, env var, where start/success/fail are sent.
4. The monitors in the file and why each one is there, with the baseline (uptime, health, TLS, DNS, heartbeats) ticked off per environment.
   If you imported them: what was created, existing monitors you left out, and the import's `skipped` and `notes` with their reasons.
5. Next steps for the user: import `pulseward-monitors.json` in Pulseward → Uptime → Monitors → Import (unless you imported it with the MCP tools), copy each heartbeat monitor's push URL from its page into the matching env var of each environment, enter the monitor secrets listed per monitor (basic auth, bearer token, header values, client certificate key, connection string) on each monitor's page in Pulseward, allow the Pulseward server's IP in bot protection or a WAF in front of the app (step 1.5), add the heartbeat lines for jobs that live on the servers, and optionally set up alert channels and a status page in Pulseward.
6. Open questions and risks (URLs you could not confirm, middleware that may block monitors, jobs you could not wire).
7. Last, as the final lines: **Finish in Pulseward**: open {{ORIGIN}}/<org>/connect?project=<slug> → "Finish setup" (what is still open, and the recommended alert rules with one click); or, with the Pulseward MCP tools connected (see above), say "finish the Pulseward setup" and you create the alert rules.
