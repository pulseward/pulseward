// SPDX-License-Identifier: MIT

import { VERSION } from "./version.js";
import { AGENT_CATEGORIES, type AgentCategory } from "./agents.js";
import { DEFAULT_POLICY, Engine, OPT_IN_RULES, type Subject } from "./engine.js";
import type { ClearEntry, Decision, Detection, EventFields, EventType, LocalRule, Logger, Mode, Outcome, Policy, PolicyEntry, RuleConfig, Severity, Sink, WireEvent } from "./types.js";

export type SecurityOptions = {
  /** Ingest base URL, e.g. https://pulseward.example.com/ingest/security (PULSEWARD_SECURITY_ENDPOINT). Without it (or the key) the SDK runs local-only. */
  endpoint?: string;
  /** Security ingest key of the project (PULSEWARD_SECURITY_KEY). */
  key?: string;
  /** App/service name sent with every event. */
  service?: string;
  environment?: string;
  /**
   * Action of rules without one of their own (local-only mode, or until the platform policy, which
   * sets one per rule, arrives). Default "monitor": detect, never block; "enforce": block.
   */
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
  /**
   * Where the country of a request comes from (used by the /next adapter for events and the
   * policy's blockCountries): a header your edge sets and overwrites, e.g. `{ header: "cf-ipcountry" }`
   * behind Cloudflare ("T1" = Tor) or `{ header: "x-vercel-ip-country" }` on Vercel. Unset: none.
   */
  country?: CountrySource;
  /** false disables policy polling. */
  policySync?: boolean;
  logger?: Logger;
  fetch?: typeof fetch;
  /**
   * Time limit of each request to the platform (events, policy) in ms, default 10000. A timed-out
   * batch stays queued and is retried with backoff; flush() then never hangs on a stuck platform.
   */
  timeoutMs?: number;
  /** Batching and memory bounds (defaults: 100 events, 2000 ms, 1000 queued). */
  batchSize?: number;
  flushIntervalMs?: number;
  maxQueue?: number;
};

export type IpSource =
  | { trustedProxies: number }
  | { header: "cf-connecting-ip" | "x-real-ip" | "true-client-ip" | "fly-client-ip" | "x-vercel-forwarded-for" }
  | ((headers: Headers) => string | null | undefined);

export type CountrySource =
  | { header: "cf-ipcountry" | "x-vercel-ip-country" | "cloudfront-viewer-country" | "x-country-code" }
  | ((headers: Headers) => string | null | undefined);

export type CheckOptions = {
  ip?: string | null;
  /** Country of the request (see SecurityOptions.country), for the policy's blockCountries. */
  country?: string | null;
  /** false: the IP comes from a header the client controls; the allowlist is then not applied to it. Default true. */
  ipTrusted?: boolean;
  userId?: string;
  email?: string;
  /** User id or email (an "@" means email). */
  account?: string;
  /** When the signed-in user's session was created: sessions older than a "require new sign-in" are signed out (Decision.signOut). */
  sessionCreatedAt?: Date | string | number | null;
  route?: string;
  method?: string;
  userAgent?: string | null;
  /** Only these local rules may block here (blocklist/allowlist always apply). */
  rules?: LocalRule[];
  /** Count this call as one request of the IP for the hammering rule (guard does). */
  request?: boolean;
  /** The request's X-Pulseward-Test header (the adapters pass it): the self-test of the Connect page. */
  test?: string | null;
};

type Fields = EventFields;
type With<T> = Fields & T;

