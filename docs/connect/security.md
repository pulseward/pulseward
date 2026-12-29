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

The SDK sends its version with every request (`X-Pulseward-SDK`). When a project runs an older SDK than the one your Pulseward server ships, the Security overview and the coverage panel on **Connect > Security** say so and name the features an update brings. Update with `pnpm up @pulseward/security`. As soon as the new version reports, the notice says the update is in progress. It disappears 24 hours after the last report from an older version, so an instance that was not updated is not missed.

Events arriving prove only the reporting side: blocks reach a request only where the guard runs. The coverage panel therefore also shows **Policy picked up** (the app fetches its policy), **Requests guarded** (the SDK checked requests since its last fetch, sent as `X-Pulseward-Guarded`) and **Blocking works**, a self-test: send one request to a guarded route with the project's test token from the panel, `curl -i -H "X-Pulseward-Test: <token>" https://your-app.example.com/api/me`. The SDK answers `403` with `X-Pulseward-Test: blocked` and reports it (`access.blocked`, reason `test`), which ticks the check. Any other answer means the guard does not run on that route. The token works on every setting, even from an allowlisted IP; it only ever refuses the request that carries it.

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

## Off, Monitor and Block

Every rule and every list (countries, each IP reputation category, each AI agent category) has its own action on the Policy page:

- **Off**: not evaluated.
- **Monitor** (the default for everything new): nothing is blocked. Tripped rules and requests a list would refuse get `{ allowed: true, wouldBlock: true }`, and the SDK reports them as `access.would_block` events (once a minute per rule or list and subject, with their count); a finding records the block it would have created (`details.wouldBlock`).
- **Block**: a tripped SDK rule blocks for its block time, a list refuses guarded requests, and the rule's findings block their IP or account automatically, again when the attack goes on after a block expired (not after someone revoked it). `signup_flood` and `reset_flood` never do: strangers can cause them, so they block only where the app names them in `check`/`guard` `rules`.

A block of an IPv6 address from a finding or an IP page, automatic ones included, covers its /64 network, since one host usually controls all of it. Manual blocks from the dashboard always apply; the allow list wins over everything. An [agent](../ai/automatic-fixes.md#let-it-block) can block for a limited time once **Agents may block** is on (off by default). Switch single settings to Block once their reports look right: the overview shows what the settings on Monitor would have blocked in the range (requests, findings, and how many IPs and accounts), and the confirmation before saving a new Block names the numbers of the last 7 days. Policies saved before 0.5.0 kept their behavior: in enforce mode the SDK rules were moved to Block (platform rules only where automatic blocks were on), country lists that had entries to Block. The SDK and HTTP integrations need the 0.5.0 policy format (`action` per rule, `countriesAction`, `monitorReputation`, `monitorAgents`).

## What a finding did

Next to its triage status (open, acknowledged, resolved, ...) every finding shows its **response**, also in the findings list (under the status, with a filter):

- **Blocked**: a block action covers its IP or account: the automatic block of a rule on Block, one added from the dashboard, or an earlier block of the same subject that was already in force (then no second block is created). The finding's detail names the block, whether it is still in force, and how many requests the app refused because of it since.
- **Blocked in app**: the SDK's own rule refused the subject locally, before Pulseward saw the finding, with the requests the rule refused since.
- **Would block**: the rule was on Monitor; the finding shows the block it would have created.
- **Detected only**: nothing was blocked, for example because the rule never blocks (cross-site probing) or an SDK detection below high severity.

"Rule action now" on the detail is the rule's current setting, not what happened when the finding was raised. The SDK (0.6.0 and later) reports each request it refuses as `access.blocked` (`attributes.reason` `blocklist` with the block's ID in `attributes.action`, `rule`, `country`, `reputation:<category>` or `agent:<category>`; once a minute per reason and subject, with a `count`), and the Actions page shows under each block's status how many requests it refused. These reports raise no findings of their own, so a blocked attacker does not keep opening new ones. Older SDKs refuse the same requests but report none of them, so their blocks show 0. SDK 0.6.3 and later also marks each refused scanner request (`access.scanner`) with outcome `blocked` and the status it was answered with; the blocked counts leave these out, since `access.blocked` covers them.

## Detection rules

The SDK evaluates `brute_force_ip`, `brute_force_account`, `credential_stuffing`, `enumeration`, `probing`, `adaptive_probing`, `scanner`, `hammering`, `authz_probe`, `harvest`, `signup_flood` and `reset_flood` locally. Pulseward adds rules across all apps of the organization, among them distributed attacks, impossible travel, new countries, account takeover, attacks across apps and bot traffic (bots and automation clients such as curl, python-requests or headless browsers by their user agent; Googlebot and Bingbot count only on sign-in and API key endpoints; scanners stay their own rule). Bot traffic is medium and blocks nothing automatically by default. It cannot tell your own automation from someone else's: your services, monitors or test runs calling the app with such clients count too, so raise its limit or turn it off when they do. A user agent can be faked: claiming to be Googlebot only keeps public-page requests out of this one rule, every other rule counts them.

