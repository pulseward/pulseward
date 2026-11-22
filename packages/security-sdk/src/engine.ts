/**
 * Local detection engine: per-process sliding windows that decide in real time whether a subject
 * (IP or account) is blocked. Ported from the member portal's abuse.ts (windows, blocks, sweep,
 * harvest) and the ecosystem hub's security-rules.ts (per-target windows capped at `limit`
 * timestamps, so each hit is O(limit)). No I/O: the client feeds it and reports what it returns.
 */
import type { Decision, Detection, LocalRule, Mode, Policy, PolicyEntry, RuleConfig } from "./types.js";

export const DEFAULT_RULES: Record<LocalRule, RuleConfig> = {
  brute_force_ip: { enabled: true, limit: 20, windowSeconds: 600, blockSeconds: 3600 },
  brute_force_account: { enabled: true, limit: 10, windowSeconds: 600, blockSeconds: 900 },
  authz_probe: { enabled: true, limit: 30, windowSeconds: 600, blockSeconds: 3600 },
  harvest: { enabled: true, limit: 1000, windowSeconds: 86_400, blockSeconds: 86_400 },
  hammering: { enabled: true, limit: 300, windowSeconds: 60, blockSeconds: 300 },
};
const LOCAL_RULES = Object.keys(DEFAULT_RULES) as LocalRule[];
/** Harvest raises one alert-only detection at this share of its limit. */
export const HARVEST_ALERT_AT = 0.6;

export const DEFAULT_POLICY: Policy = { version: 0, mode: "monitor", refreshSeconds: 60, rules: {}, blocklist: [], allowlist: [], stepUp: [] };

const SWEEP_EVERY_MS = 60_000;

type Hits = { ts: number[]; blockedUntil: number };
type Records = { keys: Set<string>; resetAt: number; alerted: boolean; blockedUntil: number };
type CountRule = Exclude<LocalRule, "harvest">;
export type Subject = Detection["subject"];

export type CheckInput = {
  ip?: string;
  /** Account identifiers of the request: user id and/or email hash. */
  accounts?: string[];
  /** Only these local rules may block (blocklist and allowlist always apply). Default: all. */
  rules?: LocalRule[];
};

export class Engine {
  private hits = new Map<string, Hits>();
  private records = new Map<string, Records>();
  private nextSweepAt = 0;
  policy: Policy = DEFAULT_POLICY;

  constructor(
    private overrides: Partial<Record<LocalRule, Partial<RuleConfig>>> = {},
    private defaultMode: Mode = "monitor",
    private maxKeys = 10_000,
  ) {}

  /** Mode in force: the platform policy once one arrived, else the configured default. */
  get mode(): Mode {
    return this.policy.version > 0 ? this.policy.mode : this.defaultMode;
  }

  /** Effective rule: built-in default < app override < platform policy. */
  rule(name: LocalRule): RuleConfig {
    return { ...DEFAULT_RULES[name], ...this.overrides[name], ...this.policy.rules[name] };
  }

  setPolicy(p: Policy) {
    this.policy = p;
  }

  allowed(ip: string | undefined, accounts: string[], now: number): boolean {
    return matches(this.policy.allowlist, ip, accounts, now) !== undefined;
  }

  /** One event against a counting rule; returns a detection when it starts a block. */
  hit(rule: CountRule, subject: Subject, now: number): Detection | null {
    const cfg = this.rule(rule);
    if (!cfg.enabled || !subject.id || this.allowed(subject.kind === "ip" ? subject.id : undefined, subject.kind === "account" ? [subject.id] : [], now)) return null;
    this.sweep(now);
    const key = `${rule}|${subject.kind}|${subject.id}`;
    const e = this.hits.get(key) ?? { ts: [], blockedUntil: 0 };
    const windowMs = cfg.windowSeconds * 1000;
    while (e.ts.length && e.ts[0]! <= now - windowMs) e.ts.shift();
    e.ts.push(now);
    if (e.ts.length > cfg.limit) e.ts.shift();
    touch(this.hits, key, e, this.maxKeys);
    if (e.ts.length < cfg.limit || e.blockedUntil > now) return null;
    e.blockedUntil = now + cfg.blockSeconds * 1000;
    return { rule, subject, count: e.ts.length, limit: cfg.limit, windowSeconds: cfg.windowSeconds, blockSeconds: cfg.blockSeconds, blocks: true };
  }

