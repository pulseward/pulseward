// SPDX-License-Identifier: MIT

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSecurity, deriveOutcome, hashEmail, isFailedAuth, isScannerPath, normalizePolicy, type SecurityOptions } from "./client.js";
import type { WireEvent } from "./types.js";
import { VERSION } from "./version.js";

const EP = "https://pw.test/ingest/security";
const quiet = { warn: () => {} };

type Call = { url: string; init: RequestInit };
function mockFetch(responder: (call: Call) => Response | Promise<Response>) {
  const calls: Call[] = [];
  const fn = vi.fn(async (url: string | URL | Request, init: RequestInit = {}) => {
    const call = { url: String(url), init };
    calls.push(call);
    return responder(call);
  });
  const events = () => calls.filter((c) => c.url.endsWith("/v1/events")).map((c) => (JSON.parse(String(c.init.body)) as { events: WireEvent[] }).events);
  return { fn: fn as unknown as typeof fetch, calls, events };
}
const ok = () => new Response(JSON.stringify({ accepted: 1, duplicates: 0, rejected: [] }), { status: 200 });
const make = (o: SecurityOptions) => createSecurity({ endpoint: EP, key: "k", policySync: false, logger: quiet, ...o });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
});
afterEach(() => {
  vi.useRealTimers();
});

