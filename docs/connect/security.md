---
title: Security SDK for Node.js
label: Security (SDK)
description: Add @pulseward/security to Next.js, Express, Fastify or Hono. It detects and blocks attacks inside your app and reports them to Pulseward. Other stacks send events over HTTP.
order: 30
---

Security is the one product with its own SDK, because it runs inside your app. `@pulseward/security` records security events (sign-ins, failed codes, permission denials, admin actions), detects attacks locally in real time and blocks them in your process, with no network call in the request path. Pulseward correlates the events across your apps, raises findings and alerts, and pushes policies (block lists, thresholds, mode) back to the SDK.

- Zero runtime dependencies, MIT licensed. Node.js 20+, Next.js Node and Edge runtimes, Bun, Deno and Workers (through Hono).
- Never throws into your app. A Pulseward outage never blocks traffic and never disables local protection.
- Adapters: `@pulseward/security/next`, `/express`, `/fastify`, `/hono`.

## Install and configure

```sh
pnpm add @pulseward/security
```

Create a **Security ingest key** under **Connect > Security** (or Project settings > API keys, product Security):

```sh
PULSEWARD_SECURITY_ENDPOINT=https://pulseward.example.com/ingest/security
PULSEWARD_SECURITY_KEY=<security ingest key>
```

Without both, the SDK runs local-only: detection and blocking work, events go only to your `sink`.

The SDK sends its version with every request (`X-Pulseward-SDK`). When a project runs an older SDK than the one your Pulseward server ships, the Security overview and the coverage panel on **Connect > Security** say so and name the features an update brings. Update with `pnpm up @pulseward/security`.

## Create the client

One client per process. In Next.js keep it on `globalThis`, so the proxy and route handlers share the detection windows:

```ts
// src/lib/security.ts
import "server-only";
import { createSecurity, type Security } from "@pulseward/security";

const g = globalThis as { __pulsewardSecurity?: Security };
export const security = (g.__pulsewardSecurity ??= createSecurity({
  endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
  key: process.env.PULSEWARD_SECURITY_KEY,
  service: "web",
  environment: process.env.NODE_ENV,
  mode: "monitor",
  clientIp: { trustedProxies: 1 }, // match your deployment, see below
}));
```

**Client IP**: the SDK trusts no forwarding header unless you say which one your infrastructure sets. Behind one platform proxy or one nginx/Caddy that appends to `X-Forwarded-For`, use `{ trustedProxies: 1 }`; behind Cloudflare (origin reachable only through Cloudflare), `{ header: "cf-connecting-ip" }`.

## Guard requests and sign-in

Next.js (`proxy.ts` or `middleware.ts`):

```ts
import { securityProxy } from "@pulseward/security/next";
import { security } from "@/lib/security";

const guard = securityProxy(security, { match: (p) => !p.startsWith("/api/health") });

export async function proxy(request: NextRequest) {
  const denied = await guard(request); // 403 (block list) or 429 (rule), else undefined
  if (denied) return denied;
  // ... your existing logic
}
```

In the sign-in route, check before verifying and report the outcome:

```ts
import { guard, requestInfo } from "@pulseward/security/next";

const d = await guard(security, request, { email, rules: ["brute_force_ip", "brute_force_account", "credential_stuffing", "enumeration"] });
if (d.response) return d.response;
const user = await verify(email, password);
if (!user) {
  void security.loginFailed({ email, reason: exists ? "bad_password" : "unknown_user", ...requestInfo(request) });
  return Response.json({ error: "Invalid credentials" }, { status: 401 });
}
void security.loginSucceeded({ userId: user.id, email, authMethod: "password", ...requestInfo(request) });
```

Express, Fastify and Hono take the same options:

```ts
// Express
import { securityMiddleware } from "@pulseward/security/express";
app.use(securityMiddleware(security, { match: (p) => p.startsWith("/api/") }));

// Fastify
import { securityPlugin } from "@pulseward/security/fastify";
await app.register(securityPlugin(security, { match: (p) => p.startsWith("/api/") }));

// Hono
import { securityMiddleware } from "@pulseward/security/hono";
app.use(securityMiddleware(security, { match: (p) => p.startsWith("/api/") }));
```

The middleware reports and blocks scanner paths (`/.env`, `/.git/`, `/wp-login.php`, ...) on every path. Give it a `user` and a `signOut` callback so that "Block account" and "Require new sign-in" in Pulseward reach signed-in users. The [SDK README](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/README.md) covers server actions, Better Auth, NextAuth, flushing on serverless and the full API.

## Monitor and enforce

- **monitor** (the default): rules never block; `check` answers `{ allowed: true, wouldBlock: true }` and the SDK reports such requests as `access.would_block` events (once a minute per rule and subject, with their count).
- **enforce**: tripped rules block for their block time.

Manual blocks from the dashboard, blocked or allowed countries and blocked IP reputation categories apply in both modes; the allow list wins over everything. Switch the mode centrally in Pulseward once the data looks right: in monitor mode the overview shows what enforce would have blocked in the range (requests the SDK rules would have refused, findings that would have been blocked automatically, and how many IPs and accounts), and the confirmation before switching names the numbers of the last 7 days.

## Detection rules

