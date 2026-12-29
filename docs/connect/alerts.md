---
title: Alerts and channels
label: Alerts and channels
description: Define notification channels once per organization, then point the alert rules of every product at them. Silences mute everything in one place.
order: 50
---

## Notification channels

An organization defines its channels once under **Organization settings > Notifications**; every product's alert rules pick from them.

| Channel | Notes |
|---|---|
| Slack, Discord, Microsoft Teams, Google Chat | incoming webhook URL of the workspace or channel |
| Email | only while the instance has [SMTP configured](../getting-started/install.md#email-optional) |
| Alphorn | the Alphorn webhook URL, optionally a key sent as `Authorization: Bearer <key>` |
| Generic webhook | JSON, optionally signed and with [your own request headers](#send-your-own-headers) |
| Claude Code, Grok Build, GitHub Actions (Codex, Gemini) | starts a coding agent that works on the problem, see [Automatic fixes](../ai/automatic-fixes.md) |
| PagerDuty | the integration key of an Events API v2 integration on a service, and the region (US or EU) |
| ntfy | the topic URL (`https://ntfy.sh/<topic>` or your own server), optionally an access token with write access |
| Telegram | a bot token from @BotFather and the chat ID (numeric, or a public channel's `@username`), optionally a forum topic ID; add the bot to the chat first |
| Push | members of the organization: a push notification on every device where they turned it on (see [Push notifications](#push-notifications)) |

Channel URLs and secrets are stored encrypted with the instance's secret key. Deliveries are retried, and the notifications page keeps a delivery log. Every channel has a test button. A secret stays with its destination: changing a channel's URL or type asks for the secret again (or to remove it).

### On-call and push channels

- **PagerDuty**: every notification triggers an event with the alert's dedup key (one per issue, monitor, finding or alert rule), so repeats land in the same incident; a resolution (monitor up again, alert resolved, finding resolved) resolves it. Severities map to PagerDuty's critical, error, warning and info; the event links to the dashboard. Custom details carry the organization, event, body and project, and the alert's fields under `fields`.
- **ntfy**: priority 5 (critical) down to 2 (info and resolved), the severity as an emoji tag, and a tap opens the dashboard. On ntfy.sh anyone who knows a topic can read it: pick a name nobody guesses, or use a protected topic with an access token.
- **Telegram**: an HTML-formatted message with the headline, body, fields and a dashboard link, link previews off, cut to Telegram's 4096-character limit. With a topic ID, messages go to that topic of a group with topics. When Telegram asks to slow down, the delivery waits as long as it says.

- **Push**: 1 to 20 members. Each gets the alert on their own devices, only while they may see the alert's project. The delivery log names what is missing when someone got nothing, for example "1 of 3 recipients failed: no signed-in device with push notifications turned on".

A PagerDuty key, Telegram token, chat or topic, or ntfy topic that the service refuses (wrong key, region or chat, bot removed from the chat, missing permission) fails the delivery at once with a hint in the delivery log instead of retrying.

### Send your own headers

A Generic webhook can send up to 10 request headers of your choice, one `Name: value` per line, for receivers that need a token (`Authorization: Bearer ...`). The values are stored encrypted and never shown again; changing the URL asks for them again. `Content-Type`, `User-Agent`, `X-Pulseward-*` and the like are set by Pulseward.

The body has `id`, `event`, `severity`, `title`, `body`, `url`, `fields`, `project`, `org`, `source`, `data`, `timestamp` and `text`, the whole alert as plain text.

### Verify signed webhooks

The generic webhook sends `X-Pulseward-Event`, `X-Pulseward-Delivery` and, with a signing secret, `X-Pulseward-Signature: t=<unix time>,v1=<hex>`. `v1` is the HMAC-SHA256 of `<t>.<raw body>` under the secret:

```js
import { createHmac, timingSafeEqual } from "node:crypto";

function verify(secret, header, rawBody) {
  const { t, v1 } = Object.fromEntries(header.split(",").map((p) => p.split("=")));
  const expected = createHmac("sha256", secret).update(`${t}.${rawBody}`).digest("hex");
  const fresh = Math.abs(Date.now() / 1000 - Number(t)) < 300;
  return fresh && expected.length === v1.length && timingSafeEqual(Buffer.from(expected), Buffer.from(v1));
}
```

## Alert rules

| Product | Rules | Recommended start |
|---|---|---|
| Errors | new issue, regression, escalating, new release, frequency, users affected, volume, spike, reminder, user feedback (its own rule, without filters); filters for environment, level, release, tags; a dry run over the last 24 hours | `new_issue` and `regression` for `production` |
| Observe | per project, on logs (count), spans (count, errors, error rate, p95) or metrics, with a warning and an optional critical level | request error rate (server and consumer spans) above 5 % over 5 minutes |
| Uptime | one rule per project (else the organization default): monitor down, optionally degraded, recovered and reminders (until the incident is acknowledged) | the project's rule with recovery on |
| Security | findings from a minimum severity: opened, escalated, resolved | severity `high` and above, findings opened and escalated |

The Errors triggers frequency, escalating and users affected count stored events: of one issue at most 1,000 per hour (an instance admin can change it: Account > Instance admin, Ingest limits), so a higher count per hour never fires. Volume and spike add up all matching issues.

A Security rule can **skip findings that were handled automatically**: no alert, on any of its channels, when Pulseward or the app already blocked the source. If the attack goes on after the block ended or was lifted, the rule sends one alert then. Findings that suggest an attacker got in (account takeover, compromise after an attack, token reuse) are never skipped.

The Connect page's **Finish setup** creates the recommended rules with one click. A coding assistant can create them over [MCP](../ai/mcp.md).

## Silences

A silence mutes notifications for the whole organization, for some products or for some projects, for a time window. It is the one central mute for every product. Held-back notifications show as "silenced" in the delivery log. If an alert went out before the silence, its recovery is still delivered, so no incident stays open in PagerDuty and the like.

## Push notifications

Pulseward can notify your phone or computer while it is closed. Turn it on per device under **Account > Notifications > Push notifications**; **Send test** shows that it works. A device then gets your personal notifications (below, following the same category switches) and the alerts of Push channels that include you.

- **iPhone and iPad** (iOS 16.4 or later): only the installed app gets push. In Safari, tap Share, then **Add to Home Screen**, and turn push on in the app.
- **HTTPS** is required (`localhost` works for testing), and `PULSEWARD_BASE_URL` should be the public address. The server needs outbound access to the push services of the browsers (Google, Apple, Mozilla, Microsoft).
- **Push ends with the session.** Signing a device out, or revoking a lost phone under **Account > Sessions**, stops it at once. It also stops after 7 days without opening Pulseward on that device, and 30 days after signing in there. Signing in again on the same device resumes it. For on-call duty keep a second channel (for example PagerDuty, ntfy or email).
- **Lock screen**: titles and text show by default; **Hide details on the lock screen** replaces them with "New alert in Pulseward" on that device.
- **Nothing shows up?** **Send test** on the device itself says whether the push arrived there. If it did, the system hides it: Android and iOS can hide notifications completely during Do Not Disturb or a focus mode, and Android has separate notification permissions for the browser and the installed app. If it did not, check the connection and the battery saver.
- **Privacy**: messages are end-to-end encrypted from your server to the browser. The push service sees that and when a device gets a message, and the address of your Pulseward instance, not the content.
- After a change of `PULSEWARD_SECRET_KEY`, turn push on again on every device.

## Personal notifications

Besides alert rules, every user has a personal inbox: the bell in the top bar shows the unread count (checked every minute while the tab is visible) and the latest items; **Account > Notifications** lists all of them, marks them read and sets which categories reach you. No setup is needed.

| Category | What lands in your inbox |
|---|---|
| Assignments | someone else assigned an Errors issue, an Uptime incident or a Security finding to you |
| Comments | a new comment on an Errors issue, a Security finding or an Uptime incident assigned to you |
| Mentions | someone mentioned you in a comment (Errors issue, Security finding, Uptime incident) with `@` and your name without spaces (`@AdaLovelace`), your first name (`@ada`, only when no other member shares it) or the part of your email address before the `@` |
| Account security | your password was changed, two-factor authentication was turned off, a passkey was added or removed, or an API token was created (also without SMTP); for those who manage an organization's [archive](../operations/archive.md): archiving fails, or data was deleted without a copy |

You only get notifications about projects you can see, and the inbox checks again whenever it is read: items of a project you lost access to, or of an organization you left, disappear. Your own actions never notify you (account security excepted). Each item names who caused it ("by Anna"); someone who has left the organization shows as a former member. Repeats of an unread item (more comments on the same issue) update it instead of adding new ones. Items are kept 90 days, at most 2000 per user, and at most 100 arrive per hour (account security items always arrive). API tokens cannot read the inbox.
