// SPDX-License-Identifier: AGPL-3.0-only

// Mirrors apps/server/modules/security (api.go, actions.go, alert.go).

export type Severity = "info" | "low" | "medium" | "high" | "critical";
/** auto_handled: open, but blocked automatically (the server's statusSQL); derived, triage cannot set it. */
export type FindingStatus = "open" | "auto_handled" | "acknowledged" | "resolved" | "false_positive" | "dismissed";

/** Stored with each event at ingestion (server clientinfo); without the raw IP. */
import type { ClientInfo as GeoClientInfo } from "@/kernel/geo";

/** The geo/user agent info plus the declared AI agent (name and category) when the user agent names one. */
type ClientInfo = GeoClientInfo & { agent?: string; agentCategory?: string };

export type SecurityEvent = {
  id: string;
  projectId: string;
  project: string;
  timestamp: string;
  type: string;
  outcome: string;
  severity: Severity;
  actorId: string;
  emailHash: string;
  ip: string;
  ipHash: string;
  country: string;
  client: ClientInfo;
  method: string;
  route: string;
  status: number | null;
  service: string;
  environment: string;
  attributes: Record<string, unknown>;
  /** Reputation tags at ingest (tor, botnet, spamhaus, datacenter); absent in older evidence snapshots. */
  reputation?: string[] | null;
};

/** Declared AI agent categories (server agents.go) with their labels, in the order of the SDK's AGENT_CATEGORIES. */
export const AGENT_CATEGORIES: Record<string, string> = {
  training: "AI training crawlers",
  assistant: "AI assistants",
  search: "AI search",
};

import type { Person } from "@/kernel/format";

/** What was done about a finding (the server's responseSQL), next to its triage status. */
export type FindingResponse = "blocked" | "app_blocked" | "would_block" | "none";

export type Finding = {
  id: string;
  /** <PROJECT>-SEC-<n>: shown, linked and accepted by the API like id. */
  shortId: string;
  project: string;
  projects: string[];
  rule: string;
  severity: Severity;
  title: string;
  subjectKind: "ip" | "account";
  subject: string;
  ip: string;
  country: string;
  details: {
    measured?: number;
    limit?: number;
    windowSeconds?: number;
    unit?: string;
    /** Rule on Monitor: the automatic block it would have created. */
    wouldBlock?: { kind: "ip" | "cidr" | "account"; value: string; seconds: number };
    /** The subject was already blocked: the ID of that block action (in the detail's actions). */
    blockedBy?: string;
    /** The app's SDK blocked the subject locally: its rule. */
    appBlocked?: string;
  };
  status: FindingStatus;
  response: FindingResponse;
  assignee: Person | null;
  eventCount: number;
  firstSeen: string;
  lastSeen: string;
  statusChangedAt: string;
  createdAt: string;
};

export type Action = {
  id: string;
  /** "" for an org-wide action (orgWide). */
  project: string;
  /** Applies to every project of the org, including later ones. */
  orgWide: boolean;
  findingId: string | null;
  type: "block" | "allow" | "step_up" | "lock_suggested" | "clear";
  kind: "ip" | "cidr" | "account";
  value: string;
  reason: string;
  automatic: boolean;
  /** An agent created it with its API token (the finding's contain route). Optional: hand-built fixtures. */
  byAgent?: boolean;
  expiresAt: string | null;
  createdBy: Person | null;
  createdAt: string;
  revokedAt: string | null;
  revokedBy: Person | null;
  active: boolean;
  /** Blocks: the requests the SDKs refused for it since it was created (reported by SDK 0.6.0+). */
  refused?: number;
};

export type IpRow = { ipHash: string; ip: string; country: string; failed: number; total: number };
export type AccountRow = { account: string; actorId: string; failed: number; total: number };

export type Overview = {
  /** Data ever arrived for the projects in scope (any time and environment): the setup shows only before that. */
  setUp: boolean;
  interval: number;
  totals: { events: number; failedAuth: number; logins: number; blocked: number; denied: number; ips: number; accounts: number; openFindings: number; activeBlocks: number };
  volume: { t: string; total: number; failed: number; blocked: number }[];
  topIps: IpRow[];
  topAccounts: AccountRow[];
  countries: { country: string; total: number; failed: number }[];
  openBySeverity: Partial<Record<Severity, number>>;
  recentFindings: Finding[];
  /** Slugs of the projects in scope with some rule or list on Block; the others of `projects` only monitor. */
  enforce: string[];
  projects: number;
  /** What the settings on Monitor would have blocked in the range: SDK requests, findings without their automatic block, distinct IPs and accounts. */
  wouldBlock: { requests: number; findings: number; subjects: number };
  /** Projects in scope running an older security SDK than this server's. */
  sdk?: (SdkStatus & { project: string })[];
};

type CountRow = { key: string; count: number };

export type ProfileStats = {
  firstSeen: string | null;
  lastSeen: string | null;
  events: number;
  failedAuth: number;
  logins: number;
  denied: number;
  blocked: number;
  types: CountRow[];
  countries: CountRow[];
  projects: string[];
  client: ClientInfo | null;
};

