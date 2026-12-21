# Pulseward API reference (project setup)

Paths are below `/api/v1` (read with `api_get`, change with `api_request`; pass them as shown). `{org}` and `{project}` are slugs. JSON in, JSON out.

## Conventions

- **Org-wide product routes** (`/orgs/{org}/<product>/...`, scope `orgwide` in `list_api_routes`) cover every project you may see; `?project=<slug>` narrows them. Creating something in one project: pass the project (query or body as noted).
- **Project routes** (`/orgs/{org}/projects/{project}/...`) are per-project configuration.
- **Errors**: `{"error": {"code", "message", "fields": {"<field>": "<problem>"}}}`. 422 = invalid fields (fix them and retry), 404 = missing or not permitted (same answer on purpose), 409 = conflict.
- Read an existing object with GET to see every field before you change it; PUT bodies replace the object.
- Secrets you send (channel URLs, monitor passwords, bearer tokens) are write-only: responses only say whether one is set.
- **Paging**: lists answer `nextCursor` (empty or missing on the last page); pass it back as `cursor` with the same filters. Uptime takes it as `before`; the audit log answers `next` and takes it as `before`. Repeat a query parameter by giving a list (`{"project": ["web", "api"]}`). Answers over 64 KB come back as a summary of their shape: ask again with filters, a smaller `limit` or the cursor.

## Projects and environments

- `GET /orgs` - your organizations. `GET /orgs/{org}/projects` - projects.
- `POST /orgs/{org}/projects` `{name, slug}` - new projects get the environments production, staging, development.
- `GET /orgs/{org}/projects/{project}/environments`; `POST` same path `{name, slug}`; `PATCH|DELETE .../environments/{env}`.
- `GET|POST /orgs/{org}/projects/{project}/keys` - POST `{name, module: errors|observe|security|uptime, kind: ingest|upload}` returns `{key, secret}` once. `DELETE .../keys/{id}` revokes.

## Uptime

