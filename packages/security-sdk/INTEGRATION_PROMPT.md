# Integrate Pulseward Security into this app

You are working inside an application's repository. Integrate Pulseward Security deeply: every security-relevant event of this app is reported to Pulseward, and requests are refused when Pulseward or local detection says so. Work in the steps below, in order. Do not skip the analysis. Make small, reviewable changes that match the code style of this repository. Never weaken an existing security check.

Pulseward detects attacks from the events apps report (brute force, credential stuffing, account enumeration, probing, vulnerability scanners, sign-up and reset floods, account takeover, reused session tokens, bulk exports, forged webhooks, impossible travel, attacks across several apps) and turns them into findings, alerts and blocks. Two ways to connect, chosen in step 0:

- **Node.js backends** (Next.js, Express, Fastify, NestJS, Remix, ...) use the SDK `@pulseward/security`: `createSecurity()` returns a client with typed event methods (`security.loginFailed({ email, ip })`, ...) that queue events and send them in batches to `{{ENDPOINT}}` (never throwing, never blocking the request). It also detects in the process in real time (brute force, credential stuffing, enumeration, probing, scanners, floods, harvesting, hammering) and answers `security.check()` / `guard()` with allow or deny. Its README is in `node_modules/@pulseward/security/README.md`: read it before you start.
- **Every other backend** (PHP, Python, Ruby, Go, Java, .NET, ...) sends the same events over HTTP and applies the policy Pulseward serves (step 8). Detection then runs in Pulseward; its blocks reach the app through the policy within a minute.

Every rule and list in the Pulseward policy starts on Monitor: nothing is blocked by detection or by the country, reputation and AI agent lists until the Pulseward admin switches single settings to Block once their reports look right. Manual blocks from the dashboard always apply.

