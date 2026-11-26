/**
 * Next.js App Router adapter (proxy.ts / middleware.ts, route handlers, server actions). Uses only
 * the web standard Request/Response, so it runs in the Node.js and Edge runtimes and never imports
 * "next" (NextRequest extends Request).
 */
import { isScannerPath, type CheckOptions, type CountrySource, type IpSource, type Security } from "./client.js";
import type { Decision, LocalRule } from "./types.js";

/**
 * The client IP of a request from an explicitly configured source (see SecurityOptions.clientIp).
 * Proxy headers are client-controlled unless a proxy you run overwrites or appends them, so
 * without a source only `request.ip` (set by some runtimes) is used, never a header.
 *
 *   { trustedProxies: 1 }   X-Forwarded-For, rightmost entry (one proxy appends it: Vercel, Railway, nginx)
 *   { trustedProxies: 2 }   second from the right (e.g. Cloudflare in front of nginx)
 *   { header: "cf-connecting-ip" }  a header your platform sets and overwrites
 */
export function clientIp(input: Request | Headers, source?: IpSource): string | undefined {
  try {
    const h = input instanceof Headers ? input : input.headers;
    if (typeof source === "function") return source(h)?.trim() || undefined;
    if (source && "header" in source) return h.get(source.header)?.split(",")[0]?.trim() || undefined;
    if (source && "trustedProxies" in source) {
      const n = Math.max(1, Math.floor(source.trustedProxies));
      const hops = (h.get("x-forwarded-for") ?? "").split(",").map((x) => x.trim()).filter(Boolean);
      return hops[hops.length - n];
    }
    const ip = (input as { ip?: unknown }).ip;
    return typeof ip === "string" && ip ? ip : undefined;
  } catch {
    return undefined;
  }
}

/** The request's country from a configured source (see SecurityOptions.country); never guessed. */
export function clientCountry(input: Request | Headers, source?: CountrySource): string | undefined {
  try {
    if (!source) return undefined;
    const h = input instanceof Headers ? input : input.headers;
    const c = (typeof source === "function" ? source(h) : h.get(source.header))?.trim().toUpperCase();
    return c && /^([A-Z]{2}|T1)$/.test(c) && c !== "XX" ? c : undefined;
  } catch {
    return undefined;
  }
}

/** What the SDK records about a request: never the query string, body or cookies. */
export function requestInfo(request: Request, source?: IpSource, countrySource?: CountrySource) {
  let route = "";
  try {
    route = new URL(request.url).pathname;
  } catch {
    // relative or invalid URL: leave the route out
  }
  const country = clientCountry(request, countrySource);
  return { ip: clientIp(request, source), userAgent: request.headers.get("user-agent") ?? undefined, route, method: request.method, ...(country && { country }) };
}

export type GuardOptions = Pick<CheckOptions, "userId" | "email" | "account" | "rules"> & {
  /** Overrides the IP taken from the headers. */
  ip?: string | null;
};

export type GuardResult = Decision & {
  /** Set when the request is denied: 403 (blocklist) or 429 with Retry-After (rule). Return it. */
  response?: Response;
};

/** Checks a request (and counts it for the hammering rule). Fails open. */
export async function guard(security: Security, request: Request, opts: GuardOptions = {}): Promise<GuardResult> {
  const info = requestInfo(request, security.clientIp, security.country);
  if (opts.ip === undefined && !info.ip) {
    security.warnOnce("no-ip", "No client IP: set createSecurity({ clientIp }) for your deployment (see README, Client IP) or pass ip to guard(). Per-IP rules are off.");
  }
  const d = await security.check({ ...info, ...opts, ip: opts.ip !== undefined ? opts.ip : info.ip, request: true });
  if (d.allowed) return d;
  return { ...d, response: denied(d) };
}

/** The response for a denied decision. */
export function denied(d: Decision): Response {
  const headers: Record<string, string> = { "Content-Type": "application/json", "Cache-Control": "no-store" };
  if (d.reason === "blocklist" || d.reason === "country") return new Response(JSON.stringify({ error: "Forbidden" }), { status: 403, headers });
  if (d.retryAfterSeconds) headers["Retry-After"] = String(d.retryAfterSeconds);
  return new Response(JSON.stringify({ error: "Too many requests. Try again later." }), { status: 429, headers });
}

export type WithSecurityOptions = {
  rules?: LocalRule[];
  /** Report 401/403/429 answers of the handler as access.unauthenticated / access.denied / rate.limited (default true). */
  reportDenied?: boolean;
  /** Resolve the signed-in user for the guard and events (e.g. from the session cookie). Errors are ignored. */
  user?: (request: Request) => Promise<{ userId?: string; email?: string } | null | undefined> | { userId?: string; email?: string } | null | undefined;
  /**
   * The answer when the policy asks this user for a step-up (re-authentication or a second
   * factor), e.g. a redirect to your re-auth page. Unset: the handler runs as usual.
   */
  stepUp?: (request: Request) => Response | Promise<Response>;
};

/**
 * Wraps an App Router route handler: guard first (a denied request never reaches the handler),
 * then the handler. Errors of the handler propagate unchanged.
 *
 *   export const POST = withSecurity(security, async (req) => { ... })
 */
export function withSecurity<C>(security: Security, handler: (request: Request, ctx: C) => Response | Promise<Response>, opts: WithSecurityOptions = {}) {
  return async (request: Request, ctx: C): Promise<Response> => {
    let user: { userId?: string; email?: string } | null | undefined;
    try {
      user = await opts.user?.(request);
    } catch {
      user = undefined;
    }
    const g = await guard(security, request, { rules: opts.rules, userId: user?.userId, email: user?.email });
    if (g.response) return g.response;
    if (g.stepUp && opts.stepUp) return opts.stepUp(request);
    const res = await handler(request, ctx);
    if (opts.reportDenied !== false) {
      const type = res.status === 401 ? "access.unauthenticated" : res.status === 403 ? "access.denied" : res.status === 429 ? "rate.limited" : null;
      if (type) void security.track(type, { ...requestInfo(request, security.clientIp, security.country), status: res.status, userId: user?.userId });
    }
    return res;
  };
}

export type ProxyOptions = {
  /** Paths to guard (default: every path). E.g. (p) => p.startsWith("/api/"). */
  match?: (pathname: string) => boolean;
  rules?: LocalRule[];
  /** Report requests for scanner paths (/.env, /.git/, /wp-login.php, ...) on every path, matched or not, except cross-site browser requests (default true). */
  scanners?: boolean;
};

/**
 * For proxy.ts (Next 16) / middleware.ts: returns a Response to send when the request is denied,
 * otherwise undefined (continue with your own logic / NextResponse.next()).
 *
 *   const deny = await securityProxy(security, { match: (p) => p.startsWith("/api/") })(request)
 *   if (deny) return deny
 */
export function securityProxy(security: Security, opts: ProxyOptions = {}) {
  return async (request: Request): Promise<Response | undefined> => {
    const info = requestInfo(request, security.clientIp, security.country);
    // Not cross-site browser requests: another site could embed scanner URLs and get its visitors blocked.
    if (opts.scanners !== false && isScannerPath(info.route) && request.headers.get("sec-fetch-site") !== "cross-site") {
      await security.track("access.scanner", { ...info, status: 404 }); // counted before the guard, so the request that trips the rule is refused
      return (await guard(security, request, { rules: opts.rules })).response;
    }
    if (opts.match && !opts.match(info.route)) return undefined;
    return (await guard(security, request, { rules: opts.rules })).response;
  };
}
