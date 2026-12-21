// SPDX-License-Identifier: MIT

/** Wire types of the Pulseward security API (POST /v1/events, GET /v1/policy) and the SDK's public types. */

import type { AgentCategory } from "./agents.js";

export type Outcome = "succeeded" | "failed" | "denied" | "blocked" | "detected";
export type Severity = "info" | "low" | "medium" | "high" | "critical";
/** The default action of rules without one (local-only mode, or until the platform policy arrives): monitor or block. */
export type Mode = "monitor" | "enforce";
/** What a rule does when it trips: off (not evaluated), monitor (reports what it would block), block. */
export type RuleAction = "off" | "monitor" | "block";
/** What a policy list does with a request it matches: monitor (report it as would block) or block (refuse it). */
export type ListAction = "monitor" | "block";

/**
 * Known event types. Any string matching ^[a-z0-9_]+(\.[a-z0-9_]+)*$ is accepted (use `custom.<name>`
 * for your own); these are the ones the platform's rules and views understand.
 */
export type EventType =
  | "auth.login.succeeded"
  | "auth.login.failed"
  | "auth.logout"
  | "auth.signup"
  | "auth.magic_link.requested"
  | "auth.otp.failed"
  | "auth.captcha.failed"
  | "auth.token.invalid"
  | "auth.password_reset.requested"
  | "auth.password_reset.succeeded"
  | "auth.password_reset.failed"
  | "auth.password.changed"
  | "auth.2fa.succeeded"
  | "auth.2fa.failed"
  | "auth.2fa.enabled"
  | "auth.2fa.disabled"
  | "auth.2fa.locked"
  | "auth.passkey.added"
  | "auth.passkey.removed"
  | "auth.session.created"
  | "auth.session.revoked"
  | "auth.session.refresh_failed"
  | "auth.token.reused"
  | "auth.email.changed"
  | "access.denied"
  | "access.unauthenticated"
  | "access.not_found"
  | "access.scanner"
  | "access.blocked"
  | "access.would_block"
  | "rate.limited"
  | "input.rejected"
  | "admin.action"
  | "api.abuse"
  | "api.key.invalid"
  | "api.key.revoked"
  | "api.scope.denied"
  | "webhook.signature_invalid"
  | "redirect.rejected"
  | "data.export"
  | (string & {});

/** One event as sent to the platform. */
export type WireEvent = {
  id: string;
  type: string;
  timestamp: string;
  outcome?: Outcome;
  severity?: Severity;
  actor?: { id?: string; emailHash?: string };
  ip?: string;
  userAgent?: string;
  country?: string;
  route?: string;
  method?: string;
  status?: number;
  service?: string;
  environment?: string;
  attributes?: Record<string, unknown>;
};

/** What the app passes when recording an event. `email` is hashed (SHA-256) before it leaves the process. */
export type EventFields = {
  userId?: string;
  email?: string;
  ip?: string | null;
  userAgent?: string | null;
  /**
   * Country of the client as your edge reports it (ISO 3166-1 alpha-2), e.g. Cloudflare's
   * cf-ipcountry header ("T1" = Tor) or Vercel's x-vercel-ip-country. Wins over Pulseward's GeoIP.
   * Only from a header your platform sets and overwrites; anything else is dropped.
   */
  country?: string | null;
  route?: string;
  method?: string;
  status?: number;
  outcome?: Outcome;
  severity?: Severity;
  /**
   * The browser loaded this URL as a subresource of another site (`requestFields` sets it from
   * Sec-Fetch-Site/Mode). Reported as attributes.embedded and never counted by adaptive_probing or
   * scanner, so a third-party page cannot get its visitors blocked; the platform counts such hits
   * only toward cross_site_probing, which raises findings but never blocks.
   */
  embedded?: boolean;
  /** Small, non-sensitive details. Never passwords, tokens, request bodies or raw emails. Max 8 KB as JSON. */
  attributes?: Record<string, unknown>;
};

export type RuleConfig = {
  /** Set per rule in the dashboard. Without one: off when `enabled` is false, else the client's `mode` (enforce: block). */
  action?: RuleAction;
  enabled: boolean;
  limit: number;
  windowSeconds: number;
  blockSeconds: number;
  /** Severity the rule's detections are reported with (set in the dashboard); default: high when it blocks, else medium. */
  severity?: Severity;
};

