# Pulseward API reference (project setup)

Paths are below `/api/v1` (pass them to `api_request` as shown). `{org}` and `{project}` are slugs. JSON in, JSON out.

## Conventions

- **Org-wide product routes** (`/orgs/{org}/<product>/...`, scope `orgwide` in `list_api_routes`) cover every project you may see; `?project=<slug>` narrows them. Creating something in one project: pass the project (query or body as noted).
- **Project routes** (`/orgs/{org}/projects/{project}/...`) are per-project configuration.
- **Errors**: `{"error": {"code", "message", "fields": {"<field>": "<problem>"}}}`. 422 = invalid fields (fix them and retry), 404 = missing or not permitted (same answer on purpose), 409 = conflict.
- Read an existing object with GET to see every field before you change it; PUT bodies replace the object.
- Secrets you send (channel URLs, monitor passwords, bearer tokens) are write-only: responses only say whether one is set.

## Projects and environments

- `GET /orgs` - your organizations. `GET /orgs/{org}/projects` - projects.
- `POST /orgs/{org}/projects` `{name, slug}` - new projects get the environments production, staging, development.
- `GET /orgs/{org}/projects/{project}/environments`; `POST` same path `{name, slug}`; `PATCH|DELETE .../environments/{env}`.
- `GET|POST /orgs/{org}/projects/{project}/keys` - POST `{name, module: errors|observe|security|uptime, kind: ingest|upload}` returns `{key, secret}` once. `DELETE .../keys/{id}` revokes.

## Uptime

- `GET /orgs/{org}/uptime/monitors?project=<slug>` - monitors with status; heartbeat monitors carry `pushPath` (push URL = `{{ORIGIN}}` + pushPath).
- `POST /orgs/{org}/uptime/monitors/import` `{project, data}` - `data` is a monitor file (see the Uptime integration prompt: `{"format": "pulseward-uptime", "version": 1, "monitors": [...]}`) or an Uptime Kuma backup. Preferred for creating several monitors at once.
- `POST /orgs/{org}/uptime/monitors` - one monitor: `{project, name, type, description?, config, parentId?, tags?: [{name}], interval (s, 20-86400), timeout (s, 1-30), retries (0-10), retryInterval?, resendEvery?, upsideDown?, notifyMode?: default|add|only|none, channelIds?}`. Types: http, tcp, dns, tls, heartbeat, ping, grpc, websocket, postgres, mysql, redis, smtp, group, change (a page or file changes: `{url, ignore?: [regex], jsonPath?}` plus the http request fields; alerts `content.changed` with a diff). `config` per type as in the monitor file (e.g. http: `{url, method?, statusCodes?, keyword?, jsonPath?, jsonOp?, jsonExpected?, maxResponseMs?, followRedirects?, warnDays?}`; heartbeat: `{cron, timezone, graceSeconds}` or interval).
- `PUT|DELETE /orgs/{org}/uptime/monitors/{id}`, `POST .../{id}/pause|resume|check`.
- `GET|PUT|DELETE /orgs/{org}/projects/{project}/uptime/alerts` - the project's alert rule `{channelIds, onDegraded, onRecovery, remindMinutes (0-1440)}`; without one the org default applies (`GET|PUT /orgs/{org}/uptime/alerts/default`, same body).
- Status pages: `GET|POST /orgs/{org}/uptime/status-pages` (read one with GET first for the shape). Maintenance: `/orgs/{org}/uptime/maintenance`.

## Project settings

- `GET|PUT /orgs/{org}/projects/{project}/errors/filters` - Errors inbound filters; `GET|PUT /orgs/{org}/projects/{project}/observe/redaction` - Observe privacy rules. PUT takes the whole object as GET returns it.

## Notification channels

- `GET /orgs/{org}/notify/channels` - `{channels: [{id, name, type, enabled}]}`; use the IDs in alert rules.
- `POST /orgs/{org}/notify/channels` `{name, type: slack|discord|teams|googlechat|webhook|alphorn, url, secret?, enabled?}` or `{name, type: email, recipients: [1-20 addresses]}` (email only when the instance has SMTP) (admin). Only with a webhook URL or addresses the user gave you; never invent one.
- `POST /orgs/{org}/notify/channels/{id}/test` sends a test message.

## Errors alert rules (org-wide)

- `GET|POST /orgs/{org}/errors/alerts/rules`, `PUT|DELETE .../rules/{id}`.
- Body: `{name, enabled, projects: [slug] (empty = all), triggers: [{type, count?, minutes?, factor?, hours?}], filters: {environment?, minLevel?, release? ("latest"), tags?: [{key, value}], contains?, issueType?, assigned?: assigned|unassigned}, channels: [channel ID], assignTo?, cooldownMinutes?, issueCooldownMinutes?}`.
- Trigger types: `new_issue`, `regression` (a new event reopens a resolved issue, or an ignored issue's ignore condition is met), `escalating`, `new_release`, `frequency` (more than `count` events in `minutes`), `users` (more than `count` users in `minutes`), `volume`, `spike` (`factor` x the previous window, at least `count`), `reminder` (unresolved longer than `hours`).
- `POST /orgs/{org}/errors/alerts/dry-run` (same body) shows what the rule would have sent in the last 24 h.

## Observe alert rules (per project)

- `GET /orgs/{org}/observe/alerts`; `POST /orgs/{org}/projects/{project}/observe/alerts`; `PUT|DELETE .../alerts/{id}`.
- Body: `{name, enabled, signal: logs|spans|metrics, filters (query string of the list page, e.g. "service=api&severity=error"), metric (metrics only), agg (logs: count; spans: count|errors|error_rate|p95; metrics: avg|p50|p95|p99|count|rate|sum|min|max|increase depending on the metric type), op: >|>=|<|<=, threshold (warning level), critical (optional critical level beyond threshold in op's direction; at least one of the two), windowMinutes (1-1440), cooldownMinutes (1-10080), channels: [channel ID]}`.

## Security

- `GET|PUT /orgs/{org}/projects/{project}/security/policy` - `{mode: monitor|enforce, rules, autoBlock, autoBlockMinutes, userLink}`. Read it first and send it back changed; start in `monitor` mode.
- Alert rules: `GET|POST /orgs/{org}/projects/{project}/security/alerts/rules`, `PUT|DELETE .../rules/{id}`: `{name, enabled, minSeverity: info|low|medium|high|critical, events?: [finding.opened|finding.escalated|finding.resolved] (default opened, escalated), channels: [channel ID]}`.
- `GET /orgs/{org}/security/coverage?project=<slug>` - which event classes arrived in the last 7 days (verify the integration).
