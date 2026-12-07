// SPDX-License-Identifier: MIT

import { describe, expect, it } from "vitest";
import { DEFAULT_POLICY, Engine, inCidr, matches, parseIp } from "./engine.js";
import type { Policy } from "./types.js";

const T = 1_700_000_000_000;
const ip = (id: string) => ({ kind: "ip" as const, id });
const acct = (id: string) => ({ kind: "account" as const, id });
const policy = (p: Partial<Policy>): Policy => ({ ...DEFAULT_POLICY, version: 1, ...p });

describe("counting rules", () => {
  it("brute_force_ip trips at the limit inside the window and blocks once", () => {
    const e = new Engine({}, "enforce");
    for (let i = 0; i < 19; i++) expect(e.hit("brute_force_ip", ip("1.2.3.4"), T + i)).toBeNull();
    const d = e.hit("brute_force_ip", ip("1.2.3.4"), T + 19);
    expect(d).toMatchObject({ rule: "brute_force_ip", count: 20, limit: 20, blocks: true, blockSeconds: 3600 });
    expect(e.hit("brute_force_ip", ip("1.2.3.4"), T + 20)).toBeNull(); // already blocked: reported once
    expect(e.decide({ ip: "1.2.3.4" }, T + 21)).toMatchObject({ allowed: false, reason: "rule", rule: "brute_force_ip", retryAfterSeconds: 3600 });
    expect(e.decide({ ip: "1.2.3.4" }, T + 19 + 3600_000)).toEqual({ allowed: true });
  });

  it("hits outside the sliding window do not count", () => {
    const e = new Engine();
    for (let i = 0; i < 9; i++) e.hit("brute_force_account", acct("a"), T + i * 1000);
    expect(e.hit("brute_force_account", acct("a"), T + 600_500)).toBeNull(); // the first hit slid out: 9 in the window
    expect(e.hit("brute_force_account", acct("a"), T + 600_600)).toMatchObject({ count: 10 });
  });

  it("authz_probe and hammering use their own limits and app overrides", () => {
    const e = new Engine({ hammering: { limit: 3 } });
    expect(e.hit("hammering", ip("9.9.9.9"), T)).toBeNull();
    e.hit("hammering", ip("9.9.9.9"), T);
    expect(e.hit("hammering", ip("9.9.9.9"), T)).toMatchObject({ rule: "hammering", limit: 3, blockSeconds: 300 });
    for (let i = 0; i < 29; i++) expect(e.hit("authz_probe", acct("u1"), T)).toBeNull();
    expect(e.hit("authz_probe", acct("u1"), T)).toMatchObject({ rule: "authz_probe" });
  });

  it("policy rules override defaults and can disable a rule", () => {
    const e = new Engine();
    e.setPolicy(policy({ rules: { brute_force_ip: { enabled: true, limit: 2, windowSeconds: 60, blockSeconds: 10 }, hammering: { enabled: false, limit: 1, windowSeconds: 1, blockSeconds: 1 } } }));
    e.hit("brute_force_ip", ip("1.1.1.1"), T);
    expect(e.hit("brute_force_ip", ip("1.1.1.1"), T)).toMatchObject({ limit: 2, blockSeconds: 10 });
    expect(e.hit("hammering", ip("1.1.1.1"), T)).toBeNull();
  });

  it("a policy clear entry lifts local blocks once per ID, not on every poll", () => {
    const e = new Engine({ brute_force_ip: { limit: 1 }, brute_force_account: { limit: 1 } }, "enforce");
    e.hit("brute_force_ip", ip("1.2.3.4"), T);
    e.hit("brute_force_account", acct("u1"), T);
    const lift = policy({ clear: [{ id: "c1", kind: "ip", value: "1.2.3.4" }, { id: "c2", kind: "account", value: "u1" }] });
    e.setPolicy(lift);
    expect(e.decide({ ip: "1.2.3.4", accounts: ["u1"] }, T + 1)).toEqual({ allowed: true });
    e.hit("brute_force_ip", ip("1.2.3.4"), T + 2); // blocked again after the lift
    e.setPolicy(lift); // the same entries on the next poll do not lift it again
    expect(e.decide({ ip: "1.2.3.4" }, T + 3)).toMatchObject({ allowed: false, rule: "brute_force_ip" });
  });

  it("flooding the windows with fresh keys never lifts an active block", () => {
    const e = new Engine({ brute_force_account: { limit: 2 } }, "enforce", 100);
    e.hit("brute_force_account", acct("victim"), T);
    expect(e.hit("brute_force_account", acct("victim"), T + 1)).toMatchObject({ blocks: true });
    for (let i = 0; i < 1000; i++) e.hit("brute_force_ip", ip(`10.0.${i >> 8}.${i & 255}`), T + 2);
    for (let i = 0; i < 1000; i++) e.hit("hammering", ip(`10.1.${i >> 8}.${i & 255}`), T + 2);
    expect(e.decide({ accounts: ["victim"] }, T + 3)).toMatchObject({ allowed: false, rule: "brute_force_account" });
  });

  it("when the block table is full of active blocks the soonest-ending one makes room", () => {
    const e = new Engine({ brute_force_account: { limit: 1, blockSeconds: 600 } }, "enforce", 3);
    for (const [i, a] of ["a", "b", "c", "d"].entries()) e.hit("brute_force_account", acct(a), T + i);
    expect(e.activeBlocks(T + 10)).toBe(3);
    expect(e.decide({ accounts: ["a"] }, T + 10).allowed).toBe(true);
    expect(e.decide({ accounts: ["d"] }, T + 10).allowed).toBe(false);
  });

  it("flooding IP blocks never removes an account block", () => {
    const e = new Engine({ brute_force_account: { limit: 1 }, brute_force_ip: { limit: 1, blockSeconds: 7200 }, hammering: { limit: 1 } }, "enforce", 10);
    e.hit("brute_force_account", acct("victim"), T);
    for (let i = 0; i < 500; i++) {
      e.hit("brute_force_ip", ip(`10.2.${i >> 8}.${i & 255}`), T + 1);
      e.hit("hammering", ip(`10.3.${i >> 8}.${i & 255}`), T + 1);
    }
    expect(e.decide({ accounts: ["victim"] }, T + 2)).toMatchObject({ allowed: false, rule: "brute_force_account" });
    expect(e.activeBlocks(T + 2)).toBe(21);
  });

  it("keys IPv6 addresses by /64 so rotating the host part does not escape", () => {
    const e = new Engine({ brute_force_ip: { limit: 3 } }, "enforce");
    e.hit("brute_force_ip", ip("2001:db8:1:2::1"), T);
    e.hit("brute_force_ip", ip("2001:db8:1:2::abcd"), T + 1);
    expect(e.hit("brute_force_ip", ip("2001:db8:1:2:ffff::9"), T + 2)).toMatchObject({ blocks: true });
    expect(e.decide({ ip: "2001:db8:1:2::77" }, T + 3)).toMatchObject({ allowed: false });
    expect(e.decide({ ip: "2001:db8:1:3::1" }, T + 3).allowed).toBe(true);
  });

  it("memory stays bounded: the oldest keys are evicted", () => {
    const e = new Engine({}, "monitor", 100);
    for (let i = 0; i < 1000; i++) e.hit("hammering", ip(`10.0.${i >> 8}.${i & 255}`), T);
    expect(e.size).toBe(100);
  });

  it("idle entries are swept after their window", () => {
    const e = new Engine();
    e.hit("hammering", ip("1.1.1.1"), T);
    e.hit("hammering", ip("2.2.2.2"), T + 120_000); // next sweep runs here
    expect(e.size).toBe(1);
  });
});

