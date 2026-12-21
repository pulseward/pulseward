// SPDX-License-Identifier: MIT

/**
 * Local detection engine: per-process sliding windows that decide in real time whether a subject
 * (IP or account) is blocked. Ported from the member portal's abuse.ts (windows, blocks, sweep,
 * harvest) and the ecosystem hub's security-rules.ts (per-target windows capped at `limit`
 * timestamps, so each hit is O(limit)). No I/O: the client feeds it and reports what it returns.
 */
import { agentOf } from "./agents.js";
import type { Decision, Detection, ListAction, LocalRule, Mode, Policy, PolicyEntry, RuleAction, RuleConfig } from "./types.js";

export const DEFAULT_RULES: Record<LocalRule, RuleConfig> = {
  brute_force_ip: { enabled: true, limit: 20, windowSeconds: 600, blockSeconds: 3600 },
  brute_force_account: { enabled: true, limit: 10, windowSeconds: 600, blockSeconds: 900 },
  authz_probe: { enabled: true, limit: 30, windowSeconds: 600, blockSeconds: 3600 },
  harvest: { enabled: true, limit: 1000, windowSeconds: 86_400, blockSeconds: 0 }, // blocks until the window ends; blockSeconds unused (Go sdkRules: 0)
  hammering: { enabled: true, limit: 300, windowSeconds: 60, blockSeconds: 300 },
  credential_stuffing: { enabled: true, limit: 5, windowSeconds: 600, blockSeconds: 3600 },
  probing: { enabled: true, limit: 30, windowSeconds: 600, blockSeconds: 900 },
  adaptive_probing: { enabled: true, limit: 15, windowSeconds: 120, blockSeconds: 3600 },
  scanner: { enabled: true, limit: 3, windowSeconds: 600, blockSeconds: 3600 },
  enumeration: { enabled: true, limit: 10, windowSeconds: 600, blockSeconds: 3600 },
  signup_flood: { enabled: true, limit: 10, windowSeconds: 3600, blockSeconds: 3600 },
  reset_flood: { enabled: true, limit: 5, windowSeconds: 3600, blockSeconds: 3600 },
};
/**
 * Rules that block only where the app names them in `check`/`guard` `rules` (the sign-up or reset
 * endpoint): a flood of sign-ups or reset mails must never lock anyone out of signing in.
 */
export const OPT_IN_RULES: ReadonlySet<LocalRule> = new Set<LocalRule>(["signup_flood", "reset_flood"]);
/** A successful sign-in makes its IP known to the account for this long (lockout protection). */
const KNOWN_IP_MS = 30 * 86_400_000;
const KNOWN_IPS_PER_ACCOUNT = 5;
const LOCAL_RULES = Object.keys(DEFAULT_RULES) as LocalRule[];
/** Harvest raises one alert-only detection at this share of its limit. */
const HARVEST_ALERT_AT = 0.6;

export const DEFAULT_POLICY: Policy = {
  version: 0,
  refreshSeconds: 60,
  rules: {},
  blocklist: [],
  allowlist: [],
  stepUp: [],
  clear: [],
  blockCountries: [],
  allowCountries: [],
  countriesAction: "monitor",
  blockReputation: {},
  monitorReputation: {},
  blockAgents: [],
  monitorAgents: [],
  testToken: "",
};

const SWEEP_EVERY_MS = 60_000;

type Hits = { ts: number[] };
type Records = { keys: Set<string>; resetAt: number; alerted: boolean };
type CountRule = Exclude<LocalRule, "harvest">;
export type Subject = Detection["subject"];

export type CheckInput = {
  ip?: string;
  /** Account identifiers of the request: user id and/or email hash. */
  accounts?: string[];
  /** Only these local rules may block (blocklist and allowlist always apply). Default: all. */
  rules?: LocalRule[];
  /** false: the IP comes from a header the client controls, so an allowlisted or known IP is not honoured. */
  ipTrusted?: boolean;
  /** ISO 3166-1 alpha-2 country of the request from a header your edge sets ("T1" = Tor), for blockCountries. */
  country?: string;
  /** When the signed-in user's session was created (ms), for the policy's "require new sign-in" entries. */
  sessionCreatedAt?: number;
  /** The request's User-Agent header, for blockAgents. */
  userAgent?: string;
  /** The request's X-Pulseward-Test header: the policy's testToken refuses it in every case. */
  test?: string;
};

