import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSecurity, deriveOutcome, hashEmail, isFailedAuth, normalizePolicy, type SecurityOptions } from "./client.js";
import type { WireEvent } from "./types.js";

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
    expect(f.calls[0]!.init.headers).toMatchObject({ Authorization: "Bearer k" });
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
  const policyBody = { version: 2, mode: "enforce", refreshSeconds: 30, rules: {}, blocklist: [{ kind: "ip", value: "8.8.8.8", expiresAt: null, reason: "manual" }], allowlist: [], stepUp: [] };

  it("fetches with the ETag, applies 200, keeps the policy on 304 and on errors", async () => {
    let n = 0;
    const f = mockFetch((c) => {
      n++;
      if (n === 1) return new Response(JSON.stringify(policyBody), { status: 200, headers: { ETag: '"v2"' } });
      if (n === 2) {
        expect((c.init.headers as Record<string, string>)["If-None-Match"]).toBe('"v2"');
        return new Response(null, { status: 304 });
      }
      throw new TypeError("platform down");
    });
    const s = createSecurity({ endpoint: EP, key: "k", fetch: f.fn, logger: quiet });
    await s.refreshPolicy();
    expect(s.mode).toBe("enforce");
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
    expect(s.mode).toBe("monitor");
    expect((await s.check({ ip: "8.8.8.8" })).allowed).toBe(true);
    await s.shutdown();
  });

  it("normalizePolicy rejects junk and filters bad entries", () => {
    expect(normalizePolicy("x")).toBeNull();
    expect(normalizePolicy({ mode: "enforce" })).toBeNull();
    const p = normalizePolicy({ version: 1, mode: "weird", refreshSeconds: 1, rules: { hammering: { limit: -1, enabled: false } }, blocklist: [{ kind: "nope", value: "x" }, { kind: "ip", value: "1.1.1.1" }] })!;
    expect(p).toMatchObject({ mode: "monitor", refreshSeconds: 60, rules: { hammering: { enabled: false } }, blocklist: [{ kind: "ip", value: "1.1.1.1" }] });
    expect(p.rules.hammering).not.toHaveProperty("limit");
    expect(p.clear).toEqual([]);
    const c = normalizePolicy({ version: 1, clear: [{ id: "a", kind: "ip", value: "1.1.1.1" }, { kind: "ip", value: "2.2.2.2" }, { id: "b", kind: "cidr", value: "1.0.0.0/8" }] })!;
    expect(c.clear).toEqual([{ id: "a", kind: "ip", value: "1.1.1.1" }]);
  });
});

it("derives outcomes and failed auth", () => {
  expect(deriveOutcome("auth.login.failed")).toBe("failed");
  expect(deriveOutcome("detection.hammering")).toBe("detected");
  expect(deriveOutcome("rate.limited")).toBe("blocked");
  expect(deriveOutcome("admin.action")).toBeUndefined();
  expect(isFailedAuth("auth.otp.failed")).toBe(true);
  expect(isFailedAuth("auth.captcha", "failed")).toBe(true);
  expect(isFailedAuth("api.key.invalid")).toBe(true);
  expect(isFailedAuth("access.denied", "denied")).toBe(false);
});