  /**
   * Distinct records `userId` was shown (harvest). One alert-only detection at HARVEST_ALERT_AT of the
   * limit, a block at the limit until the window ends. `alertOnly` (staff paging lists for their
   * work): one detection at the limit, never a block.
   */
  addRecords(userId: string, keys: string[], now: number, alertOnly = false): Detection | null {
    const cfg = this.rule("harvest");
    if (!cfg.enabled || !userId || this.allowed(undefined, [userId], now)) return null;
    this.sweep(now);
    let r = this.records.get(userId);
    if (!r || r.resetAt <= now) {
      // ponytail: fixed window like abuse.ts; a harvester spanning the reset gets up to 2x.
      r = { keys: new Set(), resetAt: now + cfg.windowSeconds * 1000, alerted: false, blockedUntil: 0 };
    }
    touch(this.records, userId, r, this.maxKeys);
    const subject: Subject = { kind: "account", id: userId };
    const d = (blocks: boolean, blockSeconds: number): Detection => ({ rule: "harvest", subject, count: r.keys.size, limit: cfg.limit, windowSeconds: cfg.windowSeconds, blockSeconds, blocks });
    let out: Detection | null = null;
    for (const k of keys) {
      if (r.keys.size >= cfg.limit) break;
      r.keys.add(k);
      if (r.keys.size >= cfg.limit) {
        r.alerted = true;
        if (alertOnly) return d(false, 0);
        r.blockedUntil = r.resetAt;
        return d(true, Math.ceil((r.resetAt - now) / 1000));
      }
      if (!alertOnly && !r.alerted && r.keys.size >= Math.ceil(cfg.limit * HARVEST_ALERT_AT)) {
        r.alerted = true;
        out = d(false, 0);
      }
    }
    return out;
  }

  /** The decision for a request, from the policy lists and the active local blocks. */
  decide(input: CheckInput, now: number): Decision {
    const ip = input.ip || undefined;
    const accounts = (input.accounts ?? []).filter(Boolean);
    if (this.allowed(ip, accounts, now)) return { allowed: true };
    const stepUp = matches(this.policy.stepUp, undefined, accounts, now) !== undefined || undefined;
    const listed = matches(this.policy.blocklist, ip, accounts, now);
    if (listed) {
      // Manual blocks by an admin apply in every mode.
      const until = listed.expiresAt ? Date.parse(listed.expiresAt) : NaN;
      return { allowed: false, reason: "blocklist", ...(until > now && { retryAfterSeconds: Math.ceil((until - now) / 1000) }), ...(stepUp && { stepUp }) };
    }
    let blockedUntil = 0;
    let rule: LocalRule | undefined;
    const consider = (r: LocalRule, until: number | undefined) => {
      if (until && until > now && until > blockedUntil && (!input.rules || input.rules.includes(r))) {
        blockedUntil = until;
        rule = r;
      }
    };
    for (const r of LOCAL_RULES) {
      if (r === "harvest") {
        for (const a of accounts) consider(r, this.records.get(a)?.blockedUntil);
        continue;
      }
      if (ip) consider(r, this.hits.get(`${r}|ip|${ip}`)?.blockedUntil);
      for (const a of accounts) consider(r, this.hits.get(`${r}|account|${a}`)?.blockedUntil);
    }
    if (!rule) return { allowed: true, ...(stepUp && { stepUp }) };
    const retryAfterSeconds = Math.ceil((blockedUntil - now) / 1000);
    if (this.mode !== "enforce") return { allowed: true, reason: "rule", rule, retryAfterSeconds, wouldBlock: true, ...(stepUp && { stepUp }) };
    return { allowed: false, reason: "rule", rule, retryAfterSeconds, ...(stepUp && { stepUp }) };
  }

  /** Lifts every local block and counter of a subject (e.g. after a false positive). */
  clear(subject: Subject) {
    for (const r of LOCAL_RULES) this.hits.delete(`${r}|${subject.kind}|${subject.id}`);
    if (subject.kind === "account") this.records.delete(subject.id);
  }

  /** Number of tracked keys (for tests and diagnostics). */
  get size() {
    return this.hits.size + this.records.size;
  }

