# @pulseward/security

The Pulseward security SDK. It records security events in your app (sign-ins, failed codes, permission denials, admin actions, ...), detects attacks **locally in real time** (brute force, credential stuffing, account enumeration, probing, vulnerability scanners, sign-up and reset floods, authorization probing, record harvesting, request hammering) and blocks them in your process, and reports everything to the Pulseward platform, which correlates across apps, raises findings, alerts and distributes policies (block lists, thresholds, mode) back to the SDK.

- Zero runtime dependencies, ESM, tree-shakeable. Node.js 20+, Next.js Node and Edge runtimes, Bun, Deno and Workers (through Hono).
- Never throws into your app. A platform outage never blocks traffic and never disables local protection.
- Works without the platform (local-only mode with a log or webhook sink).
- Framework adapters are subpath exports: `@pulseward/security/next` (Next.js App Router), `/express` (Express and Connect-style middleware), `/fastify`, `/hono`. They import no framework code; other frameworks use `check()` and `track()` directly.
- Not on Node.js (PHP, Python, Go, ...)? Send the same events over HTTP and apply the policy yourself: see "Without the SDK" below. Browser apps (Angular, React, Vue) never hold the key; report from their backend.

## Install

```sh
pnpm add @pulseward/security
# or: npm install @pulseward/security
# or: yarn add @pulseward/security
```

## Configure

Create a **Security ingest key** in Pulseward (project settings → API keys, product Security, or the Security → Connect page) and set:

```sh
PULSEWARD_SECURITY_ENDPOINT=https://pulseward.example.com/ingest/security
PULSEWARD_SECURITY_KEY=<security ingest key>
```

Without both, the SDK runs local-only: detection and blocking work, events go only to your `sink`.

## Next.js (App Router)

One client per process, in `src/lib/security.ts`. Keep it on `globalThis`: Next.js may load the proxy and route handler bundles as separate module instances, and the detection windows must be shared.

```ts
// src/lib/security.ts
import "server-only";
import { createSecurity, type Security } from "@pulseward/security";

const g = globalThis as { __pulsewardSecurity?: Security };
export const security = (g.__pulsewardSecurity ??= createSecurity({
  endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
  key: process.env.PULSEWARD_SECURITY_KEY,
  service: "member-portal",
  environment: process.env.NODE_ENV,
  mode: "monitor", // until the platform policy (an action per rule) arrives; "enforce" blocks on local detections
  clientIp: { trustedProxies: 1 }, // see "Client IP": match your deployment
  country: { header: "cf-ipcountry" }, // optional, only behind an edge that sets it (Vercel: x-vercel-ip-country)
}));
```

### Client IP

`X-Forwarded-For`, `X-Real-IP` and `CF-Connecting-IP` are request headers: any client can send them. A wrong source lets an attacker rotate fake IPs past the per-IP rules, or get someone else's IP blocked. So the SDK reads no header unless you say which one your infrastructure sets:

| Deployment | `clientIp` |
|---|---|
| Vercel, Railway, Render, Fly (one platform proxy appends to X-Forwarded-For) | `{ trustedProxies: 1 }` |
| nginx / Caddy / a load balancer you run, appending `$remote_addr` | `{ trustedProxies: 1 }` (one per proxy in the chain) |
| Cloudflare in front of a platform proxy | `{ header: "cf-connecting-ip" }` (only if the origin accepts traffic from Cloudflare only) |
| Something else | a function `(headers) => string \| undefined` |

`trustedProxies: n` takes the n-th entry from the right of `X-Forwarded-For`: entries further left were written by the client. Unset, only `request.ip` is used where the runtime provides it, and the adapter warns once that per-IP rules are off. Use the same resolver for `ip` in events (`clientIp(await headers(), security.clientIp)` in server actions). If you pass an IP you took from a header you do not control, add `ipTrusted: false` to `check()`: the allowlist is then not applied to it.

### proxy.ts / middleware.ts