describe("events", () => {
  it("batches, sends the wire format and hashes emails", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn, service: "portal", environment: "production" });
    await s.loginFailed({ email: " Alice@Example.com ", ip: "1.2.3.4", userAgent: "UA", country: "t1", route: "/api/login?token=secret", method: "post", reason: "bad_password" });
    await s.accessDenied({ userId: "u1", ip: "1.2.3.4", country: "Austria", route: "/admin", permission: "members.edit" });
    expect(f.calls).toHaveLength(0); // waits for the interval
    await vi.advanceTimersByTimeAsync(2000);
    const [batch] = f.events();
    expect(batch).toHaveLength(2);
    const [a, b] = batch!;
    expect(a).toMatchObject({
      type: "auth.login.failed",
      outcome: "failed",
      actor: { emailHash: await hashEmail("alice@example.com") },
      ip: "1.2.3.4",
      country: "T1",
      route: "/api/login",
      method: "POST",
      service: "portal",
      environment: "production",
      attributes: { reason: "bad_password" },
    });
    expect(JSON.stringify(a)).not.toContain("lice@");
    expect(a!.id).toMatch(/^[0-9a-f-]{36}$/);
    expect(b).toMatchObject({ type: "access.denied", outcome: "denied", status: 403, actor: { id: "u1" }, attributes: { permission: "members.edit" } });
    expect(b).not.toHaveProperty("country");
    expect(f.calls[0]!.init.headers).toMatchObject({ Authorization: "Bearer k", "X-Pulseward-SDK": `@pulseward/security/${VERSION}` });
  });

  it("flushes at once when a batch is full", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn, batchSize: 3 });
    for (let i = 0; i < 3; i++) await s.track("custom.thing", {});
    await vi.advanceTimersByTimeAsync(0);
    expect(f.events()[0]).toHaveLength(3);
  });

  it("retries 5xx and network errors with backoff, keeping ids and timestamps", async () => {
    let n = 0;
    const f = mockFetch(() => {
      n++;
      if (n === 1) throw new TypeError("network down");
      if (n === 2) return new Response("", { status: 503 });
      return ok();
    });
    const s = make({ fetch: f.fn });
    await s.track("custom.a");
    await vi.advanceTimersByTimeAsync(2000); // attempt 1 fails, retry in 1s
    expect(f.calls).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1000); // attempt 2: 503, retry in 2s
    expect(f.calls).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(1999);
    expect(f.calls).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(1);
    const sent = f.events();
    expect(sent).toHaveLength(3);
    expect(sent[2]![0]).toEqual(sent[0]![0]);
    expect(s.stats().queued).toBe(0);
  });

  it("honours Retry-After on 429", async () => {
    let n = 0;
    const f = mockFetch(() => (++n === 1 ? new Response("", { status: 429, headers: { "Retry-After": "10" } }) : ok()));
    const s = make({ fetch: f.fn });
    await s.track("custom.a");
    await vi.advanceTimersByTimeAsync(2000);
    await vi.advanceTimersByTimeAsync(9999);
    expect(f.calls).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(f.calls).toHaveLength(2);
  });

  it("backoff is capped at 60s", async () => {
    const f = mockFetch(() => new Response("", { status: 500 }));
    const s = make({ fetch: f.fn });
    await s.track("custom.a");
    await vi.advanceTimersByTimeAsync(2000 + 1000 + 2000 + 4000 + 8000 + 16000 + 32000); // 7 attempts
    expect(f.calls).toHaveLength(7);
    await vi.advanceTimersByTimeAsync(59_999);
    expect(f.calls).toHaveLength(7);
    await vi.advanceTimersByTimeAsync(1);
    expect(f.calls).toHaveLength(8);
  });

  it("drops a batch the platform refuses (4xx) and warns once", async () => {
    const warn = vi.fn();
    const f = mockFetch(() => new Response("", { status: 401 }));
    const s = make({ fetch: f.fn, logger: { warn } });
    await s.track("custom.a");
    await vi.advanceTimersByTimeAsync(2000);
    await s.track("custom.b");
    await vi.advanceTimersByTimeAsync(2000);
    expect(f.calls).toHaveLength(2);
    expect(s.stats().queued).toBe(0);
    expect(warn).toHaveBeenCalledTimes(1);
  });

  it("keeps a batch of multibyte events below the server's limit in bytes", async () => {
    const f = mockFetch(({ init }) => (new TextEncoder().encode(String(init.body)).length > 1 << 20 ? new Response("", { status: 413 }) : ok()));
    const s = make({ fetch: f.fn, batchSize: 500 });
    for (let i = 0; i < 499; i++) await s.track("custom.a", { attributes: { text: "\u754c".repeat(900) } });
    await vi.advanceTimersByTimeAsync(10_000);
    expect(f.calls.length).toBeGreaterThan(1);
    expect(new Set(f.events().flat().map((e) => e.id)).size).toBe(499);
    expect(s.stats()).toMatchObject({ queued: 0, dropped: 0 });
  });

  it("measures the attribute limit in bytes", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn });
    await s.track("custom.a", { attributes: { text: "\u754c".repeat(3000) } }); // 3000 characters, 9000 bytes
    await s.track("custom.a", { attributes: { text: "a".repeat(3000) } });
    await vi.advanceTimersByTimeAsync(2000);
    expect(f.events()[0]!.map((e) => e.attributes)).toEqual([{ truncated: true }, { text: "a".repeat(3000) }]);
  });

  it("counts events the platform refuses as dropped", async () => {
    let n = 0;
    const f = mockFetch(() => (++n === 1 ? new Response("", { status: 413 }) : new Response(JSON.stringify({ accepted: 1, duplicates: 0, rejected: [{ index: 0, error: "x" }] }), { status: 200 })));
    const s = make({ fetch: f.fn });
    for (let i = 0; i < 3; i++) await s.track("custom.a");
    await vi.advanceTimersByTimeAsync(2000);
    expect(s.stats()).toMatchObject({ queued: 0, dropped: 3 });
    for (let i = 0; i < 2; i++) await s.track("custom.b");
    await vi.advanceTimersByTimeAsync(2000);
    expect(s.stats()).toMatchObject({ queued: 0, dropped: 4 });
  });

  it("keeps memory bounded: drops the oldest events", async () => {
    const f = mockFetch(() => new Response("", { status: 503 }));
    const s = make({ fetch: f.fn, maxQueue: 5, batchSize: 100 });
    for (let i = 0; i < 12; i++) await s.track(`custom.e${i}`);
    expect(s.stats()).toMatchObject({ queued: 5, dropped: 7 });
  });

  it("never throws into the app", async () => {
    const f = mockFetch(() => {
      throw new Error("boom");
    });
    const s = make({
      fetch: f.fn,
      sink: () => {
        throw new Error("sink boom");
      },
      onDetection: () => {
        throw new Error("cb boom");
      },
      rules: { brute_force_ip: { limit: 1 } },
    });
    await expect(s.loginFailed({ ip: "1.1.1.1" })).resolves.toBeUndefined();
    await expect(s.track("Not A Type")).resolves.toBeUndefined();
    await expect(s.check({ ip: "1.1.1.1" })).resolves.toMatchObject({ wouldBlock: true });
    await expect(s.flush()).resolves.toBeUndefined();
    await expect(s.shutdown()).resolves.toBeUndefined();
  });

  it("local-only mode delivers to the sink", async () => {
    const got: WireEvent[] = [];
    const s = createSecurity({ sink: (e) => void got.push(...e), logger: quiet });
    await s.signup({ userId: "u1" });
    await s.flush();
    expect(got.map((e) => e.type)).toEqual(["auth.signup"]);
    expect(s.stats().remote).toBe(false);
  });

  it("a retried batch reaches the sink once", async () => {
    let n = 0;
    const got: WireEvent[] = [];
    const f = mockFetch(() => (++n === 1 ? new Response("", { status: 503 }) : ok()));
    const s = make({ fetch: f.fn, sink: (e) => void got.push(...e) });
    await s.track("custom.a");
    await vi.advanceTimersByTimeAsync(3000);
    expect(f.calls).toHaveLength(2);
    expect(got).toHaveLength(1);
  });

  it("shutdown drains a full queue of small batches", async () => {
    const got: string[] = [];
    const s = createSecurity({ sink: (e) => void got.push(...e.map((x) => x.id)), logger: quiet, batchSize: 1 });
    await Promise.all(Array.from({ length: 250 }, () => s.track("custom.a")));
    await s.shutdown();
    expect(s.stats()).toMatchObject({ queued: 0, dropped: 0 });
    expect(got).toHaveLength(250);
    expect(new Set(got).size).toBe(250);
  });

  it("shutdown drains the queue after a request whose event was pushed out meanwhile", async () => {
    let release = () => {};
    let n = 0;
    const f = mockFetch(() => (++n === 1 ? new Promise<Response>((r) => (release = () => r(ok()))) : ok()));
    const s = make({ fetch: f.fn, batchSize: 1, maxQueue: 2 });
    for (const type of ["custom.a", "custom.b", "custom.c"] as const) await s.track(type); // a is on its way when c pushes it out
    release();
    await s.shutdown();
    expect(f.events().flat().map((e) => e.type)).toEqual(["custom.a", "custom.b", "custom.c"]);
    expect(s.stats().queued).toBe(0);
  });

  it("flush and shutdown send what is queued", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn });
    void s.track("custom.a");
    await s.shutdown();
    expect(f.events()[0]).toHaveLength(1);
    await s.track("custom.after");
    await s.flush();
    expect(f.events()).toHaveLength(1);
  });
});