  private sweep(now: number) {
    if (now < this.nextSweepAt) return;
    this.nextSweepAt = now + SWEEP_EVERY_MS;
    for (const [k, e] of this.hits) {
      const cfg = this.rule(k.split("|")[0] as CountRule);
      const newest = e.ts[e.ts.length - 1] ?? 0;
      if (e.blockedUntil <= now && newest <= now - cfg.windowSeconds * 1000) this.hits.delete(k);
    }
    for (const [k, r] of this.records) if (r.resetAt <= now) this.records.delete(k);
  }
}

/** Re-inserts key at the end (most recent) and evicts the oldest keys beyond max. */
function touch<V>(m: Map<string, V>, key: string, v: V, max: number) {
  m.delete(key);
  m.set(key, v);
  while (m.size > max) m.delete(m.keys().next().value!);
}

/** The first unexpired entry matching the IP or one of the accounts. */
export function matches(list: PolicyEntry[], ip: string | undefined, accounts: string[], now: number): PolicyEntry | undefined {
  const addr = ip ? parseIp(ip) : null;
  return list.find((e) => {
    if (e.expiresAt && Date.parse(e.expiresAt) <= now) return false;
    if (e.kind === "account") return accounts.includes(e.value);
    if (!addr) return false;
    if (e.kind === "ip") {
      const v = parseIp(e.value);
      return !!v && v.v === addr.v && v.n === addr.n;
    }
    return inCidr(addr, e.value);
  });
}

type Addr = { v: 4 | 6; n: bigint };

/** Parses IPv4 and IPv6 (incl. "::", embedded IPv4 and IPv4-mapped addresses, which become IPv4). */
export function parseIp(s: string): Addr | null {
  s = s.trim();
  if (s.startsWith("[") && s.endsWith("]")) s = s.slice(1, -1);
  const zone = s.indexOf("%");
  if (zone >= 0) s = s.slice(0, zone);
  if (!s.includes(":")) {
    const n = v4(s);
    return n === null ? null : { v: 4, n };
  }
  const halves = s.split("::");
  if (halves.length > 2) return null;
  const groups = (h: string) => (h === "" ? [] : h.split(":"));
  const head = groups(halves[0]!);
  const tail = halves.length === 2 ? groups(halves[1]!) : [];
  const words: number[] = [];
  const push = (parts: string[], last: boolean): boolean => {
    for (let i = 0; i < parts.length; i++) {
      const p = parts[i]!;
      if (last && i === parts.length - 1 && p.includes(".")) {
        const n = v4(p);
        if (n === null) return false;
        words.push(Number(n >> 16n), Number(n & 0xffffn));
      } else if (/^[0-9a-f]{1,4}$/i.test(p)) words.push(parseInt(p, 16));
      else return false;
    }
    return true;
  };
  const hasTail = halves.length === 2;
  if (!push(head, !hasTail)) return null;
  const headLen = words.length;
  if (!push(tail, true)) return null;
  const tailWords = words.splice(headLen);
  if (hasTail) {
    if (headLen + tailWords.length > 7) return null;
    words.push(...new Array<number>(8 - headLen - tailWords.length).fill(0), ...tailWords);
  }
  if (words.length !== 8) return null;
  let n = 0n;
  for (const w of words) n = (n << 16n) | BigInt(w);
  if (n >> 32n === 0xffffn) return { v: 4, n: n & 0xffffffffn }; // ::ffff:a.b.c.d
  return { v: 6, n };
}

function v4(s: string): bigint | null {
  const p = s.split(".");
  if (p.length !== 4) return null;
  let n = 0n;
  for (const x of p) {
    if (!/^\d{1,3}$/.test(x) || Number(x) > 255) return null;
    n = (n << 8n) | BigInt(x);
  }
  return n;
}

export function inCidr(addr: Addr, cidr: string): boolean {
  const [base, len] = cidr.split("/");
  const net = base ? parseIp(base) : null;
  if (!net || net.v !== addr.v) return false;
  const bits = net.v === 4 ? 32 : 128;
  const l = len === undefined ? bits : Number(len);
  if (!Number.isInteger(l) || l < 0 || l > bits) return false;
  const shift = BigInt(bits - l);
  return net.n >> shift === addr.n >> shift;
}
