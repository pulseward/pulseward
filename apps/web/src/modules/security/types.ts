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
  details: { measured?: number; limit?: number; windowSeconds?: number; unit?: string };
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
  totals: { events: number; failedAuth: number; logins: number; blocked: number; denied: number; ips: number; accounts: number; openFindings: number };
  volume: { t: string; total: number; failed: number; blocked: number }[];
  topIps: IpRow[];
  topAccounts: AccountRow[];
  countries: { country: string; total: number; failed: number }[];
  openBySeverity: Partial<Record<Severity, number>>;
  recentFindings: Finding[];
  /** Slugs of the projects in scope in enforce mode; the others of `projects` monitor. */
  enforce: string[];
  projects: number;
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

export type IpProfile = { ip: string; ipHash: string; stats: ProfileStats; accounts: AccountRow[]; findings: Finding[]; actions: Action[] };
type UserLink = { project: string; userId: string; url: string };
export type AccountProfile = { account: string; actorIds: string[]; emailHashes: string[]; stats: ProfileStats; ips: IpRow[]; findings: Finding[]; actions: Action[]; userLinks: UserLink[] };

export type RuleConfig = { enabled: boolean; limit: number; windowSeconds: number; blockSeconds: number };
export type RuleInfo = { name: string; title: string; description: string; where: "sdk" | "platform" | "both"; default: RuleConfig };

export type PolicyResponse = {
  settings: { mode: "monitor" | "enforce"; rules: Record<string, RuleConfig>; autoBlock: boolean; autoBlockMinutes: number; userLink: string; blockCountries: string[]; storeIp: boolean; version: number; updatedAt: string | null };
  rules: Record<string, RuleConfig>;
  catalog: RuleInfo[];
  document: unknown;
  /** The org's opt-in: automatic blocks of findings spanning several projects apply org-wide. */
  orgAutoBlock: boolean;
  instanceStoreIp: boolean;
};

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
export type Coverage = { since: string; projects: { project: string; checks: CoverageCheck[] }[] };
