// SPDX-License-Identifier: MIT

/**
 * Hono adapter: middleware on the web standard Request/Response, so it runs wherever Hono and
 * the SDK run (Node.js, Bun, Deno, Cloudflare Workers). Uses minimal structural types and never
 * imports "hono".
 *
 *   app.use(securityMiddleware(security, { user: (c) => c.get("user") && { userId: c.get("user").id } }))
 *
 * Client IP: the configured `clientIp` source (a header your platform sets, e.g.
 * `{ header: "cf-connecting-ip" }` on Workers), else the `remoteIp` option (e.g. Hono's getConnInfo on
 * Bun, Deno or Node), else none (warned once; per-IP rules are off).
 */
import type { Security } from "./client.js";
import { fieldsOf, guardFields, middlewareFlow, reportAnswer, type GuardOptions, type MiddlewareOptions, type RequestFields, type User } from "./http.js";
import { denied, type GuardResult } from "./next.js";

export type { GuardOptions } from "./http.js";
export { denied } from "./next.js";

/** What the adapter uses of Hono's Context. */
export type HonoContext = { req: { raw: Request }; res: Response };

/** C: your Context type, so callbacks can use it (`(c: Context) => c.get("user")`). */
export type HonoOptions<C extends HonoContext = HonoContext> = MiddlewareOptions<C> & {
  /** The client IP when no `clientIp` source is configured, e.g. `(c) => getConnInfo(c).remote.address`. */
  remoteIp?: (c: C) => string | null | undefined;
  /**
   * Sign the user out (their account is blocked, or Pulseward asks for a new sign-in): revoke their
   * sessions and answer, e.g. `async (c, user) => { await revokeSessions(user.userId); return c.redirect("/sign-in") }`.
   * Unset: a blocked account gets 403 and "require new sign-in" does nothing.
   */
  signOut?: (c: C, user: NonNullable<User>) => Response | Promise<Response>;
};

function runtimeIp<C extends HonoContext>(c: C, remoteIp?: HonoOptions<C>["remoteIp"]): string | undefined {
  try {
    return remoteIp?.(c) ?? undefined;
  } catch {
    return undefined;
  }
}

/** Event fields of a request for the SDK's event methods: `security.loginFailed({ ...requestFields(security, c), email })`. */
export function requestFields<C extends HonoContext>(security: Security, c: C, opts: Pick<HonoOptions<C>, "remoteIp"> = {}): RequestFields {
  const r = c.req.raw;
  return fieldsOf(security, r.headers, r.url, r.method, runtimeIp(c, opts.remoteIp));
}

/** Checks a request, e.g. in a sign-in route with the email; return `response` when it is set. Fails open. */
export async function guard<C extends HonoContext>(security: Security, c: C, opts: GuardOptions & Pick<HonoOptions<C>, "remoteIp"> = {}): Promise<GuardResult> {
  const { remoteIp, ...rest } = opts;
  const d = await guardFields(security, requestFields(security, c, { remoteIp }), rest);
  return d.allowed ? d : { ...d, response: denied(d) };
}

/**
 * Middleware: reports and blocks scanners on every path, guards matching paths (a denied request
 * gets its 403/429 response and never reaches the handler) and reports 401/403/429 answers.
 */
export function securityMiddleware<C extends HonoContext>(security: Security, opts: HonoOptions<C> = {}) {
  return async (c: C, next: () => Promise<void>): Promise<Response | void> => {
    const info = requestFields(security, c, opts);
    const r = await middlewareFlow(security, c, info, c.req.raw.headers, opts);
    if (r.signOut && r.user && opts.signOut) return opts.signOut(c, r.user);
    if (r.deny) return denied(r.deny);
    await next();
    if (r.guarded && opts.reportDenied !== false) reportAnswer(security, info, c.res.status, r.user);
  };
}
