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
