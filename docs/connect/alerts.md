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
| Generic webhook | JSON, optionally signed (see below) |

Channel URLs and secrets are stored encrypted with the instance's secret key. Deliveries are retried, and the notifications page keeps a delivery log. Every channel has a test button.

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
| Errors | new issue, regression, escalating, new release, frequency, users affected, volume, spike, reminder; filters for environment, level, release, tags; a dry run over the last 24 hours | `new_issue` and `regression` for `production` |
| Observe | per project, on logs (count), spans (count, errors, error rate, p95) or metrics, with a warning and an optional critical level | request error rate (server and consumer spans) above 5 % over 5 minutes |
| Uptime | one rule per project (else the organization default): monitor down, optionally degraded, recovered and reminders | the project's rule with recovery on |
| Security | findings from a minimum severity: opened, escalated, resolved | severity `high` and above, findings opened and escalated |

The Connect page's **Finish setup** creates the recommended rules with one click. A coding assistant can create them over [MCP](../ai/mcp.md).

## Silences

A silence mutes notifications for the whole organization, for some products or for some projects, for a time window. It is the one central mute for every product. Held-back notifications show as "silenced" in the delivery log.