The SDK evaluates `brute_force_ip`, `brute_force_account`, `credential_stuffing`, `enumeration`, `probing`, `scanner`, `hammering`, `authz_probe`, `harvest`, `signup_flood` and `reset_flood` locally. Pulseward adds rules across all apps of the organization, among them distributed attacks, impossible travel, new countries, account takeover, attacks across apps and bot traffic (bots and automation clients such as curl, python-requests or headless browsers by their user agent; Googlebot and Bingbot count only on sign-in and API key endpoints; scanners stay their own rule). Bot traffic is medium and blocks nothing automatically by default. It cannot tell your own automation from someone else's: your services, monitors or test runs calling the app with such clients count too, so raise its limit or turn it off when they do. A user agent can be faked: claiming to be Googlebot only keeps public-page requests out of this one rule, every other rule counts them.

Each rule's threshold, window, severity and automatic block are set per project on the Policy page. By default findings of high and critical rules block their IP or account automatically (only in enforce mode with automatic blocks on); a platform rule's Block column sets its own block duration (0 = the project's automatic block duration). Findings of the SDK's own detections come from the rule "Detected by the SDK", so its Auto block decides for all of them (by default those the SDK reports as high or critical). In monitor mode, or with automatic blocks off, a finding records the block it would have created instead (`details.wouldBlock`) and nothing is blocked. Defaults and thresholds are in the [SDK README](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/README.md#detection-and-policy).

On a finding's page, members triage it (acknowledge, resolve, dismiss, false positive, assign) and comment on it in Markdown, so the team can see what happened and what was done; the assignee and members mentioned with `@name` are notified. Acknowledged findings leave the findings list's default view and the overview's open count but stay active: new events still update and escalate them; the status filter shows them.

## Countries and IP reputation

On the Policy page each project can refuse guarded requests by country, in every mode. Use either **blocked countries** or **allowed countries** (only these may sign in or call the guarded routes), not both. Both need a country header your edge sets and the SDK's `country` option (for example `{ header: "cf-ipcountry" }` behind Cloudflare). With allowed countries, a request without a known country passes: a missing or misconfigured header would otherwise lock everyone out. `T1` is Tor in Cloudflare's header.

**IP reputation** is off by default. When a project turns it on, Pulseward downloads free public lists once a day and tags that project's events from listed IPs (the tag is stored with the event; the events list filters by it, and IP pages and Copy for AI show it):

| Category | Source | Terms |
| --- | --- | --- |
| `tor` | Tor Project exit list (`check.torproject.org/torbulkexitlist`) | public data |
| `spamhaus` | Spamhaus DROP for IPv4 and IPv6 (`www.spamhaus.org/drop/drop_v4.json`, `drop_v6.json`; EDROP is part of DROP since 2024) | free under the [DROP terms](https://www.spamhaus.org/drop/terms/) |
| `botnet` | abuse.ch Feodo Tracker botnet C2 IPs, recommended list (`feodotracker.abuse.ch/downloads/ipblocklist_recommended.txt`) | CC0 |
| `datacenter` | the event's network (ASN) is one of a short built-in list of hosting and cloud providers (AWS, Google Cloud, Azure, Oracle, DigitalOcean, Hetzner, OVH, Linode, Vultr, Scaleway, Contabo, Alibaba, Tencent, Leaseweb, M247) | tag only |

Per category you can also **block** `tor`, `spamhaus` and `botnet`: the policy then carries those ranges (at most 20000 in all, IPv6 at most /64) and the SDK refuses guarded requests from them in every mode with `403`, reported as `access.blocked` with `attributes.reason` `reputation:<category>` (once a minute per IP and category, with a `count`). `datacenter` cannot be blocked: the SDK sees addresses, not networks. When the categories together exceed 20000 ranges, they are filled in the order `tor`, `botnet`, `spamhaus`. Downloads happen only while at least one project on the instance has reputation on, at most once an hour per list (a failed download waits an hour, a successful one a day, also with several instances); the Policy page shows each list's size, age and last error, and for Spamhaus DROP the credit with the list's own copyright text and date.

**Spamhaus DROP terms, for operators.** Your Pulseward installation downloads DROP itself, so you, the operator, are the DROP user and its [terms](https://www.spamhaus.org/drop/terms/) apply to you: free use, including commercial use, with credit (shown on the Policy page), no redistribution of the data, no warranty, and the Spamhaus name must not appear in marketing or promotional material. If you offer Pulseward as a hosted service to third parties, get a licence from Spamhaus Technology before you or your customers turn on the `spamhaus` category. The Tor exit list and abuse.ch's Feodo Tracker (CC0) need no credit.

## Privacy

Emails are hashed (SHA-256 of the trimmed, lowercased address) before anything leaves the process, and query strings are cut from routes. Never put passwords, tokens, cookies or request bodies into `attributes`.

## Without the SDK (PHP, Python, Go, ...)

Send the same events over HTTP with the Security ingest key (`Authorization: Bearer <key>`):

- `POST https://pulseward.example.com/ingest/security/v1/events` with `{"events": [...]}` (at most 500 events, 1 MB). Each event: `id` (UUID), `type` (for example `auth.login.failed`), `timestamp` (RFC 3339) and optional `actor`, `ip`, `route`, `status`, ...
- `GET https://pulseward.example.com/ingest/security/v1/policy` (with ETag): apply the allow list, block list, blocked or allowed countries and blocked reputation ranges in a middleware.

Detection then runs in Pulseward. The Connect page has PHP and curl snippets.
