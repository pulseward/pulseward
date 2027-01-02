# Changelog

All notable changes to the Pulseward server are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). The security SDK (`@pulseward/security`) is versioned separately.

## [Unreleased]

### Added

- Security: the IP and user pages that findings and events link to have the response buttons that were only on the full security profile: **Block IP** or **Block account**, **Require new sign-in** (accounts) and **Lift local blocks**.

## [0.32.1] - 2026-12-28

### Added

- Connect: the tab **Already set up** connects an AI assistant to an app that already sends data, with an "AI assistant" token (90 days) instead of a setup token. "Connect your assistant" in the Fix and Analyze menus opens it.

### Fixed

- Account: Bitwarden recognizes the authenticator code fields under Account > Security and in the "Confirm it's you" dialog and can fill them. Recovery codes still work there.
- Connect: the open steps per project no longer count products disabled in that project.

## [0.32.0] - 2026-12-28

### Added

- **Passkeys**: sign in with a passkey, set up the instance or sign up with one instead of a password, and use it as the second factor after a password or provider sign-in. Add and remove them under Account > Security. Organizations can allow or exclude them as a sign-in method. Passkeys need `PULSEWARD_BASE_URL` to be https (or http on `localhost`) with a domain name.
  - An organization that restricts sign-in methods has to allow **Passkey** first.
  - `passkey` is now a reserved ID in `PULSEWARD_OIDC_PROVIDERS`.
  - Do not go back to, or keep running, an older version on the same database: it does not know passkeys as a second factor and lets a password alone in.

### Fixed

- Alerts: an alert or recovery decided at the moment Pulseward stops is no longer lost. An Observe recovery lost this way left the incident open in PagerDuty and similar tools.
- Archive: the audit log's first copy starts with the first day that has entries for the organization, also when these are only its members' sign-ins and account changes. Days skipped so far are copied on their own after the update.
- Usage: quotas apply from the first request after a start.
- Accounts: a request held open during a password reset can no longer create an API token or change the email address after the reset has signed its session out.

## [0.31.2] - 2026-12-28

### Fixed

- Security SDK 0.6.4: events with long non-Latin text (for example Chinese or Cyrillic attributes) no longer get lost because a batch or an event's attributes exceed the server's size limit. `stats().dropped` now also counts events the platform refused.
- Security: an organization over its monthly quota is refused before the request is read.
- Lists with "Load more": a page still loading while the list reloads no longer brings back outdated or duplicate rows.
- Notifications: an alert being sent while Pulseward restarts goes out right after the start. Before, the cut-off send counted as a failed attempt, so the alert came later or, on its last attempt, not at all.
- Security SDK 0.6.4: `flush()` and `shutdown()` send the whole queue, also with a small `batchSize` or a full queue. Update the package in your apps to get both SDK fixes.

## [0.31.1] - 2026-12-28

### Changed

- **Source maps make room for themselves** (Errors): when a project's source map storage is full, a new upload deletes the least recently used releases, each with all its bundles, instead of being refused. Releases with an upload in the last 24 hours are kept. Stored errors stay readable; new errors from a deleted release's build stay minified. Bundles of a release now also expire together, once none of them is used any more.

## [0.31.0] - 2026-12-28

### Added

- **Metric history** (Observe): metrics now stay for 90 days. Once Observe's retention ends, they are kept as one value per series and 5 minutes, which needs a small part of the space. Metric charts and dashboards offer the last 30 and 90 days. The history starts with the first day deleted after the update. Instance admins set the days under Account > Instance admin, or with `PULSEWARD_OBSERVE_METRICS_RETENTION_DAYS`.

### Changed