/** Rules the SDK evaluates in-process. The policy may carry more (platform rules); the SDK ignores those. */
export type LocalRule =
  | "brute_force_ip"
  | "brute_force_account"
  | "authz_probe"
  | "harvest"
  | "hammering"
  | "credential_stuffing"
  | "probing"
  | "adaptive_probing"
  | "scanner"
  | "enumeration"
  | "signup_flood"
  | "reset_flood";

export type PolicyEntry = {
  /** blocklist: the block action's ID, reported with the requests it refuses (access.blocked, attributes.action). */
  id?: string;
  kind: "ip" | "cidr" | "account";
  value: string;
  expiresAt?: string | null;
  reason?: string;
  /** An automatic account block others can trigger: it does not apply to IPs the account signed in from before. */
  exceptKnownIps?: boolean;
  /** stepUp entries ("require new sign-in"): when it was asked for. Sessions created before it are signed out. */
  since?: string | null;
};

/** Lift the local blocks and counters of a subject, once per entry ID (a "lift" in the dashboard, or a revoked block). */
export type ClearEntry = { id: string; kind: "ip" | "account"; value: string };

/** GET /v1/policy. */
export type Policy = {
  version: number;
  refreshSeconds: number;
  rules: Record<string, RuleConfig>;
  blocklist: PolicyEntry[];
  allowlist: PolicyEntry[];
  /** "Require new sign-in": accounts whose sessions created before the entry's `since` are signed out. */
  stepUp: PolicyEntry[];
  clear: ClearEntry[];
  /** Countries (ISO 3166-1 alpha-2, "T1" = Tor) whose guarded requests countriesAction applies to. */
  blockCountries: string[];
  /**
   * When not empty: guarded requests from any other country get countriesAction. A request without
   * a known country passes (no country header configured, or the edge did not know).
   */
  allowCountries: string[];
  /** What the country lists do: monitor (report as would block) or block (refuse). */
  countriesAction: ListAction;
  /**
   * IP ranges per reputation category ("tor", "botnet", "spamhaus") refused on guarded requests, and
   * those only reported. At most 20000 ranges in all; IPv6 ranges are at most /64.
   */
  blockReputation: Record<string, string[]>;
  monitorReputation: Record<string, string[]>;
  /** Declared AI agent categories (see agents.ts) refused on guarded requests, and those only reported. */
  blockAgents: AgentCategory[];
  monitorAgents: AgentCategory[];
  /** A guarded request with this value in X-Pulseward-Test is refused (403), to prove blocking works. "" = none. */
  testToken: string;
};

/** Result of `check` / `guard`. */
export type Decision = {
  allowed: boolean;
  /** Why it was denied (or would have been, see wouldBlock). */
  /** "test": the request carried the policy's test token (X-Pulseward-Test), the self-test on the Connect page. */
  reason?: "blocklist" | "rule" | "country" | "reputation" | "agent" | "test";
  /** reason "reputation": the category whose list contains the IP; reason "agent": the AI agent's category. */
  category?: string;
  rule?: string;
  /** reason "blocklist": the ID of the platform's block action that matched. */
  actionId?: string;
  retryAfterSeconds?: number;
  /** A local rule or a policy list (reputation, country, AI agent) on monitor would have blocked this request. */
  wouldBlock?: boolean;
  /**
   * Sign this user out (revoke their sessions): their account is on the blocklist, or Pulseward asks
   * for a new sign-in and the session started before that. The adapters call their `signOut` option.
   */
  signOut?: boolean;
};

/** A local rule tripped. Reported as a `detection.<rule>` event. */
export type Detection = {
  rule: LocalRule;
  subject: { kind: "ip" | "account"; id: string };
  count: number;
  limit: number;
  windowSeconds: number;
  blockSeconds: number;
  /** True when this detection starts a block (enforced when the rule is on block, would-be on monitor). */
  blocks: boolean;
};

export type Sink = (events: WireEvent[]) => void | Promise<void>;

export type Logger = { warn: (message: string, meta?: Record<string, unknown>) => void };