describe("timeouts", () => {
  // A platform that never answers: the request only ends when its signal aborts.
  const hanging = (c: Call) =>
    new Promise<Response>((_, reject) => c.init.signal?.addEventListener("abort", () => reject(c.init.signal!.reason as Error)));

  it("a hanging platform times out: flush returns, the batch stays queued and is retried", async () => {
    vi.useRealTimers(); // AbortSignal.timeout runs on its own timer
    let n = 0;
    const f = mockFetch((c) => (++n === 1 ? hanging(c) : ok()));
    const s = make({ fetch: f.fn, timeoutMs: 50 });
    await s.track("custom.a");
    await s.flush();
    expect(f.calls).toHaveLength(1);
    expect(s.stats().queued).toBe(1); // kept for the retry
    await new Promise((r) => setTimeout(r, 1100)); // backoff 1 s
    await s.flush();
    expect(f.calls).toHaveLength(2);
    expect(f.events()[1]![0]!.id).toBe(f.events()[0]![0]!.id);
    expect(s.stats().queued).toBe(0);
    await s.shutdown();
  });

  it("a hanging policy fetch times out and keeps the last policy", async () => {
    vi.useRealTimers();
    const f = mockFetch(hanging);
    const s = createSecurity({ endpoint: EP, key: "k", fetch: f.fn, logger: quiet, timeoutMs: 50 });
    await s.refreshPolicy();
    expect(f.calls[0]!.init.signal).toBeInstanceOf(AbortSignal);
    expect(s.policy.version).toBe(0);
    await s.shutdown();
  });
});

