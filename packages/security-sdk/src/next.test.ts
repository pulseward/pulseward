// SPDX-License-Identifier: MIT

import { describe, expect, it } from "vitest";
import { createSecurity } from "./client.js";
import { clientIp, guard, requestInfo, securityProxy, withSecurity } from "./next.js";
import type { WireEvent } from "./types.js";

const quiet = { warn: () => {} };
const req = (path: string, headers: Record<string, string> = {}, method = "GET") =>
  new Request(`https://app.test${path}`, { method, headers: { "x-forwarded-for": "4.4.4.4, 10.0.0.1", "user-agent": "UA", ...headers } });

describe("next adapter", () => {
  it("reads the client IP and request info without the query", () => {
    // Spoofed headers: a client prepends fake entries; only the proxy-appended rightmost ones count.
    const spoofed = new Headers({ "x-forwarded-for": "6.6.6.6, 1.1.1.1 , 2.2.2.2", "x-real-ip": "7.7.7.7", "cf-connecting-ip": "8.8.8.8" });
    expect(clientIp(spoofed)).toBeUndefined(); // nothing configured: no header is trusted
    expect(clientIp(spoofed, { trustedProxies: 1 })).toBe("2.2.2.2");
    expect(clientIp(spoofed, { trustedProxies: 2 })).toBe("1.1.1.1");
    expect(clientIp(new Headers({ "x-forwarded-for": "2.2.2.2" }), { trustedProxies: 2 })).toBeUndefined();
    expect(clientIp(spoofed, { header: "cf-connecting-ip" })).toBe("8.8.8.8");
    expect(clientIp(spoofed, (h) => h.get("x-real-ip"))).toBe("7.7.7.7");
    expect(clientIp(Object.assign(new Request("https://a.test"), { ip: "9.9.9.9" }))).toBe("9.9.9.9");
    expect(requestInfo(req("/api/x?token=secret", {}, "POST"), { trustedProxies: 1 })).toEqual({ ip: "10.0.0.1", userAgent: "UA", route: "/api/x", method: "POST" });
  });

  it("guard counts requests for hammering and answers 429 with Retry-After in enforce mode", async () => {
    const s = createSecurity({ mode: "enforce", rules: { hammering: { limit: 2 } }, logger: quiet, clientIp: { trustedProxies: 2 } });
    expect((await guard(s, req("/api/a"))).response).toBeUndefined();
    const g = await guard(s, req("/api/a"));
    expect(g).toMatchObject({ allowed: false, rule: "hammering" });
    expect(g.response!.status).toBe(429);
    expect(g.response!.headers.get("Retry-After")).toBe("300");
  });

  it("withSecurity blocks before the handler and reports denied answers", async () => {
    const got: WireEvent[] = [];
    const s = createSecurity({ mode: "enforce", rules: { hammering: { limit: 3 } }, sink: (e) => void got.push(...e), logger: quiet, clientIp: { trustedProxies: 2 } });
    let calls = 0;
    const handler = withSecurity(s, async () => {
      calls++;
      return new Response("no", { status: 403 });
    }, { user: () => ({ userId: "u7" }) });
    expect((await handler(req("/api/admin"), {})).status).toBe(403);
    await handler(req("/api/admin"), {});
    expect((await handler(req("/api/admin"), {})).status).toBe(429);
    expect(calls).toBe(2);
    await s.flush();
    expect(got.filter((e) => e.type === "access.denied")).toHaveLength(2);
    expect(got.find((e) => e.type === "access.denied")).toMatchObject({ actor: { id: "u7" }, route: "/api/admin", status: 403, ip: "4.4.4.4" });
    expect(got.some((e) => e.type === "detection.hammering")).toBe(true);
  });

  it("securityProxy only guards matching paths; blocklisted IPs get 403 even in monitor mode", async () => {
    const s = createSecurity({ logger: quiet, clientIp: { trustedProxies: 2 }, endpoint: "https://pw.test/ingest/security", key: "k", policySync: true, fetch: (async () =>
      new Response(JSON.stringify({ version: 1, mode: "monitor", refreshSeconds: 60, rules: {}, blocklist: [{ kind: "ip", value: "4.4.4.4" }], allowlist: [], stepUp: [] }), { status: 200 })) as typeof fetch });
    await s.refreshPolicy();
    const proxy = securityProxy(s, { match: (p) => p.startsWith("/api/") });
    expect(await proxy(req("/about"))).toBeUndefined();
    expect((await proxy(req("/api/x")))!.status).toBe(403);
    await s.shutdown();
  });

  it("never trusts a spoofed header for the allowlist", async () => {
    const s = createSecurity({ logger: quiet, endpoint: "https://pw.test/ingest/security", key: "k", fetch: (async () =>
      new Response(JSON.stringify({ version: 1, mode: "enforce", refreshSeconds: 60, rules: {}, blocklist: [{ kind: "account", value: "u1" }], allowlist: [{ kind: "ip", value: "4.4.4.4" }], stepUp: [] }), { status: 200 })) as typeof fetch });
    await s.refreshPolicy();
    expect(await s.check({ ip: "4.4.4.4", userId: "u1" })).toMatchObject({ allowed: true });
    expect(await s.check({ ip: "4.4.4.4", userId: "u1", ipTrusted: false })).toMatchObject({ allowed: false, reason: "blocklist" });
    // Without a configured source the adapter reads no header, so a forged X-Forwarded-For gets nothing.
    const warns: string[] = [];
    const t = createSecurity({ logger: { warn: (m) => void warns.push(m) } });
    expect((await guard(t, req("/x", { "x-forwarded-for": "4.4.4.4" }))).allowed).toBe(true);
    await guard(t, req("/x"));
    expect(warns.filter((w) => w.includes("No client IP"))).toHaveLength(1);
    await s.shutdown();
  });
});