```ts
import { securityProxy } from "@pulseward/security/next";
import { security } from "@/lib/security";

const guard = securityProxy(security, {
  match: (p) => !p.startsWith("/api/health"), // every page and API route, health checks excluded; also tried on the decoded and lowercase path
  // The signed-in user with their session's creation time (Better Auth: auth.api.getSession).
  user: async (request) => {
    const s = await getSession(request);
    return s && { userId: s.user.id, email: s.user.email, sessionCreatedAt: s.session.createdAt };
  },
  // A blocked account, or "Require new sign-in" in Pulseward: end the session(s), back to sign-in.
  signOut: async (request, user) => {
    await revokeAllSessions(user.userId);
    const res = NextResponse.redirect(new URL("/sign-in", request.url));
    res.cookies.delete("session"); // your session cookie(s)
    return res;
  },
});

export async function proxy(request: NextRequest) {
  const denied = await guard(request); // signOut's answer, 403 (block list) or 429 (rule), else undefined
  if (denied) return denied;
  // ... your existing logic
}
```

### Signed-in users: blocks and "Require new sign-in"

An account action in Pulseward reaches a signed-in user only where the guard knows the user. Give every guard (`securityProxy`, `withSecurity`, the Express/Fastify/Hono middleware) a `user` callback returning `{ userId, email?, sessionCreatedAt }` and a `signOut` callback:

- **Block account**: every guarded request of the user calls `signOut` (revoke the sessions, answer with the sign-in page or 401); sign-in attempts with the account's email are refused (`check`/`guard` with `email` at sign-in). Without `signOut`, guarded requests get 403.
- **Require new sign-in**: sessions created before the action call `signOut` once; the next sign-in is a newer session and passes. Needs `sessionCreatedAt`.

Pulseward maps user IDs and email hashes it saw together (e.g. a sign-in event with both) onto each other, so a block by email reaches the session and a block by user ID refuses the sign-in.

`middleware.ts` before Next 16 runs on the Edge runtime: a separate isolate whose windows are not shared with route handlers. Prefer guarding in route handlers there, or set `export const config = { runtime: "nodejs" }` where supported.

### Route handlers

```ts
import { guard, requestInfo, withSecurity } from "@pulseward/security/next";
import { security } from "@/lib/security";

export async function POST(request: Request) {
  const { email, password } = await request.json();
  const d = await guard(security, request, { email, rules: ["brute_force_ip", "brute_force_account", "credential_stuffing", "enumeration"] });
  if (d.response) return d.response;
  const user = await verify(email, password);
  if (!user) {
    // "unknown_user" when no account has this email: counts toward enumeration (answer the user the same way)
    void security.loginFailed({ email, reason: exists ? "bad_password" : "unknown_user", ...requestInfo(request) });
    return Response.json({ error: "Invalid credentials" }, { status: 401 });
  }
  void security.loginSucceeded({ userId: user.id, email, authMethod: "password", ...requestInfo(request) });
  // ...
}

// Or wrap a whole handler: guard first, 401/403/429 answers reported as events.
export const GET = withSecurity(security, async (request) => Response.json(await list()), {
  user: async () => { const s = await getSession(); return s && { userId: s.user.id, sessionCreatedAt: s.session.createdAt }; },
  signOut: async (request, user) => { await revokeAllSessions(user.userId); return Response.json({ error: "Signed out" }, { status: 401 }); },
});

// Sign-up and reset/magic-link endpoints check their flood rules explicitly (they block nothing else):
const r = await security.check({ ip, email, rules: ["reset_flood"] }); // sign-up: { ip, rules: ["signup_flood"] }
if (!r.allowed) return sameAnswerAsUsual(); // skip the mail, answer as if it was sent
void security.passwordResetRequested({ email, ip, ...(!exists && { reason: "unknown_user" }) });
```

### Server actions

