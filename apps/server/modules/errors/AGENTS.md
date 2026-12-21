# Errors module

Sentry-protocol error tracking, server (`apps/server/modules/errors`) and web (`apps/web/src/modules/errors`). The root `AGENTS.md` applies; this file adds what is specific here. Keep it current like the root (stale entries are bugs).

## Alerts

- Code: `alert*.go`.
- Org-wide rules with an optional project filter (`project_ids`, empty = all), several triggers (`new_issue`, `regression`, `escalating`, `new_release`, `frequency`, `users` evaluated at ingest in a savepoint with bounded index-backed window counts; `volume`, `spike`, `reminder` every minute in `Run`), AND-combined filters (environment, min level, release or `latest`, tags incl. derived ones, contains, issue type, assigned), channel IDs + optional "assign to", per-issue cooldown (`cooldown_minutes`, default 30, `errors.alert_state`), rule cooldown (`rule_cooldown_minutes`; volume/spike wait at least their window), mute (`muted_until`), dry run over the last 24 h (`POST /alerts/dry-run`, 10 s statement timeout, fixed windows).
- Trigger `feedback` (`notifyFeedback`, after the feedback insert, event `feedback.received`, link `/{org}/errors/feedback?project=&feedback=<id>`): alone in its rule, no filters, no `assignTo` (422 otherwise; the web sends neither and hides them), only the rule cooldown throttles it; the dry run counts the reports.
- Notifications are enqueued via `Deps.Notify` after the ingest commit.
- Users holding `errors.settings.manage` org-wide see every rule; project-level holders only rules listing just their projects.
- Background work resolves tenants by ID through `SetProjects(tenancy)` (`tenancy.ProjectByID`/`OrgByID`, not part of `kernel.Tenancy`).
- Migration 0011 converted per-project rules (old `targets` with sealed webhook URLs); at startup `migrateLegacyAlerts` turns each target into an org channel named "<rule> (<host>)" and links it; targets that cannot be decrypted stay and show as `legacyTargets` (columns `project_id`/`targets` are legacy, droppable later).
- `errors.alert_deliveries` was dropped: deliveries live in `notify.deliveries`.
- UI (`modules/errors/alerts.tsx`): a new rule starts from a template (`TEMPLATES`); the drawer shows name, triggers, projects and channels, with filters and advanced options (assign to, cooldowns, mute) in collapsed accordion sections that open on a field error inside them.

## Issue states and releases

- Code: `issue_actions.go`, `ingest_store.go`, migration 0012.
- `PATCH /issues[/{issue}]` takes Sentry's `statusDetails` (resolved: `inNextRelease`, `inRelease` version or `latest`; ignored: `ignoreCount`, `ignoreUserCount`, `ignoreDuration` minutes, `ignoreUntil`, `ignoreUntilEscalating` = more events in an hour than twice the busiest hour of the week before, at least 10), returned as `Issue.statusDetails` (counts = what is left).
- A release resolution reopens only on events of a release first seen after `resolved_after` (a release created by sentry-cli counts from its creation; events without release never reopen) and only from an environment the issue had been seen in when it was resolved (`issue_environments.first_seen <= status_changed_at`), so a preview deployment's release in its own environment never reopens a production issue; a met ignore condition returns the issue to unresolved at ingest (`ignore_until` also by the minute sweep `runUnignore`, without alert).
- Every status change lands in `errors.issue_activity` (`IssueDetail.activity`, moved on merge).
- Alerts: an event that reopens or unignores fires `regression`; still ignored or still resolved issues only `escalating`.
- An issue keeps its first event's title, culprit and type and the highest level seen.
- Only a broken event item fails an envelope (and only before an event is stored); other item failures, e.g. feedback before the event, are logged and dropped.
- `auto_reopened` (migration 0015) marks an issue an event or met ignore condition returned to unresolved, cleared by any user status change
- `is:regressed` and the regression alert use it (never `status_changed_by IS NULL`, which is also a deleted user).
- Search: `is:regressed|resolved_in_release|archived|archived_forever|archived_until_condition_met|archived_until_escalating`, `trace:<32 hex>` (index `events_trace_idx`, migration 0014; without `is:` and `status` every status matches: the Observe trace page links `/{org}/errors/issues?q=trace:<id>[&project=]`, keep it working).
- Sentry release API (`releases.go`, same upload keys as source maps): `releases new/finalize/set-commits` (`--local` commits or `--commit` refs, author emails dropped) and `deploys new/list` stored in `errors.releases` (`date_released`, `url`, `ref`), `release_commits`, `release_deploys` (migration 0013)
- `GET /releases/{version}/` (`releases info`, `lastEvent`) and `GET /repos/` (answers `[]`); the release page shows deploys and commits.
- UI: Resolve and Ignore menus (`triage.tsx` `StatusMenus`) on the issue page and bulk bar, Activity panel, the event's trace ID linking to `/{org}/observe/traces/{id}` when Observe is visible (else to the issues of the trace).

