// SPDX-License-Identifier: MIT

/**
 * Fastify adapter: a plugin (onRequest and onResponse hooks for every route) or the hook alone.
 * Uses minimal structural types and never imports "fastify".
 *
 *   await app.register(securityPlugin(security, { user: (req) => req.user && { userId: req.user.id } }))
 *
 * Client IP: the configured `clientIp` source; without one Fastify's `request.ip` (which follows
 * its own `trustProxy` option, the socket address by default).
 */
import type { Security } from "./client.js";
import { denial, fieldsOf, guardFields, middlewareFlow, reportAnswer, toHeaders, type GuardOptions, type MiddlewareOptions, type NodeHeaders, type RequestFields, type User } from "./http.js";
import type { Decision } from "./types.js";

export type { GuardOptions } from "./http.js";

/** What the adapter reads of a FastifyRequest. */
export type FastifyRequest = { method: string; url: string; headers: NodeHeaders; ip?: string };

/** What the adapter uses of a FastifyReply. */
export type FastifyReply = {
  statusCode: number;
  code(status: number): FastifyReply;
  header(name: string, value: string): FastifyReply;
  send(body?: string): FastifyReply;
};

/** R: your request type, so callbacks can use it (`(req: FastifyRequest) => req.user`). */
export type FastifyOptions<R extends FastifyRequest = FastifyRequest> = MiddlewareOptions<R> & {
  /**
   * Sign the user out (their account is blocked, or Pulseward asks for a new sign-in): revoke their
   * sessions and answer, e.g. `(req, reply, user) => { revokeSessions(user.userId); return reply.redirect("/sign-in") }`.
   * Unset: a blocked account gets 403 and "require new sign-in" does nothing.
   */
  signOut?: (request: R, reply: FastifyReply, user: NonNullable<User>) => unknown;
};

/** Event fields of a request for the SDK's event methods: `security.loginFailed({ ...requestFields(security, request), email })`. */
export function requestFields(security: Security, request: FastifyRequest): RequestFields {
  return fieldsOf(security, toHeaders(request.headers), request.url, request.method, request.ip);
}

/** Checks a request, e.g. in a sign-in route with the email. Answer a denied decision with deny(). Fails open. */
export function guard(security: Security, request: FastifyRequest, opts: GuardOptions = {}): Promise<Decision> {
  return guardFields(security, requestFields(security, request), opts);
}

/** Sends the answer to a denied decision: 403 (blocklist, country) or 429 with Retry-After. Return its result from the handler or hook. */
export function deny(reply: FastifyReply, d: Decision): FastifyReply {
  const a = denial(d);
  reply.code(a.status);
  for (const [k, v] of Object.entries(a.headers)) reply.header(k, v);
  return reply.send(a.body);
}

/**
 * The hooks: `onRequest` reports and blocks scanners on every path and guards matching paths (a
 * denied request never reaches the handler); `onResponse` reports 401/403/429 answers of guarded
 * requests. Register both (securityPlugin does).
 */
export function securityHooks<R extends FastifyRequest>(security: Security, opts: FastifyOptions<R> = {}) {
  const guarded = new WeakMap<object, { info: RequestFields; user: User }>();
  return {
    onRequest: async (request: R, reply: FastifyReply) => {
      const headers = toHeaders(request.headers);
      const info = fieldsOf(security, headers, request.url, request.method, request.ip);
      const r = await middlewareFlow(security, request, info, headers, opts);
      if (r.signOut && r.user && opts.signOut) {
        await opts.signOut(request, reply, r.user);
        return reply;
      }
      if (r.deny) return deny(reply, r.deny);
      if (r.guarded && opts.reportDenied !== false) guarded.set(request, { info, user: r.user });
      return undefined;
    },
    onResponse: async (request: R, reply: FastifyReply) => {
      const g = guarded.get(request);
      if (g) reportAnswer(security, g.info, reply.statusCode, g.user);
    },
  };
}

// ponytail: `any` request: Fastify's real addHook signature is generic; a narrower one would refuse its instance.
type FastifyInstance = { addHook(name: "onRequest" | "onResponse", hook: (request: any, reply: any) => Promise<unknown>): unknown };

/**
 * A plugin adding the hooks to every route of the app (it skips Fastify's encapsulation, like
 * fastify-plugin does). For some routes only, use `match` or add securityHooks() in a scope.
 */
export function securityPlugin<R extends FastifyRequest>(security: Security, opts: FastifyOptions<R> = {}) {
  const hooks = securityHooks(security, opts);
  const plugin = async (app: FastifyInstance) => {
    app.addHook("onRequest", hooks.onRequest);
    app.addHook("onResponse", hooks.onResponse);
  };
  return Object.assign(plugin, { [Symbol.for("skip-override")]: true, [Symbol.for("fastify.display-name")]: "pulseward-security" });
}
