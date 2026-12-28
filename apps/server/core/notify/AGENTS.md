# core/notify

Org notification channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn, Email, PagerDuty, ntfy, Telegram, Push, coding agents), delivery outbox, per-type formatting, silences. Schema `notify`.

## Outbox and formatting

- Secrets are encrypted. Deliveries (`notify.deliveries`): worker with `SKIP LOCKED`, backoff 30s/2m/8m/32m, 5 attempts (a send cut off by a shutdown costs none and is due at once after the start), permanent on 401/403/404/410 and SSRF blocks (PagerDuty and ntfy also on 400/422, with a hint naming what to check, `statusHint`; Telegram by `telegramError`), 7-day history, response bodies never kept, channel URLs never logged, returned or audited. All per-type formatting is in `format.go`, golden files in `testdata/`. Claims take turns across organizations and keep the order per channel and dedup key: a later delivery waits while an earlier one is retried, so a recovery never overtakes its alert.

## Channels

- API `/api/v1/orgs/{org}/notify/...`: `GET /notify/channels` returns `{channels: [{id, name, type, enabled}]}` for every product's alert rule picker (`notify.channels.view`, MinRole viewer, so project-level alert managers can pick channels; never hosts, URLs or secrets)
- `GET /notify/channels/details` (host, hasSecret, 7-day delivery counts), channel CRUD, `/channels/{id}/test` and `/deliveries?channel=&status=&source=` need `notify.channels.manage` (admin); create/update/delete/test audited as `notify.channel.*` with name, type and host only.
- Changing a channel's URL requires re-entering (or clearing) its secret, so a stored secret never follows the channel to a new destination; the audit meta then carries `urlChanged` and `previousHost`.
- Changing a channel's type needs its secret again (to a vendor type "is required"; to webhook/alphorn/ntfy an update without `secret` while one is stored answers 422 on `secret`, `""` clears it; the UI's Remove button then appears); a region change keeps it.
- **PagerDuty** (`vendors.go`, migration 0005; `build` renders every type's request, `format` the webhook types' bodies): Events API v2, `region` us|eu picks the host, no URL; the 32-character routing key is the required secret. `dedup_key` = `Notification.DedupKey` (else the delivery ID); a `resolved` notification with a DedupKey sends `resolve`. `custom_details` = org, event, body, project plus the notification's fields under `fields`, so field names never overwrite those keys.
- **ntfy**: url = the topic URL `https://<server>/<topic>`, write-only like every URL, published as JSON to the server root; optional access token as Bearer; priority 5..2 like Alphorn, emoji tag from the severity, title without the emoji, click = dashboard URL.
- **Telegram**: Bot API `sendMessage` at `api.telegram.org/bot<token>/sendMessage`.
  - The bot token is the required secret, validated strictly (`telegramTokenRe`) as it goes into the request path, so errors from `http.Client` are unwrapped from `url.Error` (which prints the URL) and scrubbed of the secret.
  - `chatId` (numeric, sent as an integer, or `@username`) and optional `topicId` (forum topic, `message_thread_id`; 0 removes it) live in the sealed settings, returned in the manage routes.
  - HTML parse mode, text escaped with only `<>&` (`"` too in the href), cut before escaping so no tag or entity splits, visible text within 4096 UTF-16 code units (fields dropped from the end, then the body cut), `link_preview_options` off.
  - Refusals read Telegram's JSON error only to pick a fixed hint (`telegramError`: token, chat, topic, supergroup migration, blocked/kicked; the description is never kept, it can echo the chat). 429 waits Telegram's `retry_after` (`retryLater`, max(backoff, wait), at most an hour), 5xx retried. `TestTelegramDelivery` runs against a fake Bot API.
- **Email** (type `email`, migration 0002): 1-20 sealed `recipients` instead of a URL (host empty), offered only while SMTP is enabled (`mailEnabled` in `/channels/details`; the UI then hides the type and names the variables). Recipients appear only in the manage routes and as a count in audit meta (`recipientsChanged` on change).
  - Delivered synchronously through core/mail's `SendEach` (one message per recipient, nobody sees the others) within notify's own outbox and retries (not the mail outbox), so the delivery log shows the SMTP outcome.
  - Recipients that accepted are kept as keyed hashes in `notify.deliveries.email_done` (migration 0003) and skipped on retries. Some accepted and some failed is `sent` once no temporary failure is left to retry (or attempts ran out), with `last_error` "N of M recipients failed: ..."; none accepted is `failed` (permanent only when every failure is, e.g. 5xx) or retried.