/**
 * Memory is bounded per structure, and flooding one can never lift a block: windows (`hits`,
 * per rule and subject), request counts for hammering (`requests`, own map so a flood of
 * requests cannot push out account lockouts) and harvest sets (`records`) evict their oldest
 * keys when full, while active blocks live in `blocks`, one table per class (account, ip,
 * hammering) with a budget of maxKeys each, so a flood of one class can only ever evict blocks of
 * the same class. Expired blocks go first. IPv6 subjects are
 * keyed by their /64, since one host usually controls a whole /64.
 */
export class Engine {
  private hits = new Map<string, Hits>();
  private requests = new Map<string, Hits>();
  private records = new Map<string, Records>();
  // "<rule>|<kind>|<key>" -> distinct value -> last seen (ms), e.g. accounts failing from one IP.
  private distinct = new Map<string, Map<string, number>>();
  // account -> IP key -> last successful sign-in (ms): brute force blocks of the account spare these IPs.
  private known = new Map<string, Map<string, number>>();
  // "<rule>|<kind>|<key>" -> blocked until (ms), per class: see blockClass.
  private blocks = { account: new Map<string, number>(), ip: new Map<string, number>(), hammering: new Map<string, number>() };
  private nextSweepAt = 0;
  // block- and monitorReputation as "<v>|<bits>|<network hex>" -> list entry, plus the prefix lengths present per family.
  private reputation = reputationIndex({}, {});
  // The allowlist and blocklist, indexed: every guarded request looks both up.
  private allowIndex = listIndex([]);
  private blockIndex = listIndex([]);
  policy: Policy = DEFAULT_POLICY;

  constructor(
    private overrides: Partial<Record<LocalRule, Partial<RuleConfig>>> = {},
    private defaultMode: Mode = "monitor",
    private maxKeys = 10_000,
  ) {}

  /** Effective rule: built-in default < app override < platform policy, with its action. */
  rule(name: LocalRule): RuleConfig & { action: RuleAction } {
    const c = { ...DEFAULT_RULES[name], ...this.overrides[name], ...this.policy.rules[name] };
    const action = c.action ?? (c.enabled === false ? "off" : this.defaultMode === "enforce" ? "block" : "monitor");
    return { ...c, action, enabled: action !== "off" };
  }

  /** Applies a new policy; each clear entry lifts its subject's local blocks once (by ID). */
  setPolicy(p: Policy) {
    const seen = new Set(this.policy.clear.map((c) => c.id));
    for (const c of p.clear) if (!seen.has(c.id)) this.clear({ kind: c.kind, id: c.value });
    if (p.blockReputation !== this.policy.blockReputation || p.monitorReputation !== this.policy.monitorReputation)
      this.reputation = reputationIndex(p.blockReputation, p.monitorReputation);
    this.allowIndex = listIndex(p.allowlist);
    this.blockIndex = listIndex(p.blocklist);
    this.policy = p;
  }

  /** The reputation category (and its action) whose ranges contain the IP. */
  private reputationOf(ip: string | undefined): ListEntry | undefined {
    const a = ip ? parseIp(ip) : null;
    if (!a) return undefined;
    for (const l of this.reputation.lens[a.v]) {
      const c = this.reputation.nets.get(netKey(a, l));
      if (c) return c;
    }
    return undefined;
  }

  allowed(ip: string | undefined, accounts: string[], now: number): boolean {
    return lookup(this.allowIndex, ip, accounts, now) !== undefined;
  }

  private blockTable(key: string): Map<string, number> {
    const [rule, kind] = key.split("|");
    return rule === "hammering" ? this.blocks.hammering : kind === "ip" ? this.blocks.ip : this.blocks.account;
  }

