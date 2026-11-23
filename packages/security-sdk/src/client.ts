import { DEFAULT_POLICY, Engine, type Subject } from "./engine.js";
import type { ClearEntry, Decision, Detection, EventFields, EventType, LocalRule, Logger, Mode, Outcome, Policy, PolicyEntry, RuleConfig, Severity, Sink, WireEvent } from "./types.js";

export type SecurityOptions = {
  /** Ingest base URL, e.g. https://pulseward.example.com/ingest/security (PULSEWARD_SECURITY_ENDPOINT). Without it (or the key) the SDK runs local-only. */
  endpoint?: string;
  /** Security ingest key of the project (PULSEWARD_SECURITY_KEY). */
  key?: string;
  /** App/service name sent with every event. */
  service?: string;
  environment?: string;
  /** Mode until the platform policy arrives (and in local-only mode). Default "monitor": detect, never block. */
  mode?: Mode;
  /** Local rule thresholds; the platform policy overrides them. */
  rules?: Partial<Record<LocalRule, Partial<RuleConfig>>>;
  /** Also receives every flushed batch (local-only mode: the only destination). See consoleSink, webhookSink. */
  sink?: Sink;
  /** Called for every local detection (e.g. to page someone without the platform). Must not throw; if it does, it is ignored. */
  onDetection?: (d: Detection) => void;
  /**
   * Where the client IP of a request comes from (used by the /next adapter). Headers such as
   * X-Forwarded-For can be set by any client, so nothing is read from them unless configured:
   * `{ trustedProxies: n }` takes the n-th X-Forwarded-For entry from the right (n = the number of
   * proxies in front of the app that append to it; Vercel and Railway: 1), `{ header }` reads one
   * header your platform sets and overwrites (cf-connecting-ip behind Cloudflare), or a function.
   * Unset: `request.ip` when the runtime provides it, else no IP (warned once).
   */
  clientIp?: IpSource;
  /** false disables policy polling. */
  policySync?: boolean;
  logger?: Logger;
  fetch?: typeof fetch;
  /** Batching and memory bounds (defaults: 100 events, 2000 ms, 1000 queued). */
  batchSize?: number;
  flushIntervalMs?: number;
  maxQueue?: number;
};

export type IpSource =
  | { trustedProxies: number }
  | { header: "cf-connecting-ip" | "x-real-ip" | "true-client-ip" | "fly-client-ip" | "x-vercel-forwarded-for" }
  | ((headers: Headers) => string | null | undefined);

export type CheckOptions = {
  ip?: string | null;
  /** false: the IP comes from a header the client controls; the allowlist is then not applied to it. Default true. */
  ipTrusted?: boolean;
  userId?: string;
  email?: string;
  /** User id or email (an "@" means email). */
  account?: string;
  route?: string;
  method?: string;
  userAgent?: string | null;
  /** Only these local rules may block here (blocklist/allowlist always apply). */
  rules?: LocalRule[];
  /** Count this call as one request of the IP for the hammering rule (guard does). */
  request?: boolean;
};

type Fields = EventFields;
type With<T> = Fields & T;

const TYPE_RE = /^[a-z0-9_]+(\.[a-z0-9_]+)*$/;
const MAX_BATCH = 500;
const MAX_BODY = 900_000; // under the server's 1 MB
const MAX_ATTRS = 8192;
const MAX_BACKOFF_MS = 60_000;

/** Outcome derived from the type when the app gives none. */
export function deriveOutcome(type: string): Outcome | undefined {
  if (type.startsWith("detection.")) return "detected";
  if (type.endsWith(".failed")) return "failed";
  if (type.endsWith(".succeeded")) return "succeeded";
  if (type === "access.denied" || type === "api.scope.denied") return "denied";
  if (type === "rate.limited") return "blocked";
  return undefined;
}

/** Failed authentication: counts toward the brute force rules. */
export function isFailedAuth(type: string, outcome?: Outcome): boolean {
  return type === "api.key.invalid" || (type.startsWith("auth.") && (outcome === "failed" || type.endsWith(".failed")));
}