## Noise control

- Code: `filters.go`, `ingest_store.go`, migration 0015.
- Inbound filters per project (`GET/PUT /api/v1/orgs/{org}/projects/{project}/errors/filters`, `errors.settings.manage`, audited `errors.filters.updated`; UI Errors > Inbound filters, `nav[].project`): localhost, browser extensions (the raising frame's URL or a known extension message), legacy browsers (parsed user agent: IE, Edge < 79, Safari < 12, Firefox < 60, Chrome < 64, ...), web crawlers (parser's bot flag or `crawlerRe`), error message and release globs (`*` only, case-insensitive, max 50 of 200 chars).
- A project without an `errors.inbound_filters` row uses the defaults: browser extensions and crawlers on, the rest off; projects with issues before 0015 got a row with everything off.
- Filtered events are answered 200 with their ID, never stored, still rate-limited, counted in memory per (project, UTC day, filter) and flushed to `errors.filter_stats` every 10 s (and on GET); settings are cached 30 s per process.
- Per-issue hourly cap (`PULSEWARD_ERRORS_ISSUE_HOURLY_CAP`, default 1000, 0 = off): `hour_start`/`hour_events` on the locked issue row count the UTC hour; beyond the cap an event updates the issue (counts, last seen, environment, release, users) and `sampled_events` but stores no event and fires no per-event alert, unless it reopens the issue
- A capped event (counted, not stored, no reopen) commits with `SET LOCAL synchronous_commit = off`: the issue row lock is held until the WAL flush, which capped a hot issue at ~200 events/s (~950/s without); a crash loses at most the counters of the last ~0.6 s. Stored events, new issues, status changes and alerts stay synchronous.
- Release counters: the event's transaction only creates the `errors.releases` row (`ON CONFLICT DO NOTHING`, locks no existing row); `event_count`/`last_seen` are buffered in memory after the commit (`countRelease`) and flushed every second (`runReleaseCounts`) and before the release views read them (`flushReleaseCounts`, keys sorted). Updating the row per event serialized all events of a deployed release (~100 events/s per project; ~1500/s without). A crash loses at most the last second's counts.
- `listEvents` reads each project's newest events in index order (LATERAL over `events_project_idx`, a page each, then merged) unless `q`, `tag`, `ip` or `user` filter: those have no index or statistics, so the planner would walk the index through every event when nothing matches (20 s for 3M); with them the events in scope are scanned and sorted.
- `Issue.sampledEvents` shows on the issue page and in Copy for AI (which also names the status condition).
- The per-project rate limit is global only (no per-project override). `check_in` items have their own bucket at the same rate (answered 200 with `X-Sentry-Rate-Limits: <s>:monitor:organization`), so an error flood never drops heartbeats.
- Ingest admission (`admission.go`, envelope, store and security endpoints): every request charges a memory budget (512 MiB, half of it per project) for the bytes it reads and 100x for each payload it decodes, waits up to 5 s for its share (Sentry SDKs do not resend a refused event, hence no cap on concurrent requests), then 429 (project) or 503 (server) with `Retry-After`; the body must arrive within 30 s (408). 413 above 2 MiB per event, feedback or check-in item, store or security body, or 2000 items per envelope (attachments only count towards the 50 MB body). A new decoded item type goes through `charge.decode`.
- Truncated at ingest (`normalize.go`): release and environment to 200 characters, a `trace_id` that is not 32 hex dropped (all indexed: a long value fails the insert), exception chains to the last 50, threads to 100 incl. the crashed or current one.
- Source map lookups (`symbolicate.go`): at most 100 script locations per event, each once; parsed maps are cached for 25 h (reloading bumps `last_used_at`, which retention reads) up to half of the 256 MiB cache each, and refused above 6 M mappings.
- User feedback (`feedback.go` `acceptFeedback`, the DSN is public): the project's localhost and web crawler filters (request IP, page URL, request user agent; counted in `filter_stats`), then `ratelimit.Window`s of 10 per client IP (IPv6 /64) and project and 300 per project and hour (never the event token bucket; a Sentry `tunnel` puts every report on the server's IP), then the same text (case-insensitive) in the project within an hour is dropped in the INSERT. `DELETE /feedback/{id}` (OrgWide, `errors.settings.manage`, audited `errors.feedback.deleted`; UI: the feedback drawer). The widget's screenshot (an `attachment` item in the feedback's envelope; every other attachment is dropped) is stored in `user_reports.screenshot` (migration 0019) when it sniffs as PNG/JPEG/WebP/GIF and is at most 2 MB, at most 30 per project and hour; served by `GET /feedback/{id}/screenshot` (`errors.overview.view`) with the sniffed type, `nosniff` and a sandbox CSP. It goes with the row (retention, delete).
- Quota (core/usage): `ingestEvent` checks `Usage.Admit` after the rate limit (429 `quota_exceeded`, `X-Sentry-Rate-Limits: <s>::organization:usage_exceeded`) and records one `events` unit per stored or sampled event after `save` (filtered and duplicate events not)
- `retention.go` `orgRetain` runs `retain` for the projects of orgs with a shorter retention (events found through `events_project_idx`: an event's timestamp is at most a minute after its arrival).
- Envelopes carrying item types Errors drops answer `X-Sentry-Rate-Limits: 3600:<categories>:project` for the categories seen (`droppedCategory` in `ingest.go`: transaction, span, profile, profile_chunk, replay, monitor, log_item), appended after an `organization` quota limit; sessions, attachments and client reports are not limited (sessions mark the key as used).

## Merge and unmerge

- Code: `merge.go`, migration 0016.
- `POST /issues/merge` folds issues into the one with the most events (fingerprints become `errors.issue_aliases`); events store their grouping fingerprint (`errors.events.fingerprint`, NULL for events of issues merged before 0016: those cannot be split and stay put).
- `GET /issues/{issue}/fingerprints` (own + aliases, events and latest title each, `unattributed` count) and `POST /issues/{issue}/unmerge {fingerprints}` (`errors.issues.manage`, audited `errors.issue.unmerged`) move alias fingerprints with their stored events, environments and users into one new unresolved issue; the own fingerprint never moves, a fingerprint without stored events cannot be unmerged, comments/activity/sampled counts and the original's affected users stay.
- UI: the issue page's Merged panel (`merged.tsx`).

## Issue list

- Code: `api.go` `issueFilter`, `issue_actions.go` `bulkTargets`.
- The list filter (status, level, q, env, project scope) is one WHERE builder shared by the list, its `total` and bulk actions by filter.
- `total` comes on the first page only, counted up to `maxBulkFilter`+1 (10001 = "more than 10000").
- `PATCH /issues?all=true&<filter>` (body = IssueUpdate, no `issues`) and `DELETE /issues?all=true&<filter>` act on the matching issues: at most 10000 per request, most recently seen first, in statements of 100; the router's write narrowing still applies; merge takes explicit short IDs only.
- `?trend=24h|14d` adds `Issue.trend` (events per UTC hour or day for the page's issues, one query over `events_issue_idx`; sampled events not counted).
- UI: "Select all N issues that match this query" once every loaded row is selected (`BulkActions` `matching`, `MAX_BULK` in `triage.tsx`), a Trend column (Sparkline) with a 24h/14d toggle (`?trend=14d`), the search help (`search-help.tsx` `SEARCH_SYNTAX`) mirroring `search.go`: change both together.
- Search also has `lastSeen:-<n>[mhdw]` and `filename:`/`function:`/`module:` (contains, case-insensitive, over exception and thread frames of stored events; unindexed, so the list, its total and bulk actions by filter (`bulkTargets`) run under `listTimeout` (15 s, then 422 `query_timeout`)).
- `Issue` JSON carries `shortId` and `url` (absolute with `PULSEWARD_BASE_URL`, else a dashboard path); the list header shows `total`, a Status column appears with `status=all`; bulk actions toast `updated` and the skipped count.
- `/events?issue=<shortId>` (422 when not in view) backs the issue page's Events/Users figures
- `GET /issues/{id}/events/{id}?compact=true` (`compactEvent`: in-app frames, vars only on the raising frame, last 30 breadcrumbs, no modules) is for assistants
- `Event.processingNotes` (`unmappedNote` in `symbolicate.go`: browser JS in-app frames left minified) shows above the stack and in Copy for AI; "Filter like this" opens Inbound filters with `?message=` prefilled (unsaved until Save).

## Repositories, links, saved searches, Crons

- Code: migration 0017.
- `repos.go`: per project `errors.repositories` (Project routes `GET/PUT/DELETE /repository`, `errors.settings.manage`, audited `errors.repository.updated|deleted`; https URL, `provider` github|gitlab|bitbucket|gitea detected from the host when empty, `defaultBranch`, code mapping `stackRoot` -> `sourceRoot`: a frame path (cleaned of scheme/host/`./`, filename tried before absPath) starting with stackRoot gets it replaced, others no link)
- `set-commits` patch sets are kept in `errors.release_commit_files` (200 per commit, 20000 per release); the event API adds `sourceLinks` (`{ref, commit, lineAnchor, files: {frame path: file URL}}`, ref = the release's first sent commit (sentry-cli sends the newest first) when it looks like a SHA, else the default branch) and `suspectCommits` (`eventCommits`: commits of the event's release whose files match an in-app frame's repository path by equality or a `/`-suffix when the shorter path has two segments or more (a bare `index.js` never matches), max 20, else the first 20 with `suspect: false`)
- UI Errors > Repository (`repository.tsx`, `nav[].project`), `frameUrl` in `stacktrace.tsx` ("View in repository" in a frame), `SuspectCommitsPanel` (`suspects.tsx`) on the issue page, both in Copy for AI.
- `links.go`: `errors.issue_links` (max 20 per issue, also after a merge: one per URL, the target's own first, then the newest of the merged issues; http(s) URL + optional title; `POST/DELETE /issues/{issue}/links[/{id}]`, `errors.issues.manage`, triage: not audited, activity `link_added`/`link_removed` with `{url, title}`, moved on merge), `Issue.links` on every issue response (one query per list)
- UI `LinksPanel` (`links.tsx`), a link icon in `IssueTitle`.
- `searches.go`: org-shared `errors.saved_searches` (OrgWide `GET /searches` (view), `POST`/`PATCH {name}`/`DELETE /searches/{id}` with `errors.views.manage` (MinRole member), audited `errors.search.created|renamed|deleted`; `projects` = `ProjectIDs` of the create request, listed and changed only with all of them in scope, so the web lists without `?project`)
- UI `SavedSearches` in the issue list's filter bar (`searches.tsx` `searchQuery` keeps q, status, level, env, sort, order, project).
- `checkin.go`: `check_in` envelope items go to `kernel.Heartbeats` (`kernel/heartbeats.go`, implemented by Uptime `modules/uptime/checkin.go`, wired with `errs.SetHeartbeats(upt)` in `cmd/pulseward`; nil drops them): the project's heartbeat monitor whose name equals the `monitor_slug` ignoring case or as a slug, `in_progress` = start, `ok` = success, `error` = fail (Uptime's `findHeartbeat` + `applyPing` in `heartbeat.go`, shared with push URLs; `applyPing` also skips paused, flooding and repeated pings)
- `monitor_config` (crontab+timezone or interval, `checkin_margin` minutes = grace, default 60 s) is passed on only when the project opted in (`errors.cron_settings.create_monitors`, default off: a DSN is public; Project routes `GET/PUT /crons {createMonitors}`, `errors.settings.manage`, audited `errors.crons.updated`; read per check-in carrying `monitor_config`; UI: the "Sentry Crons check-ins" panel on Errors > Inbound filters, saved on toggle), else Errors drops it and the check-in only pings an existing monitor; with it Uptime creates a missing monitor under an advisory lock, within the project cap, the org quota (`checkMonitorQuota`) and 10 per project and hour per instance (`checkInCreates`: a DSN is public), audited `uptime.monitor.created` (meta `source: sentry_check_in`)
- `monitor` is no longer in the dropped-category rate-limit hint.

## Web: event view

Server side and API: the sections above.

- `event-viewer.tsx` (switcher: a Popover listing `GET /issues/{issue}/events` with Show more, older (left) / newer (right), counter `eventCount - position + 1` of `eventCount` from the event detail (API `position` 1 = latest, `eventCount` = stored events, env applies), so the latest is "N of N" and the number grows to the right, keys `[`/`]` outside text fields and without modifiers; actions menu: copy event link, copy event ID, Raw JSON = the event API URL in a new tab)
- `client.tsx` `EventFacts` ("This event": 8 rows then Show all; filterable facts and the event's tag chips link to the issue list with `status=all` and a search term, user and IP to the entity pages, the URL scrolls to `#event-request`)
- `stacktrace.tsx` (`useStackView`: App/Full/Raw, App folds runs of library frames into one row with their packages, offered only when a stack mixes app and library frames; frame order kept per viewer in localStorage `pulseward:errors.frameOrder`; stacks over 22 rows show 20 from the crash end plus "Show N more frames"; Copy trace and Raw use `rawExceptions`/`rawThreads`; a chain is an Accordion with the raised exception open and causes collapsed to their top frame)
- `breadcrumbs.tsx` (table oldest first ending in a "This event" row, category `MultiSelect` with more than one category, the last 15 first, data rows expandable as key/value lists)
- `request.tsx` (URL linked only for http/https, Formatted / Raw where Raw is the stored request as an HTTP message, deliberately not curl; collapsible Query/Headers/Body; the server keeps no request cookies or env: `normalize.go` `request()`, Cookie header always `[Filtered]`).
- `EventSections` entries may carry `panel` (a component rendering its own Panel).