  private blockedUntil(key: string, now: number): number {
    const until = this.blockTable(key).get(key) ?? 0;
    return until > now ? until : 0;
  }

  private block(key: string, until: number, now: number) {
    const table = this.blockTable(key);
    table.delete(key);
    if (table.size >= this.maxKeys) {
      for (const [k, u] of table) if (u <= now) table.delete(k);
      if (table.size >= this.maxKeys) {
        // ponytail: a class full of active blocks drops its soonest-ending one (in-memory ceiling,
        // reached only after maxKeys subjects each failed `limit` times); platform-side policy
        // blocks (Pulseward findings -> blocklist) are the durable layer above it.
        let soonest: string | undefined;
        let min = Infinity;
        for (const [k, u] of table) if (u < min) [soonest, min] = [k, u];
        if (soonest !== undefined) table.delete(soonest);
      }
    }
    table.set(key, until);
  }

  /** One event against a counting rule; returns a detection when it starts a block. */
  hit(rule: CountRule, subject: Subject, now: number): Detection | null {
    const cfg = this.rule(rule);
    if (!cfg.enabled || !subject.id || this.allowed(subject.kind === "ip" ? subject.id : undefined, subject.kind === "account" ? [subject.id] : [], now)) return null;
    this.sweep(now);
    const key = `${rule}|${subject.kind}|${subjectKey(subject)}`;
    const map = rule === "hammering" ? this.requests : this.hits;
    const e = map.get(key) ?? { ts: [] };
    const windowMs = cfg.windowSeconds * 1000;
    while (e.ts.length && e.ts[0]! <= now - windowMs) e.ts.shift();
    e.ts.push(now);
    if (e.ts.length > cfg.limit) e.ts.shift();
    touch(map, key, e, this.maxKeys);
    return this.trip(rule, subject, key, e.ts.length, cfg, now);
  }

  /** One distinct value (e.g. an account failing from the subject IP) against a counting rule. */
  hitDistinct(rule: CountRule, subject: Subject, value: string, now: number): Detection | null {
    const cfg = this.rule(rule);
    if (!cfg.enabled || !subject.id || !value || this.allowed(subject.kind === "ip" ? subject.id : undefined, subject.kind === "account" ? [subject.id] : [], now)) return null;
    this.sweep(now);
    const key = `${rule}|${subject.kind}|${subjectKey(subject)}`;
    const seen = this.distinct.get(key) ?? new Map<string, number>();
    for (const [v, t] of seen) {
      if (t > now - cfg.windowSeconds * 1000) break; // insertion order = time order
      seen.delete(v);
    }
    seen.delete(value);
    seen.set(value, now);
    if (seen.size > cfg.limit) seen.delete(seen.keys().next().value!);
    touch(this.distinct, key, seen, this.maxKeys);
    return this.trip(rule, subject, key, seen.size, cfg, now);
  }

  private trip(rule: CountRule, subject: Subject, key: string, count: number, cfg: RuleConfig, now: number): Detection | null {
    if (count < cfg.limit || this.blockedUntil(key, now)) return null;
    this.block(key, now + cfg.blockSeconds * 1000, now);
    return { rule, subject, count, limit: cfg.limit, windowSeconds: cfg.windowSeconds, blockSeconds: cfg.blockSeconds, blocks: true };
  }

  /** A successful sign-in: the IP becomes known to the accounts (see decide). */
  remember(accounts: string[], ip: string, now: number) {
    const k = subjectKey({ kind: "ip", id: ip });
    for (const a of accounts) {
      const m = this.known.get(a) ?? new Map<string, number>();
      m.delete(k);
      m.set(k, now);
      while (m.size > KNOWN_IPS_PER_ACCOUNT) m.delete(m.keys().next().value!);
      touch(this.known, a, m, this.maxKeys);
    }
  }