/** SHA-256 hex of the trimmed, lowercased email: the only form an email leaves the process in. */
export async function hashEmail(email: string): Promise<string> {
  const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(email.trim().toLowerCase()));
  return [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** Writes each event as one JSON line to the console (warn for anything but successes). */
export const consoleSink: Sink = (events) => {
  for (const e of events) (e.outcome === "succeeded" ? console.info : console.warn)(JSON.stringify({ log: "pulseward-security", ...e }));
};

/** Posts each batch as {"events": [...]} to a URL of yours (failures are ignored). */
export function webhookSink(url: string, headers: Record<string, string> = {}): Sink {
  return async (events) => {
    await fetch(url, { method: "POST", headers: { "Content-Type": "application/json", ...headers }, body: JSON.stringify({ events }) });
  };
}

export type Security = ReturnType<typeof createSecurity>;

/**
 * Creates the SDK client. Create it once per process (a module-level singleton). No method ever
 * throws into the app; event methods return a promise that resolves when the event was processed
 * locally (detection done, queued), never rejecting.
 */
export function createSecurity(options: SecurityOptions = {}) {
  const log = options.logger ?? { warn: (m: string, meta?: Record<string, unknown>) => console.warn(`[pulseward-security] ${m}`, meta ?? "") };
  const doFetch = options.fetch ?? ((...a: Parameters<typeof fetch>) => fetch(...a));
  const endpoint = options.endpoint?.replace(/\/+$/, "");
  const remote = !!(endpoint && options.key);
  const batchSize = Math.min(options.batchSize ?? 100, MAX_BATCH);
  const flushMs = options.flushIntervalMs ?? 2000;
  const maxQueue = options.maxQueue ?? 1000;
  const engine = new Engine(options.rules, options.mode ?? "monitor");

  let queue: WireEvent[] = [];
  let dropped = 0;
  let sending: Promise<void> | null = null;
  let retryAt = 0;
  let attempt = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let closed = false;
  const pending = new Set<Promise<unknown>>();
  const sunk = new WeakSet<WireEvent>();
  const warned = new Set<string>();
  const warnOnce = (key: string, msg: string, meta?: Record<string, unknown>) => {
    if (warned.has(key)) return;
    warned.add(key);
    safe(() => log.warn(msg, meta));
  };
  const hashes = new Map<string, Promise<string>>();
  const hash = (email: string) => {
    let h = hashes.get(email);
    if (!h) {
      h = hashEmail(email);
      hashes.set(email, h);
      if (hashes.size > 1000) hashes.delete(hashes.keys().next().value!);
    }
    return h;
  };

  // Every async entry point goes through track(): never rejects, flush() waits for it.
  const run = <T>(fn: () => Promise<T>, fallback: T): Promise<T> => {
    const p = fn().catch((err: unknown) => {
      warnOnce("err", "internal error (ignored)", { err: String(err) });
      return fallback;
    });
    pending.add(p);
    void p.finally(() => pending.delete(p));
    return p;
  };

  function schedule(delay = flushMs) {
    if (timer || closed) return;
    timer = setTimeout(() => {
      timer = undefined;
      void flushOnce();
    }, delay);
    unref(timer);
  }

  function enqueue(e: WireEvent) {
    queue.push(e);
    if (queue.length > maxQueue) {
      const n = queue.length - maxQueue;
      queue.splice(0, n);
      dropped += n;
      warnOnce("dropped", "event queue full, dropping the oldest events");
    }
    if (queue.length >= batchSize && Date.now() >= retryAt) void flushOnce();
    else schedule();
  }

  /** Sends one batch (or waits for the one in flight). */
  function flushOnce(): Promise<void> {
    if (sending) return sending;
    if (!queue.length || Date.now() < retryAt) {
      if (queue.length) schedule(Math.max(retryAt - Date.now(), 0));
      return Promise.resolve();
    }
    sending = send().finally(() => {
      sending = null;
      if (queue.length) schedule(Date.now() < retryAt ? retryAt - Date.now() : queue.length >= batchSize ? 0 : flushMs);
    });
    return sending;
  }

  async function send() {
    // Take events up to batchSize and the body limit; they stay in the queue until the outcome is known.
    let size = 20;
    let n = 0;
    while (n < queue.length && n < batchSize) {
      size += JSON.stringify(queue[n]).length + 1;
      if (size > MAX_BODY && n > 0) break;
      n++;
    }
    const batch = queue.slice(0, n);
    const done = () => {
      queue = queue.filter((e) => !batch.includes(e));
    };
    const fresh = batch.filter((e) => !sunk.has(e)); // a retried batch reaches the sink once
    for (const e of fresh) sunk.add(e);
    if (options.sink && fresh.length) await Promise.resolve().then(() => options.sink!(fresh)).catch(() => warnOnce("sink", "sink failed (ignored)"));
    if (!remote) return done();
    let res: Response;
    try {
      res = await doFetch(`${endpoint}/v1/events`, {
        method: "POST",
        headers: { Authorization: `Bearer ${options.key}`, "Content-Type": "application/json" },
        body: JSON.stringify({ events: batch }),
      });
    } catch (err) {
      return backoff(undefined, String(err));
    }
    if (res.ok) {
      attempt = 0;
      const body = (await res.json().catch(() => null)) as { rejected?: { index: number; error: string }[] } | null;
      if (body?.rejected?.length) warnOnce("rejected", "the platform rejected some events", { first: body.rejected[0] });
      return done();
    }
    if (res.status === 429 || res.status >= 500) return backoff(res.headers.get("Retry-After"), `HTTP ${res.status}`);
    if (res.status === 401 || res.status === 403 || res.status === 404) warnOnce("auth", "the platform refused the key (check PULSEWARD_SECURITY_KEY and the endpoint); dropping events", { status: res.status });
    else warnOnce(`http${res.status}`, "the platform refused a batch; dropping it", { status: res.status });
    done();
  }

  function backoff(retryAfter: string | null | undefined, why: string) {
    attempt++;
    const ra = retryAfter ? Number(retryAfter) * 1000 || Date.parse(retryAfter) - Date.now() : NaN;
    const wait = Math.min(ra > 0 ? ra : 1000 * 2 ** (attempt - 1), MAX_BACKOFF_MS);
    retryAt = Date.now() + wait;
    warnOnce("retry", "sending events failed, retrying with backoff", { reason: why });
  }

  // ---- policy sync -------------------------------------------------------------------------
  let etag = "";
  let policyAt = 0;
  let policyTimer: ReturnType<typeof setTimeout> | undefined;
  let refreshing: Promise<void> | null = null;
  const policyOn = remote && options.policySync !== false;

  function refreshPolicy(): Promise<void> {
    if (!policyOn) return Promise.resolve();
    refreshing ??= run(async () => {
      try {
        const res = await doFetch(`${endpoint}/v1/policy`, { headers: { Authorization: `Bearer ${options.key}`, ...(etag && { "If-None-Match": etag }) } });
        policyAt = Date.now();
        if (res.status === 200) {
          const p = normalizePolicy(await res.json());
          if (p) {
            engine.setPolicy(p);
            etag = res.headers.get("ETag") ?? "";
          }
        } else if (res.status !== 304) warnOnce(`policy${res.status}`, "policy fetch failed, keeping the last known policy", { status: res.status });
      } catch (err) {
        policyAt = Date.now();
        warnOnce("policy-net", "policy fetch failed, keeping the last known policy", { err: String(err) });
      }
    }, undefined).finally(() => {
      refreshing = null;
      if (!closed) {
        clearTimeout(policyTimer);
        policyTimer = setTimeout(() => void refreshPolicy(), engine.policy.refreshSeconds * 1000);
        unref(policyTimer);
      }
    });
    return refreshing;
  }
  if (policyOn) void refreshPolicy();

  // ---- events -------------------------------------------------------------------------------
  function report(d: Detection, ctx: { ip?: string; route?: string; method?: string; userAgent?: string }, actor?: WireEvent["actor"]) {
    if (options.onDetection) safe(() => options.onDetection!(d));
    const enforce = engine.mode === "enforce";
    enqueue(
      build(`detection.${d.rule}`, {
        outcome: d.blocks && enforce ? "blocked" : "detected",
        severity: d.blocks ? "high" : "medium",
        ...ctx,
        ...(d.subject.kind === "ip" && { ip: d.subject.id }),
        attributes: { rule: d.rule, count: d.count, limit: d.limit, windowSeconds: d.windowSeconds, blockSeconds: d.blockSeconds, subjectKind: d.subject.kind, mode: engine.mode },
      }, actor),
    );
  }

  function build(type: string, f: Omit<Fields, "email" | "userId">, actor?: WireEvent["actor"]): WireEvent {
    const e: WireEvent = { id: crypto.randomUUID(), type, timestamp: new Date().toISOString() };
    const outcome = f.outcome ?? deriveOutcome(type);
    if (outcome) e.outcome = outcome;
    if (f.severity) e.severity = f.severity;
    if (actor && (actor.id || actor.emailHash)) e.actor = actor;
    if (f.ip) e.ip = f.ip;
    if (f.userAgent) e.userAgent = f.userAgent.slice(0, 512);
    const country = f.country?.trim().toUpperCase();
    if (country && /^([A-Z]{2}|T1)$/.test(country) && country !== "XX") e.country = country;
    if (f.route) e.route = f.route.split("?")[0]!.slice(0, 300);
    if (f.method) e.method = f.method.toUpperCase();
    if (typeof f.status === "number") e.status = f.status;
    if (options.service) e.service = options.service;
    if (options.environment) e.environment = options.environment;
    if (f.attributes && Object.keys(f.attributes).length) {
      const json = JSON.stringify(f.attributes);
      e.attributes = json.length <= MAX_ATTRS ? (JSON.parse(json) as Record<string, unknown>) : { truncated: true };
    }
    return e;
  }

  /** Records an event: local detection first (so a block applies at once), then the queue. */
  function track(type: EventType, fields: Fields = {}): Promise<void> {
    return run(async () => {
      if (closed) return;
      if (!TYPE_RE.test(type) || type.length > 100) return warnOnce(`type:${type}`, "invalid event type ignored", { type });
      const emailHash = fields.email ? await hash(fields.email) : undefined;
      const actor = { ...(fields.userId && { id: fields.userId }), ...(emailHash && { emailHash }) };
      const ip = fields.ip ?? undefined;
      const outcome = fields.outcome ?? deriveOutcome(type);
      const now = Date.now();
      const ctx = { ip, route: fields.route, method: fields.method, userAgent: fields.userAgent ?? undefined };
      enqueue(build(type, { ...fields, outcome }, actor));
      if (isFailedAuth(type, outcome)) {
        if (ip) {
          const d = engine.hit("brute_force_ip", { kind: "ip", id: ip }, now);
          if (d) report(d, ctx);
        }
        const account = emailHash ?? fields.userId;
        if (account) {
          const d = engine.hit("brute_force_account", { kind: "account", id: account }, now);
          if (d) report(d, ctx, actor);
        }
      }
      if ((type === "access.denied" || type === "api.scope.denied") && fields.userId) {
        const d = engine.hit("authz_probe", { kind: "account", id: fields.userId }, now);
        if (d) report(d, ctx, actor);
      }
    }, undefined);
  }

  const withAttrs = (type: EventType, f: Fields, extra: Record<string, unknown>) => {
    const attrs = Object.fromEntries(Object.entries(extra).filter(([, v]) => v !== undefined && v !== null && v !== ""));
    return track(type, { ...f, attributes: { ...attrs, ...f.attributes } });
  };

  async function accountIds(o: CheckOptions): Promise<string[]> {
    const ids: string[] = [];
    const email = o.email ?? (o.account?.includes("@") ? o.account : undefined);
    const userId = o.userId ?? (o.account && !o.account.includes("@") ? o.account : undefined);
    if (userId) ids.push(userId);
    if (email) ids.push(await hash(email));
    return ids;
  }

  const api = {
    track,
    /** `authMethod`: how the user signed in, e.g. "password", "magic_link", "google", "passkey". */
    loginSucceeded: ({ authMethod, ...f }: With<{ authMethod?: string }>) => withAttrs("auth.login.succeeded", f, { authMethod }),
    loginFailed: ({ reason, ...f }: With<{ reason?: string }>) => withAttrs("auth.login.failed", f, { reason }),
    logout: (f: Fields) => track("auth.logout", f),
    signup: (f: Fields) => track("auth.signup", f),
    passwordResetRequested: (f: Fields) => track("auth.password_reset.requested", f),
    passwordResetSucceeded: (f: Fields) => track("auth.password_reset.succeeded", f),
    passwordResetFailed: (f: With<{ reason?: string }>) => withAttrs("auth.password_reset.failed", f, { reason: f.reason }),
    passwordChanged: (f: Fields) => track("auth.password.changed", f),
    twoFactorSucceeded: (f: Fields) => track("auth.2fa.succeeded", f),
    twoFactorFailed: (f: With<{ reason?: string }>) => withAttrs("auth.2fa.failed", f, { reason: f.reason }),
    twoFactorEnabled: (f: Fields) => track("auth.2fa.enabled", f),
    twoFactorDisabled: (f: Fields) => track("auth.2fa.disabled", { severity: "medium", ...f }),
    twoFactorLocked: (f: Fields) => track("auth.2fa.locked", { severity: "high", ...f }),
    sessionRevoked: (f: With<{ reason?: string }>) => withAttrs("auth.session.revoked", f, { reason: f.reason }),
    accessDenied: (f: With<{ permission?: string }>) => withAttrs("access.denied", { status: 403, ...f }, { permission: f.permission }),
    rateLimited: (f: With<{ limiter?: string }>) => withAttrs("rate.limited", { status: 429, ...f }, { limiter: f.limiter }),
    inputRejected: (f: With<{ reason?: string }>) => withAttrs("input.rejected", f, { reason: f.reason }),
    adminAction: (f: With<{ action: string; target?: string }>) => withAttrs("admin.action", f, { action: f.action, target: f.target }),
    apiAbuse: (f: With<{ reason?: string }>) => withAttrs("api.abuse", { severity: "medium", ...f }, { reason: f.reason }),

    /**
     * Distinct records (e.g. "member:<id>") `userId` was shown, for the harvest rule. `alertOnly` for
     * staff who page such lists for their work: one detection at the limit, never a block.
     */
    recordAccess: (userId: string, keys: string[], opts: { alertOnly?: boolean; ip?: string | null; route?: string } = {}) =>
      run(async () => {
        const d = engine.addRecords(userId, keys, Date.now(), opts.alertOnly);
        if (d) report(d, { ip: opts.ip ?? undefined, route: opts.route }, { id: userId });
      }, undefined),

    /** Allow or deny a request: allowlist, blocklist, active local blocks (enforced in enforce mode). Fails open. */
    check: (o: CheckOptions): Promise<Decision> =>
      run(async () => {
        if (policyOn && Date.now() - policyAt > engine.policy.refreshSeconds * 2000) void refreshPolicy();
        const accounts = await accountIds(o);
        const ip = o.ip ?? undefined;
        const now = Date.now();
        if (o.request && ip) {
          const d = engine.hit("hammering", { kind: "ip", id: ip }, now);
          if (d) report(d, { ip, route: o.route, method: o.method, userAgent: o.userAgent ?? undefined });
        }
        return engine.decide({ ip, accounts, rules: o.rules, ipTrusted: o.ipTrusted }, now);
      }, { allowed: true } as Decision),

    /** Lifts local blocks and counters of an IP or account (user id or email). */
    clear: (subject: { ip?: string; account?: string }) =>
      run(async () => {
        if (subject.ip) engine.clear({ kind: "ip", id: subject.ip });
        for (const id of await accountIds({ account: subject.account })) engine.clear({ kind: "account", id } satisfies Subject);
      }, undefined),

    refreshPolicy,
    /** The configured client IP source (see SecurityOptions.clientIp). */
    clientIp: options.clientIp,
    /** Logs a message once per key (used by the adapters). */
    warnOnce: (key: string, message: string) => warnOnce(key, message),
    /** The policy in force (defaults until the platform answered). */
    get policy(): Policy {
      return engine.policy;
    },
    get mode(): Mode {
      return engine.mode;
    },
    /** Queue diagnostics. */
    stats: () => ({ queued: queue.length, dropped, remote }),

    /** Sends everything queued (best effort: stops at a backoff). Never rejects. */
    flush: async (): Promise<void> => {
      try {
        while (pending.size) await Promise.all([...pending]);
        let guard = 0;
        while (queue.length && Date.now() >= retryAt && guard++ < 100) await flushOnce();
        if (sending) await sending;
      } catch {
        // never throws
      }
    },
    /** Flushes and stops timers. Call on shutdown; later events are ignored. */
    shutdown: async (): Promise<void> => {
      try {
        await api.flush();
      } finally {
        closed = true;
        clearTimeout(timer);
        clearTimeout(policyTimer);
        offExit();
      }
    },
  };

  // Best effort: flush when Node's event loop drains. No signal handlers (they change exit behaviour).
  const proc = (globalThis as { process?: { once?: (e: string, f: () => void) => void; removeListener?: (e: string, f: () => void) => void } }).process;
  const onExit = () => void api.flush();
  if (typeof proc?.once === "function") proc.once("beforeExit", onExit);
  function offExit() {
    proc?.removeListener?.("beforeExit", onExit);
  }
  return api;
}

function safe(fn: () => void) {
  try {
    fn();
  } catch {
    // never throw into the host app
  }
}

function unref(t: unknown) {
  (t as { unref?: () => void } | undefined)?.unref?.();
}

/** Validates a policy from the platform; null when it is not one (the last known policy stays). */
export function normalizePolicy(raw: unknown): Policy | null {
  if (!raw || typeof raw !== "object") return null;
  const r = raw as Record<string, unknown>;
  if (typeof r.version !== "number") return null;
  const entries = (v: unknown): PolicyEntry[] =>
    Array.isArray(v)
      ? v.filter((e): e is PolicyEntry => !!e && typeof e === "object" && ["ip", "cidr", "account"].includes((e as PolicyEntry).kind) && typeof (e as PolicyEntry).value === "string")
      : [];
  const rules: Record<string, RuleConfig> = {};
  if (r.rules && typeof r.rules === "object") {
    for (const [k, v] of Object.entries(r.rules as Record<string, Partial<RuleConfig>>)) {
      if (!v || typeof v !== "object") continue;
      const c: Partial<RuleConfig> = {};
      if (typeof v.enabled === "boolean") c.enabled = v.enabled;
      for (const n of ["limit", "windowSeconds", "blockSeconds"] as const) if (typeof v[n] === "number" && v[n]! > 0) c[n] = v[n];
      rules[k] = c as RuleConfig;
    }
  }
  return {
    version: r.version,
    mode: r.mode === "enforce" ? "enforce" : "monitor",
    refreshSeconds: typeof r.refreshSeconds === "number" && r.refreshSeconds >= 5 ? r.refreshSeconds : DEFAULT_POLICY.refreshSeconds,
    rules,
    blocklist: entries(r.blocklist),
    allowlist: entries(r.allowlist),
    stepUp: entries(r.stepUp),
    clear: Array.isArray(r.clear)
      ? r.clear.filter((e): e is ClearEntry => !!e && typeof e === "object" && ["ip", "account"].includes((e as ClearEntry).kind) && typeof (e as ClearEntry).value === "string" && typeof (e as ClearEntry).id === "string")
      : [],
  };
}

export type { Severity };