- `GET /orgs/{org}/uptime/monitors?project=<slug>` - monitors with status; heartbeat monitors carry `pushPath` (push URL = `{{ORIGIN}}` + pushPath).
- `POST /orgs/{org}/uptime/monitors/import[?dryRun=true]` `{project, data}` - `data` is a monitor file (see the Uptime integration prompt: `{"format": "pulseward-uptime", "version": 1, "monitors": [...]}`) or an Uptime Kuma backup. Preferred for creating several monitors at once. Answers `{created, monitors: [{id, name, type, paused, pushPath?, pushUrl?}], skipped, notes, channels, dryRun}`; `skipped` and `notes` are `[{name, reason}]` (a skip names every failing field; notes name unknown fields, a group not found, a secret to enter). A monitor whose secret the file lacks is created paused. `dryRun=true` validates the same way and stores nothing (no `id`s). Imports are not deduplicated. In the file an absent `followRedirects` means off.
- `POST /orgs/{org}/uptime/monitors` - one monitor: `{project, name, type, description?, config, parentId?, tags?: [{name}], interval (s, 20-86400), timeout (s, 1-30), retries (0-10), retryInterval?, resendEvery?, upsideDown?, notifyMode?: default|add|only|none, channelIds?}`. Types: http, tcp, dns, tls, heartbeat, ping, grpc, websocket, postgres, mysql, redis, smtp, group, change (a page or file changes: `{url, ignore?: [regex], jsonPath?}` plus the http request fields; alerts `content.changed` with a diff). `config` per type as in the monitor file (e.g. http: `{url, method?, statusCodes?, keyword?, jsonPath?, jsonOp?, jsonExpected?, maxResponseMs?, followRedirects? (absent: on when created, unchanged on update), warnDays?}`; heartbeat: `{cron, timezone, graceSeconds}` or interval). Secrets are required here (no paused creation).
- `POST /orgs/{org}/uptime/monitors/test` - the same body (plus `id` to reuse a saved monitor's secrets): runs one check and answers `{result: {status, responseMs, message, tlsInfo?, body?}}`, nothing stored; 409 for heartbeat and group. `GET /orgs/{org}/uptime/cron/next?cron=&timezone=` - the next 3 times of a cron schedule (422 like saving).
- `PUT|DELETE /orgs/{org}/uptime/monitors/{id}`, `POST .../{id}/pause|resume|check`. A monitor's dashboard page is `{{ORIGIN}}/{org}/uptime/monitors/<id>` (the UUID from the list or the import answer, never the name).
- `GET|PUT|DELETE /orgs/{org}/projects/{project}/uptime/alerts` - the project's alert rule `{channelIds, onDegraded, onRecovery, remindMinutes (0-1440)}`; without one the org default applies (`GET|PUT /orgs/{org}/uptime/alerts/default`, same body).
- Status pages (`uptime.statuspages.manage`): `GET|POST /orgs/{org}/uptime/status-pages`, `GET|PUT|DELETE .../status-pages/{id}`. Body (PUT sends the whole page): `{project (create only), slug (3-60 lowercase letters, digits, dashes; public at {{ORIGIN}}/status/<slug>), title (1-100), description? (max 2000), logoUrl? (https), footer? (max 1000), showCertExpiry?, published, domain? (custom host name, optional), subscriptions? (email subscribers, default on), monitors: [{monitorId, displayName (1-100, the public name), group? (section, max 100)}]}` (at most 100 monitors of the page's project, each once, in display order). Posts: `POST .../status-pages/{id}/posts {title, impact: none|minor|major|maintenance, status: investigating|identified|monitoring|resolved|update, body}`, `POST .../posts/{post}/updates {status, body}`, corrections `PUT .../posts/{post} {title, impact}` and `PUT .../posts/{post}/updates/{update} {body}` (no mail).
- Maintenance windows (`uptime.maintenance.manage`): `GET|POST /orgs/{org}/uptime/maintenance`, `PUT|DELETE .../maintenance/{id}`. Body: `{project (create only), title (public on status pages, 1-200), description? (internal, max 2000), mode: once|recurring|manual, monitorIds (empty = every monitor of the project; a group covers its monitors; max 200)}` plus for `once` `startsAt`, `endsAt` (RFC 3339, at most 31 days); `recurring` `cron`, `timezone` (IANA, default UTC), `durationMinutes` (1-10080), optional `startsAt`/`endsAt` bounds; `manual` `active`. Alerts are suppressed during a window; a new once or recurring window mails the subscribers of status pages showing its monitors.

## Project settings

- `GET|PUT /orgs/{org}/projects/{project}/errors/filters` - Errors inbound filters; `GET|PUT /orgs/{org}/projects/{project}/errors/crons` - `{createMonitors}`: whether Sentry Crons check-ins may create missing Uptime heartbeat monitors (default false; turn it on only when the user asks, since the DSN is public, otherwise create the heartbeat monitors yourself); `GET|PUT /orgs/{org}/projects/{project}/observe/redaction` - Observe privacy rules. PUT takes the whole object as GET returns it.

## Notification channels

- `GET /orgs/{org}/notify/channels` - `{channels: [{id, name, type, enabled}]}`; use the IDs in alert rules.
- `POST /orgs/{org}/notify/channels` `{name, type: slack|discord|teams|googlechat|webhook|alphorn, url, secret?, enabled?}` or `{name, type: email, recipients: [1-20 addresses]}` (email only when the instance has SMTP), `{name, type: pagerduty, secret: <integration key>, region?: us|eu}`, `{name, type: ntfy, url: <topic URL>, secret?: <access token>}`, `{name, type: telegram, secret: <bot token>, chatId, topicId?}` (admin). Only with a webhook URL, key, token or addresses the user gave you; never invent one.
- `POST /orgs/{org}/notify/channels/{id}/test` sends a test message.

## Errors alert rules (org-wide)

- `GET|POST /orgs/{org}/errors/alerts/rules`, `PUT|DELETE .../rules/{id}`.
- Body: `{name, enabled, projects: [slug] (empty = all), triggers: [{type, count?, minutes?, factor?, hours?}], filters: {environment?, minLevel?, release? ("latest"), tags?: [{key, value}], contains?, issueType?, assigned?: assigned|unassigned}, channels: [channel ID], assignTo?, cooldownMinutes?, issueCooldownMinutes?}`.
- Trigger types: `new_issue`, `regression` (a new event reopens a resolved issue, or an ignored issue's ignore condition is met), `escalating`, `new_release`, `frequency` (more than `count` events in `minutes`), `users` (more than `count` users in `minutes`), `volume`, `spike` (`factor` x the previous window, at least `count`), `reminder` (unresolved longer than `hours`).
- `POST /orgs/{org}/errors/alerts/dry-run` (same body) shows what the rule would have sent in the last 24 h.

## Observe alert rules (per project)

- `GET /orgs/{org}/observe/alerts`; `POST /orgs/{org}/projects/{project}/observe/alerts`; `PUT|DELETE .../alerts/{id}`.
- Body: `{name, enabled, signal: logs|spans|metrics, filters (query string of the list page, e.g. "service=api&severity=error"; spans match each span on its own: service, status=error|ok, minDuration, q (span name contains), spanName, spanKind (e.g. server,consumer: requests as on the Services page), attr, root=true (root spans only: one per trace, as the trace list counts traces) or root=false), metric (metrics only: a name from `GET /orgs/{org}/observe/metrics`), agg (logs: count; spans: count|errors|error_rate|p95; metrics: one of the metric's `aggs` in that catalog), op: >|>=|<|<=, threshold (warning level), critical (optional critical level beyond threshold in op's direction; at least one of the two), windowMinutes (1-1440), cooldownMinutes (1-10080), noData (optional: ok|alert|keep, what an aggregation without data does; default keep for metrics, error_rate and p95, ok for counts), channels: [channel ID], groupBy (optional: service.name or an attribute key, for metrics one of the metric's attributes; each value then fires, notifies and resolves on its own, at most 50 per rule), forMinutes (optional, 0-1440, default 0: fire only once the condition has held at every evaluation for this long; meanwhile `state` is ok and `pendingSince` set)}`.

## Security

- `GET|PUT /orgs/{org}/projects/{project}/security/policy` - `{rules, autoBlockMinutes, userLink, blockCountries, storeIp?, allowCountries?, countriesAction?, reputation?, reputationBlock?, reputationMonitor?, blockAgents?, monitorAgents?}` (absent `?` fields stay unchanged; every rule in `rules` has `action` `off|monitor|block`: block = the SDK refuses and findings block their IP or account automatically for `autoBlockMinutes` unless the rule's `blockSeconds` says otherwise; `countriesAction` `monitor|block` applies to both country lists, which exclude each other; `reputation` turns on IP reputation tags, `reputationBlock`/`reputationMonitor` list `tor`, `botnet`, `spamhaus` to refuse or only report; `blockAgents`/`monitorAgents` the AI agent categories `training`, `assistant`, `search`; a category in both lists counts as block). Read it first and send it back changed; everything starts on monitor; change actions, rules, countries, IP reputation or IP storage only when the user asks. PUT needs `security.settings.manage`, which the "App setup" token preset leaves out (alert rules need `security.alerts.manage`).
- Alert rules: `GET|POST /orgs/{org}/projects/{project}/security/alerts/rules`, `PUT|DELETE .../rules/{id}`: `{name, enabled, minSeverity: info|low|medium|high|critical, events?: [finding.opened|finding.escalated|finding.resolved] (default opened, escalated), channels: [channel ID]}`.
- `GET /orgs/{org}/security/coverage?project=<slug>` - which event classes arrived in the last 7 days (verify the integration; `policy`, `guarded` and `block_test` say whether blocks reach the app, `testToken` is the `X-Pulseward-Test` value of the self-test) and `sdk` (SDK versions in use, `outdated` against the SDK this server ships).