const TYPE_RE = /^[a-z0-9_]+(\.[a-z0-9_]+)*$/;
const MAX_BATCH = 500;
const MAX_BODY = 900_000; // under the server's 1 MB
const MAX_ATTRS = 8192;
const MAX_BACKOFF_MS = 60_000;
const TIMEOUT_MS = 10_000;
/** Names the SDK and its version to the platform, so the dashboard can say when an update brings missing features. */
const SDK_HEADER = { "X-Pulseward-SDK": `@pulseward/security/${VERSION}` };
/** Requests a rule or list on monitor would have refused (the platform's wouldBlockType). */
const WOULD_BLOCK = "access.would_block";
/** Repeats of one would-be block, reputation or AI agent refusal are reported once per minute with their count, for at most this many subjects. */
const REPEAT_EVERY_MS = 60_000;
const MAX_REPEAT_KEYS = 10_000;
/** Local rules whose subject is an account (the others track IPs). */
const ACCOUNT_RULES = new Set<string>(["brute_force_account", "authz_probe", "harvest"]);

/** Outcome derived from the type when the app gives none (the platform's deriveOutcome in model.go: change both together). */
export function deriveOutcome(type: string): Outcome | undefined {
  if (type.endsWith(".failed") || type.endsWith(".invalid")) return "failed";
  if (type.endsWith(".succeeded")) return "succeeded";
  if (type.endsWith(".denied") || type === "redirect.rejected") return "denied";
  if (type === "rate.limited" || type.endsWith(".blocked") || type.endsWith(".locked")) return "blocked";
  if (type.startsWith("detection.") || type === WOULD_BLOCK) return "detected";
  return undefined;
}

/** Failed authentication: counts toward the brute force rules (the platform's failedAuth). */
export function isFailedAuth(type: string, outcome: Outcome | undefined = deriveOutcome(type)): boolean {
  return outcome === "failed" && (type.startsWith("auth.") || type === "api.key.invalid");
}

/** Counts toward the probing rule (the platform's probingEvent). */
export function isProbing(type: string, outcome: Outcome | undefined = deriveOutcome(type)): boolean {
  return outcome === "denied" || type === "access.unauthenticated" || type === "input.rejected" || type === "access.not_found";
}

// Files no app serves (the platform's scannerRoutePattern) plus what a Node.js app never serves.
const SCANNER_RE =
  /(^|\/)(\.(env|git|svn|hg|aws|ssh|htpasswd|htaccess|DS_Store|npmrc|dockerenv)|eval-stdin\.php)|\.(php\d?|aspx?|jsp|cgi)$|(^|\/)(wp-(admin|login|content|includes)|phpmyadmin|cgi-bin|xmlrpc)/i;

/** A request path only vulnerability scanners ask for (/.env, /.git/config, /wp-login.php, ...). */
export function isScannerPath(pathname: string): boolean {
  return !pathname.startsWith("/.well-known/") && SCANNER_RE.test(pathname);
}

const utf8 = new TextEncoder();
/** The size on the wire: the server's limits count bytes, not characters. */
const bytes = (s: string) => utf8.encode(s).length;

/** Longest route, user agent and account ID kept (the platform's limits), and the longest valid email. */
const MAX_ROUTE = 300;
const MAX_UA = 512;
const MAX_ACCOUNT = 200;
const MAX_EMAIL = 320;

/**
 * The first n characters, as a string of its own: a slice keeps the whole original in memory, and
 * these come from requests of any size and are kept in the windows and the queue.
 */
function cap(s: string, n: number): string {
  s = String(s); // a numeric user ID from an untyped req.user must not switch the checks off
  return s.length <= n ? s : (JSON.parse(JSON.stringify(s.slice(0, n))) as string);
}