describe("harvest", () => {
  it("alerts once at 60%, blocks at the limit until the window ends", () => {
    const e = new Engine({ harvest: { limit: 10 } }, "enforce");
    const keys = (from: number, n: number) => Array.from({ length: n }, (_, i) => `m:${from + i}`);
    expect(e.addRecords("u", keys(0, 5), T)).toBeNull();
    expect(e.addRecords("u", keys(0, 5), T)).toBeNull(); // the same records again: not distinct
    expect(e.addRecords("u", keys(5, 1), T)).toMatchObject({ rule: "harvest", count: 6, blocks: false });
    expect(e.addRecords("u", keys(6, 2), T)).toBeNull();
    expect(e.addRecords("u", keys(8, 5), T + 1000)).toMatchObject({ count: 10, blocks: true, blockSeconds: 86_399 });
    expect(e.decide({ accounts: ["u"] }, T + 2000)).toMatchObject({ allowed: false, rule: "harvest" });
    expect(e.decide({ accounts: ["u"] }, T + 86_400_000)).toEqual({ allowed: true });
  });

  it("alertOnly never blocks", () => {
    const e = new Engine({ harvest: { limit: 3 } }, "enforce");
    expect(e.addRecords("staff", ["a", "b", "c"], T, true)).toMatchObject({ blocks: false, count: 3 });
    expect(e.decide({ accounts: ["staff"] }, T)).toEqual({ allowed: true });
  });
});