describe("local detection through the client", () => {
  it("brute force by IP and by account, reported as detection events, enforced in enforce mode", async () => {
    const f = mockFetch(ok);
    const detections: string[] = [];
    const s = make({ fetch: f.fn, mode: "enforce", rules: { brute_force_ip: { limit: 3 }, brute_force_account: { limit: 2 } }, onDetection: (d) => detections.push(`${d.rule}:${d.subject.kind}`) });
    await s.loginFailed({ email: "a@x.io", ip: "6.6.6.6" });
    expect((await s.check({ ip: "6.6.6.6", email: "a@x.io" })).allowed).toBe(true);
    await s.loginFailed({ email: "a@x.io", ip: "6.6.6.6" });
    expect(await s.check({ account: "A@x.io" })).toMatchObject({ allowed: false, rule: "brute_force_account" });
    await s.twoFactorFailed({ userId: "u2", ip: "6.6.6.6" });
    expect(await s.check({ ip: "6.6.6.6" })).toMatchObject({ allowed: false, rule: "brute_force_ip" });
    expect(detections).toEqual(["brute_force_account:account", "brute_force_ip:ip"]);
    await s.flush();
    const det = f.events().flat().filter((e) => e.type.startsWith("detection."));
    expect(det[0]).toMatchObject({ type: "detection.brute_force_account", outcome: "blocked", severity: "high", actor: { emailHash: await hashEmail("a@x.io") }, attributes: { rule: "brute_force_account", count: 2, subjectKind: "account" } });
    expect(det[1]).toMatchObject({ type: "detection.brute_force_ip", ip: "6.6.6.6" });
  });

  it("monitor mode reports detected and lets requests through", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn, rules: { authz_probe: { limit: 1 } } });
    await s.accessDenied({ userId: "u", route: "/admin" });
    expect(await s.check({ userId: "u" })).toMatchObject({ allowed: true, wouldBlock: true, rule: "authz_probe" });
    await s.flush();
    expect(f.events().flat().find((e) => e.type === "detection.authz_probe")).toMatchObject({ outcome: "detected" });
  });

  it("monitor mode reports would-be blocks once a minute per subject with their count, none lost", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn, rules: { probing: { limit: 1, blockSeconds: 3600 } } });
    await s.notFound({ ip: "7.7.7.7", route: "/nope" });
    for (let i = 0; i < 3; i++) expect(await s.check({ ip: "7.7.7.7", route: "/api/x", method: "get" })).toMatchObject({ wouldBlock: true, rule: "probing" });
    await vi.advanceTimersByTimeAsync(61_000); // the minute is over: the two repeats are reported
    await s.check({ ip: "7.7.7.7", route: "/api/x" }); // a new first report
    await s.check({ ip: "7.7.7.7", route: "/api/x" }); // a repeat, reported at shutdown
    await s.shutdown();
    const wb = f.events().flat().filter((e) => e.type === "access.would_block");
    expect(wb.map((e) => e.attributes!.count)).toEqual([1, 2, 1, 1]);
    expect(wb[0]).toMatchObject({ outcome: "detected", ip: "7.7.7.7", route: "/api/x", method: "GET", attributes: { rule: "probing", reason: "rule", count: 1, subjectKind: "ip" } });
    // Enforce mode refuses instead and reports nothing of the kind.
    const g = mockFetch(ok);
    const e = make({ fetch: g.fn, mode: "enforce", rules: { probing: { limit: 1 } } });
    await e.notFound({ ip: "7.7.7.7", route: "/nope" });
    expect((await e.check({ ip: "7.7.7.7" })).allowed).toBe(false);
    await e.shutdown();
    expect(g.events().flat().some((x) => x.type === "access.would_block")).toBe(false);
  });

  it("reports a rule's detections with its severity override", async () => {
    const f = mockFetch(ok);
    const s = make({ fetch: f.fn, mode: "enforce", rules: { brute_force_ip: { limit: 1, severity: "critical" } } });
    await s.loginFailed({ ip: "5.5.5.5" });
    await s.shutdown();
    expect(f.events().flat().find((e) => e.type === "detection.brute_force_ip")).toMatchObject({ severity: "critical" });
    // Alert-only detections never go above medium: a high one could be auto-blocked by the platform.
    const g = mockFetch(ok);
    const t = make({ fetch: g.fn, mode: "enforce", rules: { harvest: { limit: 2, severity: "critical" }, signup_flood: { limit: 1, severity: "high" } } });
    await t.recordAccess("staff", ["a", "b", "c"], { alertOnly: true });
    await t.signup({ ip: "6.6.6.6" });
    await t.shutdown();
    expect(g.events().flat().filter((e) => e.type.startsWith("detection.")).map((e) => [e.type, e.severity])).toEqual([["detection.harvest", "medium"], ["detection.signup_flood", "medium"]]);
    expect(normalizePolicy({ version: 1, rules: { probing: { severity: "high" }, scanner: { severity: "extreme" } } })!.rules).toEqual({ probing: { severity: "high" }, scanner: {} });
  });

  it("hammering counts guarded requests, harvest counts records", async () => {
    const s = make({ fetch: mockFetch(ok).fn, mode: "enforce", rules: { hammering: { limit: 2 }, harvest: { limit: 2 } } });
    await s.check({ ip: "3.3.3.3", request: true });
    expect((await s.check({ ip: "3.3.3.3", request: true })).allowed).toBe(false);
    await s.recordAccess("u", ["m:1", "m:2"]);
    expect((await s.check({ userId: "u" })).rule).toBe("harvest");
    await s.clear({ account: "u" });
    expect((await s.check({ userId: "u" })).allowed).toBe(true);
  });
});