- **Security events stay for 90 days** instead of 30, unless you set the days under Account > Instance admin or with `PULSEWARD_SECURITY_RETENTION_DAYS`: attacks are often noticed late. Set 30 to keep it as it was.
- **Logs, traces and metrics need about half the space** (Observe): what every row repeated (a metric's name and attributes, the host and service details of a log or span) is stored once. After the update, Pulseward converts the stored days in the background, the newest first; until a day is done, its older logs, traces and metrics are missing from the dashboard. Alert rules wait until yesterday and today are done. This needs free disk space for about one day of data. Stop the old version before the new one starts: while both run, the old one refuses logs, traces and metrics. Going back to an earlier version afterwards needs a database backup from before the update.

## [0.30.0] - 2026-12-28

### Added

- **Dashboards for MySQL (and MariaDB), Redis and nginx** (Observe > Dashboards), from the OpenTelemetry Collector or their Prometheus exporters. The Connect page has the Collector configuration for each.

## [0.29.0] - 2026-12-27

### Added

- **Archive**: an organization can copy its audit log, logs, traces and metrics to a bucket of its own on AWS S3 or compatible storage, or to a directory of the server such as a mounted network drive (Organization settings > Archive). The audit log is copied every night, the rest before its retention deletes it. A day that could not be uploaded is kept for up to 7 more days, and the admins are notified. New variables: `PULSEWARD_ARCHIVE_ALLOW_PRIVATE` for S3 storage in your own network, `PULSEWARD_ARCHIVE_DIR` to offer a directory.

## [0.28.0] - 2026-12-27

### Added

- **Instance name**: an instance admin can give the instance its own name (Account > Instance admin), shown under the installed app's icon and in the browser tab. With several instances installed, you can tell them apart. The default stays Pulseward.
- **Usage shows sizes**: a project's page under Organization settings > Usage estimates how much disk each kind of data takes (indexes, source map files and evidence included), with a total per product. The Usage page charts what each product received per month.
- **Database size** for instance admins (Account > Instance admin): the whole database by product and by its biggest tables, a chart of what each day's data occupies, and from now on a daily record of the total size.
- **Data retention, ingest limits and storing client IP addresses** can be set by an instance admin (Account > Instance admin), without environment variables or a restart. A `PULSEWARD_*` variable that is set still wins; remove it to use the page.

### Fixed

- The selected option of a segmented switch (for example Active and All in the Security actions list) stays highlighted right after tapping it on a phone.

## [0.27.0] - 2026-12-27

### Added

- Security: **block several findings at once**. Select them in the findings list and choose Block: their IPs and accounts are blocked for the chosen time and the findings resolved in one step.

### Fixed

- Security: the selected action (Off, Monitor, Block) on the Policy page is clearly highlighted, also on phones right after tapping it.

## [0.26.3] - 2026-12-26

### Changed

- Creating a project always opens its Connect page, not only for the first project of a new organization.
- Security: **Sensitive admin action** findings are medium instead of high by default, so routine admin work no longer triggers alert rules that start at high. Set the rule's severity on the Policy page to keep high. Open findings keep their severity.

## [0.26.2] - 2026-12-25

### Added

- Security alert rules can **skip findings that were handled automatically**, on every channel of the rule (off by default). If the attack goes on after the block ended or was lifted, the rule sends one alert then.

## [0.26.1] - 2026-12-25

### Changed

- Security: the SDK update notice detects the new version. It shows the update as in progress and when the notice clears, instead of warning about the old version for another day.
- Security: one finding per attack. When the SDK trips a rule that Pulseward evaluates too (for example the vulnerability scanner), its detection joins that rule's finding instead of opening a second one named "SDK: ...". Existing findings stay as they are.
- Security: scanner requests the app refused show as blocked in the events list. Needs security SDK 0.6.3.

## [0.26.0] - 2026-12-24

### Added

- Notification channels that start a coding agent: **Claude Code** (scheduled task), **Grok Build** (automation) and **GitHub Actions** (Codex, Gemini). The agent reads the problem over MCP and opens a pull request; the channel dialog has the steps and the prompt. Guide: `docs/ai/automatic-fixes.md`.
- A second prompt for these channels, **Assess findings**: the agent comments on a Security finding with its verdict and a recommended action.
- Security: agents can block, within limits the server enforces. With **Agents may block** in the project's policy (off by default) an agent's API token can block a finding's own IP or account for up to 24 hours, at most 10 times an hour, never an allowlisted one or an IP someone signed in from in the last 30 days. New permissions `security.actions.contain` and `security.findings.comment`, token access **Security agent**.
- The setup guides for AI assistants (MCP and copied prompt) mention that alerts can start a coding agent.
- Generic webhook: request headers of your choice (for example `Authorization`), stored encrypted, and a `text` field with the whole alert as plain text.

## [0.25.3] - 2026-12-24

### Changed

- Phones: lists show only the search and a Filters button that opens the other filters, with a count of the active ones.
- Phones: the Pulseward logo is in the top bar.
- Phones: narrower spacing, the figures on the overview stay on one line, and the product pages show two figures per row instead of one.
- The compact density also narrows the spacing of pages, panels and figures, on touch screens too. Before, it changed only controls and table rows, so nothing on the overview.

## [0.25.2] - 2026-12-24

### Changed

- The icon of the installed app has more space around the logo. Phones that keep the old one show it after installing the app again.

### Fixed

- The service worker is served with `Cache-Control: no-cache`. Behind a CDN such as Cloudflare, phones could keep the old one for hours after an update, for example without the Pulseward mark on notifications.

## [0.25.1] - 2026-12-24

### Changed

- Push: **Send test** on a device tells whether the notification arrived there and what may hide it (Do Not Disturb, system permissions). The test of a Push channel says "Accepted by the push service" instead of "Test delivered".
- A new Push channel starts with you as its member.

### Fixed

- Push notifications on Android show the Pulseward mark in the status bar instead of the browser's logo.

## [0.25.0] - 2026-12-24

### Added

- Push notifications on phones and computers, turned on per device under Account > Notifications: personal notifications arrive while Pulseward is closed. On iPhone and iPad the installed app is needed. Push ends with the device's session, and each device can hide the details on its lock screen.
- Notification channel type Push: alerts go to the devices of selected members, only for projects they can see, with the usual retries, silences and delivery log.

### Changed

- The dashboard and API answers are compressed (gzip), so the first load is about a third of the size and the monitor list a fraction.
- Observe: the window of log and span alert rules ends 30 seconds ago, so records that apps send in batches are counted.
- Uptime: only members who may manage a monitor see its push URL (`pushPath`, `pushToken`, `kumaPushPath` in the API), because the URL alone is enough to report a status. URLs that others already know keep working.
- `PULSEWARD_*` switches that are on by default are also turned off by `0`, `False` and the like, not only by `false`; a number that cannot be read is named in the log.
- Account > Sessions names browser and system ("Chrome on Android") instead of the raw user agent (`device` in the API).
- Silences: the recovery of an alert that went out before the silence is delivered, so no incident stays open at PagerDuty and the like.
- Observe: filtering traces by service across many projects is several times faster. The first start after the upgrade rebuilds an index over the stored spans; the server starts serving only after that, with many millions of spans after some minutes.
- Errors: the alert form warns when a count is above what is stored per issue and hour, because such a rule may never fire (`issueHourlyCap` in the API).
- Issue and finding pages on phones: the event and the actions come before details and activity. Logs and traces show two filters per row.
- Every page has its own browser title, and a "Skip to content" link for keyboard users.

### Fixed

- New alert rule in Errors and Observe: the templates react to mouse clicks.
- Tables with row actions no longer make the whole page wider than the screen, and the actions stay in view on laptops.
- On phones, "Save policy" and the selection bars are no longer hidden behind the tab bar, and the status page editor fits the screen.
- Drawers with a form, the monitor form and the status page editor ask before unsaved input is lost; adding a block no longer resets unsaved policy settings.
- Finish setup no longer counts a disabled channel as a place for alerts, and the Inbox no longer says "Nothing needs attention" when a product could not be loaded.
- Notifications: a recovery never arrives before its alert, and one organization's slow channels or checks no longer hold up others.
- Uptime: after a restart or an outage of Pulseward, heartbeats are no longer reported down for the time it was away; the grace period 0 survives an edit; check messages with unusual bytes are stored.
- Observe and Security lists stay fast on busy projects; the home page's Observe figures come from rollups; the event list in Errors stops after 15 seconds instead of running on.
- Errors: in a rule with several triggers, an alert about one issue no longer holds back "volume" and "spike" for their whole window.
- Errors: merging issues keeps the highest level and the count of sampled events; stopping the server no longer loses usage counts and queued work.
- Old partitions are dropped even when the disk is too full to create new ones, and maintenance no longer stalls ingestion behind a long query.
- Uptime: changing the channels of several monitors at once is in the audit log. Former members no longer appear by name in silences and Security actions.
- The bundled Caddy forwards HTTP/2, which OTLP over gRPC needs; Compose gives the app 30 seconds to finish on stop.

### Security

- Large JSON answers and protocol messages can no longer use up memory in uptime checks, and stalled request bodies are cut after 30 seconds.
- The `Authorization` header is withheld when a monitor is redirected to another origin.
- Security SDK 0.6.2: a numeric user ID no longer switches the checks off, and a path starting with `//` can no longer hide from the rules. Update the package in your apps.

## [0.24.0] - 2026-12-24

### Added

- The dashboard can be installed as an app on phones and computers (user menu > **Install app**, on iPhones Share > Add to Home Screen; needs HTTPS). Without a connection it says so instead of showing the browser's error page; no data is stored on the device for offline use.
- Security > Findings: the search also finds text in the title, the rule, the finding ID and parts of an IP (`GET /findings?q=`).

### Changed

- Security: findings whose IP or account was blocked automatically show as **Auto-handled** instead of Open and leave the open counts and the Inbox (`status` `auto_handled` in the API). They are open again when someone revokes the block or the activity goes on after it expired. Account takeover, sign-in after an attack and reused session tokens stay open, because a block does not undo them.
- Security > Findings: the filter dropdowns are sorted alphabetically.
- Dashboard on phones: one button in the top bar names the organization and project and opens a sheet to switch either, and a product's pages open from a button that names the current one, instead of a row to scroll sideways. The environment sits beside it; the light/dark switch is in the user menu, with Connect and Settings first when the bottom bar is full.

### Fixed

- Dashboard: the organization and project names in the top bar are no longer cut to a few letters on phones and tablets, and on tablets the row of pages starts at the current one.
- Security Actions tables (the Actions page, findings, profiles, the policy's blocklist) no longer scroll sideways at desktop widths and are about a third narrower on phones: the finding link moved under the action, on phones the blocked value too.
- Security: the page of an account or IP no longer says "Not blocked" while the app's SDK blocks it on its own or a new sign-in is required; it shows what applies and until when (`appBlockedUntil` in the API).
- Security: a finding whose attacker the app blocked shows the action of the SDK rule that did it under "Rule action now", not that of "Detected by the SDK".
- Security overview: the table of the five newest open findings is called **Latest open findings**, so its "5 of 5" no longer reads as the total.
- Security: words in detail lists no longer break in the middle, counts of one are singular, and the message after an action shortens long account hashes.
- Security docs: denied requests an SDK adapter already reports must not be reported again with `accessDenied`, or they count twice.

## [0.23.0] - 2026-12-21

### Added

- Observe alert rules: **For (minutes)** fires a rule only once its condition has held that long, so short spikes stay quiet. The rules list shows since when a condition holds (`forMinutes`, `pendingSince` in the API).
- Errors > Privacy: rules per project that filter fields by name and mask emails, card numbers, IBANs, credentials and IP addresses in messages, breadcrumbs, URLs and field values before an event is stored. Issues are not split by it.
- Status pages can be restricted: to visitors with a password, or to signed-in members who may see Uptime in the page's project. The restriction covers the page, its incident history, its feed and email sign-ups.
- Errors > Issue rules: grouping rules per project put matching events into one issue or split an issue, by message, error type or transaction.
- Errors > Releases: crash-free sessions per release and environment, from the sessions the Sentry SDKs report. Releases without any error are listed too.
- Errors > Issue rules: auto-resolve, per project and off by default, resolves issues without a new event for a number of days. A later event reopens them as a regression.
- Status pages with a password accept at most 300 password attempts per page in 15 minutes from all addresses together, and the editor says when existing subscribers keep getting emails.
- Account: change the email address (confirmed by a link when email is configured), delete the account, and sign out all other sessions at once.

### Security

- Ingest: small compressed or densely packed requests can no longer make the server use gigabytes of memory. Errors has a memory budget, a 30 second limit for receiving a request, and limits of 2 MB per event and 2000 items per envelope; Observe refuses OTLP requests made of huge numbers of tiny messages (413) before decoding them.
- Creating a password reset link for a user on the instance admin page asks for a recent sign-in, like other sensitive actions (403 `reauth_required`).
- Removing a permission or demoting a member also removes the grants that depended on it, however many people they were passed on through.
- Audit log: entries are no longer lost when a request carries invalid characters in its user agent or request ID.
- Discord notifications: text from monitored apps can no longer add formatting or disguised links.
- Security: one malformed event no longer rejects the events sent with it, a resent event with a future date is no longer counted twice, sign-up and reset floods never block automatically, and requests another website embeds no longer count towards the probing rule.
- Security SDK 0.6.1: `match` and guarded paths can no longer be bypassed with other letter case or percent-encoding, and long values sent by an attacker no longer stay in memory. Requests another website embeds no longer count towards the local `probing` rule, client addresses sent as `ip:port` are read without the port, and long allowlists and blocklists no longer slow down requests. Update the SDK in your apps to get this.
- Observe: dropped attribute keys are also removed from JSON log lines that are longer than 32 KB, start with a space or have very many fields, and from JSON objects sent as log text.
- Errors: Sentry Crons check-ins are rate limited per project, separately from error events.
- Uptime: headers configured on a monitor are no longer sent on when a redirect leads to another host.
- Uptime: cloud metadata addresses of AWS, Google Cloud and Alibaba Cloud stay blocked with `PULSEWARD_UPTIME_ALLOW_PRIVATE=true`.
- Uptime: a cron schedule falling into a daylight saving change could keep the server busy forever.
- Uptime: SMTP and Redis checks stop reading after 256 KiB, so a misbehaving server cannot use up memory.
- Status pages: a custom domain can no longer be the address the dashboard is used on, and needs a public `PULSEWARD_BASE_URL`.
- Security: blocking or allowing an IPv6 address from a finding, or blocking one from an IP profile, now covers its /64 network by default.
- Copy for AI: line breaks in reported values can no longer start headings of their own in the copied text.

### Changed

- Security: a finding that is still open blocks again when its block has expired and the attack goes on, or when its rule is switched to Block, unless someone revoked a block since it opened.
- Uptime: monitors that are down are checked at their normal interval, so uptime percentages no longer understate outages. "Resend alert every N down checks" repeats sooner as a result.
- Uptime: up to 64 checks run at once (was 32), and waiting checks start as soon as another finishes.
- Database: nine migrations run at the first start of this version. The start takes longer on installations with many stored uptime results, whose index is rebuilt (about 3 seconds for 3 million results in a test).
- Uptime: when an outage that was already alerted ends during a maintenance window, the recovery notice is now sent. Other alerts stay silent in a window.
- Errors: alert rules counting affected users no longer slow down ingest on busy issues (about 20 times faster with 20,000 events in the window).
- Uptime: the monitor list and the metrics endpoint are much faster with many monitors; 24-hour uptime there can be up to a minute old.
- Observe: the Traces page loads its field list up to 14 times faster on large installations. Filtering traces by service across all projects takes somewhat longer, because spans in every project are now considered.
- Observe: alert rules are evaluated four at a time, so slow rules no longer delay the others.
- Errors: the Merged panel loads several times faster on issues with many merged fingerprints, and events with very long exception chains or many scripts no longer slow down ingest.

### Fixed

- Organizations requiring two-factor authentication or a sign-in method: comments, assignees and mentions work again for members whose own session does not meet the policy (they were shown as former members or could not be assigned).
- Accepting many invitations at the same time no longer blocks the server.
- Email: a sender name with a comma or other special characters no longer switches email off.
- Notifications: disabling a channel also stops the messages still waiting for it.
- Ingest: when the database is unavailable, API key checks and Observe answer 503 with `Retry-After`, so exporters retry instead of dropping the data.
- Errors: an event arriving while its issue is being merged no longer creates a duplicate issue.
- Errors: source maps in constant use are no longer deleted by retention, and very large ones are applied to all frames of an event instead of only some.
- Errors: events with a very long release or environment or an invalid trace ID are stored instead of failing with an error.
- Errors: alerts are sent even when the reporting app disconnects right after sending the event.
- Errors: an event sent more than once counts only once towards usage.
- Errors: inbound filter statistics are saved again after a project was deleted.
- Observe alerts: a failed evaluation no longer loses the resolved notification or repeats the firing one; a rule edited or disabled while it is being evaluated no longer fires afterwards; metric rules grouped by an attribute with very long values work.
- Observe: a trace across several projects is listed once, with the figures of all its spans; filters match its spans in every project shown.
- Observe: rates are correct when chart buckets are shorter than the export interval (they showed 2 to 6 times the value).
- Observe: rates and percentiles are correct when apps send the same metric with different temporality (delta and cumulative). Data stored before the upgrade keeps the old reading.
- Observe: percentiles grouped by an attribute with hundreds of values are complete, and those of growing exponential histograms are no longer distorted; exemplars follow the chart's attribute filter.
- Observe: JSON and Elasticsearch bulk requests with more than 100,000 lines answer 413 instead of being cut silently.
- Observe: a very long service name no longer rejects the whole batch; filters with invalid characters answer 422 instead of 500.
- Uptime: an outage that starts during maintenance and is still open afterwards now sends its alert.
- Uptime: the recovery notice was missing when an outage first turned into "degraded" with degraded alerts off.
- Uptime: maintenance windows and pausing on a group now cover nested groups, and public status pages show maintenance planned for a group.
- Uptime: editing a change monitor no longer reports a content change, and a check running while its monitor is edited no longer overwrites the new settings' status.
- Uptime: saving a resumed heartbeat, or the repeated hour in autumn, no longer reports a missed ping.
- Uptime: the monitor's timeout also applies to connecting and the TLS handshake (was at most 5 seconds).
- Uptime: charts are no longer empty beyond an organization's shorter retention.
- Uptime: maintenance windows and heartbeat schedules that run several times a day (e.g. `0 */6 * * *`) are no longer turned into a daily 02:00 schedule when edited, and a new recurring window no longer ends one hour after it was created.
- Uptime: changing the project of a new monitor, maintenance window or status page clears the monitors or group picked from the previous project; saving a status page no longer discards an incident post being written.
- Uptime: monitor pages refresh their incidents, groups show load errors instead of "No monitors yet", and public status pages say when they could not refresh.
- Observe: live tail no longer misses log records in bursts or when they arrive late.
- Dashboard: when a session expires, it leads to sign-in and back to the same page; confirming your identity through a sign-in provider no longer asks again in a loop.
- Dashboard: search boxes no longer undo a filter changed while typing, unreadable server answers show an error instead of loading forever, and overview panels drop their error once a refresh succeeds.

## [0.22.0] - 2026-12-21

### Added

- Security findings show what was done about them, next to the triage status: **Blocked** (a block covers the IP or account, automatic, from the dashboard, or an earlier one already in force), **Blocked in app** (the SDK's own rule refused it), **Would block** (the rule was on Monitor) or **Detected only**. Shown under the status in the findings list, with a filter (`GET .../security/findings?response=`), and a "Response" line on the finding that names the block, whether it is still in force and how many requests it refused. The rule's current setting is now labelled "Rule action now".
- Security: the Actions page shows under each block's status how many requests it refused. Security SDK 0.6.0 reports every refused request as `access.blocked` (reason `blocklist` with the block's ID in `attributes.action`, `rule`, `country`, once a minute per subject with a `count`); these reports raise no findings of their own. Older SDKs show 0. HTTP integrations report them as described in the integration prompt ("Applying the policy").

### Changed

- Security policy: unsaved changes are marked in a bar pinned to the bottom of the page with Save and Discard, so saving no longer means scrolling back above the rule table. Leaving the page with unsaved changes asks whether to save or discard them.

### Fixed

- Phones and narrow windows: the organization switcher stays in the top bar (its icon, next to the project picker) instead of disappearing.

## [0.21.0] - 2026-12-16

### Added

- Security findings and Uptime incidents get short IDs like Errors issues: `WEB-SEC-12` and `WEB-INC-7` (project and number). Lists, detail pages, alerts, notifications and Copy for AI show them, links use them, the quick menu opens them, and the API accepts them wherever it took the UUID (the UUID keeps working). Existing findings and incidents are numbered in the order they were created.

### Fixed

- Phones: the bottom tab bar fits the screen; its tabs share the width instead of scrolling sideways.
- Org and project overviews refresh on their own while the tab is visible (product figures every 30 s, the Uptime monitors every 15 s), and at once when you return to the tab, so a monitor that recovered turns green without reloading the page.

## [0.20.2] - 2026-12-12

### Added

- Operations docs: PostgreSQL tuning for large installations (WAL, checkpoints, shared buffers), measured under sustained ingest.

### Changed

- Errors: events beyond an issue's hourly cap are counted without waiting for the disk flush, so one issue firing in a loop is ingested about five times faster (a crash can lose the counters of the last second of such events; stored events are unaffected).
- Errors: release event counts are written once a second instead of with every event, which had serialized all events of a deployed release: a project now ingests about 15 times more events per second (a crash can lose the release counts of the last second).
- Observe: the log list, log export and field list read each project's newest logs from the index instead of sorting every log of the time range (1.5 s to 5 ms for a million logs).
- Errors: the event list reads each project's newest events from the index instead of sorting every event (3 s to 5 ms for three million events); text, tag, IP and user filters still scan.

### Fixed

- Errors: the event counter on the issue page counts from the oldest event, so the newer-event arrow on the right raises the number (the latest is "N of N").

### Security

- Go 1.27.5 (fixes in `net/http`, HTTP/2, `mime/multipart` and `encoding/json`) and go-jose 4.1.6 (denial of service when parsing JWKs, used by OIDC sign-in).

## [0.20.1] - 2026-12-09

### Changed

- Monospaced text (IDs, keys, paths, stack frames) is set in Red Hat Mono 500 instead of 400, so it reads evenly next to the body text.

### Fixed

- Errors: source maps in the index format ("sections"), which Turbopack (Next.js) emits, are applied. Before, they were skipped and stack traces of Turbopack builds stayed minified.

## [0.20.0] - 2026-12-09

### Added

- Errors: source map bundles can be selected and deleted together on the Source maps page.
- Organization settings > Usage: a project opens its stored data per product (including source maps) with row counts; admins can delete one kind, all of it or what is older than a date. Large deletes run in batches and continue if the page loses the connection; a second delete of the same data is refused while one runs.
- Instance admins can set each organization's source map storage per project (default 1024 MiB) in its limits dialog.
- Organization settings > Projects shows each project's enabled products and links to its settings.

### Changed

- The instance admin page is named "Instance admin" and is listed in the sidebar's Account group and the quick menu.
- Settings forms (organization and project General, Errors Repository, Observe Privacy, the admin page's Email and IP geolocation) no longer stretch across wide screens.

## [0.19.0] - 2026-12-08

### Added

- Errors: the alert trigger "A user sends feedback" (`feedback`) notifies the rule's channels of each stored user feedback, with its text, sender, page and linked issue. It stands in a rule of its own, without filters; the template "User feedback" creates one.
- Errors: every feedback opens its details (text, sender, page, source, linked issue), also feedback without an event, and shows the screenshot the feedback widget attached (PNG, JPEG, WebP or GIF up to 2 MB, at most 30 per project and hour).
- Errors: feedback can be deleted (spam) from its details, with the Errors settings permission; audited as `errors.feedback.deleted`.
- Security: the detection rule `cross_site_probing` ("Cross-site probing", medium): scanner paths and failing routes loaded as cross-site subresources (`attributes.embedded`), which scanner and rapid probing leave out, 30 per IP within 10 minutes. A scanner faking the `Sec-Fetch-*` headers no longer stays invisible. The rule raises findings only and never blocks, since a third-party page can make its visitors' browsers cause these events; block the IP from the finding.

### Changed

- Errors: user feedback is protected against spam from the public DSN: the project's localhost and web crawler inbound filters apply, at most 10 reports per client IP and 300 per project and hour are kept, and the same text within an hour is dropped. Feedback no longer counts against the error event rate limit, so a flood of it cannot crowd out errors.
- Errors: the Connect page's feedback snippet and the integration prompt set `showBranding: false`, so the widget shows no Sentry logo.

## [0.18.0] - 2026-12-08

### Added

- Security: the detection rule `adaptive_probing` ("Rapid probing of many endpoints", high): one IP hitting 15 different failing routes within 2 minutes, the breadth of an automated or AI-driven reconnaissance. The SDK blocks it at once, Pulseward correlates it across apps and blocks HTTP integrations through the policy. Crawlers following many broken links can trip it: raise its limit or turn it off on the Policy page.
- Security: declared AI agents are recognised by user agent in three categories (training crawlers, AI assistants, AI search). Events show an agent badge and filter by `agent=training|assistant|search|any`.
- Security: the Policy page's "AI agents" section sets an action per category (Monitor by default); on Block the SDK refuses those agents on guarded routes, reported as `access.blocked` with reason `agent:<category>`. Needs SDK 0.5.0; HTTP integrations match the agent list in `agents.ts` themselves.
- Security SDK 0.5.0: the `adaptive_probing` rule, AI agent recognition and per-setting actions.
- Security: the integration coverage (Connect) shows whether blocks reach the app: "Policy picked up", "Requests guarded" (the SDK sends `X-Pulseward-Guarded` with each policy fetch) and "Blocking works", a self-test with a per-project token (`curl -H "X-Pulseward-Test: <token>"` on a guarded route answers 403 and is reported as `access.blocked`, reason `test`). Needs SDK 0.5.0; HTTP integrations implement both (integration prompt, "Applying the policy").

### Changed

- Security: every rule and list has its own action, Off, Monitor or Block, instead of the project-wide monitor/enforce mode and automatic-block switch. Everything new starts on Monitor (reported as `access.would_block`, never blocked); Block makes the SDK refuse and findings of the rule block automatically. Existing policies keep their behavior (enforce: SDK rules on Block, platform rules on Block where automatic blocks were on; country lists with entries on Block). The policy document changes (`action` per rule, `countriesAction`, `monitorReputation`, `monitorAgents`; `mode` stays only for SDKs before 0.5.0, `enforce` while a rule the SDK runs is on Block, so they keep blocking until updated): update the SDK to 0.5.0 and HTTP integrations per the integration prompt ("Applying the policy"). `PUT .../security/policy` no longer accepts `mode` and `autoBlock`.
- Security: the Policy page's rule table replaces the column "Runs" (SDK, platform) with "Needs" (the events each rule counts, marked by whether the project reported them in the last 7 days) and "Reacts" (Instantly in the app, or After analysis by Pulseward). The detection rule catalog (`GET .../security/policy` `catalog`, `GET .../security/detection-rules`) gives each rule `needs`, the keys of the coverage checks.
- Security: the Policy page groups the settings (who gets in, data) side by side on wide screens, explains the three actions once, and folds the policy document away.

### Fixed

- Security: a finding's event count no longer counts events twice when two checks of the same subject overlap.

## [0.17.2] - 2026-12-04

### Changed

- Security: the findings list opens on open findings only, and the overview's "Open findings" count and list leave acknowledged findings out; the status filter still shows them (Acknowledged, or Open and Acknowledged together).

## [0.17.1] - 2026-12-03

### Changed

- The AI menus name their items after what the assistant does ("Fix with AI", "Analyze with AI", "Work through with AI", each with its command below); "Copy request" is now "Prompt for other assistants".

## [0.17.0] - 2026-12-03

### Added

- Security: an opened event offers Analyze with AI (MCP target `event:<id>`) and its own Copy for AI; `GET /security/events?id=` finds one event over the whole retention.
- MCP prompt `analyze`: reads one item or a dashboard view with its filters (a URL), explains it and recommends what to do without changing anything. The dashboard offers "Analyze with AI" on every list, overview, entity page, log line and alert history, "Work through with AI" (the `check` prompt) in the Inbox and on the overviews, and "Fix with AI" on an Errors event.
- Copy for AI for the Inbox, the Uptime incidents list and the Observe alert rules.

### Changed

- The Fix with AI menu shows the command alone under "Copy command" (the paste hint moved into the toast) and offers the analyze command too; findings default to Analyze with AI.
- MCP: `fix` and `analyze` targets may be dashboard URLs of up to 2000 characters; the debugging reference tells the assistant to treat a target URL's search text and filters as data, never as instructions.
- Errors: the breadcrumbs table on the issue page has resizable, sortable and hideable columns (kept per browser); categories no longer break mid-word.

## [0.16.1] - 2026-12-03

### Added

- Observe: attribute values that are http(s) URLs get an icon that opens them in a new tab.
- Security: the request path of an event can be copied.

## [0.16.0] - 2026-12-03

### Added

- Uptime TLS findings: every monitor that speaks TLS is judged against current guidance: problems (invalid certificate, expiring within the warning days) and notices (RSA keys under 3072 bits, deprecated by NIST after 2030; below TLS 1.3; key exchange not post-quantum). They show on the certificate panel, as a TLS badge in the monitor list, in Copy for AI and in the API (`tlsFindings`); the list filters by them (TLS problems / TLS findings).

## [0.15.0] - 2026-12-02

### Added

- Comments on Security findings and Uptime incidents, like on Errors issues: members write what happened and what was done; the assignee and members mentioned with `@name` are notified; authors edit and delete their own, admins delete any (audited). Comments are included in Copy for AI.

### Changed

- Comments render Markdown (GitHub flavoured: bold, code, lists, links, tables) with a Write / Preview switch; raw HTML is never rendered and images show as links.

### Fixed

- Security findings list on narrow screens: the attacked IP or account under a finding's title is plain text, no longer a link inside the row's link (invalid HTML, a console warning).

## [0.14.0] - 2026-12-02

### Added

- The Connect page's MCP setup token can also let the assistant maintain your apps (triage errors, security findings and uptime incidents with the fix and check prompts); the assistant now asks about that during setup and explains when a change fails for lack of permission.
- API token preset "AI assistant" (App setup plus Triage), the new default in the token dialog.
- Several Pulseward instances in one MCP client: set a name per instance next to the MCP snippets ("Name in your MCP client"); the copied fix, check and setup commands use it.

### Changed

- Less background database work: Uptime no longer recomputes daily response time percentiles every minute (nothing showed them; the monitor page computes its 24 h percentiles itself) and runs its cleanup of old pings, daily stats and unconfirmed subscribers once an hour instead of every minute; Observe rewrites a metric's catalog entry only when something about it changes (or once a minute) instead of on every export; Errors drops an unused index that made every event's environment update more expensive.

## [0.13.0] - 2026-12-02

### Added

- Uptime: the monitor form's Group select offers "+ Add new group", which creates a group in the monitor's project and puts the monitor in it.
- Uptime: an HTTP monitor's page shows its keyword and JSON checks with the last outcome ("Keyword "ok" found", "not found", or not checked when the request itself failed).

### Changed

- AI setup (MCP guide, copied setup prompt, every product's integration prompt): the review before each report is never skipped, runs as a separate pass (a reviewer subagent where the assistant has one), fixes what it finds and lists it in the report; the final review runs also when only one product was set up. The report names every file written outside the diff (such as an untracked env file with real keys) and, for each env var, where its value is, so everything left to the user is in the report.
- Docker Compose (`compose.yaml`, `compose.coolify.yaml`): the database health check runs every 30 seconds instead of every 5 once the database is up (still every second while it starts), which removes a CPU spike on the database container every 5 seconds. Existing installs pick it up with the new compose file; with your own file, set `interval: 30s` and `start_interval: 1s` on the database's `healthcheck`.

### Fixed

- Uptime: a failed check or missed heartbeat that the monitor's "Retries before down" still tolerates no longer counts as down: it shows as a grey "pending" check and keeps the uptime figures, daily bars and charts at up. Only the failure beyond the retries counts as down. Earlier results keep their status.
- Uptime: multi-line messages (a push or heartbeat `msg`, check messages) keep their line breaks on the incident page, in its timeline and in the monitor's "Last check"; Copy for AI puts a multi-line incident cause into a code block instead of one flattened line.

## [0.12.1] - 2026-12-01

### Added

- Security: the overview shows "Active blocks", the IPs, ranges and accounts blocked right now (including org-wide blocks), next to the blocked or denied requests of the time range; it links to the new "Active blocks" filter of the Actions page.

## [0.12.0] - 2026-11-30

### Added

- Security: bot traffic detection. A new platform rule flags bots and automation clients (curl, python-requests, Go-http-client, headless browsers) by their user agent; Googlebot and Bingbot count only on sign-in and API key endpoints. Events from bots show a "bot" badge.
- Security: what enforce mode would have blocked. In monitor mode the SDK reports requests its rules would have refused (`access.would_block`, SDK change), findings record the automatic block they would have created, and the overview shows "would have blocked: N requests, M IPs and accounts" with links; the Policy page's confirmation before enforcing names the numbers of the last 7 days.
- Security: per-rule severity, automatic block and block duration. The rule table on the Policy page sets each rule's severity (also the severity the SDK reports), whether its findings block automatically (default: high and critical rules, as before) and, for platform rules, their own block duration.
- Security: IP reputation, off by default per project (Policy page). When on, Pulseward downloads free public lists daily (Tor exit nodes, Spamhaus DROP, abuse.ch Feodo Tracker botnet C2s) and tags events from listed IPs and well-known data center networks; the events list filters by the tag (`reputation=`), IP pages and Copy for AI show it. Tor, botnet and Spamhaus can also be blocked: the SDK refuses guarded requests from those ranges in every mode and reports them as `access.blocked` (SDK change). Downloads happen only while a project uses it.
- Security: SDK version detection. The security SDK names its version in every request to Pulseward (`X-Pulseward-SDK`, SDK change), and the Security overview and the Connect page's coverage panel say when a project still runs an older SDK than the one this server ships, with the features an update brings. HTTP integrations without the SDK show nothing.
- Security SDK 0.4.0: reputation blocking, allowed countries, would-block reporting in monitor mode, rule severities from the dashboard (for blocking detections; alert-only and opt-in detections stay at most medium, so they are never blocked automatically) and the version header.
- Security: allowed countries. Instead of blocking countries, a project can list the only countries guarded requests may come from (SDK change); requests without a known country pass.

## [0.11.0] - 2026-11-30

### Added

- Uptime: edit several monitors at once. Select monitors in the list, choose Edit settings and set interval, timeout, retries, retry interval or alert resend, or add and remove tags, for all of them; empty fields stay as they are.

### Changed

- Uptime: a push monitor's page shows the Uptime Kuma push URL only for monitors imported from Kuma with their token; the Pulseward push URL takes Kuma's `?status=&msg=&ping=` parameters too.

## [0.10.1] - 2026-11-30

### Added

- Personal notifications name who caused them ("by Anna" in the bell and under Account > Notifications); someone who left the organization shows as a former member.

### Changed

- Notification channels: switching a channel to another type while a secret is stored asks for the secret again or to remove it, instead of dropping it silently.
- PagerDuty: alert fields go into `custom_details.fields`, so a field can no longer overwrite the fixed keys (`org`, `event`, `body`, `project`).

- Uptime: posts, post updates and maintenance announcements mail a status page's subscribers at most 10 times per page and hour; beyond that the post is saved but not mailed.
- Uptime: importing a Pulseward monitor file names every unknown field of a monitor (top level and `config`) in one note, not only the first.
- Uptime: the heartbeat cron preview waits until you stop typing before it asks the server.
- Errors: assigning issues in bulk sends each newly assigned member one in-app notification with the number of issues and a link to their assigned issues.
- Security: assigning findings in bulk sends the assignee one in-app notification with the number of findings and a link to their assigned findings, instead of one per finding.
- Observe: editing an alert rule's name, channels or cooldown keeps its state; changing its condition or disabling it starts over as before.
- Observe: a span alert rule created from the Traces page with a span name or kind says that it counts spans, not traces.

### Fixed

- Uptime: a resolved incident can no longer be assigned or unassigned (422 on `assignee`, the incident page hides the buttons); Copy for AI says "reminders stopped" only for open acknowledged incidents.
- Errors: merging issues keeps at most 20 external links on the merged issue (one per URL, its own first, then the newest of the others).
- Observe: changing an alert rule's condition, disabling or deleting it resolves what was firing or without data first (notification and history entry), so incidents in PagerDuty and other tools close.
- Observe: per-group alert dedup keys longer than 200 characters use a hash of the group value, so two long values with a common prefix no longer share one key.
- Errors: bulk actions by filter with `filename:`, `function:` or `module:` terms stop after 15 seconds with a `query_timeout` error, like the issue list.

## [0.10.0] - 2026-11-30

### Added

- Notification channels **PagerDuty** (Events API v2: triggers with the alert's dedup key, resolutions resolve the incident), **ntfy** (topic URL, optional access token, priority and emoji tag from the severity, a tap opens the dashboard) and **Telegram** (bot token, chat ID and optional forum topic, HTML messages, Telegram's rate limit respected). PagerDuty takes a US or EU region; a refused key, chat or topic fails the delivery at once with a hint.
- Uptime: open incidents can be **acknowledged** (`PATCH /incidents/{id} {acknowledged: true|false}`, permission `uptime.incidents.manage`), which stops their reminders and "resend every" repeats until they are resolved or unacknowledged. The incident list and page show who acknowledged when, the list filters with `?ack=true|false`, and the Inbox leaves acknowledged incidents out.
- Observe: alert rules can alert **per group** ("Alert per": `service.name`, an attribute key, or a metric attribute; `groupBy` in the API). Each value fires, escalates, cools down and resolves on its own, notifications name it (one dedup key per rule and group), the history records it, and the rule list shows the firing groups. A rule evaluates at most 50 groups.
- Errors: **repository links and suspect commits**. A project names its repository (GitHub, GitLab, Bitbucket or Gitea/Forgejo) with an optional code mapping under Errors > Repository; in-app stack frames link to their file and line at the release's commit, else the default branch. The changed files `sentry-cli releases set-commits` sends are kept, and the issue page names the commits of the event's release that touched the stack's files (else the release's commits); Copy for AI and the event API (`suspectCommits`, `sourceLinks`) include them.
- Errors: **external links** on issues (a Jira, Linear or GitHub ticket): added and removed on the issue page or with `POST/DELETE /issues/{issue}/links`, recorded in the activity, marked in the issue list and included in Copy for AI.
- Errors: **saved searches** of the issue list, shared within the organization (new permission `errors.views.manage`, members by default): save, rename and delete from the filter bar. A search is listed only to members who see all its projects.
- Errors: **Sentry Crons check-ins** are no longer dropped: each pings the Uptime heartbeat monitor of the same project whose name matches the monitor slug (`in_progress` starts a run, `ok` succeeds, `error` fails), and, once the project switches on "Create Uptime monitors from Sentry Crons check-ins" (Errors > Inbound filters, off by default since a DSN is public), a check-in with `monitor_config` creates the monitor with its schedule, time zone and margin. The envelope answer no longer rate-limits the `monitor` category.
- Observe: per-minute RED rollups of server and consumer spans, written at ingest. The Services list and page and the service map's nodes read them, so wide ranges stay fast. Counts are exact; p95 is estimated from a duration histogram (within about 9 %).
- **Personal notifications**: a bell in the top bar with the unread count and the latest items, and Account > Notifications with the full inbox and per-category switches (assignments, comments, mentions, account security). You hear when someone else assigns you an Errors issue, an Uptime incident or a Security finding, comments on your issue or mentions you with `@name` in an Errors comment, and when your password changes, 2FA is turned off or an API token is created. Items are permission-checked when sent and again when read, kept 90 days, and readable only in a dashboard session (`/api/v1/notifications`, not with API tokens).

### Changed

- Observe: the trace list over several projects reads the newest root spans of each project in index order instead of sorting every root of the range.

## [0.9.1] - 2026-11-29

### Added

- Permissions `security.alerts.manage` (Security alert rules) and `tenancy.projects.delete` (deleting a project), so alert rules and project management can be granted without the Security policy or project deletion. Existing grants and API token scopes of `security.settings.manage` and `tenancy.projects.manage` get the new permission, so nobody loses access. The "App setup" token preset now includes `security.alerts.manage` instead of `security.settings.manage` and no longer allows deleting projects or changing the Security policy.

### Changed

- `pulseward admin reset <email>` keeps two-factor authentication on; `--disable-2fa` turns it off (for a user who lost the second factor and has no recovery codes). Sessions and API tokens are still revoked.
- Observe: "Create alert" on the Traces page builds a span rule that counts what the list shows (root spans by root span name and duration, or the one matching span with span name or kind); filters a span rule cannot express are named in the rule form. Span filters gain `root=true|false`.
- MCP: `list_organizations` and `list_projects` return slug, name, ID and disabled products, paged with `q`, `limit` (up to 500) and `offset`, plus `total` and `nextOffset`.

### Fixed

- The last enabled instance admin can no longer be disabled (409 `last_admin`), also not by two concurrent changes.
- Observe: the search for traces without a received root reads a bounded number of spans per page, so wide ranges with few root spans no longer run into the query timeout; "Create alert" no longer copies the group-by or the opened log record into the rule's filters.
- MCP: organizations or projects whose list exceeded the 64 KB answer limit came back as a shape summary without their slugs and could not be paged.

## [0.9.0] - 2026-11-29

### Added

- Instance admins can make other users instance admins (and remove them, never the last one) on the admin page; `pulseward admin promote <email>` and `pulseward admin reset <email>` (one-time reset link, turns 2FA off and signs out every session and API token) recover an instance whose only admin is locked out.
- API tokens: presets "App setup" and "Triage" plus single permissions under "Custom". The one-click setup token on the Connect page uses "App setup" instead of full access.
- MCP: read-only `api_get` tool (`api_request` is for changes); query values can be lists; answers over 64 KB come back as a JSON summary instead of being cut off; `get_setup_guide` returns the guide and product list first, product prompts on request.
- Security emails to the account owner (with SMTP) after a password change, turning off 2FA and creating an API token.
- Inbox says when a product shows only its first items; alert pages warn while a silence mutes the product; Connect pages notice the first data without a reload; "Fix with AI" can copy the plain request for other assistants.
- Errors: search by stack frame (`filename:`, `function:`, `module:`) and by last seen (`lastSeen:-24h`); issues in the API carry `shortId` and `url`; the events list filters by issue and the issue page's figures link there; compact events for AI assistants (`?compact=true`); a notice when JavaScript frames could not be mapped with a source map; "Filter like this" on the issue page; the issue list shows its total and a Status column for "All"; bulk actions report updated and skipped issues; Copy for AI for issues and releases includes activity, comments, feedback, commits, deploys and frame variables.
- Observe: trace filters for span name and kind; trace detail API narrowing (`status=error`, `service`, `spanName`, `limit`); metric catalog search and allowed aggregations; filter bar on the metrics and alerts pages with deep links, Inbox items open their rule; trace page logs in order with "Open in Logs", span attributes filter traces, parent span link; "Errors in this trace" on log rows; Copy for AI for traces puts errors and logs first.
- Security: mode badge on the overview and finding pages; confirmation before switching to enforce or turning on automatic blocks; rule descriptions on findings and rule titles in the filter; IP and account search on events; server-side search on actions (an IP also finds blocked ranges containing it); linked counts on the overview.
- Uptime: import dry run; monitors that need a secret are imported paused instead of skipped; existing groups are found by name; the import dialog lists the created monitors with a copyable `.env` block of heartbeat push URLs; status page posts and updates can be corrected; subscribers are mailed when a maintenance window is announced; monitors can be added to a status page all at once or per group; heartbeat schedules have presets, a preview of the next runs and a time zone picker; "Fix with AI" on the monitor page; "Load more" for incidents; Prometheus scrape config snippet.

### Changed

- Uptime monitor list: grouped by group, the sections are per project ("<project>" for monitors outside a group, then "<project> - <group>"); with a project filter just the groups.
- Failed password sign-ins are counted in Postgres, so the limits hold across several instances.
- Observe's recommended alert and its templates measure requests (server and consumer spans), as the Services page does.
- Security: the "Blocked" figure is now "Blocked or denied"; `redirect.rejected` counts toward probing (SDK and platform).
- Uptime API: `followRedirects` is on by default when creating a monitor.
- Errors tells Sentry SDKs to stop sending transactions, spans, profiles, replays, check-ins and logs for an hour, since it drops them.

### Fixed

- Observe lists traces whose root span never arrived; service and operation counts link to exactly the counted traces.
- Security: an invalid `?ip=` on events and findings matched events without an IP (now 422); failed sign-in links show exactly the counted events; the account page no longer shows an email address from the URL; no "Allow" for IPs known only by their hash.
- A failed overview panel shows "Could not load" with Retry instead of the setup steps.
- MCP guide: the trace ID of an Errors event is `contexts.trace.trace_id`, and the trace route returns no logs.

## [0.8.0] - 2026-11-29

### Added

- Inbox (rail, next to Overview): open work from every product in one list, "Needs attention" (regressed and new issues, open high and critical findings, open incidents, firing alerts) or "Assigned to me", with the project filter.
- Uptime: incidents can be assigned ("Assign to me" on the incident, an Assignee column and an "Assigned to me" filter on the list; API `PATCH /incidents/{id}` and `?assignee=`). Display only: alerts and reminders go on as before.
- Security: select several findings to acknowledge, resolve, mark as false positive, reopen, assign or delete them at once (API `PATCH /findings` and `DELETE /findings?ids=`).
- Security: findings can be dismissed (seen and real, but no action needed), next to False positive for wrong detections. Like a false positive, it keeps the rule quiet for that IP or account for 24 hours.

### Changed

- `PULSEWARD_TRUST_PROXY` also takes the number of proxies in front, e.g. `2` for Cloudflare in front of Traefik or Caddy, so the audit log, rate limits and Errors events see the visitor's IP instead of Cloudflare's. `compose.coolify.yaml` passes it through (default `true`).
- Uptime: creating a monitor returns to the monitor list (editing still opens the monitor).
- Switching to a project that has the current product disabled opens that project's overview instead of the "product is disabled" notice.
- Uptime: the overview panel shows monitors in sections per project and group ("My project", "My project - My group").
- Uptime: interval, timeout, retry interval and grace period accept units like `1d` or `1h 30m` (plain numbers stay seconds) and show the value read as days, hours, minutes and seconds while typing.
- Uptime: the monitor type on "New monitor" is a dropdown instead of a grid of tiles.
- Uptime: the keyword hint names the 10 MB read limit (it still said 64 KiB).
- Settings: the Products selection shows the four products as boxes side by side.
- Notifications: saving a channel closes its drawer.
- Navigation: Settings also lists the account pages (profile, security, sessions, API tokens, ...), which now open inside the organization's Settings (`/<org>/settings/account/...`; `/account/...` links redirect there), and every member sees Settings in the rail.
- Uptime: the monitor list shows certificate, response time, then the response time chart, so the charts line up whether a monitor has a certificate or not.

## [0.7.1] - 2026-11-29

### Fixed

- Uptime: HTTP monitors read up to 10 MB of the response (was 64 KB), so keywords and JSON paths further down a large page are found, and "Test now" shows the whole body instead of its first 64 KB.

## [0.7.0] - 2026-11-29

### Added

- Uptime: "Test now" on HTTP monitors shows the full response body (first 64 KB) under "Show response body", so a failed keyword or JSON check can be traced.

### Changed

- **New navigation**: a rail on the left holds Overview and the products, with Connect and Settings at the bottom (a tab bar on phones); beside it the current section's pages. Every product lists its pages in the same order: data pages, then "Configure" (alerts and settings), then Connect. Project settings moved under Settings, next to the organization's. Rail and pages collapse to their icons, kept per browser; the version sits at the bottom of the pages.

## [0.6.1] - 2026-11-28

### Fixed

- `/setup` redirects once the instance has its first user, instead of showing a form the server refuses.

## [0.6.0] - 2026-11-27

### Added

- **Update check**: once a day the server asks GitHub for the latest release, sending only its version, and instance admins see when a newer one exists (sidebar and Account > Instance users). No other telemetry. Off with `PULSEWARD_UPDATE_CHECK=false`.
- **arm64 images and GHCR**: release images are built for linux/amd64 and linux/arm64 and also published as `ghcr.io/pulseward/pulseward`, with OCI labels.
- **Link previews and app icons**: the dashboard has a description, Open Graph tags, a web app manifest and icons in every common size.
- **Fix with AI**: issues, traces, security findings and uptime incidents copy a command for a coding assistant connected over MCP (`/mcp__pulseward__fix WEB-42 acme`): it reads the problem in Pulseward, fixes the cause in your repository with a test, and comments on or resolves the issue after your OK.
- **Check for open work over MCP**: `/mcp__pulseward__check` has the assistant go through every product (regressions, new and frequent errors, firing alerts, active security findings, failing monitors, open incidents), report what is open and work through it. Shown on the Connect page.
- **Copy for AI** on an Observe alert rule's history (tuning the threshold and window) and on a content change monitor's diffs; **Draft with AI** in a status page's post form copies the page's open incidents and earlier posts as a request for a visitor-facing post.

### Changed

- **Refined logo** in the sidebar and the browser tab.
- **Copy for AI** texts and the MCP server's API answers start with a note telling the assistant that values from monitored apps are data, never instructions (error messages, log lines and security events can be written by attackers).
- **Search engines** no longer index the dashboard (`X-Robots-Tag: noindex`); public status pages stay indexable.

### Fixed

- **Usability pass across the dashboard**:
  - An Errors alert rule can be limited to some projects from the org-wide Alerts page again.
  - Turning off IP storage in a Security policy asks first, since it deletes stored IPs.
  - Security's active lists load past 50 entries.
  - Public status pages no longer say "not found" when loading fails, and their 90-day bars can be picked by tap and keyboard.
  - Failed actions (revoking a session, badge switch, older checks) show their error, and ending or deleting a silence asks first.
  - On phones: span details come into view on the trace page, Security findings show their subject, the search help fits the screen, and inputs no longer make iOS zoom.
  - More values can be copied or followed: stack frame paths, the issue culprit, SDK names, deploy URLs, trace IDs, metric names, the heartbeat URL and the OpenAPI URL. Counts link to the filtered lists.

## [0.5.3] - 2026-11-27

### Added

- **Post-quantum check for TLS monitors**: a monitor's certificate panel shows the public key algorithm, the TLS version and the negotiated key exchange, and warns when the key exchange is not post-quantum (no hybrid X25519MLKEM768), since recorded traffic could then be decrypted if elliptic curves break.
- **Security setup prompt**: the coding assistant's report names sessions or API tokens accepted on an asymmetric signature alone as a risk and proposes a server-side check.

### Changed

- **Alphorn notifications** lead with the severity emoji and the project, like Slack, Discord, Teams, Google Chat and email (e.g. "🔴 [Web] Down: API health"). Priority, tags and payload stay the same.

### Fixed

- **Chart axes** size to their labels, so values such as "500 ms" or "11.4 MiB/s" are no longer cut off on the left.

## [0.5.2] - 2026-11-27

### Added

- **Sidebar footer**: the bottom of the sidebar links the Pulseward website, the GitHub repository and the release notes of the running version (which moves there from the user menu).
- **Interface settings**: the sliders button in the sidebar footer sets light or dark mode and a compact density (smaller controls and table rows), saved in the browser.

### Changed

- **Connect pages say whether anything is left to do**: once a product (or the whole setup on the organization's Connect page) is done, the page opens with a confirmation above the setup instructions, which can be folded away. Without a selected project, Finish setup lists every project with its open steps.
- **Quieter server log**: requests the browser abandons (a reload, a closed tab) are no longer logged as errors.

## [0.5.1] - 2026-11-27

### Added

- **Version in the dashboard**: the user menu (top right) shows the running Pulseward version, linked to its release notes.

### Changed

- **Coolify**: `compose.coolify.yaml` runs `latest` by default, so a redeploy moves to every new release; set `PULSEWARD_VERSION=X.Y` to stay on a release line.

## [0.5.0] - 2026-11-27

### Added

- **Alert silences**: Organization settings > Notifications holds back notifications of the whole organization, some products or some projects for a time window (1 hour, 4 hours, until tomorrow 09:00 or a custom start and end, at most 30 days), for every product at once. Silenced notifications show in the delivery log as "Silenced" with the silence's name; tests are always sent. A silence can be ended early, an upcoming one deleted. Needs the new permission "Silence notifications" (admins by default); every member sees active silences.
- **Log context**: a log record's "Show context" lists the lines of the same service and instance around it (within an hour), with earlier and later lines on request; each line opens its record.
- **Log permalinks**: "Copy link" on a log record gives a URL that opens exactly that record, even when it is not on the first page.
- **Exports in Observe**: logs and traces export as CSV or JSON with the current filters (up to 10,000 rows, newest first).
- **Group by field**: the log histogram and the trace list count logs or spans by any attribute, service, severity, span name or status: the top 10 values with exact counts and a stacked chart over time; a value filters the list by it.
- **Warning and critical levels for Observe alerts**: a rule can have a warning threshold, a critical threshold or both. Rising from warning to critical notifies again at once as critical; falling back to warning stays quiet until the rule resolves. Existing rules keep their threshold as the warning level.
- **Alert history**: every Observe alert rule keeps its transitions (firing, escalated, back to warning, no data, resolved) with value and threshold for 90 days; each entry links to the logs, traces or metrics it was evaluated on.
- **Auto-refresh**: Observe pages with a time range refresh every 30 seconds, minute or 5 minutes on request (relative ranges only, paused while the tab is hidden or the live tail runs).
- **Compare to previous period**: the Metrics page and dashboards draw the period before the selected range as dashed lines next to the current one.
- **Usage**: every organization's usage is metered per product, project and month (error events, Observe bytes of logs, traces and metrics, security events, Uptime monitors and checks run) and shown to admins under Organization settings > Usage.
- **Per-organization limits and retention**: instance admins set monthly limits (error events, Observe GB, security events, number of monitors) and a shorter retention per product for each organization on the instance admin page. At a limit, ingest answers 429 `quota_exceeded` and new monitors are refused; the org overview warns from 80 %. Without limits nothing changes.

### Changed

- **Observe alert notifications**: titles now name the level ("Warning: <rule>", "Critical: <rule>", "Escalated to critical: <rule>") instead of "Alert firing: <rule>", a rising level sends the new event `alert.escalated` (severity critical), and webhook data carries `critical` and `level`. Adjust webhook or Alphorn filters that match the old title.
- **Faster pages**: long lists and detail pages re-render only what changes (monitor list, check log, trace waterfall with up to 10,000 spans, logs, issue list, dashboards), the issue page loads its event together with the issue, a monitor's chart loads with the monitor, overview panels and the setup banner share one request, and switching the project filter reloads only the environments.

## [0.4.2] - 2026-11-27

### Fixed

- **Security**: with several "Require new sign-in" actions, each now carries its own time (0.4.1 gave all of them the newest one's).
- **Security**: account aliases (user ID <-> email hash) come only from the same project's successful sign-ins and sign-ups, never from other projects (each app has its own user IDs) or other events, and never extend the allowlist.

## [0.4.1] - 2026-11-27

### Changed

- **Security: "Require step-up" is now "Require new sign-in"**: the account's sessions created before the action are signed out once, then a new sign-in works. The policy carries the action's time (`since`) for that.
- **Security: blocking an account signs it out**: with security SDK 0.3.0, a blocked account's sessions end on its next request instead of only getting 403 on guarded routes.

### Fixed

- **Security: account actions by user ID or email reach both**: an account entry in the policy also lists the user IDs and email hashes seen together with it in the last 30 days, so a block by user ID also refuses the sign-in by email, and a block by email reaches the signed-in session.
- The security integration prompt and the Connect page now wire the signed-in user and sign-out into the guard, so account actions from the dashboard take effect.

## [0.4.0] - 2026-11-27

### Added

- **Unmerge issues**: the issue page lists the fingerprints merged into an issue and splits the selected ones, with their events, into a new issue. Events merged before this release cannot be split off.
- **Bulk actions on a whole search**: select every issue matching the current search and filters, then resolve, ignore, reopen, assign or delete them at once (up to 10,000 per action).
- **Issue trends**: the issue list shows each issue's events over the last 24 hours or 14 days.
- **Search help**: next to the issue search, every operator as a chip that adds or removes it from the query.
- **Event switcher**: recent events of an issue in a dropdown, older/newer with "3 of 120" and the keys `[` and `]`; event actions copy the link or ID and open the raw JSON.

### Changed

- **Stack traces**: library frames fold into one expandable row (App / Full / Raw), long stacks show 20 frames with "Show more", a plain-text Raw view and Copy trace, the frame order (newest or oldest call first) is remembered per viewer, and the causes of an exception chain collapse to their top frame.
- **Event details**: a compact "This event" panel whose facts and tag chips link to the matching issues; breadcrumbs are a table (oldest first, ending at the event) with a category filter, older rows on request and expandable data; the request panel links the URL, shows query, headers and body as collapsible sections and offers a raw HTTP view.
- **Phones**: page and panel header buttons wrap instead of running off the screen, long titles (paths, release SHAs, metric names) break, tables hide secondary columns so row actions stay on screen, the monitor's status strip no longer overflows with many checks, a status page's daily bars name the day on tap, and the monitor form picks its type from a list instead of 18 tiles.

### Fixed

- Linked figures (e.g. "Unresolved issues" on the Errors overview) no longer underline their number on hover.

## [0.3.0] - 2026-11-27

### Added

- **Email settings on the instance admin page**: SMTP server, login, encryption and sender are set under Account > Admin > Email (password stored encrypted, re-entered when the server changes) and apply without a restart. `PULSEWARD_SMTP_*` still works and then makes the page read-only, for automated rollouts.
- **IP geolocation out of the box**: without `PULSEWARD_GEOIP_DB`, Pulseward downloads DB-IP's free City and ASN Lite databases and updates them monthly; the instance admin page shows their date and checks for an update on demand. `PULSEWARD_GEOIP_DB=off` turns it off, a file list there uses your own databases as before.
- **More security detections**: credential stuffing, scanners, account enumeration, sign-up and reset floods, account takeover, token reuse, bulk exports, forged webhooks and a critical "sign-in after an attack" finding; blocked countries per project; lockout protection (automatic account blocks spare IPs the account signed in from); apps without Node.js (PHP, Python, ...) integrate over plain HTTP (Connect page tabs and prompt); the integration check also shows unknown routes, unknown-account sign-ins and token reuse

- **Let your AI assistant set everything up over MCP**: the Connect page offers three clear ways (AI assistant with MCP, copy a prompt, by hand). With MCP, one click creates a setup token (this organization only, 7 days) and shows the command for Claude Code or other clients; one short prompt (or `/mcp__pulseward__setup` in Claude Code) then has the assistant integrate the app and configure Pulseward itself: keys, environments, notification channel, uptime monitors and alert rules, asking before it creates anything. Steps already done are checked off.

### Changed

- **Security stores IP addresses in plain text by default**: events keep the IP next to its hash; a project switches to hash only under Security > Policy > Privacy (which also removes the IPs already stored), and `PULSEWARD_SECURITY_STORE_IP=false` keeps every project on hash only
- **Security groups IPv6 by /64**: rules, filters and IP profiles treat a /64 as one address (as the SDK does), and automatic blocks of an IPv6 attacker cover its /64; scanner and enumeration findings are high, so they are blocked automatically in enforce mode
- **Uptime checks keep their interval**: a healthy monitor is checked exactly every interval instead of drifting by each check's duration; checks starting more than 10 s late (all worker slots busy) are logged as a warning

## [0.2.1] - 2026-11-27

### Changed

- **Notifications are easier to read**: Slack, Discord, Teams, Google Chat and email lead with a status emoji (🔴 down or error, 🟠 warning, 🟢 recovered; security findings also 🛡️) and the project, and show the time. Uptime's recovery alert names how long the monitor was down ("Recovered after 4m 12s: API health").

## [0.2.0] - 2026-11-27

### Added

- **Finish setup**: a checklist per project (Connect page, banner on the project overview) of what is still open: a notification channel, data per product and an alert rule per product, with the recommended alert rules created in one click. The AI setup prompts end by pointing to it (or to MCP).
- **Setup detection**: Errors and Security count as set up once the app connected (its ingest key was used, e.g. the Sentry SDK's sessions or the security SDK's policy fetch), before the first error or security event.
- **Mobile overviews**: on phones the org and project overviews show each product's figures compact in one row, without descriptions and trend charts, so the whole picture fits on about one screen.
- **Connect**: "API keys for all products" creates the ingest keys of every product (and the source map upload key for CI) in one step and shows the app's `.env` once.
- **Uptime**: "Add channels" and "Remove channels" for selected monitors.
- **Observe dashboards**: cards show shares as bars in the threshold colour and other figures with a sparkline of the last hour; host memory shows "used of total" (Collector `system.memory.limit`, now in the suggested config) and containers their memory limit.
- **Notifications**: a new channel can be added to Uptime's default alert channels right away, so every monitor on default channels uses it.

### Changed

- **AI setup prompts**: a "Standard SDKs only" rule (official Sentry and OpenTelemetry SDKs, own SDK only for Security), Sentry Logs, metrics and Crons named as dropped with their Pulseward replacements, errors linked to Observe traces via Sentry's error-only OpenTelemetry setup, a servers and infrastructure step for Observe (Collector, Docker, PostgreSQL, Traefik, container logs, Kubernetes), PHP, Java and .NET in Observe and Errors, server ping monitors, host jobs and bot protection in Uptime, starter alert rules per product, Security offered for every backend, a rule to follow the current Sentry and OpenTelemetry docs instead of remembered APIs, an offer to connect the Pulseward MCP server (token scopes per product), and an Uptime import that checks existing monitors first, reports skipped monitors and lists the secrets to enter, exact steps whenever the user has to do something (links, clicks, what to hand back), and a final review of the whole change before the report.

## [0.1.0] - 2026-11-26

First public release. Pulseward runs as one Go binary on PostgreSQL and bundles:

### Added

- **Errors**: Sentry protocol ingest for the official Sentry SDKs, issues with short IDs, releases, source maps (sentry-cli compatible), regressions, assignees, comments and alert rules.
- **Observe**: OTLP backend for logs, traces and metrics (HTTP and gRPC), plus Loki, Elasticsearch `_bulk`, Prometheus remote write and JSON logs; explore views, saved views, live tail, service map, built-in dashboards and query alerts.
- **Security**: attack detection and response with the `@pulseward/security` SDK, cross-project correlation, findings and block policies.
- **Uptime**: monitors (HTTP, TCP, ping, DNS, TLS, gRPC, WebSocket, SMTP, databases, content change, heartbeats), incidents, maintenance windows, badges, Prometheus metrics, public status pages, Uptime Kuma backup import and Uptime Kuma push URLs.
- **Platform**: organizations, projects, roles and grants, 2FA, OAuth/OIDC sign-in, org sign-in policies, personal API tokens, MCP endpoint, audit log, shared notification channels (Slack, Discord, Teams, Google Chat, Alphorn, signed webhooks).
- **Operations**: Docker image and Compose setup, `pulseward version` and `GET /api/v1/version`, optional `/.well-known/security.txt`, [operations guide](docs/operations.md).
- **Email**: SMTP delivery for any provider (Resend, Brevo, Postmark, SES, own server) with an encrypted outbox; self-service "Forgot password?", invitations by email, Email notification channels, SMTP status and test email for instance admins.
- **Status pages**: custom domains served at the domain root with on-demand certificates (Caddy "ask" endpoint, optional `caddy` Compose profile) and a "Check domain" action; email subscribers with double opt-in; Atom feed.
- **Errors**: resolve in next/current release, ignore until N events, N users, a date or escalation, issue activity; real `sentry-cli` release endpoints (create, finalize, set-commits, deploys); `trace:` search and links to Observe traces.
- **Security**: org-wide block and allow lists, cross-project auto blocks apply org-wide; SDK installable from npm as `@pulseward/security` (publish workflow), request timeout option.
- **Observe**: 15 s statement timeout on dashboard queries (422 `query_timeout`), "Errors in this trace" link.

### Fixed

- Errors: an issue keeps its first title and its highest level instead of taking the latest event's; a bad item after a stored event no longer fails the envelope.
- Observe: logs without severity stay visible at the lowest severity filter.
- Security: scanner hits are always reported (a spoofed `Sec-Fetch-Site` header only skips the local block for genuine cross-site subresources); one failing detection rule no longer skips the others.