```ts
"use server";
import { headers } from "next/headers";
import { clientIp } from "@pulseward/security/next";
import { security } from "@/lib/security";

export async function deleteMember(id: string) {
  const h = await headers();
  const user = await currentUser();
  if (!can(user, "members.delete")) {
    void security.accessDenied({ userId: user.id, ip: clientIp(h, security.clientIp), route: "action:deleteMember", permission: "members.delete" });
    return { ok: false, error: "Forbidden" };
  }
  // ...
  void security.adminAction({ userId: user.id, ip: clientIp(h, security.clientIp), action: "member.delete", target: id, severity: "medium" });
}
```

### Better Auth

```ts
import { createAuthMiddleware } from "better-auth/api";
import { clientIp } from "@pulseward/security/next";

betterAuth({
  hooks: {
    after: createAuthMiddleware(async (ctx) => {
      const ip = ctx.headers ? clientIp(ctx.headers, security.clientIp) : undefined;
      const returned = ctx.context.returned;
      const failed = returned instanceof Error || (returned as { status?: number })?.status >= 400;
      if (ctx.path === "/sign-in/email") {
        if (failed) void security.loginFailed({ email: ctx.body?.email, ip, reason: "bad_credentials" });
      }
      if (ctx.path === "/two-factor/verify-totp" && failed) void security.twoFactorFailed({ userId: ctx.context.session?.user.id, ip });
    }),
  },
  databaseHooks: {
    session: { create: { after: async (s, ctx) => void security.loginSucceeded({ userId: s.userId, ip: s.ipAddress ?? undefined, userAgent: s.userAgent }) } },
  },
});
```

### NextAuth (v4)

```ts
export const authOptions: NextAuthOptions = {
  callbacks: {
    async signIn({ user }) {
      const allowed = await isMember(user.email);
      if (!allowed) void security.loginFailed({ email: user.email ?? undefined, reason: "not_a_member" });
      return allowed;
    },
  },
  events: {
    signIn: ({ user, account }) => void security.loginSucceeded({ userId: user.id, email: user.email ?? undefined, authMethod: account?.provider }),
    signOut: ({ token }) => void security.logout({ userId: token?.sub }),
  },
};
```

### Flushing

Events are sent in batches every 2 s (or at 100 events). On a long-running server (`next start`, Docker, Railway) nothing else is needed. On serverless (Vercel) flush before the function freezes: `after(() => security.flush())` (from `next/server`) in route handlers and server actions. `security.shutdown()` flushes and stops timers. Every request to the platform times out after `timeoutMs` (default 10 s), so a stuck platform never keeps `flush()` waiting; the batch stays queued for the next attempt.

## Express (and Connect)

Create the client once (as in `src/lib/security.ts` above, without `server-only` and `globalThis`), then:

```ts
import { deny, guard, requestFields, securityMiddleware } from "@pulseward/security/express";

// Every path: scanner paths reported and blocked; matching paths guarded (403/429), their 401/403/429 answers reported.
app.use(securityMiddleware(security, {
  match: (p) => p.startsWith("/api/"),
  user: (req: Request) => req.user && { userId: req.user.id, email: req.user.email, sessionCreatedAt: req.session.createdAt }, // after your session middleware
  signOut: async (req, res: Response, user) => { await revokeAllSessions(user.userId); res.redirect("/sign-in"); }, // blocked account, "Require new sign-in"
}));

app.post("/api/login", async (req, res) => {
  const { email, password } = req.body;
  const d = await guard(security, req, { email, rules: ["brute_force_ip", "brute_force_account", "credential_stuffing", "enumeration"] });
  if (!d.allowed) return deny(res, d);
  const user = await verify(email, password);
  if (!user) {
    void security.loginFailed({ ...requestFields(security, req), email, reason: exists ? "bad_password" : "unknown_user" });
    return res.status(401).json({ error: "Invalid credentials" });
  }
  void security.loginSucceeded({ ...requestFields(security, req), userId: user.id, email, authMethod: "password" });
  // ...
});
```

