// SPDX-License-Identifier: MIT

/**
 * Next.js App Router adapter (proxy.ts / middleware.ts, route handlers, server actions). Uses only
 * the web standard Request/Response, so it runs in the Node.js and Edge runtimes and never imports
 * "next" (NextRequest extends Request).
 */
import type { CountrySource, IpSource, Security } from "./client.js";
import { clientCountry, clientIp, denial, guardFields, isEmbedded, pathMatches, reportAnswer, resolveUser, trackScanner, type GuardOptions, type User } from "./http.js";
import type { Decision, LocalRule } from "./types.js";

export { clientIp, clientCountry, type GuardOptions } from "./http.js";

/** What the SDK records about a request: never the query string, body or cookies. */
export function requestInfo(request: Request, source?: IpSource, countrySource?: CountrySource) {
  let route = "";
  try {
    route = new URL(request.url).pathname;
  } catch {
    // relative or invalid URL: leave the route out
  }
  const country = clientCountry(request, countrySource);
  const test = request.headers.get("x-pulseward-test");
  return { ip: clientIp(request, source), userAgent: request.headers.get("user-agent") ?? undefined, route, method: request.method, ...(country && { country }), ...(isEmbedded(request.headers) && { embedded: true }), ...(test && { test }) };
}

export type GuardResult = Decision & {
  /** Set when the request is denied: 403 (blocklist) or 429 with Retry-After (rule). Return it. */
  response?: Response;
};

/** Checks a request (and counts it for the hammering rule). Fails open. */
export async function guard(security: Security, request: Request, opts: GuardOptions = {}): Promise<GuardResult> {
  const d = await guardFields(security, requestInfo(request, security.clientIp, security.country), opts);
  if (d.allowed) return d;
  return { ...d, response: denied(d) };
}

/** The response for a denied decision. */
export function denied(d: Decision): Response {
  const a = denial(d);
  return new Response(a.body, { status: a.status, headers: a.headers });
}

/** Options both withSecurity and securityProxy take. */
type UserOptions = {
  rules?: LocalRule[];
  /**
   * Resolve the signed-in user (e.g. from the session cookie), with `sessionCreatedAt` so
   * "require new sign-in" works. Errors count as no user.
   */
  user?: (request: Request) => User | Promise<User>;
  /**
   * Sign the user out: their account is blocked, or Pulseward asks for a new sign-in and this
   * session started before that. Revoke their sessions and answer, e.g. a redirect to the sign-in
   * page. Unset: a blocked account gets 403 and "require new sign-in" does nothing.
   */
  signOut?: (request: Request, user: NonNullable<User>) => Response | Promise<Response>;
};

export type WithSecurityOptions = UserOptions & {
  /** Report 401/403/429 answers of the handler as access.unauthenticated / access.denied / rate.limited (default true). */
  reportDenied?: boolean;
};

/** Guard with the user; a signOut answer comes before a denial. */
async function guardUser(security: Security, request: Request, opts: UserOptions): Promise<{ response?: Response; user: User }> {
  const user = await resolveUser(opts.user, request);
  const g = await guard(security, request, { rules: opts.rules, userId: user?.userId, email: user?.email, sessionCreatedAt: user?.sessionCreatedAt });
  if (g.signOut && user && opts.signOut) return { response: await opts.signOut(request, user), user };
  return { response: g.response, user };
}

/**
 * Wraps an App Router route handler: guard first (a denied request never reaches the handler),
 * then the handler. Errors of the handler propagate unchanged.
 *
 *   export const POST = withSecurity(security, async (req) => { ... })
 */
export function withSecurity<C>(security: Security, handler: (request: Request, ctx: C) => Response | Promise<Response>, opts: WithSecurityOptions = {}) {
  return async (request: Request, ctx: C): Promise<Response> => {
    const g = await guardUser(security, request, opts);
    if (g.response) return g.response;
    const res = await handler(request, ctx);
    if (opts.reportDenied !== false) reportAnswer(security, requestInfo(request, security.clientIp, security.country), res.status, g.user);
    return res;
  };
}

export type ProxyOptions = UserOptions & {
  /** Paths to guard (default: every path). E.g. (p) => p.startsWith("/api/"). */
  match?: (pathname: string) => boolean;
  /**
   * Report requests for scanner paths (/.env, /.git/, /wp-login.php, ...) on every path, matched or
   * not, and block IPs that keep asking (default true). Cross-site subresource loads are reported
   * but never counted (see trackScanner in http.ts).
   */
  scanners?: boolean;
};

/**
 * For proxy.ts (Next 16) / middleware.ts: returns a Response to send when the request is denied
 * or the user is signed out, otherwise undefined (continue with your own logic / NextResponse.next()).
 *
 *   const deny = await securityProxy(security, { match: (p) => p.startsWith("/api/") })(request)
 *   if (deny) return deny
 */
export function securityProxy(security: Security, opts: ProxyOptions = {}) {
  return async (request: Request): Promise<Response | undefined> => {
    const info = requestInfo(request, security.clientIp, security.country);
    if (opts.scanners !== false) {
      const d = await trackScanner(security, info, request.headers, opts.rules);
      if (d && !d.allowed) return denied(d);
    }
    if (!pathMatches(opts.match, info.route)) return undefined;
    return (await guardUser(security, request, opts)).response;
  };
}
