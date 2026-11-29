// SPDX-License-Identifier: MIT

import { describe, expect, it } from "vitest";
import { createSecurity } from "./client.js";
import * as express from "./express.js";
import * as fastify from "./fastify.js";
import * as hono from "./hono.js";
import type { WireEvent } from "./types.js";

const quiet = { warn: () => {} };
const embed = { "sec-fetch-site": "cross-site", "sec-fetch-mode": "no-cors" };

/** A client recording its events, enforcing, with small scanner and hammering limits. */
function setup(o: Parameters<typeof createSecurity>[0] = {}) {
  const got: WireEvent[] = [];
  const s = createSecurity({ mode: "enforce", rules: { scanner: { limit: 2 }, hammering: { limit: 3 } }, sink: (e) => void got.push(...e), logger: quiet, ...o });
  return { s, got };
}

// ---- Express / Connect ---------------------------------------------------------------------

type FakeRes = express.ExpressResponse & { headers: Record<string, string>; body?: string; finish: () => void; ended: Promise<void> };

function expressReq(path: string, headers: Record<string, string> = {}, ip = "5.5.5.5"): express.ExpressRequest {
  return { method: "get", url: path, originalUrl: path, headers: { "user-agent": "UA", ...headers }, ip };
}

function expressRes(): FakeRes {
  let done!: () => void;
  const listeners: (() => void)[] = [];
  const res: FakeRes = {
    statusCode: 200,
    headers: {},
    ended: new Promise((r) => (done = r)),
    setHeader(n, v) {
      res.headers[n.toLowerCase()] = v;
    },
    end(b) {
      res.body = b;
      done();
    },
    on(_e, fn) {
      listeners.push(fn);
    },
    finish: () => listeners.forEach((f) => f()),
  };
  return res;
}

/** Runs the middleware; resolves with "next" or "ended". */
function runExpress(mw: ReturnType<typeof express.securityMiddleware>, req: express.ExpressRequest, res: FakeRes) {
  return new Promise<"next" | "ended">((resolve) => {
    void res.ended.then(() => resolve("ended"));
    mw(req, res, () => resolve("next"));
  });
}

describe("express adapter", () => {
  it("uses req.ip without a clientIp source and the configured source otherwise; never the query", () => {
    const { s } = setup();
    const req = { method: "post", url: "/login?token=x", headers: { "x-forwarded-for": "6.6.6.6, 7.7.7.7", "user-agent": "UA" }, socket: { remoteAddress: "8.8.8.8" } };
    expect(express.requestFields(s, req)).toEqual({ ip: "8.8.8.8", userAgent: "UA", route: "/login", method: "POST" });
    expect(express.requestFields(s, { ...req, ip: "9.9.9.9" }).ip).toBe("9.9.9.9");
    const t = createSecurity({ logger: quiet, clientIp: { trustedProxies: 1 } });
    expect(express.requestFields(t, { ...req, ip: "9.9.9.9" }).ip).toBe("7.7.7.7");
  });

  it("guards, answers 429 with Retry-After and reports denied answers of guarded routes", async () => {
    const { s, got } = setup();
    const mw = express.securityMiddleware(s, { match: (p) => p.startsWith("/api/"), user: () => ({ userId: "u1" }) });
    const res = expressRes();
    expect(await runExpress(mw, expressReq("/api/a"), res)).toBe("next");
    res.statusCode = 403;
    res.finish();
    expect(await runExpress(mw, expressReq("/about"), expressRes())).toBe("next"); // not matched: not counted
    await runExpress(mw, expressReq("/api/a"), expressRes());
    const denied = expressRes();
    expect(await runExpress(mw, expressReq("/api/a"), denied)).toBe("ended");
    expect(denied.statusCode).toBe(429);
    expect(denied.headers["retry-after"]).toBe("300");
    await s.flush();
    expect(got.find((e) => e.type === "access.denied")).toMatchObject({ actor: { id: "u1" }, route: "/api/a", status: 403, ip: "5.5.5.5" });
    expect(got.some((e) => e.type === "detection.hammering")).toBe(true);
  });

  it("reports scanners on every path, blocks the IP but not for embedded subresource loads", async () => {
    const { s, got } = setup();
    const mw = express.securityMiddleware(s, { match: () => false });
    for (let i = 0; i < 3; i++) expect(await runExpress(mw, expressReq("/.env", embed), expressRes())).toBe("next");
    expect(await runExpress(mw, expressReq("/.env"), expressRes())).toBe("next");
    const res = expressRes();
    expect(await runExpress(mw, expressReq("/wp-login.php"), res)).toBe("ended");
    expect(res.statusCode).toBe(429);
    await s.flush();
    expect(got.filter((e) => e.type === "access.scanner").map((e) => e.attributes?.embedded ?? false)).toEqual([true, true, true, false, false]);
  });

  it("guard() and deny() for a route handler; blocklist answers 403", async () => {
    const { s } = setup({ endpoint: "https://pw.test/ingest/security", key: "k", fetch: (async () =>
      new Response(JSON.stringify({ version: 1, mode: "monitor", refreshSeconds: 60, rules: {}, blocklist: [{ kind: "account", value: "u2" }], allowlist: [], stepUp: [] }))) as typeof fetch });
    await s.refreshPolicy();
    const d = await express.guard(s, expressReq("/login"), { userId: "u2" });
    expect(d).toMatchObject({ allowed: false, reason: "blocklist" });
    const res = expressRes();
    express.deny(res, d);
    expect(res.statusCode).toBe(403);
    expect(JSON.parse(res.body!)).toEqual({ error: "Forbidden" });
    await s.shutdown();
  });
});

// ---- Fastify -------------------------------------------------------------------------------