- **Push** (type `push`, migration 0006): 1-20 sealed `members` (user IDs of the org, checked on save; someone who left later may stay in the list and gets nothing), sent through `SetPush` (core/notifications `PushAlert`, which checks each member's permission for the project). Shares `sendEach` with Email: per-recipient outcome, `email_done` holds keyed hashes of the members that got it.
- **Coding agents** (`agents.go`, migration 0007): an alert starts a run, what the agent does is the user's saved prompt there. `claude` = the Fire URL of a Claude Code scheduled task (`{text}`, `anthropic-version` required; no idempotency key, so a retry after a timeout can start a second run), `grok` = the webhook URL of a Grok Build automation (`{context}`; any https host, the vendor is renaming its hosts), `github` = `https://github.com/<owner>/<repo>`, sent as `repository_dispatch` type `pulseward` (`client_payload` at most 10 keys: 9 used).
  - Prompt injection: `agentNote` heads the alert text, the saved prompt has the web's `AGENT_GUARD`, `core/mcp/debug.md` repeats it for unattended runs. Keep all three.
  - The token is the required secret. A URL never carries over between kinds (`urlKind`, mirrored in the web).
  - `Notify` leaves them out of `resolved` notifications, so nothing is recorded in the delivery log either.
  - Codex cloud has no documented inbound trigger; both Codex and Gemini run through GitHub Actions.
- `formatEmail` (subject = headline, text and simple HTML with body, fields and the dashboard link), golden `testdata/email.{txt,html}`.
- Channel tests are limited to 10 per hour per channel and per user (429).
- Human formats (Slack, Discord, Teams, Google Chat, Email) and Alphorn's title lead with `headline` = severity emoji (🚨 critical, 🔴 error, 🟠 warning, 🟢 resolved, 🔵 info) (security adds 🛡️) + `[<project name or slug>]` + title, so module titles never name the project; their footer ends with the event time (UTC). The Generic webhook keeps the plain title.

## Silences

- Silences (`silences.go`, migration 0004, `notify.silences`): the one central mute for every product
- `Notify` checks for an active silence of the org (`starts_at <= now() < ends_at`, not `ended_at`; `sources` empty or containing `Notification.Source`; `project_ids` empty or containing `Notification.Project`, so project-less notifications match only org-wide silences) inside its enqueue INSERT (no cache, so it applies on every instance at once) and records matching deliveries as status `silenced` with `silence_id` (never sent, shown in `/deliveries?status=silenced` with `silenceName`).
  - Events `test` (rule tests) and channel tests are never silenced, nor is a `resolved` notification when the channel's last pending or sent delivery with its `DedupKey` is an alert (an incident would stay open at the receiver).
- API `GET /notify/silences` (`notify.channels.view`: every member sees why alerts are quiet; active and upcoming, then the last 20 ended), `POST /notify/silences {name?, startsAt?, endsAt, sources?, projectIds?}` (end at most 30 days ahead, an earlier start counts as now, sources = product module IDs and projects of the org via `SetCore(dir, tenancy, modules)` wired in `cmd/pulseward`), `POST /silences/{id}/end` (active only) and `DELETE /silences/{id}` (upcoming only), 409 otherwise.
  - These need `notify.silences.manage` (admin), audited `notify.silence.created|ended|deleted` (name, window, sources, project count).
- UI: Organization settings > Notifications (`core/settings/notifications.tsx`, silences in `silences.tsx` with a notice while one is active); the kernel's `SilenceHint({source})` (every product's alert page) reads `GET /notify/silences` and warns while an active silence covers that product and project, else points there.

## Generic webhook body

- Stable: only ever add fields.
- `{id (delivery ID, stable across retries), event, severity, title, body, url, fields: [{name, value}], project: {slug, name} | null, org: {slug, name}, source, data, timestamp, text}` (`text` = headline, body, fields and link as plain text), headers `X-Pulseward-Event`, `X-Pulseward-Delivery` and, with a signing secret, `X-Pulseward-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>` (verify in constant time, reject old `t`).
- Own request headers (`headers`, sealed; the manage routes and audit show names only): never the reserved ones (`reservedHeaders`, `X-Pulseward-*`), and a URL change needs them again, like the secret.

## Alphorn

- Alphorn's native inbound message `{title (the `headline`: severity emoji, `[project]`, title), message, priority 1-5, tags[]}` plus `source: "pulseward"`, `module`, `event`, `severity`, `url`, `project`, `org`, `fields`, `data` (kept as payload for Alphorn payload filters).
- Priority: critical 5, error 4, warning 3, info/resolved 2.
- Tags `pulseward`, `source:<module>`, `event:<event>`, `severity:<s>`, `project:<slug>`.
- The channel's URL is the Alphorn webhook (`…/n/<publicId>`); its optional API key goes in `Authorization: Bearer`.
- Alphorn's auto extraction has a `pulseward` source (detects `X-Pulseward-Event`), so Generic webhook bodies sent to Alphorn map the same way; keep `core/notify/testdata/{alphorn,webhook}.json` in sync with its test fixture when the bodies change.
