// SPDX-License-Identifier: AGPL-3.0-only

// Mirrors apps/server/modules/security (api.go, actions.go, alert.go).

export type Severity = "info" | "low" | "medium" | "high" | "critical";
export type FindingStatus = "open" | "acknowledged" | "resolved" | "false_positive" | "dismissed";

/** Stored with each event at ingestion (server clientinfo); without the raw IP. */
import type { ClientInfo } from "@/kernel/geo";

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

import type { Person } from "@/kernel/format";

export type Finding = {
  id: string;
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
    /** Monitor mode (or automatic blocks off): the automatic block enforce mode would have created. */
    wouldBlock?: { kind: "ip" | "cidr" | "account"; value: string; seconds: number };
  };
  status: FindingStatus;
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
  expiresAt: string | null;
  createdBy: Person | null;
  createdAt: string;
  revokedAt: string | null;
  revokedBy: Person | null;
  active: boolean;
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
  /** Slugs of the projects in scope in enforce mode; the others of `projects` monitor. */
  enforce: string[];
  projects: number;
  /** What enforce mode would have blocked in the range: SDK requests, findings without their automatic block, distinct IPs and accounts. */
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

/** `reputation`: tags of the IP's events plus what the lists say now. */
export type IpProfile = { ip: string; ipHash: string; stats: ProfileStats; accounts: AccountRow[]; findings: Finding[]; actions: Action[]; reputation: string[] };
type UserLink = { project: string; userId: string; url: string };
export type AccountProfile = { account: string; actorIds: string[]; emailHashes: string[]; stats: ProfileStats; ips: IpRow[]; findings: Finding[]; actions: Action[]; userLinks: UserLink[] };

export type RuleConfig = {
  enabled: boolean;
  limit: number;
  windowSeconds: number;
  /** SDK rules: the local block. Platform-only rules: their automatic block (0 = the project's duration). */
  blockSeconds: number;
  /** Override of the rule's severity; absent = the rule's default. */
  severity?: Exclude<Severity, "info">;
  /** Rules with a platform side: findings block automatically (enforce mode with automatic blocks on). */
  autoBlock?: boolean;
};
/** `severity`: the platform rule's default ("" for SDK-only rules and SDK detections). */
export type RuleInfo = { name: string; title: string; description: string; where: "sdk" | "platform" | "both"; severity: Severity | ""; default: RuleConfig };

export type PolicyResponse = {
  settings: { mode: "monitor" | "enforce"; rules: Record<string, RuleConfig>; autoBlock: boolean; autoBlockMinutes: number; userLink: string;
    blockCountries: string[];
    /** The only countries guarded requests may come from (never together with blockCountries). Optional: hand-built fixtures. */
    allowCountries?: string[];
    storeIp: boolean;
    /** IP reputation: tag events; reputationBlock = categories served to the SDKs as blocks. */
    reputation?: boolean;
    reputationBlock?: string[];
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

/** GET /findings/{id}: the finding with its rule's description and the raising project's mode. */
export type FindingDetail = {
  finding: Finding;
  evidence: SecurityEvent[];
  actions: Action[];
  rule?: { name: string; title: string; description: string };
  policy?: { mode: "monitor" | "enforce"; autoBlock: boolean };
};

export type AlertRule = {
  id: string;
  name: string;
  enabled: boolean;
  minSeverity: Severity;
  /** Finding events the rule notifies of (default opened and escalated). */
  events: AlertEvent[];
  channels: string[];
};

export type AlertEvent = "finding.opened" | "finding.escalated" | "finding.resolved";

/** GET /coverage: which SDK event classes each project sent in the last 7 days. */
export type CoverageCheck = { key: string; label: string; hint: string; optional: boolean; type: string; lastSeen: string | null; count: number };
export type Coverage = { since: string; projects: { project: string; checks: CoverageCheck[]; sdk: SdkStatus | null }[] };
/** SDK versions a project reported in the last 30 days (newest sighting first); `running` = the oldest still in use, outdated when older than `latest` (it lacks `missing`). */
export type SdkStatus = { versions: { version: string; lastSeen: string }[]; running: string; latest: string; outdated: boolean; missing: string[] };
