// SPDX-License-Identifier: MIT

import { describe, expect, it } from "vitest";
import { createSecurity } from "./client.js";
import { DEFAULT_RULES } from "./engine.js";
import { fieldsOf } from "./http.js";
import type { SecurityOptions } from "./client.js";
import type { WireEvent } from "./types.js";

const local = (o: SecurityOptions = {}) => {
  const got: WireEvent[] = [];
  const s = createSecurity({ mode: "enforce", logger: { warn: () => {} }, sink: (e) => void got.push(...e), ...o });
  return { s, got };
};
const miss = (s: ReturnType<typeof createSecurity>, ip: string, n: number, from = 0) =>
  Promise.all(Array.from({ length: n }, (_, i) => s.track("access.not_found", { ip, route: `/r${from + i}?q=${i}` })));

describe("adaptive_probing", () => {
  it("has the platform defaults", () => {
    expect(DEFAULT_RULES.adaptive_probing).toEqual({ enabled: true, limit: 15, windowSeconds: 120, blockSeconds: 3600 });
  });

  it("blocks the IP at the 15th distinct failing route and reports a detection", async () => {
    const { s, got } = local();
    await miss(s, "5.5.5.5", 14);
    expect(await s.check({ ip: "5.5.5.5" })).toEqual({ allowed: true });
    await miss(s, "5.5.5.5", 1, 14);
    expect(await s.check({ ip: "5.5.5.5" })).toMatchObject({ allowed: false, reason: "rule", rule: "adaptive_probing" });
    await s.flush();
    expect(got.map((e) => e.type)).toContain("detection.adaptive_probing");
  });

  it("repeating a route (query ignored) does not raise the count", async () => {
    const { s } = local();
    for (let i = 0; i < 40; i++) await s.track("access.not_found", { ip: "6.6.6.6", route: `/same?x=${i}` });
    expect(await s.check({ ip: "6.6.6.6", rules: ["adaptive_probing"] })).toEqual({ allowed: true });
  });

  it("scanner hits count, embedded ones do not", async () => {
    const { s } = local({ rules: { scanner: { enabled: false }, probing: { enabled: false } } });
    for (let i = 0; i < 20; i++) await s.track("access.scanner", { ip: "8.8.8.8", route: `/a${i}.php`, attributes: { embedded: true } });
    expect(await s.check({ ip: "8.8.8.8" })).toEqual({ allowed: true });
    for (let i = 0; i < 15; i++) await s.track("access.scanner", { ip: "8.8.4.4", route: `/a${i}.php` });
    expect(await s.check({ ip: "8.8.4.4" })).toMatchObject({ allowed: false, rule: "adaptive_probing" });
  });

  it("embedded cross-site loads of any probing type do not count", async () => {
    const { s } = local({ rules: { probing: { enabled: false } } });
    for (let i = 0; i < 20; i++) await s.track("access.not_found", { ip: "7.7.7.7", route: `/e${i}`, embedded: true });
    for (let i = 0; i < 20; i++) await s.track("access.denied", { ip: "7.7.7.7", route: `/d${i}`, attributes: { embedded: true } });
    expect(await s.check({ ip: "7.7.7.7" })).toEqual({ allowed: true });
  });

  it("requestFields marks cross-site subresource requests as embedded", () => {
    const s = createSecurity({ mode: "enforce", logger: { warn: () => {} }, sink: () => {} });
    const h = (site: string, mode: string) => new Headers({ "sec-fetch-site": site, "sec-fetch-mode": mode });
    expect(fieldsOf(s, h("cross-site", "no-cors"), "/x", "GET", "1.1.1.1").embedded).toBe(true);
    expect(fieldsOf(s, h("cross-site", "navigate"), "/x", "GET", "1.1.1.1").embedded).toBeUndefined();
    expect(fieldsOf(s, h("same-origin", "no-cors"), "/x", "GET", "1.1.1.1").embedded).toBeUndefined();
  });

  it("signed-in users and automatic adapter reports do not count", async () => {
    const { s } = local({ rules: { probing: { enabled: false } } });
    for (let i = 0; i < 20; i++) await s.track("access.denied", { ip: "9.9.9.9", route: `/s${i}`, userId: "u1" });
    for (let i = 0; i < 20; i++) await s.track("access.unauthenticated", { ip: "9.9.9.9", route: `/a${i}`, attributes: { auto: true } });
    expect(await s.check({ ip: "9.9.9.9" })).toEqual({ allowed: true });
    for (let i = 0; i < 15; i++) await s.track("access.unauthenticated", { ip: "9.9.9.9", route: `/m${i}` });
    expect(await s.check({ ip: "9.9.9.9" })).toMatchObject({ allowed: false, rule: "adaptive_probing" });
  });
});