/** A client whose platform answers every policy poll with `p` (events are accepted and dropped). */
const withPolicy = (p: Record<string, unknown>, o: Parameters<typeof createSecurity>[0] = {}) =>
  createSecurity({
    endpoint: "https://pw.test/ingest/security",
    key: "k",
    logger: quiet,
    clientIp: { trustedProxies: 1 },
    fetch: async (url) => new Response(JSON.stringify(String(url).endsWith("/v1/policy") ? { version: 1, ...p } : {})),
    ...o,
  });

describe("next adapter: scanners, countries, step-up", () => {
  it("securityProxy reports scanner paths outside its match and blocks the IP", async () => {
    const got: WireEvent[] = [];
    const s = createSecurity({ mode: "enforce", rules: { scanner: { limit: 2 } }, sink: (e) => void got.push(...e), logger: quiet, clientIp: { trustedProxies: 1 } });
    const proxy = securityProxy(s, { match: (p) => p.startsWith("/api/") });
    // A cross-site page embedding scanner URLs must not get its visitors blocked: reported, not counted.
    const embed = { "sec-fetch-site": "cross-site", "sec-fetch-mode": "no-cors", "sec-fetch-dest": "image" };
    for (let i = 0; i < 3; i++) expect(await proxy(req("/wp-login.php", embed))).toBeUndefined();
    expect(await proxy(req("/.env"))).toBeUndefined();
    expect((await proxy(req("/.git/config")))!.status).toBe(429);
    expect((await proxy(req("/api/x")))!.status).toBe(429); // the IP is blocked everywhere now
    await s.flush();
    const scans = got.filter((e) => e.type === "access.scanner");
    expect(scans.map((e) => e.route)).toEqual(["/wp-login.php", "/wp-login.php", "/wp-login.php", "/.env", "/.git/config"]);
    expect(scans.map((e) => e.attributes?.embedded ?? false)).toEqual([true, true, true, false, false]);
    // the refused one says so, with the status it was answered with
    expect(scans.map((e) => [e.outcome, e.status])).toEqual([...Array(4).fill([undefined, 404]), ["blocked", 429]]);
    await s.shutdown();
  });

  it("securityProxy: sec-fetch-site alone (or on a navigation) does not skip scanner blocking", async () => {
    const s = createSecurity({ mode: "enforce", rules: { scanner: { limit: 2 } }, logger: quiet, clientIp: { trustedProxies: 1 } });
    const proxy = securityProxy(s);
    expect(await proxy(req("/.env", { "sec-fetch-site": "cross-site" }))).toBeUndefined();
    expect((await proxy(req("/.git/config", { "sec-fetch-site": "cross-site", "sec-fetch-mode": "navigate" })))!.status).toBe(429);
    await s.shutdown();
    await s.shutdown();
  });

  it("reads the country only from the configured header and refuses blocked countries", async () => {
    expect(requestInfo(req("/a", { "cf-ipcountry": "t1" }), undefined, { header: "cf-ipcountry" })).toMatchObject({ country: "T1" });
    expect(requestInfo(req("/a", { "cf-ipcountry": "T1" }))).not.toHaveProperty("country");
    expect(requestInfo(req("/a", { "cf-ipcountry": "XX" }), undefined, { header: "cf-ipcountry" })).not.toHaveProperty("country");
    const s = withPolicy({ countriesAction: "block", blockCountries: ["T1"] }, { country: { header: "cf-ipcountry" } });
    await s.refreshPolicy();
    expect(await guard(s, req("/api/a", { "cf-ipcountry": "AT" }))).toMatchObject({ allowed: true });
    const g = await guard(s, req("/api/a", { "cf-ipcountry": "T1" }));
    expect(g).toMatchObject({ allowed: false, reason: "country" });
    expect(g.response!.status).toBe(403);
    await s.shutdown();
  });

  it("refuses a guarded request with the policy's test token, reports it, and counts guarded requests", async () => {
    const got: WireEvent[] = [];
    const sent: Record<string, string>[] = [];
    const s = withPolicy(
      { testToken: "t0k" },
      {
        sink: (e) => void got.push(...e),
        fetch: async (url, init) => {
          if (String(url).endsWith("/v1/policy")) {
            sent.push(init?.headers as Record<string, string>);
            return new Response(JSON.stringify({ version: 1, testToken: "t0k", allowlist: [{ kind: "ip", value: "4.4.4.4" }, { kind: "ip", value: "10.0.0.1" }] }));
          }
          return new Response("{}");
        },
      },
    );
    await s.refreshPolicy();
    expect(sent[0]!["X-Pulseward-Guarded"]).toBe("0");
    expect(await guard(s, req("/api/a", { "x-pulseward-test": "wrong" }))).toMatchObject({ allowed: true });
    const g = await guard(s, req("/api/a", { "x-pulseward-test": "t0k" })); // from the allowlisted IP too
    expect(g).toMatchObject({ allowed: false, reason: "test" });
    expect(g.response!.status).toBe(403);
    expect(g.response!.headers.get("x-pulseward-test")).toBe("blocked");
    await s.refreshPolicy();
    expect(sent[1]!["X-Pulseward-Guarded"]).toBe("2");
    await s.shutdown();
    expect(got.find((e) => e.type === "access.blocked")).toMatchObject({ status: 403, attributes: { reason: "test" } });
  });

  it("withSecurity and securityProxy sign out a blocked account or an old session", async () => {
    const since = new Date().toISOString();
    const s = withPolicy({ blocklist: [{ kind: "account", value: "u7" }], stepUp: [{ kind: "account", value: "u9", since }] });
    await s.refreshPolicy();
    const signOut = (_r: Request, u: { userId?: string }) => new Response(u.userId, { status: 401 });
    const as = (userId: string, sessionCreatedAt?: number) => ({ user: () => ({ userId, sessionCreatedAt }), signOut });
    const ok = async () => new Response("ok");
    const old = await withSecurity(s, ok, as("u9", Date.now() - 60_000))(req("/api/a"), {});
    expect([old.status, await old.text()]).toEqual([401, "u9"]);
    expect((await withSecurity(s, ok, as("u9", Date.now() + 60_000))(req("/api/a"), {})).status).toBe(200);
    expect((await securityProxy(s, as("u7"))(req("/api/a")))!.status).toBe(401);
    // Without signOut, a blocked account is refused as before.
    expect((await securityProxy(s, { user: () => ({ userId: "u7" }) })(req("/api/a")))!.status).toBe(403);
    expect(await securityProxy(s, as("u1"))(req("/api/a"))).toBeUndefined();
    await s.shutdown();
  });
});