**Rapid probing of many endpoints** (`adaptive_probing`, high) counts the distinct routes one IP hits with failing requests the app reports (denials, unauthenticated calls, rejected input, unknown routes, scanner paths; events without a route, events of signed-in users, the 401/403 answers the framework adapters report on their own, cross-site embedded loads (events with `attributes.embedded = true`, which the SDK sets from `Sec-Fetch-Site`/`Sec-Fetch-Mode` when you spread `requestFields`/`requestInfo` into the event; an HTTP integration sets it itself for cross-site `no-cors`/`cors` subresource requests) and `access.would_block` do not count): by default 15 different routes within 2 minutes, block 1 hour. It catches the breadth of an automated or AI-driven reconnaissance that stays under the per-route limits of the other rules. The SDK counts it locally and blocks at once; Pulseward also evaluates it across your apps, so HTTP integrations get the block through the policy within a minute. Repeats of one route do not count. A search engine or crawler that follows many broken links, or a single-page app that reports every unknown route as a 404, can trip it: raise its limit or turn it off on the Policy page if that is your traffic.

**Cross-site probing** (`cross_site_probing`, medium) counts what scanner and rapid probing leave out: scanner paths and failing routes the browser loaded as a subresource of another site (`attributes.embedded`, set from `Sec-Fetch-Site`/`Sec-Fetch-Mode`), by default 30 within 10 minutes per IP. Either a third-party page makes its visitors' browsers load such URLs, or a scanner fakes these headers to stay under the other rules. Since a stranger's page can cause these events, the rule only raises findings and never blocks (its action is Off or Monitor): check the evidence and block the IP from the finding when it is a scanner.

**Sensitive admin action** (`sensitive_admin_action`, medium) raises a finding when an account performs an administrative action your app reports as high or critical (`admin.action` with that `severity`, for example for role changes or bulk exports). One is enough by default. At medium it does not trigger alert rules that start at high: to be alerted by those, set the rule's severity to high on the Policy page.