const RESET_TYPES = new Set(["auth.password_reset.requested", "auth.magic_link.requested"]);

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
    await fetch(url, { method: "POST", headers: { "Content-Type": "application/json", ...headers }, body: JSON.stringify({ events }), signal: AbortSignal.timeout(TIMEOUT_MS) });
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
  const timeoutMs = options.timeoutMs ?? TIMEOUT_MS;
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
    if (email.length > MAX_EMAIL) return hashEmail(email); // no address: never kept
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
      size += bytes(JSON.stringify(queue[n])) + 1;
      if (size > MAX_BODY && n > 0) break;
      n++;
    }
    const batch = queue.slice(0, n);
    const done = () => {
      const sent = new Set(batch);
      queue = queue.filter((e) => !sent.has(e));
    };
    const fresh = batch.filter((e) => !sunk.has(e)); // a retried batch reaches the sink once
    for (const e of fresh) sunk.add(e);
    if (options.sink && fresh.length) await Promise.resolve().then(() => options.sink!(fresh)).catch(() => warnOnce("sink", "sink failed (ignored)"));
    if (!remote) return done();
    let res: Response;
    try {
      res = await doFetch(`${endpoint}/v1/events`, {
        method: "POST",
        headers: { Authorization: `Bearer ${options.key}`, "Content-Type": "application/json", ...SDK_HEADER },
        body: JSON.stringify({ events: batch }),
        signal: AbortSignal.timeout(timeoutMs),
      });
    } catch (err) {
      return backoff(undefined, String(err));
    }
    if (res.ok) {
      attempt = 0;
      const body = (await res.json().catch(() => null)) as { rejected?: { index: number; error: string }[] } | null;
      if (body?.rejected?.length) {
        dropped += body.rejected.length;
        warnOnce("rejected", "the platform rejected some events", { first: body.rejected[0] });
      }
      return done();
    }
    if (res.status === 429 || res.status >= 500) return backoff(res.headers.get("Retry-After"), `HTTP ${res.status}`);
    if (res.status === 401 || res.status === 403 || res.status === 404) warnOnce("auth", "the platform refused the key (check PULSEWARD_SECURITY_KEY and the endpoint); dropping events", { status: res.status });
    else warnOnce(`http${res.status}`, "the platform refused a batch; dropping it", { status: res.status });
    const before = queue.length;
    done();
    dropped += before - queue.length; // not batch.length: a full queue may have dropped (and counted) some meanwhile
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
  // Requests checked since the last policy fetch, so Pulseward can tell the guard runs (coverage).
  let guarded = 0;

  function refreshPolicy(): Promise<void> {
    if (!policyOn) return Promise.resolve();
    refreshing ??= run(async () => {
      try {
        const res = await doFetch(`${endpoint}/v1/policy`, {
          headers: { Authorization: `Bearer ${options.key}`, ...SDK_HEADER, "X-Pulseward-Guarded": String(guarded), ...(etag && { "If-None-Match": etag }) },
          signal: AbortSignal.timeout(timeoutMs),
        });
        policyAt = Date.now();
        guarded = 0;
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
    const action = engine.rule(d.rule).action;
    enqueue(
      build(`detection.${d.rule}`, {
        outcome: d.blocks && action === "block" ? "blocked" : "detected",
        severity: severityOf(d),
        ...ctx,
        ...(d.subject.kind === "ip" && { ip: d.subject.id }),
        attributes: { rule: d.rule, count: d.count, limit: d.limit, windowSeconds: d.windowSeconds, blockSeconds: d.blockSeconds, subjectKind: d.subject.kind, action },
      }, actor),
    );
  }

  // The rule's severity override (dashboard) applies to blocking detections. Alert-only and opt-in
  // detections stay at most medium: the platform auto-blocks high findings, and those must never lock
  // anyone out (staff paging lists, the account a mail flood targets).
  function severityOf(d: Detection): Severity {
    const s = engine.rule(d.rule).severity;
    if (!d.blocks || OPT_IN_RULES.has(d.rule)) return s === "low" ? "low" : "medium";
    return s ?? "high";
  }

  // Repeated would-be blocks (on monitor) and reputation or AI agent refusals: the first of a subject is
  // reported at once, the repeats within the minute after it as one event with their count when the
  // minute is over (one timer), at shutdown, or when the subject is evicted at the cap.
  const repeats = new Map<string, { at: number; n: number; make: (count: number) => WireEvent }>();
  let repeatTimer: ReturnType<typeof setTimeout> | undefined;
  function drainRepeats(all: boolean) {
    clearTimeout(repeatTimer);
    repeatTimer = undefined;
    const now = Date.now();
    let waiting = false;
    for (const [key, r] of repeats) {
      if (!all && now - r.at < REPEAT_EVERY_MS) {
        waiting ||= r.n > 0;
        continue;
      }
      repeats.delete(key);
      if (r.n) enqueue(r.make(r.n));
    }
    if (waiting && !closed) armRepeats();
  }
  function armRepeats() {
    repeatTimer ??= setTimeout(() => drainRepeats(false), REPEAT_EVERY_MS);
    unref(repeatTimer);
  }
  function reportRepeat(key: string, make: (count: number) => WireEvent) {
    const r = repeats.get(key);
    if (r && Date.now() - r.at < REPEAT_EVERY_MS) {
      r.n++;
      r.make = make;
      armRepeats();
      return;
    }
    repeats.delete(key);
    if (repeats.size >= MAX_REPEAT_KEYS) {
      const [oldest, o] = repeats.entries().next().value!;
      repeats.delete(oldest);
      if (o.n) enqueue(o.make(o.n));
    }
    repeats.set(key, { at: Date.now(), n: 0, make });
    enqueue(make((r?.n ?? 0) + 1));
  }

  // The actor of a report: the user ID given, and the email hash among the accounts checked.
  function actorOf(o: CheckOptions, accounts: string[]): WireEvent["actor"] {
    const userId = accountId(o);
    const emailHash = accounts.find((a) => a !== userId);
    return { ...(userId && { id: userId }), ...(emailHash && { emailHash }) };
  }

  // What a report needs of a check: it is kept for a minute per subject, so bounded in size.
  function reported(o: CheckOptions): CheckOptions {
    return { ...o, email: undefined, account: undefined, userId: accountId(o), route: o.route && cap(o.route, MAX_ROUTE), userAgent: o.userAgent && cap(o.userAgent, MAX_UA) };
  }

  function accountId(o: CheckOptions): string | undefined {
    const id = o.userId ?? (o.account && !String(o.account).includes("@") ? o.account : undefined);
    return id && cap(id, MAX_ACCOUNT);
  }

  // On monitor: what a local rule or a policy list would have refused, so the dashboard can count it.
  function reportWouldBlock(d: Decision, opts: CheckOptions, ip: string | undefined, accounts: string[]) {
    const o = reported(opts);
    const reason = d.category ? `${d.reason}:${d.category}` : d.reason;
    reportRepeat(`w|${d.rule ?? reason}|${ip ?? ""}|${accounts.join(",")}`, (count) =>
      build(WOULD_BLOCK, {
        outcome: "detected",
        ip,
        route: o.route,
        method: o.method,
        userAgent: o.userAgent ?? undefined,
        country: o.country ?? undefined,
        attributes: { rule: d.rule, reason, count, subjectKind: d.rule && ACCOUNT_RULES.has(d.rule) ? "account" : "ip", retryAfterSeconds: d.retryAfterSeconds },
      }, actorOf(o, accounts)),
    );
  }

  // Refused requests: access.blocked per reason (with the block action's ID, the local rule or the
  // category), IP and accounts, so the dashboard counts what each block and rule refused.
  function reportRefusal(d: Decision, opts: CheckOptions, ip: string | undefined, accounts: string[]) {
    const o = reported(opts);
    reportRepeat(`${d.reason}|${d.actionId ?? d.rule ?? d.category ?? ""}|${ip ?? ""}|${accounts.join(",")}`, (count) =>
      build("access.blocked", {
        ip,
        route: o.route,
        method: o.method,
        status: 403,
        userAgent: o.userAgent ?? undefined,
        country: o.country ?? undefined,
        attributes: { reason: d.category ? `${d.reason}:${d.category}` : d.reason, ...(d.actionId && { action: d.actionId }), ...(d.rule && { rule: d.rule }), count },
      }, actorOf(o, accounts)),
    );
  }

  function build(type: string, f: Omit<Fields, "email" | "userId">, actor?: WireEvent["actor"]): WireEvent {
    const e: WireEvent = { id: crypto.randomUUID(), type, timestamp: new Date().toISOString() };
    const outcome = f.outcome ?? deriveOutcome(type);
    if (outcome) e.outcome = outcome;
    if (f.severity) e.severity = f.severity;
    if (actor && (actor.id || actor.emailHash)) e.actor = actor;
    if (f.ip) e.ip = f.ip;
    if (f.userAgent) e.userAgent = cap(f.userAgent, MAX_UA);
    const country = f.country?.trim().toUpperCase();
    if (country && /^([A-Z]{2}|T1)$/.test(country) && country !== "XX") e.country = country;
    if (f.route) e.route = cap(f.route.split("?")[0]!, MAX_ROUTE);
    if (f.method) e.method = f.method.toUpperCase();
    if (typeof f.status === "number") e.status = f.status;
    if (options.service) e.service = options.service;
    if (options.environment) e.environment = options.environment;
    if (f.attributes && Object.keys(f.attributes).length) {
      const json = JSON.stringify(f.attributes);
      e.attributes = bytes(json) <= MAX_ATTRS ? (JSON.parse(json) as Record<string, unknown>) : { truncated: true };
    }
    return e;
  }

  /**
   * Records an event: counted for the local rules at once, so a block applies to the next check.
   * @internal `settle` runs after the counting, before the event is queued, and completes it (trackScanner).
   */
  function track(type: EventType, fields: Fields = {}, settle?: () => Promise<Pick<WireEvent, "outcome" | "status">>): Promise<void> {
    return run(async () => {
      if (closed) return;
      if (!TYPE_RE.test(type) || type.length > 100) return warnOnce(`type:${type}`, "invalid event type ignored", { type });
      if (fields.embedded) fields = { ...fields, attributes: { ...fields.attributes, embedded: true } }; // see isEmbedded (http.ts)
      if (fields.userId) fields = { ...fields, userId: cap(fields.userId, MAX_ACCOUNT) };
      const emailHash = fields.email ? await hash(fields.email) : undefined;
      const actor = { ...(fields.userId && { id: fields.userId }), ...(emailHash && { emailHash }) };
      const ip = fields.ip ?? undefined;
      const outcome = fields.outcome ?? deriveOutcome(type);
      const now = Date.now();
      const ctx = { ip, route: fields.route, method: fields.method, userAgent: fields.userAgent ?? undefined };
      const event = build(type, { ...fields, outcome }, actor);
      if (!settle) enqueue(event);
      const account = emailHash ?? fields.userId;
      const ipHit = (rule: Parameters<typeof engine.hit>[0]) => {
        const d = ip ? engine.hit(rule, { kind: "ip", id: ip }, now) : null;
        if (d) report(d, ctx);
      };
      const accountHit = (rule: Parameters<typeof engine.hit>[0]) => {
        const d = account ? engine.hit(rule, { kind: "account", id: account }, now) : null;
        if (d) report(d, ctx, actor);
      };
      if (isFailedAuth(type, outcome)) {
        ipHit("brute_force_ip");
        accountHit("brute_force_account");
        const d = ip && account ? engine.hitDistinct("credential_stuffing", { kind: "ip", id: ip }, account, now) : null;
        if (d) report(d, ctx);
      }
      if ((type === "access.denied" || type === "api.scope.denied") && fields.userId) {
        const d = engine.hit("authz_probe", { kind: "account", id: fields.userId }, now);
        if (d) report(d, ctx, actor);
      }
      const embedded = fields.attributes?.embedded === true; // a cross-site page can cause these hits: see isEmbedded (http.ts)
      const scan = type === "access.scanner" && !embedded;
      if (isProbing(type, outcome) && !embedded) ipHit("probing");
      if (scan) ipHit("scanner");
      const route = fields.route && cap(fields.route.split("?")[0]!, MAX_ROUTE);
      // not for signed-in users (authz_probe covers them) nor the adapters' automatic 401/403 reports (attributes.auto)
      if ((scan || isProbing(type, outcome)) && !embedded && ip && route && !account && fields.attributes?.auto !== true) {
        const d = engine.hitDistinct("adaptive_probing", { kind: "ip", id: ip }, route, now); // distinct failing routes: recon of an agent, too fast for the policy poll
        if (d) report(d, ctx);
      }
      if (type.startsWith("auth.") && fields.attributes?.reason === "unknown_user") ipHit("enumeration");
      if (type === "auth.signup") ipHit("signup_flood");
      if (RESET_TYPES.has(type)) {
        ipHit("reset_flood");
        accountHit("reset_flood");
      }
      if (type === "auth.login.succeeded" && ip) engine.remember([fields.userId, emailHash].filter((a): a is string => !!a), ip, now);
      if (settle) enqueue(Object.assign(event, await settle()));
    }, undefined);
  }

  const withAttrs = (type: EventType, f: Fields, extra: Record<string, unknown>) => {
    const attrs = Object.fromEntries(Object.entries(extra).filter(([, v]) => v !== undefined && v !== null && v !== ""));
    return track(type, { ...f, attributes: { ...attrs, ...f.attributes } });
  };

  async function accountIds(o: CheckOptions): Promise<string[]> {
    const ids: string[] = [];
    const email = o.email ?? (o.account && String(o.account).includes("@") ? o.account : undefined);
    const userId = accountId(o);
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
    /** `reason: "unknown_user"` when no account has this email (counts toward enumeration; answer the user the same way). */
    passwordResetRequested: (f: With<{ reason?: string }>) => withAttrs("auth.password_reset.requested", f, { reason: f.reason }),
    magicLinkRequested: (f: With<{ reason?: string }>) => withAttrs("auth.magic_link.requested", f, { reason: f.reason }),
    passwordResetSucceeded: (f: Fields) => track("auth.password_reset.succeeded", f),
    passwordResetFailed: (f: With<{ reason?: string }>) => withAttrs("auth.password_reset.failed", f, { reason: f.reason }),
    passwordChanged: (f: Fields) => track("auth.password.changed", f),
    twoFactorSucceeded: (f: Fields) => track("auth.2fa.succeeded", f),
    twoFactorFailed: (f: With<{ reason?: string }>) => withAttrs("auth.2fa.failed", f, { reason: f.reason }),
    twoFactorEnabled: (f: Fields) => track("auth.2fa.enabled", f),
    twoFactorDisabled: (f: Fields) => track("auth.2fa.disabled", { severity: "medium", ...f }),
    twoFactorLocked: (f: Fields) => track("auth.2fa.locked", { severity: "high", ...f }),
    otpFailed: (f: With<{ reason?: string }>) => withAttrs("auth.otp.failed", f, { reason: f.reason }),
    captchaFailed: (f: With<{ reason?: string }>) => withAttrs("auth.captcha.failed", f, { reason: f.reason }),
    /** An invalid or expired session, link, invite, reset or access token or code; `reason` says which. */
    tokenInvalid: (f: With<{ reason?: string }>) => withAttrs("auth.token.invalid", f, { reason: f.reason }),
    /** A rotated refresh or session token was presented again: it was copied. Revoke the session family too. */
    tokenReused: (f: With<{ reason?: string }>) => withAttrs("auth.token.reused", { severity: "high", ...f }, { reason: f.reason }),
    emailChanged: (f: Fields) => track("auth.email.changed", { severity: "medium", ...f }),
    passkeyAdded: (f: Fields) => track("auth.passkey.added", f),
    passkeyRemoved: (f: Fields) => track("auth.passkey.removed", f),
    sessionRefreshFailed: (f: With<{ reason?: string }>) => withAttrs("auth.session.refresh_failed", f, { reason: f.reason }),
    sessionRevoked: (f: With<{ reason?: string }>) => withAttrs("auth.session.revoked", f, { reason: f.reason }),
    accessDenied: (f: With<{ permission?: string }>) => withAttrs("access.denied", { status: 403, ...f }, { permission: f.permission }),
    unauthenticated: (f: Fields) => track("access.unauthenticated", { status: 401, ...f }),
    /** An unknown route answered 404 (the app's not-found handler, not a missing record). */
    notFound: (f: Fields) => track("access.not_found", { status: 404, ...f }),
    rateLimited: (f: With<{ limiter?: string }>) => withAttrs("rate.limited", { status: 429, ...f }, { limiter: f.limiter }),
    inputRejected: (f: With<{ reason?: string }>) => withAttrs("input.rejected", f, { reason: f.reason }),
    adminAction: (f: With<{ action: string; target?: string }>) => withAttrs("admin.action", f, { action: f.action, target: f.target }),
    apiAbuse: (f: With<{ reason?: string }>) => withAttrs("api.abuse", { severity: "medium", ...f }, { reason: f.reason }),
    /** `prefix`: the key's public prefix, never the key. */
    apiKeyInvalid: (f: With<{ prefix?: string }>) => withAttrs("api.key.invalid", f, { prefix: f.prefix }),
    apiKeyRevoked: (f: With<{ prefix?: string }>) => withAttrs("api.key.revoked", f, { prefix: f.prefix }),
    scopeDenied: (f: With<{ scope?: string }>) => withAttrs("api.scope.denied", { status: 403, ...f }, { scope: f.scope }),
    webhookSignatureInvalid: (f: With<{ source?: string; reason?: string }>) => withAttrs("webhook.signature_invalid", f, { source: f.source, reason: f.reason }),
    redirectRejected: (f: With<{ host?: string }>) => withAttrs("redirect.rejected", f, { host: f.host }),
    /** `kind`: what was exported, `rows`: how many records. */
    dataExport: (f: With<{ kind?: string; rows?: number }>) => withAttrs("data.export", f, { kind: f.kind, rows: f.rows }),

    /**
     * Distinct records (e.g. "member:<id>") `userId` was shown, for the harvest rule. `alertOnly` for
     * staff who page such lists for their work: one detection at the limit, never a block.
     */
    recordAccess: (userId: string, keys: string[], opts: { alertOnly?: boolean; ip?: string | null; route?: string } = {}) =>
      run(async () => {
        const d = engine.addRecords(userId, keys, Date.now(), opts.alertOnly);
        if (d) report(d, { ip: opts.ip ?? undefined, route: opts.route }, { id: userId });
      }, undefined),

    /** Allow or deny a request: allowlist, blocklist (every mode), policy lists and active local blocks (on block). Fails open. */
    check: (o: CheckOptions): Promise<Decision> =>
      run(async () => {
        if (policyOn && Date.now() - policyAt > engine.policy.refreshSeconds * 2000) void refreshPolicy();
        guarded++;
        const accounts = await accountIds(o);
        const ip = o.ip ?? undefined;
        const now = Date.now();
        if (o.request && ip) {
          const d = engine.hit("hammering", { kind: "ip", id: ip }, now);
          if (d) report(d, { ip, route: o.route, method: o.method, userAgent: o.userAgent ?? undefined });
        }
        const created = o.sessionCreatedAt == null ? NaN : new Date(o.sessionCreatedAt).getTime();
        const d = engine.decide({ ip, accounts, rules: o.rules, ipTrusted: o.ipTrusted, country: o.country ?? undefined, userAgent: o.userAgent ?? undefined, test: o.test ?? undefined, ...(!isNaN(created) && { sessionCreatedAt: created }) }, now);
        if (d.wouldBlock && !closed) reportWouldBlock(d, o, ip, accounts);
        else if (!d.allowed && d.reason && !closed) reportRefusal(d, o, ip, accounts);
        return d;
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
    /** The configured country source (see SecurityOptions.country). */
    country: options.country,
    /** Logs a message once per key (used by the adapters). */
    warnOnce: (key: string, message: string) => warnOnce(key, message),
    /** The policy in force (defaults until the platform answered). */
    get policy(): Policy {
      return engine.policy;
    },
    /** Queue diagnostics. */
    stats: () => ({ queued: queue.length, dropped, remote }),

    /** Sends everything queued (best effort: stops at a backoff). Never rejects. */
    flush: async (): Promise<void> => {
      try {
        while (pending.size) await Promise.all([...pending]);
        if (sending) await sending; // not a round: a full queue may have pushed its events out already
        let guard = 0; // every round sends at least one event; ends although new ones keep coming
        while (queue.length && Date.now() >= retryAt && guard++ < maxQueue) await flushOnce();
        if (sending) await sending;
      } catch {
        // never throws
      }
    },
    /** Flushes and stops timers. Call on shutdown; later events are ignored. */
    shutdown: async (): Promise<void> => {
      try {
        drainRepeats(true);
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
  const onExit = () => {
    drainRepeats(true);
    void api.flush();
  };
  atExit(onExit);
  function offExit() {
    atExit(onExit, false);
  }
  return api;
}

// One beforeExit listener for all instances (one each would warn about a listener leak beyond 10).
const proc = (globalThis as { process?: { once?: (e: string, f: () => void) => void; removeListener?: (e: string, f: () => void) => void } }).process;
const exitFlushes = new Set<() => void>();
function runExitFlushes() {
  const fns = [...exitFlushes];
  exitFlushes.clear();
  for (const f of fns) f();
}
function atExit(f: () => void, add = true) {
  if (typeof proc?.once !== "function") return;
  if (add) {
    if (!exitFlushes.size) proc.once("beforeExit", runExitFlushes);
    exitFlushes.add(f);
  } else if (exitFlushes.delete(f) && !exitFlushes.size) proc.removeListener?.("beforeExit", runExitFlushes);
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
      if (v.action === "off" || v.action === "monitor" || v.action === "block") c.action = v.action;
      for (const n of ["limit", "windowSeconds", "blockSeconds"] as const) if (typeof v[n] === "number" && v[n]! > 0) c[n] = v[n];
      if (typeof v.severity === "string" && ["low", "medium", "high", "critical"].includes(v.severity)) c.severity = v.severity;
      rules[k] = c as RuleConfig;
    }
  }
  return {
    version: r.version,
    refreshSeconds: typeof r.refreshSeconds === "number" && r.refreshSeconds >= 5 ? r.refreshSeconds : DEFAULT_POLICY.refreshSeconds,
    rules,
    blocklist: entries(r.blocklist),
    allowlist: entries(r.allowlist),
    stepUp: entries(r.stepUp),
    blockCountries: countries(r.blockCountries),
    allowCountries: countries(r.allowCountries),
    countriesAction: r.countriesAction === "block" ? "block" : "monitor",
    blockReputation: reputationLists(r.blockReputation),
    monitorReputation: reputationLists(r.monitorReputation),
    blockAgents: agentList(r.blockAgents),
    monitorAgents: agentList(r.monitorAgents),
    testToken: typeof r.testToken === "string" && r.testToken.length <= 64 ? r.testToken : "",
    clear: Array.isArray(r.clear)
      ? r.clear.filter((e): e is ClearEntry => !!e && typeof e === "object" && ["ip", "account"].includes((e as ClearEntry).kind) && typeof (e as ClearEntry).value === "string" && typeof (e as ClearEntry).id === "string")
      : [],
  };
}

function countries(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((c): c is string => typeof c === "string").map((c) => c.toUpperCase()) : [];
}

function agentList(v: unknown): AgentCategory[] {
  return Array.isArray(v) ? AGENT_CATEGORIES.filter((c) => v.includes(c)) : [];
}

/** At most this many reputation ranges are applied, like the platform's cap. */
const MAX_REPUTATION_RANGES = 20_000;

function reputationLists(v: unknown): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  if (!v || typeof v !== "object" || Array.isArray(v)) return out;
  let left = MAX_REPUTATION_RANGES;
  for (const [category, list] of Object.entries(v as Record<string, unknown>)) {
    if (!/^[a-z_]{1,32}$/.test(category) || !Array.isArray(list)) continue;
    const cidrs = list.filter((c): c is string => typeof c === "string" && c.length <= 64).slice(0, left);
    left -= cidrs.length;
    out[category] = cidrs;
  }
  return out;
}