  private knownIp(account: string, ipKey: string, now: number): boolean {
    const t = this.known.get(account)?.get(ipKey);
    return t !== undefined && t > now - KNOWN_IP_MS;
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
      r = { keys: new Set(), resetAt: now + cfg.windowSeconds * 1000, alerted: false };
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
        this.block(`harvest|account|${userId}`, r.resetAt, now);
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
    // The self-test answers before the allowlist, so it works from an allowlisted office too.
    if (input.test && this.policy.testToken && input.test === this.policy.testToken) return { allowed: false, reason: "test" };
    const accounts = (input.accounts ?? []).filter(Boolean);
    if (this.allowed(input.ipTrusted === false ? undefined : ip, accounts, now)) return { allowed: true };
    // Sign out: a blocked account, or a new sign-in asked for after this session started.
    const resign = this.policy.stepUp.some((e) => e.since && input.sessionCreatedAt !== undefined && input.sessionCreatedAt < Date.parse(e.since) && matches([e], undefined, accounts, now));
    const ipKey = ip ? subjectKey({ kind: "ip", id: ip }) : undefined;
    // Lockout protection: blocks others can trigger on an account spare IPs it signed in from.
    const known = (account: string) => input.ipTrusted !== false && !!ipKey && this.knownIp(account, ipKey, now);
    const spared = (e: PolicyEntry) => !!e.exceptKnownIps && e.kind === "account" && known(e.value);
    const listed = lookup(this.blockIndex, ip, accounts, now, spared);
    const signOut = resign || lookup(this.blockIndex, undefined, accounts, now, spared) !== undefined || undefined;
    if (listed) {
      // Manual blocks by an admin always apply.
      const until = listed.expiresAt ? Date.parse(listed.expiresAt) : NaN;
      return { allowed: false, reason: "blocklist", ...(typeof listed.id === "string" && { actionId: listed.id }), ...(until > now && { retryAfterSeconds: Math.ceil((until - now) / 1000) }), ...(signOut && { signOut }) };
    }
    // The policy's lists (reputation, countries, AI agents) refuse on block; on monitor they only say
    // they would. A monitor match is never final: a later list or local rule on block still refuses.
    let would: Decision | undefined;
    const list = (d: Decision, action: ListAction): Decision | undefined => {
      if (action === "block") return d;
      would ??= { ...d, allowed: true, wouldBlock: true };
      return undefined;
    };
    const rep = this.reputationOf(ip);
    const repD = rep && list({ allowed: false, reason: "reputation", category: rep.category, ...(signOut && { signOut }) }, rep.action);
    if (repD) return repD;
    const country = input.country?.trim().toUpperCase();
    const allow = this.policy.allowCountries;
    // Unknown country passes the allowlist: without a country header every request would be refused.
    const countryD =
      country && (this.policy.blockCountries.includes(country) || (allow.length > 0 && !allow.includes(country))) && list({ allowed: false, reason: "country", ...(signOut && { signOut }) }, this.policy.countriesAction);
    if (countryD) return countryD;
    const agent = (this.policy.blockAgents.length || this.policy.monitorAgents.length) && input.userAgent ? agentOf(input.userAgent) : undefined;
    const agentAction = !agent ? undefined : this.policy.blockAgents.includes(agent.category) ? "block" : this.policy.monitorAgents.includes(agent.category) ? "monitor" : undefined;
    const agentD = agent && agentAction && list({ allowed: false, reason: "agent", category: agent.category, ...(signOut && { signOut }) }, agentAction);
    if (agentD) return agentD;
    // A rule on block wins over one on monitor; among each, the longest block.
    const found = { block: { until: 0, rule: undefined as LocalRule | undefined }, monitor: { until: 0, rule: undefined as LocalRule | undefined } };
    const consider = (r: LocalRule, key: string) => {
      const until = this.blockedUntil(key, now);
      const applies = input.rules ? input.rules.includes(r) : !OPT_IN_RULES.has(r);
      const action = this.rule(r).action;
      if (!until || !applies || action === "off") return;
      const f = found[action];
      if (until > f.until) Object.assign(f, { until, rule: r });
    };
    for (const r of LOCAL_RULES) {
      if (ipKey) consider(r, `${r}|ip|${ipKey}`);
      for (const a of accounts) if (r !== "brute_force_account" || !known(a)) consider(r, `${r}|account|${a}`);
    }
    const { block, monitor } = found;
    if (block.rule) return { allowed: false, reason: "rule", rule: block.rule, retryAfterSeconds: Math.ceil((block.until - now) / 1000), ...(signOut && { signOut }) };
    if (would) return would;
    if (monitor.rule)
      return { allowed: true, reason: "rule", rule: monitor.rule, retryAfterSeconds: Math.ceil((monitor.until - now) / 1000), wouldBlock: true, ...(signOut && { signOut }) };
    return { allowed: true, ...(signOut && { signOut }) };
  }