function fastifyReply() {
  const reply = {
    statusCode: 200,
    headers: {} as Record<string, string>,
    sent: undefined as string | undefined,
    code(n: number) {
      reply.statusCode = n;
      return reply;
    },
    header(k: string, v: string) {
      reply.headers[k.toLowerCase()] = v;
      return reply;
    },
    send(b?: string) {
      reply.sent = b;
      return reply;
    },
  };
  return reply;
}

const fastifyReq = (url: string, headers: Record<string, string> = {}): fastify.FastifyRequest => ({ method: "GET", url, headers: { "user-agent": "UA", ...headers }, ip: "5.5.5.5" });

describe("fastify adapter", () => {
  it("onRequest guards and denies, onResponse reports denied answers", async () => {
    const { s, got } = setup();
    const h = fastify.securityHooks(s, { user: () => ({ email: "a@b.c" }) });
    const ok = fastifyReq("/api/a?x=1");
    const reply = fastifyReply();
    expect(await h.onRequest(ok, reply)).toBeUndefined();
    reply.statusCode = 401;
    await h.onResponse(ok, reply);
    await h.onRequest(fastifyReq("/api/a"), fastifyReply());
    const denied = fastifyReply();
    expect(await h.onRequest(fastifyReq("/api/a"), denied)).toBe(denied);
    expect(denied.statusCode).toBe(429);
    expect(denied.headers["retry-after"]).toBe("300");
    await s.flush();
    const unauth = got.find((e) => e.type === "access.unauthenticated");
    expect(unauth).toMatchObject({ route: "/api/a", status: 401, ip: "5.5.5.5" });
    expect(unauth?.actor?.emailHash).toHaveLength(64);
  });

  it("blocks scanners except embedded loads, and the plugin skips encapsulation", async () => {
    const { s } = setup();
    const h = fastify.securityHooks(s, { match: () => false });
    for (let i = 0; i < 3; i++) expect(await h.onRequest(fastifyReq("/.git/config", embed), fastifyReply())).toBeUndefined();
    expect(await h.onRequest(fastifyReq("/.env"), fastifyReply())).toBeUndefined();
    const r = fastifyReply();
    await h.onRequest(fastifyReq("/.env"), r);
    expect(r.statusCode).toBe(429);
    const plugin = fastify.securityPlugin(s);
    const hooks: string[] = [];
    await plugin({ addHook: (n) => void hooks.push(n) });
    expect(hooks).toEqual(["onRequest", "onResponse"]);
    expect((plugin as unknown as Record<symbol, unknown>)[Symbol.for("skip-override")]).toBe(true);
  });

  it("signOut answers a blocked account with the app's reply", async () => {
    const s = createSecurity({ logger: quiet, endpoint: "https://pw.test/ingest/security", key: "k", fetch: (async () =>
      new Response(JSON.stringify({ version: 1, mode: "monitor", refreshSeconds: 60, rules: {}, blocklist: [{ kind: "account", value: "u9" }], allowlist: [], stepUp: [] }))) as typeof fetch });
    await s.refreshPolicy();
    const h = fastify.securityHooks(s, { user: () => ({ userId: "u9" }), signOut: (_req, reply) => reply.code(401).send("signed out") });
    const r = fastifyReply();
    expect(await h.onRequest(fastifyReq("/api/a"), r)).toBe(r);
    expect(r.sent).toBe("signed out");
    await s.shutdown();
  });
});

// ---- Hono ----------------------------------------------------------------------------------

const honoCtx = (path: string, headers: Record<string, string> = {}): hono.HonoContext => ({
  req: { raw: new Request(`https://app.test${path}`, { headers: { "user-agent": "UA", "cf-connecting-ip": "5.5.5.5", ...headers } }) },
  res: new Response(null),
});

describe("hono adapter", () => {
  it("reads the IP from the configured source or remoteIp, guards and reports", async () => {
    const { s, got } = setup({ clientIp: { header: "cf-connecting-ip" } });
    const mw = hono.securityMiddleware(s, { match: (p) => p.startsWith("/api/") });
    const c = honoCtx("/api/a");
    let calls = 0;
    expect(
      await mw(c, async () => {
        calls++;
        c.res = new Response("no", { status: 403 });
      }),
    ).toBeUndefined();
    await mw(honoCtx("/api/a"), async () => void calls++);
    const denied = await mw(honoCtx("/api/a"), async () => void calls++);
    expect(denied!.status).toBe(429);
    expect(calls).toBe(2);
    await s.flush();
    expect(got.find((e) => e.type === "access.denied")).toMatchObject({ ip: "5.5.5.5", route: "/api/a", status: 403 });
    // Without a source, only remoteIp (e.g. getConnInfo) gives an IP; the header is not trusted.
    const t = createSecurity({ logger: quiet });
    expect(hono.requestFields(t, honoCtx("/x")).ip).toBeUndefined();
    expect(hono.requestFields(t, honoCtx("/x"), { remoteIp: () => "4.4.4.4" }).ip).toBe("4.4.4.4");
  });

  it("blocks scanners except embedded loads; guard() returns a response when denied", async () => {
    const { s } = setup({ clientIp: { header: "cf-connecting-ip" } });
    const mw = hono.securityMiddleware(s, { match: () => false });
    const next = async () => {};
    for (let i = 0; i < 3; i++) expect(await mw(honoCtx("/.env", embed), next)).toBeUndefined();
    expect(await mw(honoCtx("/.env"), next)).toBeUndefined();
    expect((await mw(honoCtx("/.aws/credentials"), next))!.status).toBe(429);
    const g = await hono.guard(s, honoCtx("/login"));
    expect(g.allowed).toBe(false);
    expect(g.response!.status).toBe(429);
  });
});
