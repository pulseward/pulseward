# Integrate the Pulseward security SDK into this Next.js app

You are working inside a Next.js application. Integrate `@pulseward/security` deeply: every security-relevant event of this app is reported to Pulseward, and requests are guarded by the SDK's local detection. Work in the steps below, in order. Do not skip the analysis. Make small, reviewable changes that match the code style of this repository. Never weaken an existing security check.

The SDK in one paragraph: `createSecurity()` returns a client with typed event methods (`security.loginFailed({ email, ip })`, ...) that queue events and send them in batches to `{{ENDPOINT}}` (never throwing, never blocking the request). It also runs local detection in the process (brute force per IP and per account, authorization probing, record harvesting, request hammering) and answers `security.check()` / `guard()` with allow or deny. In `monitor` mode (the default) it only reports; the Pulseward admin switches to `enforce` centrally once the data looks right. Manual blocks from the dashboard always apply. Its README is in `node_modules/@pulseward/security/README.md`: read it before you start.

**Pulseward MCP**: if your client has the Pulseward MCP tools connected (`list_projects`, `create_api_key`, `api_request`, ...), you can do the Pulseward side yourself instead of sending the user to the dashboard. Find the organization and project with `list_organizations` and `list_projects` (ask if it is unclear which one is this app's), then **ask the user** whether you should create the Security ingest key (`create_api_key`, product `security`), and do it only after they agree. Say what you created (key names and prefixes, never full secrets). Without the tools, the user does these steps in Pulseward; tell them where.

## 1. Analyse the project (read only)

Find and write down (you will need it for the report):

1. Next.js version, App Router or Pages Router, package manager, test runner, lint/typecheck/test commands.
2. `src/proxy.ts` (Next 16) or `middleware.ts`: what it does, its runtime (proxy.ts: Node.js; middleware.ts before 16: Edge unless configured).
3. The auth stack: Better Auth (`betterAuth({...})`, `hooks`, `databaseHooks`, plugins like twoFactor, passkey, emailOTP, magicLink, captcha), NextAuth/Auth.js (`callbacks.signIn`, `events`, `logger.error`), or custom (JWT, sessions table, magic links). Find every auth flow:
   - sign-in success and failure (password, magic link, email OTP, OAuth, passkey), sign-out, sign-up,
   - password reset request/completion, password change, email change,
   - 2FA / TOTP / backup codes: verify success and failure, lockouts, enable, disable; passkeys added/removed,
   - session creation, refresh failure, revocation (sign out everywhere, admin revoke, eviction),
   - captcha failures, invalid or expired link/invite/reset tokens, invalid access codes.
4. Authorization: where 401/403 are decided (route wrappers, `requireUser`/`requirePermission` helpers, server action wrappers, page guards, API key checks and scopes).
5. **An existing central security logger** (e.g. `logSecurity()`, `securityEvent()`, a `security-log.ts`, a `security-events.ts`) and existing abuse/rate-limit code (`abuse.ts`, `rate-limit.ts`, `security-rules.ts`). List every event type it emits.
6. **An existing audit log helper** (e.g. `recordAudit()`): the choke point of admin actions.
7. Webhook handlers with signature checks, redirect/return-URL validation, file upload validation, input validation helpers (zod at the action boundary).
8. Endpoints that list records of other people (member directories, CRM contacts, user lists, exports): candidates for harvest tracking.
9. How the client IP is derived today (a `getRequestIp()` helper, `cf-connecting-ip`, `x-forwarded-for`) and **the deployment in front of the app**: hosting platform (Vercel, Railway, Render, Fly, Docker behind nginx/Caddy/a load balancer), whether Cloudflare proxies it and whether the origin accepts traffic only from Cloudflare, and how many proxies append to `X-Forwarded-For`. Look at Dockerfiles, `railway.json`/`vercel.json`/`fly.toml`, nginx configs, docs and env files. If you cannot determine it, ask the user; do not guess. These headers are written by the client unless a proxy overwrites or appends them, and a wrong choice lets attackers dodge per-IP rules or get other people blocked.

## 2. Install and configure

1. Install the package: `pnpm add @pulseward/security` (or the repo's package manager). If it is not on the registry, stop and ask the user for the tarball or workspace path; do not vendor the source.
2. Environment variables, added to `.env.example` (with a comment) and to the env validation schema if the app has one (both optional: without them the SDK runs local-only):
   ```sh
   # Pulseward security SDK. Ingest endpoint and the project's Security ingest key (Pulseward → Security → Connect).
   PULSEWARD_SECURITY_ENDPOINT={{ENDPOINT}}
   PULSEWARD_SECURITY_KEY=
   ```
3. Create one singleton, `src/lib/security.ts` (keep it on `globalThis`: the proxy and route bundles can be separate module instances in one process, and detection windows must be shared):
   ```ts
   import "server-only"; // if the app uses the server-only package
   import { createSecurity, type Security } from "@pulseward/security";

   const g = globalThis as { __pulsewardSecurity?: Security };
   export const security = (g.__pulsewardSecurity ??= createSecurity({
     endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
     key: process.env.PULSEWARD_SECURITY_KEY,
     service: "<short app name>",
     environment: process.env.APP_ENV ?? process.env.NODE_ENV,
     mode: "monitor",
     // From step 1.9: { trustedProxies: 1 } for Vercel/Railway/Render/Fly or one nginx you run (one per
     // appending proxy), { header: "cf-connecting-ip" } only behind Cloudflare with a locked-down origin,
     // or (headers) => yourExistingTrustedHelper(headers).
     clientIp: { trustedProxies: 1 },
   }));
   ```
   Every `ip` you pass in events must come from the same resolver: `clientIp(request, security.clientIp)` or `clientIp(await headers(), security.clientIp)` from `@pulseward/security/next`, or the app's existing helper if it implements exactly the deployment's rule (if that helper takes the leftmost `X-Forwarded-For` entry or trusts `X-Real-IP` without a proxy that sets it, do not reuse it: report it as a finding). Never read the leftmost `X-Forwarded-For` entry yourself.

## 3. Wire the events

Rules for every call:

- Fire and forget: `void security.loginFailed({...})`. Never `await` it in a request path where it could delay the response, never wrap app logic around its result, never let it change control flow (it does not throw).
- Pass `email` (the SDK hashes it), `userId`, `ip`, `userAgent`, `route` (path only) and `method` when available. If the app runs behind an edge that sets a country header it overwrites (Cloudflare `cf-ipcountry`, Vercel `x-vercel-ip-country`), pass it as `country` (Cloudflare marks Tor as `T1`); never take it from a header the client can set. `attributes` hold small non-sensitive details only: a `reason` code, a permission name, a target id.
- **Never send**: passwords, OTP/TOTP/backup codes, tokens, magic links, API keys (a key prefix is fine), cookies, request or response bodies, query strings, raw emails in attributes, free text typed by users.
- Requests made while an admin impersonates or "views as" another user must not be reported as that user's denials (they would trip authorization probing for the wrong person): skip them or report them as `adminAction`.
- Plain 401s from expired access tokens of real users (a client that refreshes and retries) are noise: report `access.unauthenticated` only where no valid credential was presented at all, or follow what the app's existing logger already filters.
- A failed credential, code or token check must use an `auth.*` type with outcome `failed` (types ending in `.failed`, or pass `outcome: "failed"`): only those count toward brute force detection.

If step 1 found a **central security logger**, bridge it first: call the SDK from inside that one function with a mapping from the app's event names to the catalog below (keep the app's original name as `attributes.event` and its reason as `attributes.reason`; keep its outcome). That covers every existing call site at once. Then add the events it does not cover yet. Do the same with the **audit helper**: report each audited admin action as `admin.action` (`action`, `target` = entity type and id, never the before/after values).

Event catalog (use the helper when there is one, else `security.track(type, fields)`):

| When | Call | Type |
|---|---|---|
| Sign-in succeeded (any method) | `loginSucceeded({ userId, email, ip, userAgent, authMethod })` | `auth.login.succeeded` |
| Sign-in failed (wrong password, unknown/inactive account, rejected OAuth account, bad magic link) | `loginFailed({ email, userId?, ip, reason })` | `auth.login.failed` |
| Sign-out | `logout({ userId, ip })` | `auth.logout` |
| Sign-up | `signup({ userId, email, ip })` | `auth.signup` |
| Magic link / email code requested | `track("auth.magic_link.requested", { email, ip })` | |
| Wrong or expired email OTP | `track("auth.otp.failed", { email, ip, attributes: { reason } })` | |
| Captcha failed | `track("auth.captcha.failed", { ip, attributes: { reason } })` | |
| Invalid/expired session, link, invite or access token or code | `track("auth.token.invalid", { ip, outcome: "failed", attributes: { reason: "<which token>" } })` | |
| Password reset requested / completed / bad token | `passwordResetRequested` / `passwordResetSucceeded` / `passwordResetFailed` | `auth.password_reset.*` |
| Password changed, email changed | `passwordChanged({ userId })`, `track("auth.email.changed", { userId })` | |
| 2FA verified / wrong code / locked / enabled / disabled | `twoFactorSucceeded` / `twoFactorFailed` / `twoFactorLocked` / `twoFactorEnabled` / `twoFactorDisabled` | `auth.2fa.*` |
| Passkey added / removed | `track("auth.passkey.added" \| "auth.passkey.removed", { userId })` | |
| Session refresh failed, session revoked | `track("auth.session.refresh_failed", {...})`, `sessionRevoked({ userId, reason })` | |
| Permission denied (403, forbidden action, page guard, a second factor still pending) | `accessDenied({ userId, ip, route, permission })` | `access.denied` |
| Forbidden resource answered as 404 on admin/staff APIs (anti-enumeration) | `accessDenied({ userId, ip, route, status: 404, permission })` | `access.denied` |
| Unauthenticated access to a protected API (401) | `track("access.unauthenticated", { ip, route, status: 401 })` | |
| App rate limiter hit | `rateLimited({ ip, userId?, route, limiter })` | `rate.limited` |
| Input validation rejected at a server boundary | `inputRejected({ userId, ip, route, reason: "<field>:<issue code>" })` | `input.rejected` |
| Admin action (role/permission change, delete, export, impersonation, settings, key creation) | `adminAction({ userId, ip, action, target, severity? })` (`"high"` for role escalations, 2FA resets of others, bulk deletes) | `admin.action` |
| Invalid / revoked API key, scope denied | `track("api.key.invalid" \| "api.key.revoked", { ip })`, `track("api.scope.denied", { ip, attributes: { scope } })` | |
| Abuse the app detected itself | `apiAbuse({ ip, userId, reason })` | `api.abuse` |
| Webhook signature invalid or stale | `track("webhook.signature_invalid", { ip, attributes: { source, reason } })` | |
| Redirect/return URL rejected | `track("redirect.rejected", { ip, attributes: { host } })` | |
| Data export started | `track("data.export", { userId, attributes: { kind, rows } })` | |
| A user was shown other people's records | `recordAccess(userId, ids.map((id) => "member:" + id), { alertOnly: isStaff })` | (harvest rule) |

Auth stack hints:

- **Better Auth**: `hooks.after` (`createAuthMiddleware`) sees every auth route; failures are an `APIError` or error status in `ctx.context.returned`, the path is `ctx.path`, the IP comes from `ctx.headers`. `databaseHooks.session.create.after` is the reliable sign-in success; `databaseHooks.user.create.after` is sign-up. Captcha failures and Better Auth's own 429s answer before any hook: map them where the auth route handler (`app/api/auth/[...all]/route.ts`) sees the response.
- **NextAuth / Auth.js**: `callbacks.signIn` returning false = `loginFailed`; `events.signIn` = `loginSucceeded`; `events.signOut` = `logout`; `logger.error` codes for OAuth failures (skip `CLIENT_*` codes).
- **Custom auth**: instrument the functions that create sessions, verify tokens/links/codes and revoke sessions, not the routes that call them.

## 4. Guard requests

1. In `proxy.ts` / `middleware.ts`, guard API routes before the existing logic, keeping everything it already does:
   ```ts
   import { securityProxy } from "@pulseward/security/next";
   const guardApi = securityProxy(security, { match: (p) => p.startsWith("/api/") && !p.startsWith("/api/health") });
   // first lines of proxy():
   const denied = await guardApi(request);
   if (denied) return denied;
   ```
   Exclude health checks, static assets and session-keeping endpoints (refresh, session, logout): blocking those signs out everyone behind a shared IP. If the middleware runs on the Edge runtime, its windows are not shared with route handlers; then also guard the sensitive route handlers (step 2).
2. Guard the sensitive entry points with the account where known, so account-level blocks apply:
   ```ts
   const d = await guard(security, request, { email, rules: ["brute_force_ip", "brute_force_account"] });
   if (d.response) return d.response;
   ```
   Sign-in, magic-link/OTP request and verify, password reset, 2FA verify, invite/link-token and access-code endpoints, API key authenticated routes, admin APIs (`{ userId }`, rule `authz_probe`), record listing endpoints (`{ userId }`, rule `harvest`). In server actions use `security.check({ ip, userId, rules })` and return the app's usual error when `!allowed`. If `d.stepUp` is true and the app has re-authentication or a second factor, require it; otherwise just note it in the report.
3. Keep existing abuse and rate-limit code working as it is: do not delete or rewire it. Report it in the events above (`rate.limited`, `api.abuse`), and list in the report how it could be replaced by the SDK's rules later (as a follow-up, not now).
4. Start in `monitor` mode. Do not set `mode: "enforce"` in code; enforcement is switched on in Pulseward.

## 5. Flush

On a long-running server (`next start`, Docker, Railway, Fly) nothing is needed. On serverless (Vercel, Lambda) add `after(() => security.flush())` (`import { after } from "next/server"`) in the route handlers and server actions that emit events, or in a shared wrapper.

## 6. Tests

- Unit tests for the bridge/mapping (each app event maps to the right catalog type, outcome kept, no email or secret in the payload): create the client with `createSecurity({ sink: (events) => captured.push(...events) })` (local-only), call the code path, `await security.flush()`, assert on `captured`.
- A test that a guarded route returns 429 once the brute force threshold is hit in `enforce` mode (`createSecurity({ mode: "enforce", rules: { brute_force_ip: { limit: 3 } }, sink })`) and passes in `monitor` mode.
- A test that the app still works when the endpoint is unreachable (`endpoint` pointing at a closed port): requests succeed, nothing throws.
- Run the app's lint, typecheck, tests and build; all must pass.

## 7. Report

Finish with a report containing:

1. Files changed or added.
2. A table of every event wired: type, file and function, which fields are sent.
3. Routes and actions guarded, with the rules applied, and what was deliberately excluded and why.
4. The mapping of the app's existing security events to the catalog (if a central logger existed).
5. Env vars added and where to set them.
6. Existing abuse/rate-limit code left in place, and a proposal for migrating it to the SDK.
7. Open questions and risks (IP trust, Edge runtime, endpoints you were unsure about, events you could not wire).
8. A verification list: how to trigger each event class once in development (a wrong password, a sign-in, a sign-up, a password reset, a forbidden page or API call, an admin action, a rate limit, a wrong 2FA code), so the user can watch Pulseward's "Integration coverage" panel (Security > Connect) turn each class green. Mark classes the app does not have.