**Pulseward MCP**: if your client has the Pulseward MCP tools connected (`list_projects`, `create_api_key`, `api_request`, ...), you can do the Pulseward side yourself instead of sending the user to the dashboard. Find the organization and project with `list_organizations` and `list_projects` (ask if it is unclear which one is this app's), then **ask the user** whether you should create the Security ingest key (`create_api_key`, product `security`) and an alert rule (a good start: `minSeverity` `high`, events `finding.opened` and `finding.escalated`, channels from GET `/orgs/{org}/notify/channels`; `get_api_reference` has the body), and do each only after they agree. Leave the policy in `monitor` mode. Say what you created (key names and prefixes, never full secrets). If the tools are not connected, offer once to connect them: the user creates a personal API token in Pulseward (Account → API tokens) (restricted to this organization, with an expiry, access preset "App setup", or at least the scopes `*.*.view`, `tenancy.keys.manage`, `security.alerts.manage`; they must hold these permissions themselves) and adds the MCP server with the snippet shown there in their own terminal or client config, never by pasting the token into this chat, then restarts the client. If a tool answers 404, the user or the token lacks a permission or scope: say which one instead of working around it. If they decline, they do these steps in Pulseward; tell them where.

## 0. Choose the path

- The server side is Node.js (or Bun, Deno, Workers with Hono): follow steps 1 to 7 with the adapter of the framework you found in step 1.1 (check `package.json` dependencies):

  | Framework | Adapter | Middleware | In a route |
  |---|---|---|---|
  | Next.js App Router | `@pulseward/security/next` | `securityProxy` in `proxy.ts`/`middleware.ts`, `withSecurity` | `guard(security, request, ...)` then `return d.response`; events `...requestInfo(request, security.clientIp, security.country)` |
  | Express, Connect (also NestJS on Express via `app.use`) | `@pulseward/security/express` | `app.use(securityMiddleware(security, { match, user }))` | `guard(security, req, ...)` then `deny(res, d)`; events `...requestFields(security, req)` |
  | Fastify (also NestJS on Fastify) | `@pulseward/security/fastify` | `app.register(securityPlugin(security, { match, user }))` | `guard(security, request, ...)` then `return deny(reply, d)`; events `...requestFields(security, request)` |
  | Hono (Node.js, Bun, Deno, Cloudflare Workers) | `@pulseward/security/hono` | `app.use(securityMiddleware(security, { match, user }))` | `guard(security, c, ...)` then `return d.response`; events `...requestFields(security, c)` |

  Steps 2 and 4 show Next.js; the other adapters take the same options (`match`, `rules`, `user`, `signOut`) and also report and block scanner paths on every path. Express and Fastify fall back to `req.ip` without `clientIp` (their own trust-proxy setting, the socket address by default): behind a proxy configure `clientIp` (step 2.3). Another Node.js framework (Koa, Remix, SvelteKit, ...): use `security.check({ ip, userId, sessionCreatedAt })` in its middleware (sign out on `signOut`), and `isScannerPath(path)` + `security.track("access.scanner", ...)` for scanner paths, adding `attributes: { embedded: true }` (and not blocking) for requests with `Sec-Fetch-Site: cross-site` and `Sec-Fetch-Mode` `no-cors` or `cors`.
- The server side is another language: follow steps 1, 3 (the event catalog and its rules, sent with your own small client) and 8 instead of 2, 4 and 5, then 6 and 7.
- **A browser-only app** (Angular, React, Vue, Svelte SPA, mobile app): the Security key is a secret and must never ship to a client. Integrate in the backend that serves its API (find it: same repo, a sibling repo, or ask the user), and report from there. If the app has no backend of its own (only a third-party auth/BaaS), stop and tell the user what is possible (that provider's webhooks or logs) instead of exposing the key.
- Several services (a frontend server and an API, microservices): integrate each one that authenticates users or decides permissions, with the same `service` name per service and one Security key per Pulseward project.

## 1. Analyse the project (read only)

Find and write down (you will need it for the report):

1. Language, framework and version (Next.js: App Router or Pages Router), package manager, test runner, lint/typecheck/test commands.
2. The request middleware: `src/proxy.ts` (Next 16) or `middleware.ts` (its runtime: proxy.ts Node.js; middleware.ts before 16 Edge unless configured), Express/Fastify middleware, Laravel/Symfony middleware, Django/Flask middleware, ...; and the not-found handler for unknown routes.
3. The auth stack: Better Auth (`betterAuth({...})`, `hooks`, `databaseHooks`, plugins like twoFactor, passkey, emailOTP, magicLink, captcha), NextAuth/Auth.js (`callbacks.signIn`, `events`, `logger.error`), Laravel (Fortify/Breeze, `Illuminate\Auth\Events\Failed`/`Login`/`Lockout`/`PasswordReset`), Symfony Security (`LoginFailureEvent`, `LoginSuccessEvent`), Django (`user_login_failed`, `user_logged_in` signals), Devise/Warden, Spring Security (`AuthenticationFailure*Event`), or custom (JWT, sessions table, magic links). Find every auth flow:
   - sign-in success and failure (password, magic link, email OTP, OAuth, passkey), sign-out, sign-up,
   - password reset request/completion, password change, email change,
   - 2FA / TOTP / backup codes: verify success and failure, lockouts, enable, disable; passkeys added/removed,
   - session creation, refresh failure, refresh token reuse (a rotated token presented again), revocation (sign out everywhere, admin revoke, eviction),
   - whether sign-in, reset and magic-link answers tell apart "no such account" (needed for `reason: "unknown_user"`; do not change what the user sees),
   - captcha failures, invalid or expired link/invite/reset tokens, invalid access codes.
4. Authorization: where 401/403 are decided (route wrappers, `requireUser`/`requirePermission` helpers, server action wrappers, page guards, API key checks and scopes).
5. **An existing central security logger** (e.g. `logSecurity()`, `securityEvent()`, a `security-log.ts`, a `security-events.ts`) and existing abuse/rate-limit code (`abuse.ts`, `rate-limit.ts`, `security-rules.ts`). List every event type it emits.
6. **An existing audit log helper** (e.g. `recordAudit()`): the choke point of admin actions.
7. Webhook handlers with signature checks, redirect/return-URL validation, file upload validation, input validation helpers (zod at the action boundary).
8. Endpoints that list records of other people (member directories, CRM contacts, user lists, exports): candidates for harvest tracking.
9. How the client IP is derived today (a `getRequestIp()` helper, `cf-connecting-ip`, `x-forwarded-for`, Laravel `TrustProxies`, Symfony `trusted_proxies`, Django `SECURE_PROXY_SSL_HEADER`/a proxy middleware) and **the deployment in front of the app**: hosting platform (Vercel, Railway, Render, Fly, Docker behind nginx/Caddy/a load balancer), whether Cloudflare proxies it and whether the origin accepts traffic only from Cloudflare, and how many proxies append to `X-Forwarded-For`. Look at Dockerfiles, `railway.json`/`vercel.json`/`fly.toml`, nginx configs, docs and env files. If you cannot determine it, ask the user; do not guess. These headers are written by the client unless a proxy overwrites or appends them, and a wrong choice lets attackers dodge per-IP rules or get other people blocked. Also note whether the edge sets a country header it overwrites (Cloudflare `cf-ipcountry`, `T1` = Tor; Vercel `x-vercel-ip-country`; CloudFront `cloudfront-viewer-country`).

## 2. Install and configure

1. Install the package from npm with the repo's package manager: `pnpm add @pulseward/security`, `npm install @pulseward/security` or `yarn add @pulseward/security`. Do not vendor the source.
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
     // Only if step 1.9 found an edge country header: events carry the country, and the policy's
     // blocked countries apply. Omit otherwise.
     // country: { header: "cf-ipcountry" },
   }));
   ```
   Every `ip` you pass in events must come from the same resolver: `clientIp(request, security.clientIp)` or `clientIp(await headers(), security.clientIp)` from `@pulseward/security/next`, `requestFields(security, req)` of the Express, Fastify or Hono adapter, or the app's existing helper if it implements exactly the deployment's rule (if that helper takes the leftmost `X-Forwarded-For` entry or trusts `X-Real-IP` without a proxy that sets it, do not reuse it: report it as a finding). Never read the leftmost `X-Forwarded-For` entry yourself.

## 3. Wire the events

Rules for every call:

- Fire and forget: `void security.loginFailed({...})`. Never `await` it in a request path where it could delay the response, never wrap app logic around its result, never let it change control flow (it does not throw).
- Pass `email` (the SDK hashes it), `userId`, `ip`, `userAgent`, `route` (path only) and `method` when available. If the app runs behind an edge that sets a country header it overwrites (Cloudflare `cf-ipcountry`, Vercel `x-vercel-ip-country`), pass it as `country` (Cloudflare marks Tor as `T1`); never take it from a header the client can set. `attributes` hold small non-sensitive details only: a `reason` code, a permission name, a target id.
- **Never send**: passwords, OTP/TOTP/backup codes, tokens, magic links, API keys (a key prefix is fine), cookies, request or response bodies, query strings, raw emails in attributes, free text typed by users.
- Requests made while an admin impersonates or "views as" another user must not be reported as that user's denials (they would trip authorization probing for the wrong person): skip them or report them as `adminAction`.
- Plain 401s from expired access tokens of real users (a client that refreshes and retries) are noise: report `access.unauthenticated` only where no valid credential was presented at all, or follow what the app's existing logger already filters.
- A failed credential, code or token check must use an `auth.*` type with outcome `failed` (types ending in `.failed` or `.invalid`, or pass `outcome: "failed"`): only those count toward brute force and credential stuffing detection.
- When a sign-in, reset or magic link is requested for an email that has no account, add `reason: "unknown_user"` (account enumeration detection). Never change the answer the user gets for it.
- Pass `email` (and `userId`) on `loginSucceeded`: the SDK remembers the IP, so a stranger failing sign-ins on purpose cannot lock the user out (blocks of that account spare IPs it signed in from).

If step 1 found a **central security logger**, bridge it first: call the SDK from inside that one function with a mapping from the app's event names to the catalog below (keep the app's original name as `attributes.event` and its reason as `attributes.reason`; keep its outcome). That covers every existing call site at once. Then add the events it does not cover yet. Do the same with the **audit helper**: report each audited admin action as `admin.action` (`action`, `target` = entity type and id, never the before/after values).

Event catalog (use the helper when there is one, else `security.track(type, fields)`):

| When | Call | Type |
|---|---|---|
| Sign-in succeeded (any method) | `loginSucceeded({ userId, email, ip, userAgent, authMethod })` | `auth.login.succeeded` |
| Sign-in failed (wrong password, unknown/inactive account, rejected OAuth account, bad magic link) | `loginFailed({ email, userId?, ip, reason })` | `auth.login.failed` |
| Sign-out | `logout({ userId, ip })` | `auth.logout` |
| Sign-up | `signup({ userId, email, ip })` | `auth.signup` |
| Magic link / email code requested | `magicLinkRequested({ email, ip, reason? })` | `auth.magic_link.requested` |
| Wrong or expired email OTP | `otpFailed({ email, ip, reason })` | `auth.otp.failed` |
| Captcha failed | `captchaFailed({ ip, reason })` | `auth.captcha.failed` |
| Invalid/expired session, link, invite or access token or code | `tokenInvalid({ ip, reason: "<which token>" })` | `auth.token.invalid` |
| A rotated refresh/session token presented again (reuse detection) | `tokenReused({ userId, ip, reason })`, and revoke that session family | `auth.token.reused` |
| Password reset requested / completed / bad token | `passwordResetRequested({ email, ip, reason? })` / `passwordResetSucceeded` / `passwordResetFailed` | `auth.password_reset.*` |
| Password changed, email changed | `passwordChanged({ userId, ip })`, `emailChanged({ userId, ip })` | `auth.password.changed`, `auth.email.changed` |
| 2FA verified / wrong code / locked / enabled / disabled | `twoFactorSucceeded` / `twoFactorFailed` / `twoFactorLocked` / `twoFactorEnabled` / `twoFactorDisabled` | `auth.2fa.*` |
| Passkey added / removed | `passkeyAdded({ userId, ip })` / `passkeyRemoved({ userId, ip })` | `auth.passkey.*` |
| Session refresh failed, session revoked | `sessionRefreshFailed({ userId, reason })`, `sessionRevoked({ userId, reason })` | |
| Permission denied (403, forbidden action, page guard, a second factor still pending) | `accessDenied({ userId, ip, route, permission })` | `access.denied` |
| Forbidden resource answered as 404 on admin/staff APIs (anti-enumeration) | `accessDenied({ userId, ip, route, status: 404, permission })` | `access.denied` |
| Unauthenticated access to a protected API (401) | `unauthenticated({ ip, route })` | `access.unauthenticated` |
| Unknown route answered 404 by the app's not-found handler (not a missing record) | `notFound({ ...requestFields(security, req) })` (Next.js: `requestInfo`; the spread carries the cross-site `embedded` flag, so another site's page cannot get visitors blocked) | `access.not_found` |
| App rate limiter hit | `rateLimited({ ip, userId?, route, limiter })` | `rate.limited` |
| Input validation rejected at a server boundary | `inputRejected({ userId, ip, route, reason: "<field>:<issue code>" })` | `input.rejected` |
| Admin action (role/permission change, delete, export, impersonation, settings, key creation) | `adminAction({ userId, ip, action, target, severity? })` (`"high"` for role escalations, 2FA resets of others, bulk deletes) | `admin.action` |
| Invalid / revoked API key, scope denied | `apiKeyInvalid({ ip, prefix })`, `apiKeyRevoked({ ip, prefix })`, `scopeDenied({ ip, scope })` | `api.key.*`, `api.scope.denied` |
| Abuse the app detected itself | `apiAbuse({ ip, userId, reason })` | `api.abuse` |
| Webhook signature invalid or stale | `webhookSignatureInvalid({ ip, source, reason })` | `webhook.signature_invalid` |
| Redirect/return URL rejected | `redirectRejected({ ip, host })` | `redirect.rejected` |
| Data export started | `dataExport({ userId, ip, kind, rows })` | `data.export` |
| A user was shown other people's records | `recordAccess(userId, ids.map((id) => "member:" + id), { alertOnly: isStaff })` | (harvest rule) |

Report each denied request once. The adapters (`securityMiddleware`, the Fastify plugin, `withSecurity`) already report the 401, 403 and 429 answers of the requests they guard; an `accessDenied`, `unauthenticated` or `rateLimited` call for the same request counts it twice, so `authz_probe` and `probing` trip at half their limit. Call these helpers where no adapter sees the answer (server actions, page guards, routes outside `match`, a denial answered as 404), or set `reportDenied: false` on the adapter and report every denial yourself (e.g. to send `permission` or `limiter`).

Auth stack hints:

- **Better Auth**: `hooks.after` (`createAuthMiddleware`) sees every auth route; failures are an `APIError` or error status in `ctx.context.returned`, the path is `ctx.path`, the IP comes from `ctx.headers`. `databaseHooks.session.create.after` is the reliable sign-in success; `databaseHooks.user.create.after` is sign-up. Captcha failures and Better Auth's own 429s answer before any hook: map them where the auth route handler (`app/api/auth/[...all]/route.ts`) sees the response.
- **NextAuth / Auth.js**: `callbacks.signIn` returning false = `loginFailed`; `events.signIn` = `loginSucceeded`; `events.signOut` = `logout`; `logger.error` codes for OAuth failures (skip `CLIENT_*` codes).
- **Custom auth**: instrument the functions that create sessions, verify tokens/links/codes and revoke sessions, not the routes that call them.

## 4. Guard requests

1. In `proxy.ts` / `middleware.ts`, guard API routes before the existing logic, keeping everything it already does:
   ```ts
   import { securityProxy } from "@pulseward/security/next";
   const guardApp = securityProxy(security, {
     match: (p) => !p.startsWith("/api/health") /* + the other exclusions below */,
     // Required: the signed-in user with their session's creation time, so account actions reach live sessions.
     user: async (request) => { const s = await getSession(request); return s && { userId: s.user.id, email: s.user.email, sessionCreatedAt: s.session.createdAt }; },
     // Required: a blocked account or "Require new sign-in" ends the user's sessions.
     signOut: async (request, user) => { await revokeAllSessions(user.userId); return redirectToSignInClearingCookies(request); },
   });
   // first lines of proxy():
   const denied = await guardApp(request);
   if (denied) return denied;
   ```
   Guard pages too, not only `/api/`: a blocked user browsing pages must be signed out as well. Leave out public pages whose path carries a token (invite, reset, verification links): the route is reported to Pulseward. Resolve the session through the auth library itself, never by parsing the session cookie yourself (a second parser can disagree with the library's cookie name, signature check or expiry, and a blocked user slips through): Better Auth `auth.api.getSession({ headers, query: { disableRefresh: true } })`, NextAuth `auth()`, custom auth its own session lookup. Look up only while `security.policy` has an `account` entry in `blocklist` or any `stepUp` entry (no cost otherwise), and fail open (no user) when it errors. `signOut` must really end the sessions server-side (delete or revoke every session of the user, not only the cookie) and clear the session cookies (including a cookie cache) in its response: a redirect to the sign-in page for page requests, `401` JSON for API requests. Express, Fastify or Hono: register the adapter's middleware (step 0 table) early, before the routers, with the same `match`, `user` and `signOut`. Exclude health checks, static assets and session-keeping endpoints (refresh, session, logout): blocking those signs out everyone behind a shared IP. If the middleware runs on the Edge runtime, its windows are not shared with route handlers; then also guard the sensitive route handlers (step 2). `securityProxy` also reports requests for scanner paths (`/.env`, `/.git/config`, `/wp-login.php`, ...) on every path the proxy sees, so keep the proxy's `matcher` broad enough (or call `isScannerPath` in a catch-all).
2. Guard the sensitive entry points with the account where known, so account-level blocks apply:
   ```ts
   const d = await guard(security, request, { email, rules: ["brute_force_ip", "brute_force_account", "credential_stuffing", "enumeration"] });
   if (d.response) return d.response;
   ```
   Sign-in, magic-link/OTP request and verify, password reset, 2FA verify, invite/link-token and access-code endpoints, API key authenticated routes, admin APIs (`{ userId }`, rule `authz_probe`), record listing endpoints (`{ userId }`, rule `harvest`). In server actions use `security.check({ ip, userId, rules })` and return the app's usual error when `!allowed`.
3. The sign-up and reset/magic-link endpoints check their flood rules explicitly; these rules block nothing else, so a flood never locks anyone out of signing in:
   ```ts
   const r = await security.check({ ip, email, rules: ["reset_flood"] }); // sign-up: { ip, rules: ["signup_flood"] }
   if (!r.allowed) return sameAnswerAsUsual(); // do not send the mail; answer exactly as for a sent one
   ```
4. Account actions from the dashboard must take effect; this is not optional. **Block account**: refused at sign-in (step 2's `guard`/`check` with the `email`, or `account` with the user's id after a lookup) and signed out on the next guarded request (`signOut` from step 1). **Require new sign-in**: sessions created before the action are signed out once (`signOut`, needs `sessionCreatedAt`); the next sign-in passes. Every other `withSecurity`/`guard`/middleware call that knows the user passes the same `user` and `signOut` (or calls your sign-out helper when `d.signOut` is set after `guard()`/`check()`). Server actions and server components are covered by the proxy guarding pages; where something runs without the proxy, check `security.check({ ip, userId, sessionCreatedAt })` and sign out on `signOut`.
5. Keep existing abuse and rate-limit code working as it is: do not delete or rewire it. Report it in the events above (`rate.limited`, `api.abuse`), and list in the report how it could be replaced by the SDK's rules later (as a follow-up, not now).
6. Keep `mode: "monitor"` (it only applies until the policy arrives). Do not set `mode: "enforce"` in code; blocking is switched on per rule and list in Pulseward.

## 5. Flush

On a long-running server (`next start`, Docker, Railway, Fly) nothing is needed. On serverless (Vercel, Lambda) add `after(() => security.flush())` (`import { after } from "next/server"`) in the route handlers and server actions that emit events, or in a shared wrapper.

## 6. Tests

- Unit tests for the bridge/mapping (each app event maps to the right catalog type, outcome kept, no email or secret in the payload): create the client with `createSecurity({ sink: (events) => captured.push(...events) })` (local-only), call the code path, `await security.flush()`, assert on `captured`.
- A test that a guarded route returns 429 once the brute force threshold is hit in `enforce` mode (`createSecurity({ mode: "enforce", rules: { brute_force_ip: { limit: 3 } }, sink })`) and passes in `monitor` mode.
- A test that the app still works when the endpoint is unreachable (`endpoint` pointing at a closed port): requests succeed, nothing throws.
- Without the SDK (step 8): tests for the event mapping (types, no email or secret in the payload, `emailHash` is the SHA-256 of the trimmed, lowercased email), for the policy middleware (blocklisted IP and account refused, allowlist wins, `exceptKnownIps` spares a known IP, an unreachable Pulseward keeps the last policy and lets requests through), and that a slow or failing Pulseward never delays or breaks a request.
- Run the app's lint, typecheck, tests and build; all must pass.
- **Review before reporting** (never skipped): review your whole diff as a separate pass, through a reviewer subagent without your context if your client has one, else yourself as a reviewer would, against this guide, and fix everything it finds before the report, which lists what was found and fixed. Check: every auth flow from step 1.3 wired or named, the client IP from one trusted resolver everywhere, no passwords, codes, tokens or raw emails in events, health and session endpoints excluded from guards, `monitor` mode in code, no secrets or real keys in committed files, `.env.example` complete and commented, the app starts and its tests pass without the new env vars, nothing sent that this guide forbids (secrets, bodies, personal data the user did not agree to), every step done or named in the report as skipped with a reason.

## 7. Report

Finish with a report. Everything the user still has to do, or has to look up, is in it, nothing only in a file you wrote or an earlier message:

1. Files changed or added, and files written outside the diff by path (an untracked env file with real values).
2. A table of every event wired: type, file and function, which fields are sent.
3. Routes and actions guarded, with the rules applied, and what was deliberately excluded and why.
4. The mapping of the app's existing security events to the catalog (if a central logger existed).
5. Env vars added and where to set them, and where each value is (the file you wrote it to, the Pulseward page, or the key still to create).
6. Existing abuse/rate-limit code left in place, and a proposal for migrating it to the SDK.
7. Open questions and risks (IP trust, Edge runtime, endpoints you were unsure about, events you could not wire). Also how sessions and API tokens are verified: if one is accepted on an asymmetric signature alone (a JWT with RS256/ES256/EdDSA, or any signed cookie, without a server-side session or token row), name it as a risk: a forged signature (a leaked or broken signing key) looks exactly like a real one, so no detection can catch it. Propose a server-side check (look up an opaque session or token ID, or a symmetric HMAC/HS256 under a server secret) and leave the change to the user.
8. A verification list: how to trigger each event class once in development (a wrong password, a sign-in, a sign-up, a password reset, a forbidden page or API call, an unknown URL (`access.not_found`), a sign-in or reset for an email without an account (`reason: "unknown_user"`), an admin action, a rate limit, a wrong 2FA code, a password or email change, a reused refresh token (`auth.token.reused`)), so the user can watch Pulseward's "Integration coverage" panel (Security > Connect) tick off each class. Mark classes the app does not have. With the Pulseward MCP tools connected, check it yourself once the user has triggered the flows: `api_request` GET `/orgs/{org}/security/coverage?project=<slug>` lists each class with `optional`, `count` and `lastSeen` (last 7 days); report every required class still at 0 with the code path that should send it, and fix what you wired wrong. Then prove blocking works, since events arriving prove only the reporting side: the panel's "Policy picked up" and "Requests guarded" must be ticked (the SDK says so on each policy fetch), and the "Blocking works" self-test must pass: `curl -i -H "X-Pulseward-Test: <token>" <app URL>/<a guarded route>` (the token is in the panel, or `testToken` in the coverage answer and the policy) answers `403` with `X-Pulseward-Test: blocked`; any other answer means the guard does not run on that route, so fix the wiring. Then the account actions: in Pulseward block a test account (Security → its account profile, or Actions) while signed in with it: within a minute (policy refresh) the next page load signs it out and signing in again is refused; revoke the block and use "Require new sign-in": the session ends once and a new sign-in works.
9. Last, as the final lines: **Finish in Pulseward**: open Pulseward → Connect (with the project selected) → "Finish setup" (what is still open, and the recommended alert rules with one click); or, with the Pulseward MCP tools connected (see above), say "finish the Pulseward setup" and you create the alert rules.

## 8. Apps without the Node.js SDK (HTTP)

The same events and the same policy, over two HTTP endpoints. Write one small module in the app's language (a class or service, like the app's other API clients); do not vendor or translate the Node.js SDK.

**Configuration**: `PULSEWARD_SECURITY_ENDPOINT={{ENDPOINT}}` and `PULSEWARD_SECURITY_KEY`, both optional (without them nothing is sent), added to `.env.example` and the config schema like in step 2.

**Sending events**: `POST {{ENDPOINT}}/v1/events`, headers `Authorization: Bearer <key>` and `Content-Type: application/json`, body `{"events": [Event, ...]}` (at most 500 events and 1 MB). Event fields:

| Field | |
|---|---|
| `id` | required, a random UUID (v4) per event; resending the same id is harmless |
| `type` | required, a type from the catalog in step 3 (`^[a-z0-9_]+(\.[a-z0-9_]+)*$`, `custom.<name>` for your own) |
| `timestamp` | required, RFC 3339 in UTC, e.g. `2026-11-24T10:00:00.123Z` |
| `outcome` | optional, `succeeded` \| `failed` \| `denied` \| `blocked` \| `detected`; derived from the type when left out (`.failed`/`.invalid` = failed) |
| `severity` | optional, `info` \| `low` \| `medium` \| `high` \| `critical` |
| `actor` | `{"id": "<user id>", "emailHash": "<hex SHA-256 of the trimmed, lowercased email>"}`; never the email itself |
| `ip` | the client IP from the framework's trusted-proxy setup (step 1.9) |
| `userAgent`, `route` (path only, never the query string), `method`, `status` | request details |
| `country` | only from an edge header your platform overwrites (ISO alpha-2, `T1` = Tor) |
| `service`, `environment` | the app's name and environment |
| `attributes` | a small JSON object (at most 8 KB): `reason`, `permission`, `action`, `target`, `kind`, `rows`, ...; never secrets, bodies or free text |

The answer is `200 {"accepted", "duplicates", "rejected": [{"index", "error"}]}`; rejected events are invalid, log the first error once and never resend them. On a network error, `429` or `5xx`, retry the batch later with backoff (honour `Retry-After`); drop it on other `4xx` (log once: wrong key or endpoint).

Delivery must never slow down or break a request: queue events in memory during the request and send them after the response (PHP-FPM: `fastcgi_finish_request()` in a shutdown function, or Laravel terminable middleware / a queued job; Python: a background thread or task queue; Go: a goroutine reading a bounded channel; Java/.NET: a bounded executor), with a timeout of a few seconds, a cap on queued events (drop the oldest) and every error caught.

**Applying the policy**: `GET {{ENDPOINT}}/v1/policy` with the same key returns `{version, refreshSeconds, rules, blocklist, allowlist, stepUp, clear, blockCountries, allowCountries, countriesAction, blockReputation, monitorReputation, blockAgents, monitorAgents}` and an `ETag`. Cache it (APCu, Redis, the app's cache, a file, or process memory) and refresh it at most every `refreshSeconds` with `If-None-Match` (`304` = unchanged). When Pulseward is unreachable keep the last policy; with none at all, allow everything. Add one middleware that runs before the app's routes (health checks excluded):

1. `allowlist` entries (`kind` `ip`, `cidr` or `account`, optional `expiresAt`) win: allow.
2. `blocklist` entries refuse the request with `403`: `ip` exact (IPv4-mapped IPv6 equals IPv4), `cidr` by prefix, `account` against the signed-in user's id or email hash, or the email hash of the account a sign-in is attempted for. A matching `account` entry on a signed-in request also ends all of that user's sessions server-side and sends them to the sign-in page (`401` for API requests). An `account` entry with `exceptKnownIps: true` (an automatic block others can trigger) does not apply when this account has a session or a successful sign-in from this IP in the last 30 days (the app's sessions table usually knows). Report a refused request as `access.blocked` with `attributes.reason` `blocklist` and `attributes.action` = the entry's `id`, at most once a minute per entry and IP with `attributes.count`, so Pulseward shows how many requests each block refused.
3. `blockReputation` (`{"tor": ["203.0.113.5/32", ...], ...}`, IP ranges per category the project blocks; checked before `monitorReputation`, the same shape for categories only reported): refuse with `403` when the client IP is in one of the ranges (IPv6 ranges are at most `/64`). Report such a request as `access.blocked` with `attributes.reason` `reputation:<category>`, at most once a minute per IP.
4. `blockCountries`: catch the request when the trusted country header names one of them. `allowCountries` (when not empty): catch it when the header names a country not in it; a request without a country passes. `countriesAction` `block`: refuse a caught request with `403` and report it as `access.blocked` with `attributes.reason` `country` (at most once a minute per IP, with `attributes.count`); `monitor`: report it as below.
5. `blockAgents` (a list of AI agent categories: `training`, `assistant`, `search`; empty = none; `monitorAgents` the categories only reported): match the request's user agent (case-insensitive substring) against the tokens of the listed categories from [`agents.ts`](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/src/agents.ts) (read that file, do not guess tokens, and copy only the tokens of the categories this app blocks into the middleware instead of fetching the file at runtime; refresh the copy when the list changes) and refuse with `403`. Report such a request as `access.blocked` with `attributes.reason` `agent:<category>`, at most once a minute per IP. Apply it only on the routes the middleware guards.
Matches of `monitorReputation`, `monitorAgents`, or the country lists with `countriesAction` `monitor` refuse nothing: report each such request as `access.would_block` with `attributes.reason` `reputation:<category>`, `country` or `agent:<category>` and `attributes.count` (at most once a minute per IP and reason) and let it pass. Steps 1, 2 and 6 always apply.
6. `stepUp` ("Require new sign-in", `account` entries with `since`): end the user's sessions created before `since` and send them to the sign-in page; newer sessions pass. Not optional.

Self-test and guard count: a request whose `X-Pulseward-Test` header equals the policy's `testToken` (when not empty) is refused with `403` and the response header `X-Pulseward-Test: blocked` before step 1, and reported as `access.blocked` with `attributes.reason` `test`. Send `X-Pulseward-Guarded: <n>` with each policy fetch, `n` = the requests the middleware checked since the last fetch, so Pulseward's coverage shows the middleware runs.

`rules` and `clear` are for the SDK's local detection and can be ignored here: Pulseward's own detection runs on the events you send, and for rules on Block it puts the attacker on the `blocklist` within a minute. Keep the app's own rate limiters and lockouts (report them as `rate.limited` and `auth.2fa.locked`), and for the sign-up and reset/magic-link endpoints keep or add a per-IP and per-account limit of their own (Pulseward reports those floods as findings).

Report unknown routes from the framework's not-found handler as `access.not_found` with their `route`: Pulseward recognises scanner paths (`/.env`, `/.git/`, ...) and probing from them.
