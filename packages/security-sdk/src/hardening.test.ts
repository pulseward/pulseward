// SPDX-License-Identifier: MIT

import { describe, expect, it } from "vitest";
import { createSecurity } from "./client.js";
import { DEFAULT_POLICY, Engine } from "./engine.js";
import { clientIp, pathMatches } from "./http.js";
import type { PolicyEntry, WireEvent } from "./types.js";

const T = Date.parse("2026-12-21T12:00:00Z");
const entry = (kind: PolicyEntry["kind"], value: string, o: Partial<PolicyEntry> = {}) => ({ kind, value, expiresAt: null, ...o }) as PolicyEntry;

describe("policy lists", () => {
  const list = [
    entry("ip", "203.0.113.7", { id: "expired", expiresAt: "2026-12-21T11:00:00Z" }),
    entry("cidr", "203.0.113.0/24", { id: "net4" }),
    entry("ip", "203.0.113.7", { id: "later" }),
    entry("cidr", "2001:db8:1:2::/64", { id: "net6" }),
    entry("account", "u1", { id: "acct", exceptKnownIps: true }),
    entry("cidr", "198.51.100.0/33", { id: "bad" }),
  ];
  const engine = () => {
    const e = new Engine();
    e.setPolicy({ ...DEFAULT_POLICY, blocklist: list, allowlist: [entry("cidr", "10.0.0.0/8")] });
    return e;
  };

  it("finds the first active entry of every kind, and nothing else", () => {
    const e = engine();
    expect(e.decide({ ip: "203.0.113.7" }, T)).toMatchObject({ allowed: false, actionId: "net4" });
    expect(e.decide({ ip: "::ffff:203.0.113.9" }, T)).toMatchObject({ allowed: false, actionId: "net4" });
    expect(e.decide({ ip: "2001:db8:1:2:ffff::1" }, T)).toMatchObject({ allowed: false, actionId: "net6" });
    expect(e.decide({ ip: "2001:db8:1:3::1" }, T)).toEqual({ allowed: true });
    expect(e.decide({ ip: "198.51.100.1" }, T)).toEqual({ allowed: true });
    expect(e.decide({ ip: "10.1.2.3", accounts: ["u1"] }, T)).toEqual({ allowed: true });
  });

  it("spares known IPs of an account only where the entry says so", () => {
    const e = engine();
    expect(e.decide({ ip: "8.8.8.8", accounts: ["u1"] }, T)).toMatchObject({ allowed: false, signOut: true });
    e.remember(["u1"], "8.8.8.8", T);
    expect(e.decide({ ip: "8.8.8.8", accounts: ["u1"] }, T)).toEqual({ allowed: true });
  });

  it("costs about the same with a long list", () => {
    const e = new Engine();
    e.setPolicy({ ...DEFAULT_POLICY, blocklist: Array.from({ length: 20_000 }, (_, i) => entry("ip", `100.${i >> 16}.${(i >> 8) & 255}.${i & 255}`)) });
    const t0 = performance.now();
    for (let i = 0; i < 500; i++) e.decide({ ip: "8.8.8.8" }, T);
    expect(performance.now() - t0).toBeLessThan(2000); // a scan of the list took over 10 s
  });
});

describe("requests of strangers", () => {
  it("a page embedding failing URLs does not get its visitors blocked", async () => {
    const s = createSecurity({ mode: "enforce", logger: { warn: () => {} }, sink: () => {} });
    for (let i = 0; i < 40; i++) await s.track("access.unauthenticated", { ip: "9.9.9.9", route: "/api/x", embedded: true });
    expect(await s.check({ ip: "9.9.9.9" })).toEqual({ allowed: true });
    for (let i = 0; i < 40; i++) await s.track("access.unauthenticated", { ip: "9.9.9.8", route: "/api/x" });
    expect(await s.check({ ip: "9.9.9.8" })).toMatchObject({ allowed: false, rule: "probing" });
  });

  it("keeps account IDs, routes and user agents short", async () => {
    const got: WireEvent[] = [];
    const s = createSecurity({ logger: { warn: () => {} }, sink: (e) => void got.push(...e) });
    await s.loginFailed({ userId: "u".repeat(5000), route: `/${"r".repeat(5000)}`, userAgent: "a".repeat(5000) });
    await s.flush();
    expect(got[0]).toMatchObject({ actor: { id: "u".repeat(200) }, route: `/${"r".repeat(299)}`, userAgent: "a".repeat(512) });
  });

  it("a cut-off emoji stays valid JSON text", async () => {
    const got: WireEvent[] = [];
    const s = createSecurity({ logger: { warn: () => {} }, sink: (e) => void got.push(...e) });
    await s.loginFailed({ userId: `${"u".repeat(199)}😀` });
    await s.flush();
    expect(got[0]!.actor!.id!.length).toBeLessThanOrEqual(200);
  });
});

it("a guard cannot be avoided by spelling the path differently", () => {
  const api = (p: string) => p.startsWith("/api/");
  for (const p of ["/api/login", "/API/login", "/%61pi/login", "/%41PI/login"]) expect(pathMatches(api, p), p).toBe(true);
  for (const p of ["/", "/about", "/%zz", "/apis"]) expect(pathMatches(api, p), p).toBe(false);
  expect(pathMatches(undefined, "/x")).toBe(true);
});

it("drops the port some proxies append to an address", () => {
  const ip = (v: string) => clientIp(new Headers({ "x-forwarded-for": v }), { trustedProxies: 1 });
  expect(ip("1.1.1.1, 203.0.113.7:51234")).toBe("203.0.113.7");
  expect(ip("[2001:db8::1]:443")).toBe("2001:db8::1");
  expect(ip("2001:db8::1")).toBe("2001:db8::1");
  expect(clientIp(new Headers({ "x-real-ip": "203.0.113.7:1" }), { header: "x-real-ip" })).toBe("203.0.113.7");
});