Each rule's action, threshold, window and severity are set per project on the Policy page. Every rule counts events your app reports: the **Needs** column names them and marks each green once it arrived in the last 7 days (the coverage checks of the Connect page), so a rule that never fires points at the event your integration does not send yet. **Reacts** says how fast: *Instantly* rules are counted by the SDK in your app, which refuses the request itself (Pulseward also evaluates the shared ones across your apps); *After analysis* rules need history or several apps (a new country within 30 days, a takeover after a sign-in, attacks across apps), so Pulseward evaluates them and the block of a new finding reaches your app with its next policy refresh, within about a minute. A platform rule's Block column sets its own block duration (0 = the project's block duration of findings). When the SDK trips a rule Pulseward evaluates too, both end up in one finding, that of the rule (with the higher of the two severities), which also shows that the app blocked. Detections of rules only the SDK has (`hammering`, `authz_probe`, `harvest`), or whose events did not all reach Pulseward, raise a finding of the rule "Detected by the SDK", so its action decides for them; even on Block only those the SDK reports as high or critical block automatically. With "Detected by the SDK" on Block and the rule itself on Monitor, both findings are raised, so the block still happens. Defaults and thresholds are in the [SDK README](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/README.md#detection-and-policy).

On a finding's page, members triage it (acknowledge, resolve, dismiss, false positive, assign) and comment on it in Markdown, so the team can see what happened and what was done; the assignee and members mentioned with `@name` are notified. Acknowledged findings leave the findings list's default view and the overview's open count but stay active: new events still update and escalate them; the status filter shows them.

In the findings list, select several findings to triage them together. **Block** blocks their IPs and accounts for the time you choose, each in the projects it was seen in, and resolves the findings afterwards (untick it to keep them open). It needs the permission to manage security actions.

An open finding whose IP or account was blocked without anyone acting (the automatic block of a rule on Block, an earlier block already in force, or the SDK's own refusal) shows as **Auto-handled** instead of Open: it leaves the default view, the open count and the Inbox, and the status filter shows it. It is open again when someone revokes the block or the activity goes on after the block expired. Findings of account takeover, sign-in after an attack and reused session tokens always stay open: the attacker already got in, and a block does not undo that. Alerts are still sent by default; to leave these findings out, switch on **Skip findings that were handled automatically** in the [alert rule](alerts.md).

The search box above the list finds text in the title and rule, the finding ID, an IP (also a part of it), and an exact user ID, email or email hash.

## AI agents

Pulseward recognises declared AI agents by their user agent, in three categories: **training** (crawlers collecting data for model training, for example GPTBot, ClaudeBot, CCBot), **assistant** (fetches an AI assistant makes because a user asked, for example ChatGPT-User, Claude-User, Perplexity-User) and **AI search** (crawlers feeding an AI search index, for example OAI-SearchBot, Claude-SearchBot, PerplexityBot). A recognised event carries the agent's name and category (`client.agent`, `client.agentCategory`); the events list shows an agent badge and filters by category (`agent=training|assistant|search|any`). Only agents that announce themselves are recognised: a faked user agent is not, though `adaptive_probing` and the other rules still see what such a client does.

The list is one file in the SDK package, [`agents.ts`](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/src/agents.ts); the server keeps a copy (`apps/server/modules/security/agents.go`) and a test fails when the two differ. User agents change, so the list ages: update both files together.

On the Policy page, **AI agents** sets an action per category (`blockAgents`/`monitorAgents`, Monitor by default). On Block the SDK answers guarded requests from those agents with `403` and reports the refusals as `access.blocked` with `attributes.reason` `agent:<category>` (once a minute per IP and category, with a `count`); on Monitor it only reports them as `access.would_block`. This needs SDK 0.5.0 or later (older SDKs ignore the field; the coverage panel says so) and applies only to the routes the adapter's `match` guards: unguarded paths, such as a public blog you want indexed, stay open. HTTP integrations without the SDK match the user agent themselves: copy the tokens of the categories you block from `agents.ts` and refresh them when the list changes (step 8 of the integration prompt).

## Countries and IP reputation

On the Policy page each project can catch guarded requests by country; the country lists share one action (`countriesAction`: Monitor reports, Block refuses). Use either **blocked countries** or **allowed countries** (only these may sign in or call the guarded routes), not both. Both need a country header your edge sets and the SDK's `country` option (for example `{ header: "cf-ipcountry" }` behind Cloudflare). With allowed countries, a request without a known country passes: a missing or misconfigured header would otherwise lock everyone out. `T1` is Tor in Cloudflare's header.

**IP reputation** is off by default. When a project turns it on, Pulseward downloads free public lists once a day and tags that project's events from listed IPs (the tag is stored with the event; the events list filters by it, and IP pages and Copy for AI show it):

| Category | Source | Terms |
| --- | --- | --- |
| `tor` | Tor Project exit list (`check.torproject.org/torbulkexitlist`) | public data |
| `spamhaus` | Spamhaus DROP for IPv4 and IPv6 (`www.spamhaus.org/drop/drop_v4.json`, `drop_v6.json`; EDROP is part of DROP since 2024) | free under the [DROP terms](https://www.spamhaus.org/drop/terms/) |
| `botnet` | abuse.ch Feodo Tracker botnet C2 IPs, recommended list (`feodotracker.abuse.ch/downloads/ipblocklist_recommended.txt`) | CC0 |
| `datacenter` | the event's network (ASN) is one of a short built-in list of hosting and cloud providers (AWS, Google Cloud, Azure, Oracle, DigitalOcean, Hetzner, OVH, Linode, Vultr, Scaleway, Contabo, Alibaba, Tencent, Leaseweb, M247) | tag only |

Per category `tor`, `spamhaus` and `botnet` have an action (Monitor by default while reputation is on): the policy carries their ranges (`blockReputation`, `monitorReputation`; at most 20000 in all, IPv6 at most /64), and on Block the SDK refuses guarded requests from them with `403` (on Monitor it reports `access.would_block`), reported as `access.blocked` with `attributes.reason` `reputation:<category>` (once a minute per IP and category, with a `count`). `datacenter` cannot be blocked: the SDK sees addresses, not networks. When the categories together exceed 20000 ranges, they are filled in the order `tor`, `botnet`, `spamhaus`. Downloads happen only while at least one project on the instance has reputation on, at most once an hour per list (a failed download waits an hour, a successful one a day, also with several instances); the Policy page shows each list's size, age and last error, and for Spamhaus DROP the credit with the list's own copyright text and date.

**Spamhaus DROP terms, for operators.** Your Pulseward installation downloads DROP itself, so you, the operator, are the DROP user and its [terms](https://www.spamhaus.org/drop/terms/) apply to you: free use, including commercial use, with credit (shown on the Policy page), no redistribution of the data, no warranty, and the Spamhaus name must not appear in marketing or promotional material. If you offer Pulseward as a hosted service to third parties, get a licence from Spamhaus Technology before you or your customers turn on the `spamhaus` category. The Tor exit list and abuse.ch's Feodo Tracker (CC0) need no credit.

## Privacy

Emails are hashed (SHA-256 of the trimmed, lowercased address) before anything leaves the process, and query strings are cut from routes. Never put passwords, tokens, cookies or request bodies into `attributes`.

## Without the SDK (PHP, Python, Go, ...)

Send the same events over HTTP with the Security ingest key (`Authorization: Bearer <key>`):

- `POST https://pulseward.example.com/ingest/security/v1/events` with `{"events": [...]}` (at most 500 events, 1 MB). Each event: `id` (UUID), `type` (for example `auth.login.failed`), `timestamp` (RFC 3339) and optional `actor`, `ip`, `route`, `status`, ...
- `GET https://pulseward.example.com/ingest/security/v1/policy` (with ETag): apply the allow list, block list, blocked or allowed countries, blocked reputation ranges and `blockAgents` (refuse a user agent that contains a token of a listed category from [`agents.ts`](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/src/agents.ts)) in a middleware.

Detection then runs in Pulseward. The Connect page has PHP and curl snippets.