describe("decide", () => {
  const tripped = (mode: "monitor" | "enforce") => {
    const e = new Engine({ brute_force_ip: { limit: 1 } }, mode);
    e.hit("brute_force_ip", ip("5.5.5.5"), T);
    return e;
  };

  it("a rule on monitor never blocks but says it would", () => {
    expect(tripped("monitor").decide({ ip: "5.5.5.5" }, T)).toMatchObject({ allowed: true, wouldBlock: true, rule: "brute_force_ip" });
  });

  it("the policy's rule action replaces the configured default", () => {
    const e = tripped("monitor");
    e.setPolicy(policy({ rules: { brute_force_ip: { action: "block", enabled: true, limit: 1, windowSeconds: 600, blockSeconds: 3600 } } }));
    expect(e.decide({ ip: "5.5.5.5" }, T).allowed).toBe(false);
    e.setPolicy(policy({ rules: { brute_force_ip: { action: "monitor", enabled: true, limit: 1, windowSeconds: 600, blockSeconds: 3600 } } }));
    expect(e.decide({ ip: "5.5.5.5" }, T)).toMatchObject({ allowed: true, wouldBlock: true });
  });

  it("a rule on block wins over one on monitor for the same subject", () => {
    const e = new Engine({ brute_force_ip: { limit: 1, action: "monitor", blockSeconds: 7200 }, probing: { limit: 1, action: "block" } });
    e.hit("brute_force_ip", ip("5.5.5.5"), T);
    e.hit("probing", ip("5.5.5.5"), T);
    expect(e.decide({ ip: "5.5.5.5" }, T)).toMatchObject({ allowed: false, rule: "probing" });
  });

  it("rules restricts which local blocks apply", () => {
    const e = tripped("enforce");
    expect(e.decide({ ip: "5.5.5.5", rules: ["hammering"] }, T).allowed).toBe(true);
    expect(e.decide({ ip: "5.5.5.5", rules: ["brute_force_ip"] }, T).allowed).toBe(false);
  });

  it("blocklist blocks in monitor mode too, honours expiry, matches CIDRs and accounts", () => {
    const e = new Engine();
    e.setPolicy(
      policy({
        blocklist: [
          { kind: "ip", value: "7.7.7.7", expiresAt: new Date(T + 60_000).toISOString() },
          { kind: "cidr", value: "2001:db8::/32" },
          { kind: "account", value: "hash-1" },
        ],
      }),
    );
    expect(e.decide({ ip: "7.7.7.7" }, T)).toEqual({ allowed: false, reason: "blocklist", retryAfterSeconds: 60 });
    expect(e.decide({ ip: "7.7.7.7" }, T + 60_000).allowed).toBe(true);
    expect(e.decide({ ip: "2001:db8:1::5" }, T).allowed).toBe(false);
    expect(e.decide({ ip: "2001:db9::5" }, T).allowed).toBe(true);
    expect(e.decide({ accounts: ["u", "hash-1"] }, T).allowed).toBe(false);
  });

  it("the allowlist wins over everything and stops counting", () => {
    const e = new Engine({ brute_force_ip: { limit: 1 } }, "enforce");
    e.setPolicy(policy({ allowlist: [{ kind: "cidr", value: "10.0.0.0/8" }], blocklist: [{ kind: "ip", value: "10.1.1.1" }] }));
    expect(e.hit("brute_force_ip", ip("10.1.1.1"), T)).toBeNull();
    expect(e.decide({ ip: "10.1.1.1" }, T)).toEqual({ allowed: true });
  });

  it("a new sign-in signs out sessions older than it, without denying", () => {
    const e = new Engine();
    const since = new Date(T).toISOString();
    e.setPolicy(policy({ stepUp: [{ kind: "account", value: "u9", since }, { kind: "account", value: "u8" }] }));
    expect(e.decide({ accounts: ["u9"], sessionCreatedAt: T - 1 }, T)).toEqual({ allowed: true, signOut: true });
    expect(e.decide({ accounts: ["u9"], sessionCreatedAt: T + 1 }, T)).toEqual({ allowed: true }); // signed in again
    expect(e.decide({ accounts: ["u9"] }, T)).toEqual({ allowed: true }); // session age unknown
    expect(e.decide({ accounts: ["u8"], sessionCreatedAt: T - 1 }, T)).toEqual({ allowed: true }); // no since (older server)
  });

  it("a blocked account signs out, a blocked IP does not", () => {
    const e = new Engine();
    e.setPolicy(policy({ blocklist: [{ kind: "ip", value: "1.1.1.1" }, { kind: "account", value: "u9" }] }));
    expect(e.decide({ ip: "1.1.1.1", accounts: ["u9"] }, T)).toMatchObject({ allowed: false, reason: "blocklist", signOut: true });
    expect(e.decide({ ip: "1.1.1.1", accounts: ["u1"] }, T)).toEqual({ allowed: false, reason: "blocklist" });
  });

  it("clear lifts a local block", () => {
    const e = tripped("enforce");
    e.clear(ip("5.5.5.5"));
    expect(e.decide({ ip: "5.5.5.5" }, T).allowed).toBe(true);
  });
});

