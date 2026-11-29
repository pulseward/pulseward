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

- **monitor** (the default): rules never block; `check` answers `{ allowed: true, wouldBlock: true }`.
- **enforce**: tripped rules block for their block time.

Manual blocks from the dashboard and blocked countries apply in both modes; the allow list wins over everything. Switch the mode centrally in Pulseward once the data looks right.

## Detection rules

The SDK evaluates `brute_force_ip`, `brute_force_account`, `credential_stuffing`, `enumeration`, `probing`, `scanner`, `hammering`, `authz_probe`, `harvest`, `signup_flood` and `reset_flood` locally. Pulseward adds rules across all apps of the organization, among them distributed attacks, impossible travel, new countries, account takeover and attacks across apps. Defaults and thresholds are in the [SDK README](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/README.md#detection-and-policy).

## Privacy

Emails are hashed (SHA-256 of the trimmed, lowercased address) before anything leaves the process, and query strings are cut from routes. Never put passwords, tokens, cookies or request bodies into `attributes`.

## Without the SDK (PHP, Python, Go, ...)

Send the same events over HTTP with the Security ingest key (`Authorization: Bearer <key>`):

- `POST https://pulseward.example.com/ingest/security/v1/events` with `{"events": [...]}` (at most 500 events, 1 MB). Each event: `id` (UUID), `type` (for example `auth.login.failed`), `timestamp` (RFC 3339) and optional `actor`, `ip`, `route`, `status`, ...
- `GET https://pulseward.example.com/ingest/security/v1/policy` (with ETag): apply the allow list, block list and blocked countries in a middleware.

Detection then runs in Pulseward. The Connect page has PHP and curl snippets.