describe("policy sync", () => {
  const policyBody = { version: 2, refreshSeconds: 30, rules: {}, blocklist: [{ kind: "ip", value: "8.8.8.8", expiresAt: null, reason: "manual" }], allowlist: [], stepUp: [] };

  it("fetches with the ETag, applies 200, keeps the policy on 304 and on errors", async () => {
    let n = 0;
    const f = mockFetch((c) => {
      if (c.url.endsWith("/v1/events")) return ok(); // the refusals' reports
      n++;
      if (n === 1) return new Response(JSON.stringify(policyBody), { status: 200, headers: { ETag: '"v2"' } });
      if (n === 2) {
        expect((c.init.headers as Record<string, string>)["If-None-Match"]).toBe('"v2"');
        expect((c.init.headers as Record<string, string>)["X-Pulseward-SDK"]).toBe(`@pulseward/security/${VERSION}`);
        return new Response(null, { status: 304 });
      }
      throw new TypeError("platform down");
    });
    const s = createSecurity({ endpoint: EP, key: "k", fetch: f.fn, logger: quiet });
    await s.refreshPolicy();
    expect(await s.check({ ip: "8.8.8.8" })).toMatchObject({ allowed: false, reason: "blocklist" });
    await vi.advanceTimersByTimeAsync(30_000); // 304
    await vi.advanceTimersByTimeAsync(30_000); // network error
    expect(n).toBe(3);
    expect(s.policy.version).toBe(2);
    expect((await s.check({ ip: "8.8.8.8" })).allowed).toBe(false);
    await s.shutdown();
  });

  it("falls back to defaults (monitor, allow) when the platform never answered", async () => {
    const f = mockFetch(() => new Response("", { status: 500 }));
    const s = createSecurity({ endpoint: EP, key: "k", fetch: f.fn, logger: quiet });
    await s.refreshPolicy();
    expect((await s.check({ ip: "8.8.8.8" })).allowed).toBe(true);
    await s.shutdown();
  });

  it("normalizePolicy rejects junk and filters bad entries", () => {
    expect(normalizePolicy("x")).toBeNull();
    expect(normalizePolicy({ refreshSeconds: 30 })).toBeNull();
    const p = normalizePolicy({
      version: 1,
      countriesAction: "weird",
      refreshSeconds: 1,
      rules: { hammering: { limit: -1, enabled: false }, scanner: { action: "block" }, probing: { action: "deny" } },
      monitorAgents: ["training", "nope"],
      blocklist: [{ kind: "nope", value: "x" }, { kind: "ip", value: "1.1.1.1" }],
    })!;
    expect(p).toMatchObject({ countriesAction: "monitor", monitorAgents: ["training"], refreshSeconds: 60, rules: { hammering: { enabled: false }, scanner: { action: "block" } }, blocklist: [{ kind: "ip", value: "1.1.1.1" }] });
    expect(p.rules.probing).not.toHaveProperty("action");
    expect(p.rules.hammering).not.toHaveProperty("limit");
    expect(p.clear).toEqual([]);
    const c = normalizePolicy({ version: 1, clear: [{ id: "a", kind: "ip", value: "1.1.1.1" }, { kind: "ip", value: "2.2.2.2" }, { id: "b", kind: "cidr", value: "1.0.0.0/8" }] })!;
    expect(c.clear).toEqual([{ id: "a", kind: "ip", value: "1.1.1.1" }]);
  });

  it("normalizePolicy keeps country lists and bounded reputation ranges", () => {
    const many = Array.from({ length: 25_000 }, (_, i) => `10.${i >> 8 & 255}.${i & 255}.0/24`);
    const p = normalizePolicy({ version: 1, allowCountries: ["at", 3], blockReputation: { tor: ["1.2.3.4/32", 5], "Bad Key": ["1.1.1.1"], spamhaus: many, botnet: "x" } })!;
    expect(p.allowCountries).toEqual(["AT"]);
    expect(p.blockReputation.tor).toEqual(["1.2.3.4/32"]);
    expect(p.blockReputation).not.toHaveProperty("Bad Key");
    expect(p.blockReputation).not.toHaveProperty("botnet");
    expect(p.blockReputation.spamhaus).toHaveLength(19_999);
    expect(normalizePolicy({ version: 1 })).toMatchObject({ allowCountries: [], blockReputation: {} });
  });

  it("refuses IPs of blocked reputation categories in enforce mode and reports them once a minute", async () => {
    const f = mockFetch((c) =>
      c.url.endsWith("/v1/policy") ? new Response(JSON.stringify({ version: 3, mode: "enforce", blockReputation: { tor: ["203.0.113.66/32"] } }), { status: 200 }) : ok(),
    );
    const s = createSecurity({ endpoint: EP, key: "k", fetch: f.fn, logger: quiet });
    await s.refreshPolicy();
    for (let i = 0; i < 3; i++) expect(await s.check({ ip: "203.0.113.66", route: "/api/x", method: "post" })).toMatchObject({ allowed: false, reason: "reputation", category: "tor" });
    expect((await s.check({ ip: "203.0.113.67" })).allowed).toBe(true);
    await vi.advanceTimersByTimeAsync(61_000);
    await s.check({ ip: "203.0.113.66" });
    await s.shutdown();
    const blocked = f.events().flat().filter((e) => e.type === "access.blocked");
    expect(blocked.map((e) => e.attributes!.count)).toEqual([1, 2, 1]);
    expect(blocked[0]).toMatchObject({ outcome: "blocked", ip: "203.0.113.66", status: 403, route: "/api/x", attributes: { reason: "reputation:tor", count: 1 } });
  });

  it("reports blocklist, local rule and country refusals with the block's ID, rule and actor", async () => {
    const policy = {
      version: 4,
      rules: { brute_force_ip: { action: "block", limit: 1, windowSeconds: 60, blockSeconds: 600 } },
      blocklist: [{ id: "act-1", kind: "ip", value: "203.0.113.70" }, { id: "act-2", kind: "account", value: "u7" }],
      blockCountries: ["KP"],
      countriesAction: "block",
    };
    const f = mockFetch((c) => (c.url.endsWith("/v1/policy") ? new Response(JSON.stringify(policy), { status: 200 }) : ok()));
    const s = createSecurity({ endpoint: EP, key: "k", fetch: f.fn, logger: quiet });
    await s.refreshPolicy();
    for (let i = 0; i < 3; i++) expect(await s.check({ ip: "203.0.113.70", route: "/a" })).toMatchObject({ allowed: false, reason: "blocklist", actionId: "act-1" });
    expect(await s.check({ ip: "203.0.113.71", userId: "u7" })).toMatchObject({ allowed: false, reason: "blocklist", actionId: "act-2" });
    expect(await s.check({ ip: "203.0.113.72", country: "KP" })).toMatchObject({ allowed: false, reason: "country" });
    await s.loginFailed({ ip: "203.0.113.73", email: "a@example.com" });
    expect(await s.check({ ip: "203.0.113.73" })).toMatchObject({ allowed: false, reason: "rule", rule: "brute_force_ip" });
    await s.shutdown();
    const blocked = f.events().flat().filter((e) => e.type === "access.blocked");
    const ip70 = blocked.filter((e) => e.ip === "203.0.113.70");
    expect(ip70.map((e) => e.attributes!.count)).toEqual([1, 2]);
    expect(ip70[0]).toMatchObject({ outcome: "blocked", status: 403, route: "/a", attributes: { reason: "blocklist", action: "act-1" } });
    expect(blocked.find((e) => e.ip === "203.0.113.71")).toMatchObject({ actor: { id: "u7" }, attributes: { reason: "blocklist", action: "act-2" } });
    expect(blocked.find((e) => e.ip === "203.0.113.72")).toMatchObject({ attributes: { reason: "country", count: 1 } });
    expect(blocked.find((e) => e.ip === "203.0.113.73")).toMatchObject({ attributes: { reason: "rule", rule: "brute_force_ip", count: 1 } });
  });
});