describe("ip parsing", () => {
  it("parses v4, v6 and mapped addresses", () => {
    expect(parseIp("1.2.3.4")).toEqual({ v: 4, n: 0x01020304n });
    expect(parseIp("::ffff:1.2.3.4")).toEqual({ v: 4, n: 0x01020304n });
    expect(parseIp("::1")).toEqual({ v: 6, n: 1n });
    expect(parseIp("[2001:db8::1]")?.v).toBe(6);
    expect(parseIp("fe80::1%eth0")?.v).toBe(6);
    for (const bad of ["1.2.3", "256.1.1.1", "1::2::3", "gggg::", "1:2:3:4:5:6:7:8:9", ""]) expect(parseIp(bad)).toBeNull();
  });

  it("matches CIDRs per family", () => {
    expect(inCidr(parseIp("192.168.1.77")!, "192.168.1.0/24")).toBe(true);
    expect(inCidr(parseIp("192.168.2.1")!, "192.168.1.0/24")).toBe(false);
    // an empty or non-decimal prefix never widens to /0
    expect(inCidr(parseIp("8.8.8.8")!, "1.2.3.4/")).toBe(false);
    expect(inCidr(parseIp("8.8.8.8")!, "1.2.3.4/0x8")).toBe(false);
    expect(inCidr(parseIp("192.168.2.1")!, "0.0.0.0/0")).toBe(true);
    expect(inCidr(parseIp("::ffff:10.0.0.1")!, "10.0.0.0/8")).toBe(true);
    expect(inCidr(parseIp("10.0.0.1")!, "::/0")).toBe(false);
    expect(inCidr(parseIp("10.0.0.1")!, "10.0.0.0/33")).toBe(false);
    expect(matches([{ kind: "ip", value: "::ffff:1.2.3.4" }], "1.2.3.4", [], T)).toBeDefined();
  });
});

