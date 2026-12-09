# Server platform: kernel, core, internal

Details of the shared server packages: the kernel contract, the core services (`apps/server/core/*` except `mcp`, which has its own file) and `apps/server/internal`. Product modules use them only through the kernel (root `AGENTS.md`, Module contract). The root `AGENTS.md` applies; this file adds what is specific here. Keep it current like the root (stale entries are bugs).

## Kernel (`apps/server/kernel`)

The contract every module builds on. Changing it touches every module: keep changes additive and small.

- the contract.
- `Module` interface, `Router` (mounts routes and enforces authentication, CSRF, tenant resolution and the permission check), `Permission`/`Registry`/`Role`, `Auditor`, `Principal`/`Org`/`Project` context helpers, the JSON error format, `Mailer` (`Deps.Mail`), `KeyActivity` (optional on the Tenancy, `IngestKeyUsed(projectIDs, module)`: an ingest key of the module was ever used; tenancy writes `api_keys.last_used_at` on every authenticated ingest request, at most once a minute; Errors and Security type-assert it so their overview's `setUp` is also true for a connected app without data yet: the Sentry SDK's sessions, the security SDK's policy fetch), `HostClaimer`/`CustomHost` (`host.go`: a module claims custom domains and names the public SPA page rendered at their root; `Platform.ClaimHost` asks every module, served by `webui.CustomHosts`).
- `Usage` (`usage.go`, `Deps.Usage`, core/usage; nil in tests, so product modules set `kernel.NopUsage{}` in `New`): `Admit(org, module)` before ingesting (in-memory; refused = 429 `quota_exceeded` via `kernel.QuotaExceeded` with `Retry-After`), `Record(org, project, module, unit, n)` after the commit (units `UnitEvents`, `UnitLogs`/`UnitTraces`/`UnitMetrics` = Observe bytes, `UnitChecks`), `Limit` for counted resources (uptime monitors), `Retention(module, globalDays)` = `[]Retention{Days, ProjectIDs}` of orgs keeping less than the global retention; optional `Gauger` on a module (`Gauges(org)`: project -> unit -> current amount, Uptime's monitors) read at display time; optional `Storer` (`Stored(project)` = `[]Stored{Kind, Label, Note, Rows}`, `Purge(project, kind, before)`, unknown kind `ErrNotFound`) for core/usage's project page, implemented by every product module in its `storage.go` as a `[]partition.Data` list.
- `UserNotifier` (`usernotify.go`, `Deps.UserNotify`, core/notifications; may be nil in tests, so callers check it): `NotifyUsers(ctx, org, users, category, n)` puts a personal notification into users' inboxes (categories `CategoryAssigned`/`Comments`/`Mentions`/`Account`), `Mentioned(ctx, org, text)` resolves @handles to member IDs.
- Changing it touches every module: keep changes additive and small.

## `core/auth`

Users, sessions, passwords, OAuth/OIDC, 2FA, personal API tokens, email verification, instance admin API.

- users, sessions, passwords, OAuth/OIDC, 2FA, personal API tokens.
- Implements `kernel.Authenticator`.
- Schema `auth`.
- API tokens (`tokens.go`, `auth.api_tokens`, `pwt_` + SHA-256 hash, max 50 active per user, audited `auth.token.created/revoked`): `Authorization: Bearer pwt_...` authenticates as the token's user (cookies then ignored, no CSRF header needed), `Principal.TokenID/Scopes/TokenOrg` set; scopes are permission patterns (`kernel.ScopeMatch`: `*`, `<module>.*`, `*.*.view`, `<module>.*.view`, exact keys; each must match a registered permission, via `SetCatalog` wired in `cmd/pulseward`), optional org restriction and expiry; the token keeps the creating session's sign-in method, so org sign-in policies apply.
- A token counts as 2FA only if its creating session had 2FA (`two_factor`) and 2FA is still on
- `revokeAll` (password change or reset, admin disable) revokes all tokens too; the account's public handlers (`GET /auth/session`, OAuth start/callback incl. identity linking) use `authenticateSession` (cookie only), never a token
- `DELETE /orgs/{org}/membership` (leave) is a session-only `User` route in tenancy, so neither tokens nor the org's session policy apply (a route whose permission is a `.view` must not change state for a token).
- Managed only in a session (`/account/tokens`, `/account/tokens/scopes`; UI Account > API tokens with the MCP setup snippet, Account > API reference reading `GET /api/v1/reference` from core/mcp), so a token never mints a token.
- Disabled users' tokens stop working.
- Instance admin API (`/api/v1/auth/admin/users`: list, disable/enable (disabling the last enabled instance admin answers 409 `last_admin`, locking the admin rows in the same order as `setInstanceAdmin`), reset link; `POST /auth/admin/users/{id}/admin {admin}` grants or revokes instance admin (recent auth, 409 `last_admin` for the last enabled admin, admin rows locked, audited `auth.user.admin_granted`/`auth.user.admin_revoked`); the CLI `pulseward admin promote <email>` and `pulseward admin reset [--disable-2fa] <email>` (prints a one-time 1 h reset link and revokes every session and token (`revokeAll`); 2FA stays on unless `--disable-2fa` (lost second factor and no recovery codes): the locked-out-admin recovery; audited without actor, `via: "cli"`, `twoFactorDisabled`); with SMTP the account owner gets a security notice mail (tag `auth.security_notice`) after a password change, 2FA turned off or a new API token; `GET /auth/admin/mail`: `mail.Settings` (enabled, env, host, port, username, hasPassword, from, tls) plus `openSignup`; `PUT /auth/admin/mail` (recent auth, audited `auth.mail.updated` with host and `previousHost`); `GET /auth/admin/geoip` (`clientinfo.Status()`), `POST /auth/admin/geoip/check` (audited `auth.geoip.checked`, 409 outside download mode); `POST /auth/admin/mail/test`: a test email to the admin's own address via core/mail's `SendNow`, audited `auth.mail.tested`; UI `/account/admin`): `startSession` is the one gate refusing disabled users on every sign-in path, `Authenticate` drops their sessions.
- Sessions store their sign-in method and `two_factor` (passed 2FA at sign-in, or enabled it; `Principal.TwoFactor` = session passed 2FA and 2FA still on, so sessions older than the 2FA never count; enabling 2FA signs out the user's other sessions).
- Sensitive account changes (2FA setup, recovery codes, linking an identity, setting a first password without 2FA (with 2FA its code is the proof), creating an API token) need a sign-in or `POST /account/reauth` (2FA code when 2FA is on, else password; 409 `reauth_sign_in` for accounts with neither) within 10 minutes (`requireRecentAuth`, 403 `reauth_required`; the web's `useReauth` in `core/auth/account/reauth.tsx` asks and retries).
- Wrong second-factor codes are counted in `auth.totp.failures` (10 per hour, then 429, in `verifySecondFactor` for every caller); recovery codes are stored as HMAC under a derived key (older plain SHA-256 rows still verify until regenerated).
- Password sign-in failures (only failures) are limited per (email, source) and, higher, per email, counted in Postgres (`auth.login_failures`, migration 0008, HMAC keys, fixed window from the first failure, pruned after a day) so every instance shares them; other limiters stay in memory.
- Using a reset link (`resetPassword`) also unlinks the user's identities and invalidates their other reset links (`revokeAll`); creating one changes nothing.
- Forgot password (`mail.go`, only with SMTP; `GET /auth/providers` says `passwordReset`, the sign-in page then links `/forgot-password`): `POST /auth/forgot-password {email}` answers the same for every address and looks up and mails after responding (no timing signal), limited per IP (10/h) and per address (3/h); a password account gets a 30-minute link (one self-service link at a time: `created_by` NULL), a provider-only account a hint to sign in with its provider (a link would unlink it), a disabled account nothing; audited `auth.password_reset.requested` without actor.
- Email verification (`verify.go`, migration 0007, `auth.users.email_verified_at`, existing users verified on upgrade; `emailVerified` in the account/session user): verified by instance setup, a sign-in provider asserting the account's own address as verified (new OAuth users, sign-in with a known identity, linking), using a self-service reset link (`created_by` NULL: it was mailed), or the link mailed at password sign-up (`/verify-email/<token>`, SHA-256 hash in `auth.email_verifications`, 24 h, one use, a new link replaces the old; `POST /auth/verify-email {token}` public, `POST /account/verify-email` resends, 3/h per user, 409 `mail_disabled`/`already_verified`; audited `auth.email.verified`).
- An invitation link never verifies (the inviter sees it).
- `EmailVerified(ctx, userID)` is read by tenancy through the Directory (`emailVerifier`)
- `GET /auth/providers` says `emailVerification` (SMTP on)
- `GET /auth/admin/mail` carries `openSignup`, and the admin page warns when open sign-up runs without SMTP.
- Forgot-password mail is prepared by at most 4 background goroutines (`resetSlots`; more are dropped with a log line).
- Rate limiters are `internal/ratelimit.Window` (sliding window; also used by tenancy and notify).
- A new sign-in revokes the browser's previous session.
- `GET /api/v1/geoip` (signed in) names the providers of the configured geolocation databases (`{sources: [{name, url}]}`, from the mmdb metadata) and with `?ip=` adds `location` (the IP page's geo/ASN summary).

## `core/tenancy`

Organizations, projects, environments, memberships, roles, grants, invitations, project API keys.

- organizations, projects, environments, memberships, roles, permission grants, invitations, project API keys.
- Implements `kernel.Tenancy` (incl. `Can`, the single permission check, which also applies an API token's scopes and org via `Principal.TokenAllows`, as do `ProjectsWith` and `/access`) and `kernel.KeyAuthenticator`.
- Schema `tenancy`.
- `GET /orgs` accepts tokens (`UserOrToken`) and lists only the token's org when restricted.
- Projects: `tenancy.projects.manage` creates and renames, `tenancy.projects.delete` (migration 0006 copied every `tenancy.projects.manage` grant, and every `security.settings.manage` grant to `security.alerts.manage`; auth migration 0009 did the same for token scopes naming the old keys exactly) deletes.
- Project slugs that are dashboard routes under `/:org` (`settings`, `connect`, `inbox`, the entity pages `ip` and `user`, every product module ID, plus the planned `errors`/`observe`/`security`/`uptime`) are rejected on create and rename; existing colliding projects are logged as a warning at startup (no migration).
- `Orgs(ctx)` lists every org (for core/usage's instance admin list; not in `kernel.Tenancy`).
- `GET /orgs/{org}/access` without `?project` adds `projects: {<slug>: project-scoped keys}`
- `GET /orgs/{org}/environments` (OrgWide) merges the environments of the projects in scope by slug.
- Disabled products: `disabled_modules text[]` on organizations and projects (migration 0005), exposed as `disabledModules` in the org payload and the project list, set via `PATCH /orgs/{org}` (`tenancy.org.manage`) and `PATCH /orgs/{org}/projects/{project}` (`tenancy.projects.manage`), validated against the registered product modules (`SetModules`), audited in `tenancy.org.updated`/`tenancy.project.updated` meta; dashboard hiding only, ingest and APIs keep working.
- Invitation email (with SMTP, `mailInvitation`): creating an invitation emails the link (`PULSEWARD_BASE_URL/invite/<token>`; inviter and org name quoted on one line, `quoteName`), the response and audit meta carry `emailed`
- `POST /orgs/{org}/invitations/{id}/resend` gives a new token (the old link dies), 7 more days and the caller as inviter, and emails it (same role rule as revoking, audited `tenancy.invitation.resent`)
- `GET /invitations` carries `mailEnabled` (the UI's Resend button).
- Invitation addresses must pass core/mail's `ValidAddress` (422 on `email`), so none is created that cannot be mailed; create and resend are limited to 50 per hour per org and per acting user (`allowInvite`, 429).
- With SMTP on, accepting needs a verified address (403 `email_unverified`; checked via the Directory's `EmailVerified`), so open sign-up cannot claim someone else's invitation or slip past `allowed_email_domains`; without SMTP acceptance works as before.

## `core/audit`

Audit log storage and API.

- audit log storage and API.
- Implements `kernel.Auditor`.
- Schema `audit`.
- The org log (`/audit`, filters `action` prefix, `actor`, `target`, `from`/`to`, `id`; sorted by `sort=time|action|ip` and `order=desc|asc` with the `before` cursor in that order; `/audit/export?format=csv|json`, audited, max 10000 rows) also shows account events (`auth.*`, no org) of current members since they joined, via `SetMembers(tenancy.MembersSince)` wired in `cmd/pulseward`.
- Retention: `PULSEWARD_AUDIT_RETENTION_DAYS`.

## `core/mail`

Email over the operator's SMTP server, sealed outbox and worker.

- email over the operator's SMTP server: set on the instance admin page (`mail.settings`, one row, migration 0002; `Settings()`/`Save()` used by auth's `GET/PUT /auth/admin/mail`; password sealed, write-only, kept only while host and username stay the same; applied at once, other instances `Reload` every 30 s and at startup from `cmd/pulseward`), or by `PULSEWARD_SMTP_HOST/PORT/USERNAME/PASSWORD/FROM/TLS`, which then win and make `Save` answer 409 `mail_env` (the page greys out; `LoadConfig` fails startup on mistakes and needs `PULSEWARD_BASE_URL`; `none` refuses a password unless the host is localhost).
- The current configuration is an atomic pointer (`m.cfg()`), so `Enabled()` changes at runtime: callers check it per request.
- Implements `kernel.Mailer` as `Deps.Mail` (created first in `cmd/pulseward`): `Send` seals the message (AES-GCM, key derived from `PULSEWARD_SECRET_KEY`) into `mail.outbox` and returns; the worker (`SKIP LOCKED` + lease, sequential, backoff 1m/4m/16m/64m, 5 attempts, permanent on 5xx and TLS/config errors) claims one message at a time (the 3-minute lease outlasts one SMTP conversation, dial 15 s + session 60 s, so no instance sends a message twice) and sends with stdlib `net/smtp` (implicit TLS or required STARTTLS, AUTH PLAIN, all recipients in one transaction), wipes the body once sent or failed and keeps metadata (tag, recipient count, status, attempts, error) 7 days.
- `SendNow` delivers synchronously (the admin test email) and `SendEach` too, one message per recipient (own `To`) as separate transactions in one SMTP conversation, returning one error per recipient (notify's Email channels) and `Status()` gives host and sender, handed over by setters (`notify.SetMail`, `auth.SetMail`).
- Errors name the stage and reply code or a coarse class ("SMTP connection failed", "SMTP TLS handshake failed", "timed out", invalid certificate), never the server's reply text (it may echo addresses) or network details (host IPs, certificate names: org admins read the delivery log); the detail is logged server-side once (`detail`); logs carry outbox IDs and tags only.
- `kernel.Mail.Unsubscribe` (absolute https URL, http only with an http `PULSEWARD_BASE_URL`, printable ASCII without `<>,"`, else `Send` refuses) adds `List-Unsubscribe` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`.
- `ValidAddress` is the address rule callers check user input with.
- Messages: text/plain or multipart/alternative, quoted-printable UTF-8, RFC 2047 subject and sender name, Date, Message-ID.
- Without SMTP `Enabled()` is false and `Send` drops the mail, so callers hide email features.
- Tests: a fake SMTP server (`mail_test.go`).
- No routes, no permissions.

## `core/notify`

Org notification channels, delivery outbox, per-type formatting, silences.

- org notification channels, their encrypted secrets, the delivery outbox (`notify.deliveries`, worker with `SKIP LOCKED`, backoff 30s/2m/8m/32m, 5 attempts, permanent on 401/403/404/410 and SSRF blocks (PagerDuty and ntfy also on 400/422, with a hint naming what to check, `statusHint`; Telegram by `telegramError`), 7-day history, response bodies never kept, channel URLs never logged, returned or audited) and all per-type formatting (`format.go`, golden files in `testdata/`).
- Implements `kernel.Notifier` and `kernel.ChannelImporter`; wired as `Deps.Notify` in `cmd/pulseward` (created right after audit, so every later module gets it).
- Schema `notify`.
- API `/api/v1/orgs/{org}/notify/...`: `GET /notify/channels` returns `{channels: [{id, name, type, enabled}]}` for every product's alert rule picker (`notify.channels.view`, MinRole viewer, so project-level alert managers can pick channels; never hosts, URLs or secrets)
- `GET /notify/channels/details` (host, hasSecret, 7-day delivery counts), channel CRUD, `/channels/{id}/test` and `/deliveries?channel=&status=&source=` need `notify.channels.manage` (admin); create/update/delete/test audited as `notify.channel.*` with name, type and host only.
- Changing a channel's URL requires re-entering (or clearing) its secret, so a stored secret never follows the channel to a new destination; the audit meta then carries `urlChanged` and `previousHost`.
- On-call and push channels (`vendors.go`, migration 0005; `build` renders every type's request, `format` the webhook types' bodies): `pagerduty` (Events API v2, `region` us|eu picks the host, no URL; the 32-character routing key is the required secret; `dedup_key` = `Notification.DedupKey` (else the delivery ID), a `resolved` notification with a DedupKey sends `resolve`; `custom_details` = org, event, body, project plus the notification's fields under `fields`, so field names never overwrite those keys), `ntfy` (url = the topic URL `https://<server>/<topic>`, write-only like every URL, published as JSON to the server root; optional access token as Bearer; priority 5..2 like Alphorn, emoji tag from the severity, title without the emoji, click = dashboard URL), `telegram` (Bot API `sendMessage` at `api.telegram.org/bot<token>/sendMessage`; the bot token is the required secret, validated strictly (`telegramTokenRe`) as it goes into the request path, so errors from `http.Client` are unwrapped from `url.Error` (which prints the URL) and scrubbed of the secret; `chatId` (numeric, sent as an integer, or `@username`) and optional `topicId` (forum topic, `message_thread_id`; 0 removes it) in the sealed settings, returned in the manage routes; HTML parse mode, text escaped with only `<>&` (`"` too in the href), cut before escaping so no tag or entity splits, visible text within 4096 UTF-16 code units (fields dropped from the end, then the body cut), `link_preview_options` off; refusals read Telegram's JSON error only to pick a fixed hint (`telegramError`: token, chat, topic, supergroup migration, blocked/kicked; the description is never kept, it can echo the chat), 429 waits Telegram's `retry_after` (`retryLater`, max(backoff, wait), at most an hour), 5xx retried; `TestTelegramDelivery` runs against a fake Bot API); golden files `testdata/{pagerduty,pagerduty-resolve,ntfy,telegram}.json`.
- Changing a channel's type needs its secret again (to a vendor type "is required"; to webhook/alphorn/ntfy an update without `secret` while one is stored answers 422 on `secret`, `""` clears it; the UI's Remove button then appears); a region change keeps it.
- Email channels (type `email`, migration 0002): 1-20 sealed `recipients` instead of a URL (host empty), offered only while SMTP is enabled (`mailEnabled` in `/channels/details`; the UI then hides the type and names the variables); recipients appear only in the manage routes and as a count in audit meta (`recipientsChanged` on change); delivered synchronously through core/mail's `SendEach` (one message per recipient, nobody sees the others) within notify's own outbox and retries (not the mail outbox), so the delivery log shows the SMTP outcome: recipients that accepted are kept as keyed hashes in `notify.deliveries.email_done` (migration 0003) and skipped on retries; some accepted and some failed is `sent` once no temporary failure is left to retry (or attempts ran out), with `last_error` "N of M recipients failed: ..."; none accepted is `failed` (permanent only when every failure is, e.g. 5xx) or retried; channel tests are limited to 10 per hour per channel and per user (429); human formats (Slack, Discord, Teams, Google Chat, Email) and Alphorn's title lead with `headline` = severity emoji (🚨 critical, 🔴 error, 🟠 warning, 🟢 resolved, 🔵 info) (security adds 🛡️) + `[<project name or slug>]` + title (so module titles no longer name the project), and their footer ends with the event time (UTC); the Generic webhook keeps the plain title
- `formatEmail` (subject = headline, text and simple HTML with body, fields and the dashboard link), golden `testdata/email.{txt,html}`.
- Silences (`silences.go`, migration 0004, `notify.silences`): the one central mute for every product
- `Notify` checks for an active silence of the org (`starts_at <= now() < ends_at`, not `ended_at`; `sources` empty or containing `Notification.Source`; `project_ids` empty or containing `Notification.Project`, so project-less notifications match only org-wide silences) inside its enqueue INSERT (no cache, so it applies on every instance at once) and records matching deliveries as status `silenced` with `silence_id` (never sent, shown in `/deliveries?status=silenced` with `silenceName`); events `test` (rule tests) and channel tests are never silenced.
- API `GET /notify/silences` (`notify.channels.view`: every member sees why alerts are quiet; active and upcoming, then the last 20 ended), `POST /notify/silences {name?, startsAt?, endsAt, sources?, projectIds?}` (end at most 30 days ahead, an earlier start counts as now, sources = product module IDs and projects of the org via `SetCore(dir, tenancy, modules)` wired in `cmd/pulseward`), `POST /silences/{id}/end` (active only) and `DELETE /silences/{id}` (upcoming only), 409 otherwise; these need `notify.silences.manage` (admin), audited `notify.silence.created|ended|deleted` (name, window, sources, project count).
- UI: Organization settings > Notifications (`core/settings/notifications.tsx`, silences in `silences.tsx` with a notice while one is active); the kernel's `SilenceHint({source})` (every product's alert page) reads `GET /notify/silences` and warns while an active silence covers that product and project, else points there.

### Generic webhook body

- `{id (delivery ID, stable across retries), event, severity, title, body, url, fields: [{name, value}], project: {slug, name} | null, org: {slug, name}, source, data, timestamp}`, headers `X-Pulseward-Event`, `X-Pulseward-Delivery` and, with a signing secret, `X-Pulseward-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>` (verify in constant time, reject old `t`).

### Alphorn

- Alphorn's native inbound message `{title (the `headline`: severity emoji, `[project]`, title), message, priority 1-5, tags[]}` plus `source: "pulseward"`, `module`, `event`, `severity`, `url`, `project`, `org`, `fields`, `data` (kept as payload for Alphorn payload filters).
- Priority: critical 5, error 4, warning 3, info/resolved 2.
- Tags `pulseward`, `source:<module>`, `event:<event>`, `severity:<s>`, `project:<slug>`.
- The channel's URL is the Alphorn webhook (`…/n/<publicId>`); its optional API key goes in `Authorization: Bearer`.
- Alphorn's auto extraction has a `pulseward` source (detects `X-Pulseward-Event`), so Generic webhook bodies sent to Alphorn map the same way; keep `core/notify/testdata/{alphorn,webhook}.json` in sync with its test fixture when the bodies change.

## `core/notifications`

Personal in-app notifications (bell, Account > Notifications).

- personal in-app notifications (implements `kernel.UserNotifier`, created right after notify in `cmd/pulseward` as `Deps.UserNotify`, `SetCore(auth, tenancy)` for `tenancy.UserCan` (Can without the org's session policies, not in `kernel.Tenancy`), `ProjectsWith`, `MembersSince`, `OrgByID`).
- Schema `notifications`: `items` (user, org/project or NULL for account items, source, event, category, severity, title, body, `path` = only the path and query of `Notification.URL`, `dedup_key`, `count`, `read_at`, `actor_id` (migration 0002, no foreign key: the principal at send time, org items only; the list returns `actor` as `kernel.Person`, Former without name once they are no longer a member of the item's org (`MembersSince`) or deleted; the bell and Account > Notifications show "by <name>")) and `preferences` (user, category, mode `inbox|off`; missing = inbox).
- `NotifyUsers` with an org needs `n.Project` of it and delivers only to users holding `<source>.overview.view` there, skips the actor (principal in ctx; not for account items, org nil), honours `off`, caps 100 items per user and hour (account items exempt, so other members cannot crowd out a security warning), and bumps an unread item with the same `source:event:DedupKey` (count, title, time) instead of adding one.
- Reading re-checks: list and count show account items plus items whose (source, project) passes `ProjectsWith(<session>, <source>.overview.view)`, so a lost project, a left org or an unmet 2FA/sign-in policy hides them; marking read touches only those visible items.
- `Mentioned`: `@handle` (not inside a word or email) matching, ignoring case, a member's name without spaces, first name or email local part, only when exactly one member matches; max 20 per text.
- `Run` prunes hourly (90 days, 2000 per user).
- Routes (`User`, session only; tokens 403; not audited): `GET /notifications?before=&unread=1&limit=` (keyset on `updated_at,id`, `{items, nextCursor, unread}`), `GET /notifications/unread` (`{count}`, capped at 1000), `POST /notifications/read {ids}|{all: true}`, `GET/PUT /notifications/preferences` (`{categories: {<key>: bool}}`, 422 `categories.<key>`).
- Senders so far: Errors (`modules/errors/inbox.go`: assignment in single `PATCH /issues/{issue}` per issue, bulk `PATCH /issues` one summary per newly assigned user and call ("N issues were assigned to you", link `?status=all&q=assigned:me` plus `project` when one project changed, `DedupKey` `bulk:<random>`), a new comment to the assignee, @mentions), Uptime incident assignment (`inbox.go`, single route only) and Security finding assignment (`inbox.go`: per finding on `PATCH /findings/{id}`, one summary per newly assigned user on bulk `PATCH /findings`), auth's `securityMail` (password changed/reset, 2FA off, new token; also without SMTP).
- UI: the top bar's bell (`core/shell/notifications.tsx`: polls `/unread` every 60 s while visible and on becoming visible; popover with the latest 10, Mark all read, All notifications) and Account > Notifications (`core/auth/account/notifications.tsx`: inbox, unread filter, category switches).
- Open: Web Push/PWA, an "App notification" channel type for alert rules, the default set of the draft (findings, monitor states, platform health), in-app security response, mentions in Uptime/Security, mention autocomplete.

## `core/usage`

Usage metering, per-org quotas and per-org retention.

- usage metering, per-org quotas and per-org retention (implements `kernel.Usage`, created right after notify in `cmd/pulseward` as `Deps.Usage`; `SetTenancy(tenancy)` for `OrgByID`/`Orgs`, `SetModules` for gauges).
- Schema `usage`: `counters` (org, month = first day UTC, module, unit, project, value; no foreign keys, so a deleted project's usage still counts) and `limits` (org, module, `quota`, `retention_days`; NULL = unlimited / the global retention).
- `Record` adds to an in-memory map (an early flush at 10000 keys, counts never dropped) that `Run` flushes every 10 s with one sorted `unnest` upsert (and on shutdown, again after the HTTP server drained via `Flush` in `cmd/pulseward`); then `refresh` reloads the limits and the running totals of orgs with a quota (database total + this instance's unflushed counts).
- `Admit` compares that total with the quota: several instances overshoot by at most about two flush intervals of traffic each plus one request in flight.
- Quotas per org and calendar month (UTC): Errors events, Observe bytes (logs + traces + metrics together), Security events
- Uptime a monitor count (`Limit`, read from the database at create time).
- `errors.sourcemaps` (`sourceMaps`, in `limitKeys` but not `quotaModules`): Errors' source map storage per project in bytes, not monthly, no retention (422), read by Errors through `Limit` at upload time (unset = its 1 GiB `projectQuota`); the limits dialog takes MiB.
- `Retry-After` is the time to the next month capped at 15 minutes (`maxRetryAfter`: Sentry SDKs pause sending for it, OTLP exporters drop a batch whose Retry-After exceeds their retry budget, so a raised quota applies within 15 minutes).
- Routes: `GET /orgs/{org}/usage?months=1-13` (`usage.org.view`, org scope, MinRole admin: counters per month/module/unit/project, gauges, this month's `used` per quota and `limits`, the org's projects); instance admin only (others 404, session only): `GET /usage/admin/orgs` (every org, max 500, with `used` and `limits`) and `PUT /usage/admin/orgs/{id}/limits {limits: {<module>: {quota, retentionDays}}}` (replaces all; 422 fields `<module>.quota`/`<module>.retentionDays`; audited `usage.limits.updated` with `old`/`new`; applied on this instance at once, others within 10 s).
- Stored data (`data.go`): `GET /orgs/{org}/usage/projects/{project}` (`usage.org.view`; `{project, modules: [{id, label, kinds}]}` from every `kernel.Storer`) and `DELETE /orgs/{org}/usage/projects/{project}/{module}/{kind}?before=YYYY-MM-DD` (`usage.data.delete`, org scope, MinRole admin; without `before` everything (`allTime`); 422 `before`, 404 for an unknown project, module or kind; runs to the end without the request's cancel; audited `usage.data.deleted` with module, kind, before, deleted, also after a partial failure). Counters are not lowered.
- UI: Organization settings > Usage (a project links to `/:org/settings/usage/:project`, `project.tsx`: a table per product, Delete… with an optional date and the slug typed to confirm), the org overview's `UsageBanner` (>= 80 % of a limit, usage viewers only), the instance admin page's Organizations table with a limits dialog (Observe in decimal GB); web code in `apps/web/src/core/usage`.

## Internal packages (`apps/server/internal`)

Shared server packages without module knowledge.

### config, db, httpserver, webui

- env config (`PULSEWARD_TRUST_PROXY`: `false`/`true`/number of proxies 0-5 = `Platform.TrustProxy`, the client IP is the X-Forwarded-For entry that many places from the right, counted across repeated headers; `config.Int(key, def, min)` for numeric env vars, `config.BaseURL()` for `PULSEWARD_BASE_URL`, `config.Version` set by `-ldflags -X` (Dockerfile `ARG VERSION`, `release.yml` from the tag, `pnpm run build` from `git describe`; default `dev`), shown by `pulseward version` (other subcommands: `migrate`, `admin promote|reset <email>`), the startup log and `GET /api/v1/version`, which adds `latest`, `latestUrl` and `updateAvailable` for instance admins from `internal/update`), pool (`db.Contains`/`db.EscapeLike` for ILIKE patterns from user input) (25 connections unless `pool_max_conns` is in `DATABASE_URL`; pgx's own default of max(4, CPUs) starves ingestion) + per-module migration runner, health probes and JSON 404s, `/.well-known/security.txt` (RFC 9116, only with `PULSEWARD_SECURITY_CONTACT`, validated in `config.Load`; else 404, never the SPA), security headers on every response (CSP: scripts from `'self'` plus the built `index.html`'s inline scripts by hash, computed at startup, so editing the theme script needs no change; `connect-src 'self'`, so the dashboard and the API explorer never call other hosts; `nosniff`, `Referrer-Policy: same-origin`, no framing and `X-Robots-Tag: noindex, nofollow` except `/status/*` and claimed custom hosts' pages, where `webui.CustomHosts` lifts both), embedded dashboard, `webui.CustomHosts` (wrapped inside the security headers via `httpserver.New`'s `wrap`: on a host a module claims, `/` is `index.html` with `<meta name="pulseward-page">` (CSP-safe, no inline script; the web's `kernel/hosted.ts` reads it and `app.tsx` then mounts only that public route at `/`), `/assets/*`, root static files and the claim's `Allow` prefixes pass, `/api` and `/ingest` 404, everything else redirects to `/`; `X-Forwarded-Host` only with `PULSEWARD_TRUST_PROXY`) (`webui/dist/.gitkeep` must stay or `go:embed` fails on a fresh clone; a missing `/assets/*` file answers 404, not `index.html`: a tab from an older build then gets a chunk load error, which the shell's root `errorElement` (`core/shell/route-error.tsx`) turns into one reload).

### partition, ratelimit

- shared ingestion plumbing without module knowledge: `partition.Set{Schema, Tables, Lock}` deletes one org's rows from the kept partitions (`DeleteRows(filter, arg, cutoff)`: partition by partition before the cutoff day, `ctid` batches; `OrgRetention`/`RunOrgRetention`: the per-org retentions of `kernel.Usage.Retention`, filter `$1` = the projects; every instance runs it hourly, idempotent), creates and drops the day partitions `<table>_pYYYYMMDD` (`Ensure`/`Drop` in a caller's transaction, `EnsureLocked`/`DropLocked`/`Run` under the set's advisory lock, `IsMissing` for the retry-on-ingest check) for Observe, Security and Uptime
- `partition.Data` (`stored.go`): one kind of a module's per-project data (`Table`, `Scope` with `$1` = project ID, `Time` column or a `Set` of day partitions, `Batch`, `After`); `Stored` counts each kind exactly (`count(*)`), `Purge` deletes in `ctid` batches (through `DeleteRows` for a `Set`). The modules' `kernel.Storer` is just their list.
- `ratelimit.New(rate)` is the per-project token bucket (burst 10x, `Allow(key, n, now)`) and `RetryAfter(wait)` its header value, used by Errors, Observe and Security.
- Each module keeps its own schema, tables, lock key, schedule and env vars.

### comments

- comments on a module's entities (Errors issues, Security findings, Uptime incidents) with one set of rules: `comments.Handlers{Table, Parent, View, Moderate, Audit, Resolve, Core, Added}` serves list/add/edit/delete on the module's own table (`<schema>.<entity>_comments`: id, parent, project_id, user_id, body, timestamps) at routes the module registers (`.../comments[/{comment}]`): read with the view permission, write with the triage permission, edit own only, delete own or with `Moderate` (audited `Audit`), bodies trimmed, max 10000 runes, Markdown (rendered by the web); authors as `kernel.Person` (Former without the view permission, null when deleted)
- `Added` sends the module's notifications (mentions via `UserNotify.Mentioned`, the assignee as `CategoryComments`).
- Routes: Errors `/issues/{issue}/comments` (`errors.issues.manage`, moderate `errors.settings.manage`, moved on merge), Security `/findings/{id}/comments` (`security.findings.manage`, `security.settings.manage`, migration 0011), Uptime `/incidents/{id}/comments` (`uptime.incidents.manage`, `uptime.settings.manage`, migration 0012); each module's `comments.go` and `inbox.go` `notifyComment`.

### update

- the update check, the only outbound request to the Pulseward project: `Run` (started by `cmd/pulseward`) asks GitHub's latest-release API a few minutes after start and then daily with jitter, sending only `User-Agent: pulseward/<version>`; never for non-release builds (`dev`, `git describe`) or with `PULSEWARD_UPDATE_CHECK=false`
- `Latest()`/`Newer()` feed `GET /api/v1/version`; the web shows "Update" next to the sidebar footer's version and a notice on the instance admin page.
- Documented in `docs/operations.md` (Update check): public texts say "no telemetry, only an update check that sends the version".

### clientinfo

- `Lookup(ip, userAgent)`: geolocation (`download.go`: without `PULSEWARD_GEOIP_DB`, `Run` (started by `cmd/pulseward`) keeps DB-IP's City and ASN Lite databases in `/var/lib/pulseward/geoip` or the user cache dir, opens them at start, checks daily and downloads a month's edition once published (previous month while none exists), swapping readers under `geoMu` and closing the old ones; `off` disables it; a file list uses those files, opened lazily as before; tests never call `Run`, so they have no database unless they set one) from MaxMind-format .mmdb (DB-IP Lite, CC BY 4.0: credit "IP Geolocation by DB-IP" where the data is shown: the web's kernel `GeoAttribution` renders the credit from `clientinfo.Attribution()`, nothing without a database) and browser/OS/device from the user agent (LRU-cached).
- No geo for private/loopback IPs.
- Shared by modules that record client events (Errors, Security).
- Errors calls it in `enrich.go` (client IP rules like Sentry's `{{auto}}`, derived contexts and tags, `Event.client`)
- `PULSEWARD_ERRORS_STORE_IP=false` keeps the derived fields but never the IP.
