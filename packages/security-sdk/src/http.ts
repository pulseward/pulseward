// SPDX-License-Identifier: MIT

/**
 * What the framework adapters (next, express, fastify, hono) share: client IP and country from the
 * configured sources, the guard, the block answer and scanner tracking. Framework neutral: it
 * works on web standard Headers and plain values, so no adapter imports its framework at runtime.
 */
import { isScannerPath, type CheckOptions, type CountrySource, type IpSource, type Security } from "./client.js";
import type { Decision, EventType, LocalRule } from "./types.js";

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
    if (source && "header" in source) return withoutPort(h.get(source.header)?.split(",")[0]?.trim()) || undefined;
    if (source && "trustedProxies" in source) {
      const n = Math.max(1, Math.floor(source.trustedProxies));
      const hops = (h.get("x-forwarded-for") ?? "").split(",").map((x) => x.trim()).filter(Boolean);
      return withoutPort(hops[hops.length - n]);
    }
    const ip = (input as { ip?: unknown }).ip;
    return typeof ip === "string" && ip ? ip : undefined;
  } catch {
    return undefined;
  }
}

/** Some proxies append "ip:port": every connection would count as another address. */
function withoutPort(ip: string | undefined): string | undefined {
  return ip?.replace(/^(\d+\.\d+\.\d+\.\d+):\d+$/, "$1").replace(/^\[(.+)\]:\d+$/, "$1");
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

/**
 * Whether `match` covers a path. Routers may decode a path or ignore its case (/%61pi/login and
 * /API/login reach /api/login), so a path also matches when one of these forms does: a guard must
 * not be avoidable by spelling.
 */
export function pathMatches(match: ((pathname: string) => boolean) | undefined, pathname: string): boolean {
  if (!match || match(pathname)) return true;
  let decoded = pathname;
  try {
    decoded = decodeURIComponent(pathname);
  } catch {
    // malformed encoding: judge it as sent
  }
  return [decoded, decoded.toLowerCase()].some((p) => p !== pathname && match(p));
}

/** What the SDK records about a request: never the query string, body or cookies. */
export type RequestFields = { ip?: string; userAgent?: string; route: string; method: string; country?: string; embedded?: boolean; test?: string };

/** A cross-site subresource load (<img src="https://app/...">): Sec-Fetch-Site cross-site with mode no-cors or cors. */
export function isEmbedded(headers: Headers): boolean {
  const mode = headers.get("sec-fetch-mode");
  return headers.get("sec-fetch-site") === "cross-site" && (mode === "no-cors" || mode === "cors");
}

/** Headers of a Node.js request (IncomingMessage: lower-case names, string or string[] values). */
export type NodeHeaders = Record<string, string | string[] | undefined>;

export function toHeaders(h: NodeHeaders): Headers {
  const out = new Headers();
  for (const [k, v] of Object.entries(h)) {
    if (v === undefined) continue;
    try {
      for (const x of Array.isArray(v) ? v : [v]) out.append(k, x);
    } catch {
      // a header value Headers refuses: leave it out
    }
  }
  return out;
}

/**
 * Request fields from parts. `runtimeIp` is what the framework reports (Express/Fastify `req.ip`,
 * which follow their own trust-proxy setting; the socket address by default): used only when no
 * `clientIp` source is configured, like `request.ip` in the next adapter.
 */
export function fieldsOf(security: Security, headers: Headers, url: string | undefined, method: string | undefined, runtimeIp?: string): RequestFields {
  let route = "";
  try {
    // A path starting with "//" would be read as a host name, and hide what follows from the rules.
    route = new URL((url ?? "").replace(/^\/{2,}/, "/"), "http://localhost").pathname;
  } catch {
    // invalid URL: leave the route out
  }
  const ip = security.clientIp ? clientIp(headers, security.clientIp) : runtimeIp || undefined;
  const country = clientCountry(headers, security.country);
  const test = headers.get("x-pulseward-test");
  return { ip, userAgent: headers.get("user-agent") ?? undefined, route, method: (method ?? "GET").toUpperCase(), ...(country && { country }), ...(isEmbedded(headers) && { embedded: true }), ...(test && { test }) };
}

export type GuardOptions = Pick<CheckOptions, "userId" | "email" | "account" | "sessionCreatedAt" | "rules"> & {
  /** Overrides the IP taken from the request. */
  ip?: string | null;
};

/** Checks a request (and counts it for the hammering rule). Fails open. */
export async function guardFields(security: Security, info: RequestFields, opts: GuardOptions = {}): Promise<Decision> {
  if (opts.ip === undefined && !info.ip) {
    security.warnOnce("no-ip", "No client IP: set createSecurity({ clientIp }) for your deployment (see README, Client IP) or pass ip to guard(). Per-IP rules are off.");
  }
  return security.check({ ...info, ...opts, ip: opts.ip !== undefined ? opts.ip : info.ip, request: true });
}

/** The answer to a denied decision: 403 for the blocklist, countries, IP reputation and AI agents, else 429 with Retry-After. */
export function denial(d: Decision): { status: number; headers: Record<string, string>; body: string } {
  const headers: Record<string, string> = { "Content-Type": "application/json", "Cache-Control": "no-store" };
  if (d.reason === "test") return { status: 403, headers: { ...headers, "X-Pulseward-Test": "blocked" }, body: JSON.stringify({ error: "Forbidden", test: "Pulseward blocked this request: blocking works." }) };
  if (d.reason === "blocklist" || d.reason === "country" || d.reason === "reputation" || d.reason === "agent") return { status: 403, headers, body: JSON.stringify({ error: "Forbidden" }) };
  if (d.retryAfterSeconds) headers["Retry-After"] = String(d.retryAfterSeconds);
  return { status: 429, headers, body: JSON.stringify({ error: "Too many requests. Try again later." }) };
}

/**
 * Scanner tracking (/.env, /.git/, /wp-login.php, ...): reports the hit and, unless it is an
 * embedded cross-site subresource load, counts it toward the scanner block (counted before the
 * guard, so the request that trips the rule is refused). A refused hit is reported with outcome
 * blocked and the status it is answered with. Returns the guard's decision, or undefined when the
 * path is no scanner path or the hit was embedded.
 *
 * A browser loading a subresource for another site (<img src="https://app/.env">): a page could
 * embed scanner URLs to get its visitors blocked, so such a hit is reported with
 * attributes.embedded (the SDK does not count it; the platform only toward cross_site_probing,
 * findings without a block) but never blocks.
 * ponytail: any local weight lets a page with enough embeds block its visitors; a scanner faking
 * these headers skips the scanner rule but shows up as cross_site_probing.
 */
export async function trackScanner(security: Security, info: RequestFields, headers: Headers, rules?: LocalRule[]): Promise<Decision | undefined> {
  if (!isScannerPath(info.route)) return undefined;
  if (isEmbedded(headers)) {
    await security.track("access.scanner", { ...info, status: 404, embedded: true });
    return undefined;
  }
  let d = undefined as Decision | undefined;
  await security.track("access.scanner", { ...info, status: 404 }, async () => {
    d = await guardFields(security, info, { rules });
    return d.allowed ? {} : { outcome: "blocked", status: denial(d).status };
  });
  return d ?? guardFields(security, info, { rules }); // not tracked (shut down): still guarded
}

/** The event a handler's 401/403/429 answer is reported as (null for other statuses). */
export function deniedEvent(status: number): EventType | null {
  return status === 401 ? "access.unauthenticated" : status === 403 ? "access.denied" : status === 429 ? "rate.limited" : null;
}

/** The signed-in user: `sessionCreatedAt` (when their session was created) enables "require new sign-in". */
export type User = { userId?: string; email?: string; sessionCreatedAt?: Date | string | number | null } | null | undefined;

/** Resolves the user with the app's callback; errors count as no user. */
export async function resolveUser<R>(fn: ((req: R) => User | Promise<User>) | undefined, req: R): Promise<User> {
  try {
    return await fn?.(req);
  } catch {
    return undefined;
  }
}

/** Options every middleware adapter shares (next's securityProxy/withSecurity have their own). */
export type MiddlewareOptions<R> = {
  /** Paths to guard (default: every path). E.g. (p) => p.startsWith("/api/"). */
  match?: (pathname: string) => boolean;
  rules?: LocalRule[];
  /** Report and block scanner paths on every path, matched or not (default true). See trackScanner. */
  scanners?: boolean;
  /** Report 401/403/429 answers of guarded requests as access.unauthenticated / access.denied / rate.limited (default true). */
  reportDenied?: boolean;
  /**
   * Resolve the signed-in user for the guard and events (e.g. from the session), with
   * `sessionCreatedAt` so "require new sign-in" works. Errors are ignored.
   */
  user?: (req: R) => User | Promise<User>;
};

/**
 * The middleware adapters' request flow: scanner tracking (every path), path match, user, guard.
 * Returns the decision to deny with (`deny`), whether to sign the user out (`signOut`: the adapter
 * calls its signOut option, before denying), `guarded` (matched and checked: report its answer).
 */
export async function middlewareFlow<R>(
  security: Security,
  req: R,
  info: RequestFields,
  headers: Headers,
  opts: MiddlewareOptions<R>,
): Promise<{ deny?: Decision; signOut: boolean; guarded: boolean; user: User }> {
  if (opts.scanners !== false) {
    const d = await trackScanner(security, info, headers, opts.rules);
    if (d && !d.allowed) return { deny: d, signOut: false, guarded: false, user: undefined };
  }
  if (!pathMatches(opts.match, info.route)) return { signOut: false, guarded: false, user: undefined };
  const user = await resolveUser(opts.user, req);
  const d = await guardFields(security, info, { rules: opts.rules, userId: user?.userId, email: user?.email, sessionCreatedAt: user?.sessionCreatedAt });
  return { ...(!d.allowed && { deny: d }), signOut: !!d.signOut && !!user, guarded: true, user };
}

/** Reports a guarded request's denied answer (see deniedEvent). `auto` marks it: adaptive_probing ignores these (a user with an expired session trips them without probing). */
export function reportAnswer(security: Security, info: RequestFields, status: number, user: User) {
  const type = deniedEvent(status);
  if (type) void security.track(type, { ...info, status, userId: user?.userId, email: user?.email, attributes: { auto: true } });
}