describe("new rules", () => {
  it("credential_stuffing counts distinct accounts per IP, not attempts", () => {
    const e = new Engine({}, "enforce");
    for (let i = 0; i < 10; i++) expect(e.hitDistinct("credential_stuffing", ip("5.5.5.5"), "same", T + i)).toBeNull();
    for (let i = 1; i < 4; i++) expect(e.hitDistinct("credential_stuffing", ip("5.5.5.5"), `a${i}`, T + 20 + i)).toBeNull();
    expect(e.hitDistinct("credential_stuffing", ip("5.5.5.5"), "a4", T + 30)).toMatchObject({ rule: "credential_stuffing", count: 5, blocks: true });
    expect(e.decide({ ip: "5.5.5.5" }, T + 31)).toMatchObject({ allowed: false, rule: "credential_stuffing" });
    // Accounts that slid out of the window no longer count.
    const f = new Engine();
    for (let i = 0; i < 4; i++) f.hitDistinct("credential_stuffing", ip("6.6.6.6"), `b${i}`, T);
    expect(f.hitDistinct("credential_stuffing", ip("6.6.6.6"), "b9", T + 600_001)).toBeNull();
  });

  it("opt-in rules block only where the app names them", () => {
    const e = new Engine({ signup_flood: { limit: 2 }, reset_flood: { limit: 1 } }, "enforce");
    e.hit("signup_flood", ip("7.7.7.7"), T);
    expect(e.hit("signup_flood", ip("7.7.7.7"), T)).toMatchObject({ blocks: true });
    expect(e.decide({ ip: "7.7.7.7" }, T)).toEqual({ allowed: true }); // sign-in, browsing: untouched
    expect(e.decide({ ip: "7.7.7.7", rules: ["signup_flood"] }, T)).toMatchObject({ allowed: false, rule: "signup_flood" });
    e.hit("reset_flood", acct("victim"), T);
    expect(e.decide({ accounts: ["victim"] }, T)).toEqual({ allowed: true }); // mail bombing never locks the account
    expect(e.decide({ accounts: ["victim"], rules: ["reset_flood"] }, T)).toMatchObject({ allowed: false });
  });

  it("brute force blocks of an account spare IPs it signed in from (lockout protection)", () => {
    const e = new Engine({ brute_force_account: { limit: 2 } }, "enforce");
    e.remember(["victim"], "1.1.1.1", T);
    e.remember(["victim"], "2001:db8:1:1::5", T);
    e.hit("brute_force_account", acct("victim"), T);
    e.hit("brute_force_account", acct("victim"), T);
    expect(e.decide({ ip: "9.9.9.9", accounts: ["victim"] }, T)).toMatchObject({ allowed: false, rule: "brute_force_account" });
    expect(e.decide({ ip: "1.1.1.1", accounts: ["victim"] }, T)).toEqual({ allowed: true });
    expect(e.decide({ ip: "2001:db8:1:1::9", accounts: ["victim"] }, T)).toEqual({ allowed: true }); // same /64
    expect(e.decide({ ip: "1.1.1.1", accounts: ["victim"], ipTrusted: false }, T)).toMatchObject({ allowed: false });
    // Other account rules are the user's own doing: no exception.
    e.hit("authz_probe", acct("victim"), T);
    const g = new Engine({ authz_probe: { limit: 1 } }, "enforce");
    g.remember(["u"], "1.1.1.1", T);
    g.hit("authz_probe", acct("u"), T);
    expect(g.decide({ ip: "1.1.1.1", accounts: ["u"] }, T)).toMatchObject({ allowed: false, rule: "authz_probe" });
    // Known IPs expire after 30 days.
    expect(e.decide({ ip: "1.1.1.1", accounts: ["victim"] }, T + 31 * 86_400_000)).toEqual({ allowed: true }); // block over too
  });

  it("policy: exceptKnownIps account blocks and blocked countries", () => {
    const e = new Engine();
    e.setPolicy(policy({ countriesAction: "block", blocklist: [{ kind: "account", value: "victim", exceptKnownIps: true }, { kind: "account", value: "rogue" }], blockCountries: ["T1", "RU"] }));
    e.remember(["victim", "rogue"], "1.1.1.1", T);
    expect(e.decide({ ip: "1.1.1.1", accounts: ["victim"] }, T)).toEqual({ allowed: true });
    expect(e.decide({ ip: "8.8.8.8", accounts: ["victim"] }, T)).toMatchObject({ allowed: false, reason: "blocklist" });
    expect(e.decide({ ip: "1.1.1.1", accounts: ["rogue"] }, T)).toMatchObject({ allowed: false, reason: "blocklist" });
    expect(e.decide({ ip: "8.8.8.8", country: "t1" }, T)).toMatchObject({ allowed: false, reason: "country" });
    expect(e.decide({ ip: "8.8.8.8", country: "AT" }, T)).toEqual({ allowed: true });
    e.setPolicy(policy({ countriesAction: "block", blockCountries: ["RU"], allowlist: [{ kind: "ip", value: "8.8.8.8" }] }));
    expect(e.decide({ ip: "8.8.8.8", country: "RU" }, T)).toEqual({ allowed: true }); // the allowlist wins
  });

  it("policy: allowed countries, unknown country passes", () => {
    const e = new Engine();
    e.setPolicy(policy({ countriesAction: "block", allowCountries: ["AT", "DE"] }));
    expect(e.decide({ ip: "8.8.8.8", country: "at" }, T)).toEqual({ allowed: true });
    expect(e.decide({ ip: "8.8.8.8", country: "US" }, T)).toMatchObject({ allowed: false, reason: "country" });
    expect(e.decide({ ip: "8.8.8.8" }, T)).toEqual({ allowed: true }); // no country header: not refused
  });

  it("policy: blocked reputation ranges refuse, IPv6 by its /64, the allowlist wins", () => {
    const e = new Engine();
    e.setPolicy(policy({ blockReputation: { tor: ["203.0.113.66/32", "2001:db8:66::1/128"], spamhaus: ["198.51.100.0/24", "junk", "1.2.3.4/99", "9.9.9.9/", "9.9.9.9/0x8"] } }));
    expect(e.decide({ ip: "203.0.113.66" }, T)).toEqual({ allowed: false, reason: "reputation", category: "tor" });
    expect(e.decide({ ip: "203.0.113.67" }, T)).toEqual({ allowed: true }); // also: no malformed range became a /0
    expect(e.decide({ ip: "198.51.100.200" }, T)).toMatchObject({ allowed: false, category: "spamhaus" });
    expect(e.decide({ ip: "2001:db8:66::abcd" }, T)).toMatchObject({ allowed: false, category: "tor" }); // same /64
    expect(e.decide({ ip: "2001:db8:67::1" }, T)).toEqual({ allowed: true });
    expect(e.decide({ ip: "::ffff:203.0.113.66" }, T)).toMatchObject({ allowed: false, category: "tor" });
    e.setPolicy(policy({ blockReputation: { tor: ["203.0.113.66/32"] }, allowlist: [{ kind: "ip", value: "203.0.113.66" }] }));
    expect(e.decide({ ip: "203.0.113.66" }, T)).toEqual({ allowed: true });
    e.setPolicy(policy({}));
    expect(e.decide({ ip: "198.51.100.200" }, T)).toEqual({ allowed: true }); // a new policy replaces the ranges
  });

  it("policy lists on monitor only say they would block; blocked entries win; manual blocks still block", () => {
    const e = new Engine();
    e.setPolicy(
      policy({
        blockCountries: ["RU"],
        monitorReputation: { tor: ["203.0.113.66/32"], spamhaus: ["198.51.100.0/24"] },
        blockReputation: { spamhaus: ["198.51.100.0/24"] },
        monitorAgents: ["training"],
        blockAgents: ["search"],
        blocklist: [{ kind: "ip", value: "9.9.9.9" }],
      }),
    );
    expect(e.decide({ ip: "198.51.100.7" }, T)).toEqual({ allowed: false, reason: "reputation", category: "spamhaus" });
    expect(e.decide({ ip: "8.8.8.8", userAgent: "Mozilla/5.0 (compatible; OAI-SearchBot/1.0)" }, T)).toMatchObject({ allowed: false, reason: "agent", category: "search" });
    expect(e.decide({ ip: "8.8.8.8", country: "RU" }, T)).toEqual({ allowed: true, reason: "country", wouldBlock: true });
    expect(e.decide({ ip: "203.0.113.66" }, T)).toEqual({ allowed: true, reason: "reputation", category: "tor", wouldBlock: true });
    expect(e.decide({ ip: "8.8.8.8", userAgent: "Mozilla/5.0 (compatible; GPTBot/1.2)" }, T)).toEqual({ allowed: true, reason: "agent", category: "training", wouldBlock: true });
    expect(e.decide({ ip: "9.9.9.9", country: "RU" }, T)).toMatchObject({ allowed: false, reason: "blocklist" });
  });

  it("a list on monitor never lets through what a later list or local rule on block refuses", () => {
    const e = new Engine({ brute_force_ip: { limit: 1, action: "block" } });
    e.setPolicy(policy({ monitorReputation: { tor: ["203.0.113.66/32"] }, blockAgents: ["search"], blockCountries: ["RU"], countriesAction: "block" }));
    expect(e.decide({ ip: "203.0.113.66", country: "RU" }, T)).toMatchObject({ allowed: false, reason: "country" });
    expect(e.decide({ ip: "203.0.113.66", userAgent: "OAI-SearchBot/1.0" }, T)).toMatchObject({ allowed: false, reason: "agent", category: "search" });
    expect(e.decide({ ip: "203.0.113.66" }, T)).toEqual({ allowed: true, reason: "reputation", category: "tor", wouldBlock: true });
    e.hit("brute_force_ip", ip("203.0.113.66"), T);
    expect(e.decide({ ip: "203.0.113.66" }, T)).toMatchObject({ allowed: false, reason: "rule", rule: "brute_force_ip" });
  });
});