  /** Lifts every local block and counter of a subject (e.g. after a false positive). */
  clear(subject: Subject) {
    for (const r of LOCAL_RULES) {
      const key = `${r}|${subject.kind}|${subjectKey(subject)}`;
      this.hits.delete(key);
      this.requests.delete(key);
      this.distinct.delete(key);
      this.blockTable(key).delete(key);
    }
    if (subject.kind === "account") this.records.delete(subject.id);
  }

  /** Number of tracked keys (for tests and diagnostics). */
  get size() {
    return this.hits.size + this.requests.size + this.distinct.size + this.known.size + this.records.size + this.blocks.account.size + this.blocks.ip.size + this.blocks.hammering.size;
  }

  /** Number of active blocks (for tests and diagnostics). */
  activeBlocks(now = Date.now()) {
    let n = 0;
    for (const t of Object.values(this.blocks)) for (const u of t.values()) if (u > now) n++;
    return n;
  }

  private sweep(now: number) {
    if (now < this.nextSweepAt) return;
    this.nextSweepAt = now + SWEEP_EVERY_MS;
    for (const map of [this.hits, this.requests]) {
      for (const [k, e] of map) {
        const cfg = this.rule(k.split("|")[0] as CountRule);
        if ((e.ts[e.ts.length - 1] ?? 0) <= now - cfg.windowSeconds * 1000) map.delete(k);
      }
    }
    for (const [k, seen] of this.distinct) {
      const cfg = this.rule(k.split("|")[0] as CountRule);
      if ([...seen.values()].every((t) => t <= now - cfg.windowSeconds * 1000)) this.distinct.delete(k);
    }
    for (const [a, m] of this.known) {
      for (const [k, t] of m) if (t <= now - KNOWN_IP_MS) m.delete(k);
      if (!m.size) this.known.delete(a);
    }
    for (const [k, r] of this.records) if (r.resetAt <= now) this.records.delete(k);
    for (const t of Object.values(this.blocks)) for (const [k, u] of t) if (u <= now) t.delete(k);
  }
}

/** The key a subject is counted and blocked by: accounts as given, IPv4 canonical, IPv6 by its /64. */
function subjectKey(s: Subject): string {
  if (s.kind !== "ip") return s.id;
  const a = parseIp(s.id);
  if (!a) return s.id;
  if (a.v === 4) return [24, 16, 8, 0].map((sh) => Number((a.n >> BigInt(sh)) & 255n)).join(".");
  return `${(a.n >> 64n).toString(16)}::/64`;
}

function netKey(a: Addr, bits: number): string {
  return `${a.v}|${bits}|${(a.n >> BigInt((a.v === 4 ? 32 : 128) - bits)).toString(16)}`;
}

type ListEntry = { category: string; action: ListAction };