it("derives outcomes and failed auth", () => {
  expect(deriveOutcome("auth.login.failed")).toBe("failed");
  expect(deriveOutcome("detection.hammering")).toBe("detected");
  expect(deriveOutcome("access.would_block")).toBe("detected");
  expect(deriveOutcome("rate.limited")).toBe("blocked");
  expect(deriveOutcome("admin.action")).toBeUndefined();
  expect(isFailedAuth("auth.otp.failed")).toBe(true);
  expect(isFailedAuth("auth.captcha", "failed")).toBe(true);
  expect(isFailedAuth("api.key.invalid")).toBe(true);
  expect(isFailedAuth("access.denied", "denied")).toBe(false);
  // Same as the platform (model.go): .invalid fails, .locked blocks, an explicit outcome wins.
  expect(deriveOutcome("auth.token.invalid")).toBe("failed");
  expect(isFailedAuth("auth.token.invalid")).toBe(true);
  expect(isFailedAuth("api.key.invalid", "denied")).toBe(false);
  expect(deriveOutcome("auth.2fa.locked")).toBe("blocked");
  expect(deriveOutcome("webhook.denied")).toBe("denied");
  expect(deriveOutcome("redirect.rejected")).toBe("denied"); // counts toward probing
  expect(isScannerPath("/.env")).toBe(true);
  expect(isScannerPath("/app/.git/config")).toBe(true);
  expect(isScannerPath("/wp-login.php")).toBe(true);
  expect(isScannerPath("/.well-known/security.txt")).toBe(false);
  expect(isScannerPath("/api/environments")).toBe(false);
});

