import { describe, expect, it } from "vitest";
import { createSecurity } from "./client.js";
import { clientIp, guard, requestInfo, securityProxy, withSecurity } from "./next.js";
import type { WireEvent } from "./types.js";

const quiet = { warn: () => {} };
const req = (path: string, headers: Record<string, string> = {}, method = "GET") =>
  new Request(`https://app.test${path}`, { method, headers: { "x-forwarded-for": "4.4.4.4, 10.0.0.1", "user-agent": "UA", ...headers } });

describe("next adapter", () => {
  it("reads the client IP and request info without the query", () => {
    expect(clientIp(new Headers({ "x-forwarded-for": " 1.1.1.1 , 2.2.2.2" }))).toBe("1.1.1.1");
    expect(clientIp(new Headers({ "x-real-ip": "3.3.3.3" }))).toBe("3.3.3.3");
    expect(clientIp(new Headers({ "cf-connecting-ip": "5.5.5.5" }))).toBe("5.5.5.5");
    expect(clientIp(new Headers())).toBeUndefined();
    expect(requestInfo(req("/api/x?token=secret", {}, "POST"))).toEqual({ ip: "4.4.4.4", userAgent: "UA", route: "/api/x", method: "POST" });
  });

  it("guard counts requests for hammering and answers 429 with Retry-After in enforce mode", async () => {
    const s = createSecurity({ mode: "enforce", rules: { hammering: { limit: 2 } }, logger: quiet });
    expect((await guard(s, req("/api/a"))).response).toBeUndefined();
    const g = await guard(s, req("/api/a"));
    expect(g).toMatchObject({ allowed: false, rule: "hammering" });
    expect(g.response!.status).toBe(429);
    expect(g.response!.headers.get("Retry-After")).toBe("300");
  });

  it("withSecurity blocks before the handler and reports denied answers", async () => {
    const got: WireEvent[] = [];
    const s = createSecurity({ mode: "enforce", rules: { hammering: { limit: 3 } }, sink: (e) => void got.push(...e), logger: quiet });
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
    const s = createSecurity({ logger: quiet, endpoint: "https://pw.test/ingest/security", key: "k", policySync: true, fetch: (async () =>
      new Response(JSON.stringify({ version: 1, mode: "monitor", refreshSeconds: 60, rules: {}, blocklist: [{ kind: "ip", value: "4.4.4.4" }], allowlist: [], stepUp: [] }), { status: 200 })) as typeof fetch });
    await s.refreshPolicy();
    const proxy = securityProxy(s, { match: (p) => p.startsWith("/api/") });
    expect(await proxy(req("/about"))).toBeUndefined();
    expect((await proxy(req("/api/x")))!.status).toBe(403);
    await s.shutdown();
  });
});