/** Indexes the reputation ranges for lookups in a few map probes (IPv6 ranges longer than /64 count as their /64); blocked ranges win. */
function reputationIndex(block: Record<string, string[]>, monitor: Record<string, string[]>) {
  const nets = new Map<string, ListEntry>();
  const lens = { 4: new Set<number>(), 6: new Set<number>() };
  for (const [lists, action] of [[block, "block"], [monitor, "monitor"]] as const) {
    for (const [category, cidrs] of Object.entries(lists)) {
      for (const c of cidrs) {
        const [base, len] = c.split("/");
        const a = base ? parseIp(base) : null;
        if (!a) continue;
        const max = a.v === 4 ? 32 : 128;
        // Strict: Number("") is 0, and a /0 would refuse every request.
        let bits = len === undefined ? max : /^\d{1,3}$/.test(len) ? Number(len) : NaN;
        if (!Number.isInteger(bits) || bits < 0 || bits > max) continue;
        if (a.v === 6) bits = Math.min(bits, 64);
        const k = netKey(a, bits);
        if (!nets.has(k)) nets.set(k, { category, action });
        lens[a.v].add(bits);
      }
    }
  }
  return { nets, lens: { 4: [...lens[4]], 6: [...lens[6]] } };
}

/** Re-inserts key at the end (most recent) and evicts the oldest keys beyond max. */
function touch<V>(m: Map<string, V>, key: string, v: V, max: number) {
  m.delete(key);
  m.set(key, v);
  while (m.size > max) m.delete(m.keys().next().value!);
}

type Indexed = { e: PolicyEntry; at: number; until: number };
type ListIndex = { nets: Map<string, Indexed[]>; lens: { 4: number[]; 6: number[] }; accounts: Map<string, Indexed[]> };

/** Indexes a policy list, so a lookup costs a few map probes however long the list is. */
function listIndex(list: PolicyEntry[]): ListIndex {
  const idx: ListIndex = { nets: new Map(), lens: { 4: [], 6: [] }, accounts: new Map() };
  const add = (m: Map<string, Indexed[]>, k: string, v: Indexed) => {
    const l = m.get(k);
    if (l) l.push(v);
    else m.set(k, [v]);
  };
  list.forEach((e, at) => {
    const v: Indexed = { e, at, until: e.expiresAt ? Date.parse(e.expiresAt) : Infinity };
    if (e.kind === "account") return add(idx.accounts, e.value, v);
    const p = e.kind === "ip" ? parseIp(e.value) : parseCidr(e.value);
    if (!p) return;
    const bits = "bits" in p ? (p as Net).bits : p.v === 4 ? 32 : 128;
    add(idx.nets, netKey(p, bits), v);
    if (!idx.lens[p.v].includes(bits)) idx.lens[p.v].push(bits);
  });
  return idx;
}

/** The first unexpired entry (in list order) matching the IP or one of the accounts, without those skip names. */
function lookup(idx: ListIndex, ip: string | undefined, accounts: string[], now: number, skip?: (e: PolicyEntry) => boolean): PolicyEntry | undefined {
  let best: Indexed | undefined;
  const consider = (l: Indexed[] | undefined) => {
    for (const x of l ?? []) if (!(x.until <= now) && (!best || x.at < best.at) && !skip?.(x.e)) best = x;
  };
  for (const a of accounts) consider(idx.accounts.get(a));
  const addr = ip && idx.nets.size ? parseIp(ip) : null;
  if (addr) for (const bits of idx.lens[addr.v]) consider(idx.nets.get(netKey(addr, bits)));
  return best?.e;
}

/** The first unexpired entry matching the IP or one of the accounts (one-off lookups; the engine keeps an index). */
export function matches(list: PolicyEntry[], ip: string | undefined, accounts: string[], now: number): PolicyEntry | undefined {
  return lookup(listIndex(list), ip, accounts, now);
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

type Net = Addr & { bits: number };

function parseCidr(cidr: string): Net | null {
  const [base, len] = cidr.split("/");
  const net = base ? parseIp(base) : null;
  if (!net) return null;
  const max = net.v === 4 ? 32 : 128;
  // A strict prefix: Number("") is 0, so "1.2.3.4/" would otherwise match every address.
  if (len !== undefined && !/^\d{1,3}$/.test(len)) return null;
  const bits = len === undefined ? max : Number(len);
  return bits > max ? null : { ...net, bits };
}

export function inCidr(addr: Addr, cidr: string): boolean {
  const net = parseCidr(cidr);
  return !!net && net.v === addr.v && netKey(net, net.bits) === netKey(addr, net.bits);
}