Client IP: the `clientIp` source when configured, else `req.ip`. `req.ip` follows Express's `trust proxy` setting and is the socket address by default: behind a proxy set `clientIp` (or `trust proxy`), or every request shares the proxy's IP and one hammering block hits everyone. On a plain Node.js server (Connect) the socket address is used.

## Fastify

```ts
import { deny, guard, requestFields, securityPlugin } from "@pulseward/security/fastify";

await app.register(securityPlugin(security, {
  match: (p) => p.startsWith("/api/"),
  user: (req: FastifyRequest) => req.user && { userId: req.user.id, email: req.user.email, sessionCreatedAt: req.session.createdAt },
  signOut: async (req, reply, user) => { await revokeAllSessions(user.userId); return reply.code(401).send({ error: "Signed out" }); },
}));

app.post("/api/login", async (request, reply) => {
  const d = await guard(security, request, { email: request.body.email, rules: ["brute_force_ip", "brute_force_account", "credential_stuffing", "enumeration"] });
  if (!d.allowed) return deny(reply, d);
  // ... security.loginFailed({ ...requestFields(security, request), email, reason }) / loginSucceeded(...)
});
```

The plugin adds an `onRequest` hook (scanners, guard) and an `onResponse` hook (401/403/429 answers) to every route; `securityHooks(security, opts)` returns them for one scope. Client IP: the `clientIp` source, else `request.ip` (Fastify's `trustProxy` option; the socket address by default, so the same caveat as Express applies).

## Hono (Node.js, Bun, Deno, Cloudflare Workers)

```ts
import { guard, requestFields, securityMiddleware } from "@pulseward/security/hono";

app.use(securityMiddleware(security, {
  match: (p) => p.startsWith("/api/"),
  user: (c: Context) => { const u = c.get("user"); return u && { userId: u.id, email: u.email, sessionCreatedAt: u.sessionCreatedAt }; },
  signOut: async (c, user) => { await revokeAllSessions(user.userId); return c.json({ error: "Signed out" }, 401); },
}));

app.post("/api/login", async (c) => {
  const { email } = await c.req.json();
  const d = await guard(security, c, { email, rules: ["brute_force_ip", "brute_force_account", "credential_stuffing", "enumeration"] });
  if (d.response) return d.response;
  // ... security.loginFailed({ ...requestFields(security, c), email, reason }) / loginSucceeded(...)
});
```

Client IP: the `clientIp` source (Workers behind Cloudflare: `{ header: "cf-connecting-ip" }`), else the `remoteIp` option, e.g. `remoteIp: (c) => getConnInfo(c).remote.address` with Hono's `getConnInfo` for your runtime; else none (warned once). On Workers an isolate's detection windows are per isolate; flush with `c.executionCtx.waitUntil(security.flush())`.

## Privacy

- `email` is hashed (SHA-256 of the trimmed, lowercased address) before anything leaves the process; the hash is unkeyed so the same account correlates across your apps.
- `route` is cut at `?`: query strings never leave the process.
- Never put passwords, tokens, codes, cookies, request bodies or raw emails into `attributes`. Attributes above 8 KB are replaced by `{ truncated: true }`.
- The IP comes only from the source you configure (see Client IP); headers are never trusted by default.
- Every request to Pulseward carries `X-Pulseward-SDK: @pulseward/security/<version>` (also exported as `VERSION`), so the dashboard can tell when an update brings features your app misses. It names only the SDK and its version, nothing about your app.

## Detection and policy

| Rule | Counts | Default |
|---|---|---|
| `brute_force_ip` | failed auth events per IP | 20 in 10 min, block 1 h |
| `brute_force_account` | failed auth events per account (email hash, else user id) | 10 in 10 min, block 15 min |
| `authz_probe` | `access.denied` / `api.scope.denied` per user id | 30 in 10 min, block 1 h |
| `harvest` | distinct records a user was shown (`recordAccess`) | notice at 600, block at 1000 per 24 h |
| `hammering` | guarded requests per IP (`guard`, `check({ request: true })`) | 300 per min, block 5 min |
| `credential_stuffing` | distinct accounts with failed auth per IP | 5 in 10 min, block 1 h |
| `probing` | denials, 401s, `input.rejected`, `access.not_found` per IP (not embedded cross-site loads, `embedded: true`) | 30 in 10 min, block 15 min |
| `adaptive_probing` | distinct routes with failing requests per IP (the events of `probing`, plus `access.scanner`; embedded cross-site loads (`embedded: true` from `requestFields`/`requestInfo`, so spread them into `notFound`), repeats of one route, events without a route, events with a user (`authz_probe` covers them) and the adapters' automatic 401/403 reports do not count; report a 401 or 404 yourself with `track` to count it): the breadth of an automated or AI-driven recon. A crawler following many broken links, or an SPA reporting every unknown route, can trip it: raise the limit or disable it | 15 distinct routes in 2 min, block 1 h |
| `scanner` | requests for scanner paths per IP (`/.env`, `/.git/`, `/wp-login.php`, ...; `securityProxy` and the Express, Fastify and Hono middleware report them as `access.scanner` on every path; cross-site subresource loads (`Sec-Fetch-Site: cross-site` with `Sec-Fetch-Mode: no-cors` or `cors`, e.g. an `<img>` another site embeds) are reported with `attributes.embedded: true` but counted neither by the local rule nor by the platform's scanner rule, so another site cannot get its visitors blocked or flagged) | 3 in 10 min, block 1 h |
| `enumeration` | auth events with `reason: "unknown_user"` per IP | 10 in 10 min, block 1 h |
| `compromise_after_attack` | platform only (the SDK does not evaluate it): a successful sign-in from an IP with an open `brute_force_ip`, `credential_stuffing` or `multi_app` finding | 1 in 1 h, critical, platform blocks the IP |
| `signup_flood` | `auth.signup` per IP; blocks only where `rules` names it | 10 per h, block 1 h |
| `reset_flood` | reset and magic link requests per account and per IP; blocks only where `rules` names it | 5 per h, block 1 h |

"Failed auth" is any `auth.*` event or `api.key.invalid` with outcome `failed` (types ending in `.failed` or `.invalid`, or an explicit outcome). Each tripped rule is reported as a `detection.<rule>` event (severity `high` when it blocks, else `medium`; a rule's `severity` set in the dashboard's policy replaces it for blocking detections, while alert-only and opt-in detections stay at most `medium`, so the platform never auto-blocks on them); the platform turns those into findings. The platform adds rules over all apps of the organization: distributed attacks, impossible travel, new countries, account takeover (a password, email, 2FA or passkey change after a sign-in from a new IP and country), reused session tokens (`tokenReused`), bulk exports, forged webhooks, attacks across apps, bot traffic (by the `userAgent` of events: pass it).

**Lockout protection**: `loginSucceeded` with an `ip` makes that IP known to the account (user id and email hash, 30 days, 5 IPs per account, in process memory). Blocks of `brute_force_account`, and automatic account blocks from the platform marked `exceptKnownIps`, do not apply to known IPs: a stranger who fails sign-ins on purpose cannot lock the owner out. On serverless the memory is per instance, so a cold instance does not know the IP yet.

Every rule and list has its own action, set per project in the dashboard's Policy page (rules: `action` `off|monitor|block`; country lists: `countriesAction`; reputation and AI agent categories: `blockReputation`/`monitorReputation`, `blockAgents`/`monitorAgents`). The `mode` option is only the action of rules without one: until the platform policy arrives, and in local-only mode (`"enforce"` = block).

- **monitor** (the default for everything): nothing blocks except the platform's block list. Tripped rules and requests a list on monitor would refuse get `{ allowed: true, wouldBlock: true }` (with `reason`, and `rule` or `category`) and are reported as an `access.would_block` event (attributes `rule`, `reason` (`rule`, `country`, `reputation:<category>`, `agent:<category>`), `subjectKind`, `count`; per rule or reason and subject the first at once, the repeats of the following minute as one event with their `count`, the rest at `shutdown()`), so the dashboard can show what would have been blocked.
- **block**: tripped rules block for `blockSeconds` (a rule on block wins over one on monitor for the same subject), and the lists on block refuse guarded requests. Every refused request is reported as `access.blocked` (per reason and subject the first at once, the repeats of the following minute as one event with their `count`): `attributes.reason` `blocklist` with `action` (the ID of the dashboard's block, needs SDK 0.6.0, so the dashboard shows how many requests each block refused), `rule` with `rule`, `country`, `reputation:<category>`, `agent:<category>` or `test`. The lists on block: blocked or allowed countries (with a `country` source), IP reputation categories and AI agent categories. With `allowCountries`, a request without a known country passes (a missing header would otherwise refuse everyone). An IP in a blocked reputation range (`blockReputation`: Tor exit nodes, botnet C2s, Spamhaus DROP; IPv6 by its /64) gets `{ allowed: false, reason: "reputation", category }` and the SDK reports it as `access.blocked` with `attributes.reason` `reputation:<category>` (aggregated the same way per IP and category). `blockAgents` (declared AI agent categories `training`, `assistant`, `search`; needs SDK 0.5.0) refuses guarded requests whose `userAgent` matches one of the categories: `{ allowed: false, reason: "agent", category }`, reported as `access.blocked` with `attributes.reason` `agent:<category>` (aggregated per IP and category). Unguarded paths are never refused. The recognised agents are listed in `src/agents.ts` (pass `userAgent` to `check`; the adapters do). 0.5.0 needs the per-setting policy format; older SDKs read the old global `mode`.
- Block list entries from the platform (manual blocks by an admin) always block; the allow list wins over everything.
- The policy (`GET {endpoint}/v1/policy`, ETag) is polled every `refreshSeconds` (default 60). Fallback: last known policy, then the built-in defaults.

## API

```ts
createSecurity(options?: SecurityOptions): Security

type SecurityOptions = {
  endpoint?: string; key?: string; service?: string; environment?: string;
  mode?: "monitor" | "enforce";
  rules?: Partial<Record<LocalRule, Partial<RuleConfig>>>;   // { action, limit, windowSeconds, blockSeconds, enabled }
  sink?: (events: WireEvent[]) => void | Promise<void>;       // consoleSink, webhookSink(url, headers?)
  clientIp?: { trustedProxies } | { header } | (headers) => string;   // see Client IP
  country?: { header: "cf-ipcountry" | "x-vercel-ip-country" | ... } | (headers) => string;
  onDetection?: (d: Detection) => void;
  policySync?: boolean; logger?: { warn(msg, meta?) }; fetch?: typeof fetch;
  timeoutMs?: number;   // per request to the platform, default 10000; a timed-out batch stays queued and is retried
  batchSize?: number; flushIntervalMs?: number; maxQueue?: number;   // 100, 2000, 1000
}

// Every event method returns Promise<void> that never rejects (fire and forget with `void`).
type Fields = { userId?, email?, ip?, userAgent?, country?, route?, method?, status?, outcome?, severity?, embedded?, attributes? }
// country: ISO 3166-1 alpha-2 from a header your edge sets (cf-ipcountry, "T1" = Tor; x-vercel-ip-country); wins over Pulseward's GeoIP
security.track(type: EventType, fields?: Fields)
security.loginSucceeded(f & { authMethod? })    // auth.login.succeeded  (e.g. "password", "magic_link", "google")
security.loginFailed(f & { reason? })           // auth.login.failed
security.logout(f) / signup(f)                  // auth.logout / auth.signup
security.passwordResetRequested(f & { reason? }) / passwordResetSucceeded(f) / passwordResetFailed(f & { reason? }) / passwordChanged(f)
security.magicLinkRequested(f & { reason? }) / otpFailed(f & { reason? }) / captchaFailed(f & { reason? })
security.tokenInvalid(f & { reason? })          // auth.token.invalid (outcome failed)
security.tokenReused(f & { reason? })           // auth.token.reused (high): a rotated token presented again
security.emailChanged(f) / passkeyAdded(f) / passkeyRemoved(f) / sessionRefreshFailed(f & { reason? })
security.twoFactorSucceeded(f) / twoFactorFailed(f & { reason? }) / twoFactorEnabled(f) / twoFactorDisabled(f) / twoFactorLocked(f)
security.sessionRevoked(f & { reason? })
security.accessDenied(f & { permission? })      // access.denied, status 403; not for answers an adapter already reports (see reportDenied)
security.unauthenticated(f)                     // access.unauthenticated, status 401
security.notFound(f)                            // access.not_found, status 404: unknown routes only
security.rateLimited(f & { limiter? })          // rate.limited, status 429
security.inputRejected(f & { reason? })         // input.rejected
security.adminAction(f & { action, target? })   // admin.action
security.apiAbuse(f & { reason? })              // api.abuse
security.apiKeyInvalid(f & { prefix? }) / apiKeyRevoked(f & { prefix? }) / scopeDenied(f & { scope? })
security.webhookSignatureInvalid(f & { source?, reason? }) / redirectRejected(f & { host? })
security.dataExport(f & { kind?, rows? })       // data.export
security.recordAccess(userId, keys: string[], { alertOnly?, ip?, route? })
security.check({ ip?, ipTrusted?, country?, userId?, email?, account?, sessionCreatedAt?, route?, method?, userAgent?, rules?, request? }): Promise<Decision>
security.clear({ ip?, account? })               // lift local blocks of a subject (in this process; "Lift local blocks" in the dashboard reaches every instance via the policy)
security.refreshPolicy(); security.policy; security.stats()
security.flush(); security.shutdown()

type Decision = { allowed: boolean; reason?: "blocklist" | "rule" | "country" | "reputation" | "agent"; category?: string; rule?: string; retryAfterSeconds?: number; wouldBlock?: boolean; signOut?: boolean }

// @pulseward/security/next
clientIp(requestOrHeaders, source?: { trustedProxies } | { header } | (headers) => string): string | undefined
clientCountry(requestOrHeaders, source?): string | undefined
requestInfo(request, ipSource?, countrySource?): { ip, userAgent, route, method, country?, embedded? }
guard(security, request, { userId?, email?, account?, sessionCreatedAt?, rules?, ip? }): Promise<Decision & { response?: Response }>
withSecurity(security, handler, { rules?, reportDenied?, user?, signOut?(request, user) })
securityProxy(security, { match?, rules?, scanners?, user?, signOut?(request, user) }): (request) => Promise<Response | undefined>   // scanner paths reported on every path
isScannerPath(pathname): boolean               // from the main entry, for other frameworks
denied(decision): Response

// @pulseward/security/express (R, S: your request/response types)
securityMiddleware(security, { match?, rules?, scanners?, reportDenied?, user?(req), signOut?(req, res, user) }): (req, res, next) => void
guard(security, req, { userId?, email?, account?, rules?, ip? }): Promise<Decision>
deny(res, decision)                             // 403 or 429 with Retry-After
requestFields(security, req): { ip?, userAgent?, route, method, country?, embedded? }

// @pulseward/security/fastify
securityPlugin(security, opts)                  // app.register(...): onRequest + onResponse on every route
securityHooks(security, opts): { onRequest, onResponse }
guard(security, request, opts?): Promise<Decision>; deny(reply, decision); requestFields(security, request)

// @pulseward/security/hono
securityMiddleware(security, { match?, rules?, scanners?, reportDenied?, user?(c), remoteIp?(c), signOut?(c, user) }): MiddlewareHandler
guard(security, c, { ...GuardOptions, remoteIp? }): Promise<Decision & { response?: Response }>
requestFields(security, c, { remoteIp? }); denied(decision): Response
```

Event types the platform understands: `auth.login.succeeded|failed`, `auth.logout`, `auth.signup`, `auth.magic_link.requested`, `auth.otp.failed`, `auth.captcha.failed`, `auth.token.invalid`, `auth.password_reset.requested|succeeded|failed`, `auth.password.changed`, `auth.2fa.succeeded|failed|enabled|disabled|locked`, `auth.passkey.added|removed`, `auth.session.created|revoked|refresh_failed`, `auth.token.reused`, `auth.email.changed`, `access.denied`, `access.unauthenticated`, `access.not_found`, `access.scanner`, `access.blocked`, `rate.limited`, `input.rejected`, `admin.action`, `api.abuse`, `api.key.invalid|revoked`, `api.scope.denied`, `webhook.signature_invalid`, `redirect.rejected`, `data.export`, and `custom.<name>` for your own.

## Without the SDK (PHP, Python, Go, ...)

The SDK is a convenience, not a requirement: the wire format is two endpoints with a Security ingest key (`Authorization: Bearer <key>`).

- `POST {endpoint}/v1/events` with `{"events": [...]}` (at most 500 events, 1 MB): each event `{id (UUID), type, timestamp (RFC 3339), outcome?, severity?, actor?: {id?, emailHash?}, ip?, userAgent?, country?, route?, method?, status?, service?, environment?, attributes?}`. `emailHash` is the hex SHA-256 of the trimmed, lowercased email. Answer `{accepted, duplicates, rejected: [{index, error}]}`; resending an id is harmless; retry on network errors, 429 and 5xx. Send after the response, never in the request path.
- `GET {endpoint}/v1/policy` (ETag, poll every `refreshSeconds`): apply `allowlist` (wins), `blocklist` (ip, cidr, account; account entries with `exceptKnownIps` spare IPs the account signed in from; report refusals as `access.blocked` with reason `blocklist` and `action` = the entry's `id`, at most once a minute per entry and IP), `blockReputation` (IP ranges per category: refuse, report as `access.blocked` with reason `reputation:<category>`; `monitorReputation`: only report as `access.would_block`), `blockAgents` (AI agent categories `training|assistant|search`: refuse with `403` when the request's user agent contains a token of a listed category from [`src/agents.ts`](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/src/agents.ts), only on guarded routes; report as `access.blocked` with reason `agent:<category>`, at most once a minute per IP), `monitorAgents` (only report), `blockCountries`, `allowCountries` (when not empty, only these countries; a request without a country passes) with `countriesAction` (`block` refuses, `monitor` reports) and `stepUp` ("Require new sign-in": end the account's sessions created before the entry's `since`) in a middleware; an `account` block also ends the account's sessions. Detection runs in Pulseward on the events; for rules on block its blocks arrive through the blocklist.
- Report unknown routes from the not-found handler as `access.not_found` with their `route`: Pulseward recognises scanner paths and probing from them.
- Self-test: refuse a request whose `X-Pulseward-Test` header equals the policy's `testToken` with `403` and `X-Pulseward-Test: blocked`, reported as `access.blocked` with reason `test`; send `X-Pulseward-Guarded: <requests checked since the last fetch>` with each policy fetch. Pulseward's coverage panel then shows that blocks reach the app.

Step 8 of `INTEGRATION_PROMPT.md` has the details, and the Security → Connect page has PHP and curl snippets.

## AI integration

`INTEGRATION_PROMPT.md` (also on the Security → Connect page of the dashboard) is a prompt for an AI coding assistant working in your app: it finds the auth flows, API routes, admin actions and existing abuse code, wires the SDK in (or, outside Node.js, the HTTP integration) and reports what it changed.
