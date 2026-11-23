# @a31labs/pulseward-security

The Pulseward security SDK. It records security events in your app (sign-ins, failed codes, permission denials, admin actions, ...), detects attacks **locally in real time** (brute force, authorization probing, record harvesting, request hammering) and blocks them in your process, and reports everything to the Pulseward platform, which correlates across apps, raises findings, alerts and distributes policies (block lists, thresholds, mode) back to the SDK.

- Zero runtime dependencies, ESM, tree-shakeable. Node.js 20+, Next.js Node and Edge runtimes.
- Never throws into your app. A platform outage never blocks traffic and never disables local protection.
- Works without the platform (local-only mode with a log or webhook sink).
- Framework adapters are subpath exports: `@a31labs/pulseward-security/next` (Next.js App Router).

## Install

Until the package is published to npm:

- inside the Pulseward monorepo: `"@a31labs/pulseward-security": "workspace:*"` (run `pnpm --filter @a31labs/pulseward-security build` once),
- in another repo: `pnpm pack` in `packages/security-sdk` of the Pulseward repo, copy the tarball into your repo (e.g. `vendor/`) and `pnpm add ./vendor/a31labs-pulseward-security-0.1.0.tgz`.

Once published: `pnpm add @a31labs/pulseward-security`.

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
import { createSecurity, type Security } from "@a31labs/pulseward-security";

