// SPDX-License-Identifier: MIT

/**
 * Express adapter, also for Connect-style middleware (`(req, res, next)` on Node's http server).
 * Uses minimal structural types and never imports "express".
 *
 *   app.use(securityMiddleware(security, { user: (req) => req.user && { userId: req.user.id } }))
 *
 * Client IP: the configured `clientIp` source; without one Express's `req.ip` (which follows its
 * own "trust proxy" setting, the socket address by default), on plain Node the socket address.
 */
import type { Security } from "./client.js";
import { denial, fieldsOf, guardFields, middlewareFlow, reportAnswer, toHeaders, type GuardOptions, type MiddlewareOptions, type NodeHeaders, type RequestFields, type User } from "./http.js";
import type { Decision } from "./types.js";

export type { GuardOptions } from "./http.js";

/** What the adapter reads of a request (Express Request or Node IncomingMessage). */
export type ExpressRequest = {
  method?: string;
  url?: string;
  /** Express: the URL before routers stripped their mount path. */
  originalUrl?: string;
  headers: NodeHeaders;
  ip?: string;
  socket?: { remoteAddress?: string };
};

/** What the adapter uses of a response (Express Response or Node ServerResponse). */
export type ExpressResponse = {
  statusCode: number;
  headersSent?: boolean;
  setHeader(name: string, value: string): unknown;
  end(body?: string): unknown;
  on?(event: "finish", listener: () => void): unknown;
};

export type ExpressNext = (err?: unknown) => void;

/** R, S: your request and response types, so callbacks can use them (`(req: Request) => req.user`). */
export type ExpressOptions<R extends ExpressRequest = ExpressRequest, S extends ExpressResponse = ExpressResponse> = MiddlewareOptions<R> & {
  /**
   * Sign the user out (their account is blocked, or Pulseward asks for a new sign-in): revoke their
   * sessions and answer, e.g. `(req, res, user) => { revokeSessions(user.userId); res.redirect("/sign-in") }`.
   * Unset: a blocked account gets 403 and "require new sign-in" does nothing.
   */
  signOut?: (req: R, res: S, user: NonNullable<User>) => void | Promise<void>;
};

/** Event fields of a request for the SDK's event methods: `security.loginFailed({ ...requestFields(security, req), email })`. */
export function requestFields(security: Security, req: ExpressRequest): RequestFields {
  return fieldsOf(security, toHeaders(req.headers), req.originalUrl ?? req.url, req.method, req.ip ?? req.socket?.remoteAddress);
}

/** Checks a request, e.g. in a sign-in route with the email. Answer a denied decision with deny(). Fails open. */
export function guard(security: Security, req: ExpressRequest, opts: GuardOptions = {}): Promise<Decision> {
  return guardFields(security, requestFields(security, req), opts);
}

/** Sends the answer to a denied decision: 403 (blocklist, country) or 429 with Retry-After. */
export function deny(res: ExpressResponse, d: Decision): void {
  const a = denial(d);
  res.statusCode = a.status;
  for (const [k, v] of Object.entries(a.headers)) res.setHeader(k, v);
  res.end(a.body);
}

/**
 * Middleware: reports and blocks scanners on every path, guards matching paths (a denied request
 * never reaches the next handler) and reports their 401/403/429 answers. The user callback fails
 * open; an error of the signOut callback goes to next(err).
 */
export function securityMiddleware<R extends ExpressRequest, S extends ExpressResponse>(security: Security, opts: ExpressOptions<R, S> = {}) {
  return (req: R, res: S, next: ExpressNext): void => {
    void (async () => {
      const headers = toHeaders(req.headers);
      const info = fieldsOf(security, headers, req.originalUrl ?? req.url, req.method, req.ip ?? req.socket?.remoteAddress);
      const r = await middlewareFlow(security, req, info, headers, opts);
      if (r.signOut && r.user && opts.signOut) return opts.signOut(req, res, r.user);
      if (r.deny) return deny(res, r.deny);
      if (r.guarded && opts.reportDenied !== false) res.on?.("finish", () => reportAnswer(security, info, res.statusCode, r.user));
      next();
    })().catch(next);
  };
}