describe("local rules from events", () => {
  const local = (o: SecurityOptions = {}) => {
    const got: WireEvent[] = [];
    const s = createSecurity({ mode: "enforce", logger: quiet, sink: (e) => void got.push(...e), ...o });
    return { s, got };
  };

  it("credential stuffing, probing, enumeration and scanners block the IP", async () => {
    const { s, got } = local({ rules: { probing: { limit: 2 }, enumeration: { limit: 2 }, scanner: { limit: 1 } } });
    for (let i = 0; i < 5; i++) await s.loginFailed({ email: `v${i}@x.test`, ip: "1.0.0.1" });
    expect(await s.check({ ip: "1.0.0.1" })).toMatchObject({ allowed: false, rule: "credential_stuffing" });
    await s.notFound({ ip: "1.0.0.2", route: "/nope" });
    await s.unauthenticated({ ip: "1.0.0.2", route: "/api/x" });
    expect(await s.check({ ip: "1.0.0.2" })).toMatchObject({ allowed: false, rule: "probing" });
    await s.passwordResetRequested({ email: "a@x.test", ip: "1.0.0.3", reason: "unknown_user" });
    await s.magicLinkRequested({ email: "b@x.test", ip: "1.0.0.3", reason: "unknown_user" });
    expect(await s.check({ ip: "1.0.0.3" })).toMatchObject({ allowed: false, rule: "enumeration" });
    await s.track("access.scanner", { ip: "1.0.0.4", route: "/.env" });
    expect(await s.check({ ip: "1.0.0.4" })).toMatchObject({ allowed: false, rule: "scanner" });
    await s.flush();
    const det = got.filter((e) => e.type.startsWith("detection."));
    expect(det.map((e) => e.type).sort()).toEqual(["detection.credential_stuffing", "detection.enumeration", "detection.probing", "detection.scanner"]);
    expect(det.every((e) => e.severity === "high")).toBe(true);
  });

  it("reset floods are reported as medium and block only the reset check", async () => {
    const { s, got } = local({ rules: { reset_flood: { limit: 2 } } });
    await s.passwordResetRequested({ email: "victim@x.test", ip: "2.0.0.1" });
    await s.magicLinkRequested({ email: "victim@x.test", ip: "2.0.0.2" });
    expect(await s.check({ ip: "2.0.0.3", email: "victim@x.test" })).toEqual({ allowed: true });
    expect(await s.check({ ip: "2.0.0.3", email: "victim@x.test", rules: ["reset_flood"] })).toMatchObject({ allowed: false, rule: "reset_flood" });
    await s.flush();
    expect(got.find((e) => e.type === "detection.reset_flood")).toMatchObject({ severity: "medium", attributes: { subjectKind: "account" } });
  });

  it("a successful sign-in makes its IP known: brute force on the account spares it", async () => {
    const { s } = local({ rules: { brute_force_account: { limit: 3 } } });
    await s.loginSucceeded({ userId: "u1", email: "owner@x.test", ip: "3.0.0.1" });
    for (let i = 0; i < 3; i++) await s.loginFailed({ email: "owner@x.test", ip: `3.0.1.${i}` });
    expect(await s.check({ ip: "3.0.2.1", email: "owner@x.test" })).toMatchObject({ allowed: false, rule: "brute_force_account" });
    expect(await s.check({ ip: "3.0.0.1", email: "owner@x.test" })).toEqual({ allowed: true });
    expect(await s.check({ ip: "3.0.0.1", userId: "u1" })).toEqual({ allowed: true });
  });

  it("new helpers send their types", async () => {
    const { s, got } = local({ mode: "monitor" });
    await s.tokenReused({ userId: "u", reason: "refresh" });
    await s.emailChanged({ userId: "u" });
    await s.dataExport({ userId: "u", kind: "members", rows: 120 });
    await s.webhookSignatureInvalid({ ip: "4.0.0.1", source: "stripe", reason: "stale" });
    await s.apiKeyInvalid({ ip: "4.0.0.1", prefix: "pk_12" });
    await s.flush();
    expect(got.map((e) => [e.type, e.outcome, e.severity])).toEqual([
      ["auth.token.reused", undefined, "high"],
      ["auth.email.changed", undefined, "medium"],
      ["data.export", undefined, undefined],
      ["webhook.signature_invalid", undefined, undefined],
      ["api.key.invalid", "failed", undefined],
    ]);
    expect(got[2]!.attributes).toEqual({ kind: "members", rows: 120 });
  });
});