/** `reputation`: tags of the IP's events plus what the lists say now. `appBlockedUntil`: end of the block an app's SDK applies on its own. */
export type IpProfile = { ip: string; ipHash: string; stats: ProfileStats; accounts: AccountRow[]; findings: Finding[]; actions: Action[]; reputation: string[]; appBlockedUntil: string | null };
type UserLink = { project: string; userId: string; url: string };
export type AccountProfile = { account: string; actorIds: string[]; emailHashes: string[]; stats: ProfileStats; ips: IpRow[]; findings: Finding[]; actions: Action[]; userLinks: UserLink[]; appBlockedUntil: string | null };

/** Off (not evaluated), Monitor (reported as would block, never blocks), Block (the SDK refuses, findings block automatically). */
export type RuleAction = "off" | "monitor" | "block";

export type RuleConfig = {
  action: RuleAction;
  /** Mirrors action (off = false). */
  enabled: boolean;
  limit: number;
  windowSeconds: number;
  /** SDK rules: the local block. Platform-only rules: their automatic block (0 = the project's duration). */
  blockSeconds: number;
  /** Override of the rule's severity; absent = the rule's default. */
  severity?: Exclude<Severity, "info">;
};
/** `severity`: the platform rule's default ("" for SDK-only rules and SDK detections). */
export type RuleInfo = { name: string; title: string; description: string; where: "sdk" | "platform" | "both"; severity: Severity | ""; default: RuleConfig; needs?: string[]; reportOnly?: boolean };

export type PolicyResponse = {
  settings: { rules: Record<string, RuleConfig>; autoBlockMinutes: number; userLink: string;
    blockCountries: string[];
    /** The only countries guarded requests may come from (never together with blockCountries). Optional: hand-built fixtures. */
    allowCountries?: string[];
    /** What the country lists do. Optional: hand-built fixtures (default monitor). */
    countriesAction?: "monitor" | "block";
    storeIp: boolean;
    /** IP reputation: tag events; categories the SDKs refuse (block) or only report (monitor). */
    reputation?: boolean;
    reputationBlock?: string[];
    reputationMonitor?: string[];
    /** AI agent categories (AGENT_CATEGORIES) refused or only reported on guarded requests. Optional: hand-built fixtures. */
    blockAgents?: string[];
    monitorAgents?: string[];
    /** Agents' API tokens may block a finding's IP or account for up to 24 hours. Optional: hand-built fixtures. */
    agentBlocks?: boolean;
    version: number;
    updatedAt: string | null;
  };
  rules: Record<string, RuleConfig>;
  catalog: RuleInfo[];
  document: unknown;
  /** The org's opt-in: automatic blocks of findings spanning several projects apply org-wide. */
  orgAutoBlock: boolean;
  instanceStoreIp: boolean;
  /** State of the downloaded reputation lists (empty until a project turned reputation on). */
  reputationSources?: ReputationSource[];
};

/** `copyright` and `listedAt`: the list's own metadata (Spamhaus DROP), shown with its credit. */
export type ReputationSource = { source: string; category: string; fetchedAt: string | null; checkedAt: string; entries: number; error: string; copyright?: string; listedAt?: string | null };

/** GET /findings/{id}: the finding with its rule's description and the rule's action in the raising project. */
export type FindingDetail = {
  finding: Finding;
  evidence: SecurityEvent[];
  actions: Action[];
  /** details.appBlocked: the requests the app's SDK refused for the rule since the finding was first seen. */
  appRefused?: number | null;
  rule?: { name: string; title: string; description: string };
  policy?: { action: RuleAction };
};

export type AlertRule = {
  id: string;
  name: string;
  enabled: boolean;
  minSeverity: Severity;
  /** Finding events the rule notifies of (default opened and escalated). */
  events: AlertEvent[];
  /** No alert for findings with status auto_handled, unless they are open again later. */
  skipAutoHandled: boolean;
  channels: string[];
};

export type AlertEvent = "finding.opened" | "finding.escalated" | "finding.resolved";

/** GET /coverage: which SDK event classes each project sent in the last 7 days. */
export type CoverageCheck = { key: string; label: string; hint: string; optional: boolean; type: string; lastSeen: string | null; count: number };
/** `testToken`: the X-Pulseward-Test value of the "Blocking works" check. Optional: hand-built fixtures. */
export type Coverage = { since: string; projects: { project: string; checks: CoverageCheck[]; sdk: SdkStatus | null; testToken?: string }[] };
/** SDK versions a project reported in the last 30 days (newest sighting first); `running` = the oldest still in use, outdated when older than `latest` (it lacks `missing`). `current` = an up-to-date version already reporting; `clearsAt` = when the notice ends, once the older ones are silent. */
export type SdkStatus = { versions: { version: string; lastSeen: string }[]; running: string; latest: string; outdated: boolean; missing: string[]; current?: string; clearsAt?: string | null };