const g = globalThis as { __pulsewardSecurity?: Security };
export const security = (g.__pulsewardSecurity ??= createSecurity({
  endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
  key: process.env.PULSEWARD_SECURITY_KEY,
  service: "member-portal",
  environment: process.env.NODE_ENV,
  mode: "monitor", // until the platform policy says otherwise; "enforce" blocks on local detections
  clientIp: { trustedProxies: 1 }, // see "Client IP": match your deployment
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
import { securityProxy } from "@a31labs/pulseward-security/next";
import { security } from "@/lib/security";

const guardApi = securityProxy(security, { match: (p) => p.startsWith("/api/") });

export async function proxy(request: NextRequest) {
  const denied = await guardApi(request); // 403 (block list) or 429 (rule), else undefined
  if (denied) return denied;
  // ... your existing logic
}
```

`middleware.ts` before Next 16 runs on the Edge runtime: a separate isolate whose windows are not shared with route handlers. Prefer guarding in route handlers there, or set `export const config = { runtime: "nodejs" }` where supported.

### Route handlers

```ts
import { guard, requestInfo, withSecurity } from "@a31labs/pulseward-security/next";
import { security } from "@/lib/security";

export async function POST(request: Request) {
  const { email, password } = await request.json();
  const d = await guard(security, request, { email, rules: ["brute_force_ip", "brute_force_account"] });
  if (d.response) return d.response;
  const user = await verify(email, password);
  if (!user) {
    void security.loginFailed({ email, reason: "bad_password", ...requestInfo(request) });
    return Response.json({ error: "Invalid credentials" }, { status: 401 });
  }
  void security.loginSucceeded({ userId: user.id, email, authMethod: "password", ...requestInfo(request) });
  // ...
}

// Or wrap a whole handler: guard first, 401/403/429 answers reported as events.
export const GET = withSecurity(security, async (request) => Response.json(await list()), {
  user: async () => { const s = await getSession(); return s && { userId: s.user.id }; },
});
```

### Server actions

```ts
"use server";
import { headers } from "next/headers";
import { clientIp } from "@a31labs/pulseward-security/next";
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
import { clientIp } from "@a31labs/pulseward-security/next";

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

Events are sent in batches every 2 s (or at 100 events). On a long-running server (`next start`, Docker, Railway) nothing else is needed. On serverless (Vercel) flush before the function freezes: `after(() => security.flush())` (from `next/server`) in route handlers and server actions. `security.shutdown()` flushes and stops timers.

## Privacy

- `email` is hashed (SHA-256 of the trimmed, lowercased address) before anything leaves the process; the hash is unkeyed so the same account correlates across your apps.
- `route` is cut at `?`: query strings never leave the process.
- Never put passwords, tokens, codes, cookies, request bodies or raw emails into `attributes`. Attributes above 8 KB are replaced by `{ truncated: true }`.
- The IP comes only from the source you configure (see Client IP); headers are never trusted by default.

## Detection and policy

| Rule | Counts | Default |
|---|---|---|
| `brute_force_ip` | failed auth events per IP | 20 in 10 min, block 1 h |
| `brute_force_account` | failed auth events per account (email hash, else user id) | 10 in 10 min, block 15 min |
| `authz_probe` | `access.denied` / `api.scope.denied` per user id | 30 in 10 min, block 1 h |
| `harvest` | distinct records a user was shown (`recordAccess`) | notice at 600, block at 1000 per 24 h |
| `hammering` | guarded requests per IP (`guard`, `check({ request: true })`) | 300 per min, block 5 min |

"Failed auth" is any `auth.*` event with outcome `failed` (types ending in `.failed`) plus `api.key.invalid`. Each tripped rule is reported as a `detection.<rule>` event; the platform turns those into findings.

- **monitor** (default): rules never block; `check` answers `{ allowed: true, wouldBlock: true }`.
- **enforce**: tripped rules block for `blockSeconds`.
- Block list entries from the platform (manual blocks by an admin) block in both modes; the allow list wins over everything.
- The policy (`GET {endpoint}/v1/policy`, ETag) is polled every `refreshSeconds` (default 60). Fallback: last known policy, then the built-in defaults.

## API

```ts
createSecurity(options?: SecurityOptions): Security

type SecurityOptions = {
  endpoint?: string; key?: string; service?: string; environment?: string;
  mode?: "monitor" | "enforce";
  rules?: Partial<Record<LocalRule, Partial<RuleConfig>>>;   // { limit, windowSeconds, blockSeconds, enabled }
  sink?: (events: WireEvent[]) => void | Promise<void>;       // consoleSink, webhookSink(url, headers?)
  onDetection?: (d: Detection) => void;
  policySync?: boolean; logger?: { warn(msg, meta?) }; fetch?: typeof fetch;
  batchSize?: number; flushIntervalMs?: number; maxQueue?: number;   // 100, 2000, 1000
}

// Every event method returns Promise<void> that never rejects (fire and forget with `void`).
type Fields = { userId?, email?, ip?, userAgent?, country?, route?, method?, status?, outcome?, severity?, attributes? }
// country: ISO 3166-1 alpha-2 from a header your edge sets (cf-ipcountry, "T1" = Tor; x-vercel-ip-country); wins over Pulseward's GeoIP
security.track(type: EventType, fields?: Fields)
security.loginSucceeded(f & { authMethod? })    // auth.login.succeeded  (e.g. "password", "magic_link", "google")
security.loginFailed(f & { reason? })           // auth.login.failed
security.logout(f) / signup(f)                  // auth.logout / auth.signup
security.passwordResetRequested(f) / passwordResetSucceeded(f) / passwordResetFailed(f & { reason? }) / passwordChanged(f)
security.twoFactorSucceeded(f) / twoFactorFailed(f & { reason? }) / twoFactorEnabled(f) / twoFactorDisabled(f) / twoFactorLocked(f)
security.sessionRevoked(f & { reason? })
security.accessDenied(f & { permission? })      // access.denied, status 403
security.rateLimited(f & { limiter? })          // rate.limited, status 429
security.inputRejected(f & { reason? })         // input.rejected
security.adminAction(f & { action, target? })   // admin.action
security.apiAbuse(f & { reason? })              // api.abuse
security.recordAccess(userId, keys: string[], { alertOnly?, ip?, route? })
security.check({ ip?, ipTrusted?, userId?, email?, account?, route?, method?, userAgent?, rules?, request? }): Promise<Decision>
security.clear({ ip?, account? })               // lift local blocks of a subject (in this process; "Lift local blocks" in the dashboard reaches every instance via the policy)
security.refreshPolicy(); security.policy; security.mode; security.stats()
security.flush(); security.shutdown()

type Decision = { allowed: boolean; reason?: "blocklist" | "rule"; rule?: string; retryAfterSeconds?: number; wouldBlock?: boolean; stepUp?: boolean }

// @a31labs/pulseward-security/next
clientIp(requestOrHeaders, source?: { trustedProxies } | { header } | (headers) => string): string | undefined
requestInfo(request, source?): { ip, userAgent, route, method }
guard(security, request, { userId?, email?, account?, rules?, ip? }): Promise<Decision & { response?: Response }>
withSecurity(security, handler, { rules?, reportDenied?, user? })
securityProxy(security, { match?, rules? }): (request) => Promise<Response | undefined>
denied(decision): Response
```

Event types the platform understands: `auth.login.succeeded|failed`, `auth.logout`, `auth.signup`, `auth.magic_link.requested`, `auth.otp.failed`, `auth.captcha.failed`, `auth.token.invalid`, `auth.password_reset.requested|succeeded|failed`, `auth.password.changed`, `auth.2fa.succeeded|failed|enabled|disabled|locked`, `auth.passkey.added|removed`, `auth.session.created|revoked|refresh_failed`, `access.denied`, `access.unauthenticated`, `rate.limited`, `input.rejected`, `admin.action`, `api.abuse`, `api.key.invalid|revoked`, `api.scope.denied`, `webhook.signature_invalid`, `redirect.rejected`, `data.export`, and `custom.<name>` for your own.

## AI integration

`INTEGRATION_PROMPT.md` (also on the Security → Connect page of the dashboard) is a prompt for an AI coding assistant working in your Next.js app: it finds the auth flows, API routes, admin actions and existing abuse code, wires the SDK in and reports what it changed.
