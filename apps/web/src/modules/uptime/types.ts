// SPDX-License-Identifier: AGPL-3.0-only

import type { Person } from "@/kernel/format";
// Mirrors apps/server/modules/uptime (api.go, api_more.go, alerts.go, status.go).
export type MonitorType =
  | "http"
  | "tcp"
  | "ping"
  | "dns"
  | "tls"
  | "grpc"
  | "websocket"
  | "smtp"
  | "postgres"
  | "mysql"
  | "redis"
  | "heartbeat"
  | "group"
  | "change";
type MonitorStatus = "pending" | "up" | "down" | "degraded";

export type MonitorConfig = {
  url?: string;
  method?: string;
  headers?: { name: string; value: string }[];
  body?: string;
  statusCodes?: string[];
  keyword?: string;
  keywordAbsent?: boolean;
  keywordIgnoreCase?: boolean;
  jsonPath?: string;
  jsonOp?: string;
  jsonExpected?: string;
  maxResponseMs?: number;
  /** change: regular expressions removed before comparing. */
  ignore?: string[];
  followRedirects?: boolean;
  maxRedirects?: number;
  ignoreTls?: boolean;
  userAgent?: string;
  ipFamily?: "" | "4" | "6";
  authMethod?: "" | "basic" | "bearer";
  basicUser?: string;
  /** Write-only secrets: never returned; empty on save keeps the stored value. */
  basicPass?: string;
  bearerToken?: string;
  clientCert?: string;
  clientKey?: string;
  connectionString?: string;
  allowInsecureAuth?: boolean;
  host?: string;
  port?: number;
  recordType?: string;
  expected?: string;
  resolver?: string;
  warnDays?: number;
  count?: number;
  service?: string;
  tls?: boolean;
  security?: "starttls" | "tls" | "none";
  cron?: string;
  timezone?: string;
  graceSeconds?: number;
};

export type Day = {
  day: string;
  up: number;
  down: number;
  degraded: number;
  uptime: number | null;
};
export type Tag = { name: string; color: string };
export type Beat = {
  t: string;
  /** pending: a failure the monitor's retries still tolerate (not counted as down). */
  s: "up" | "down" | "degraded" | "pending";
  ms: number | null;
  msg?: string;
};
type TLSInfo = {
  subject: string;
  issuer: string;
  dnsNames: string[];
  notBefore: string;
  notAfter: string;
  fingerprint: string;
  valid: boolean;
  error?: string;
  keyAlgorithm?: string;
  /** From the handshake; absent when it failed. postQuantum = a hybrid ML-KEM key exchange. */
  version?: string;
  keyExchange?: string;
  postQuantum?: boolean;
};

/** tlsfindings.go: judged at read time from tlsInfo; problem = broken or about to break, notice = should be changed. */
export type TLSFinding = { level: "problem" | "notice"; code: string; message: string };

export type Monitor = {
  id: string;
  project: string;
  name: string;
  description: string;
  type: MonitorType;
  target: string;
  config: MonitorConfig;
  /** Header values are write-only. */
  headers: { name: string; set: boolean }[];
  /** Which secret config fields are stored. */
  secrets: Partial<
    Record<
      "basicPass" | "bearerToken" | "clientKey" | "connectionString",
      boolean
    >
  >;
  parentId: string | null;
  tags: Tag[];
  interval: number;
  timeout: number;
  retries: number;
  retryInterval: number;
  resendEvery: number;
  upsideDown: boolean;
  notifyMode: "default" | "add" | "only" | "none";
  /** The monitor's own channels (notifyMode add or only). */
  channelIds: string[];
  /** Detail: who gets the alerts (defaults from the project rule or the org's defaults). */
  effectiveChannels?: {
    source: "project" | "org" | "none";
    defaults: string[];
    channels: string[];
  };
  paused: boolean;
  status: MonitorStatus;
  statusSince: string;
  inMaintenance: boolean;
  lastCheckAt: string | null;
  lastResponseMs: number | null;
  lastMessage: string;
  tlsExpiresAt: string | null;
  tlsInfo: TLSInfo | null;
  tlsFindings?: TLSFinding[];
  pushPath?: string;
  pushToken?: string;
  /** Uptime Kuma push path, only for heartbeats imported from Kuma with their token. */
  kumaPushPath?: string;
  badgeToken?: string;
  lastPingAt: string | null;
  nextCheckAt: string;
  createdAt: string;
  updatedAt: string;
  uptime24h: number | null;
  /** List: the last 50 checks, oldest first. */
  beats?: Beat[];
  /** Detail: 90 days. */
  days?: Day[];
};

/** A change seen by a content change monitor (GET /monitors/{id}/changes). */
export type ContentChange = {
  id: string;
  detectedAt: string;
  added: number;
  removed: number;
  diff: string;
  sizeBytes: number;
};

export type Counts = Record<
  "up" | "down" | "degraded" | "pending" | "paused" | "maintenance",
  number
>;

export type Stats = {
  uptime: Record<"24h" | "7d" | "30d" | "90d" | "1y", number | null>;
  avgMs: number | null;
  minMs: number | null;
  maxMs: number | null;
  p50Ms: number | null;
  p95Ms: number | null;
  p99Ms: number | null;
  checks: number;
};

export type CheckResult = {
  checkedAt: string;
  status: "up" | "down" | "degraded" | "pending";
  responseMs: number | null;
  message: string;
  tlsInfo?: TLSInfo;
  /** /monitors/test only: the HTTP response body (up to 10 MB). */
  body?: string;
};
/** A single check (bucketSeconds 0) or a bucket with min/avg/max and the worst status. */
type ChartPoint = {
  t: string;
  avgMs: number | null;
  minMs: number | null;
  maxMs: number | null;
  up: number;
  down: number;
  degraded: number;
  status: "up" | "down" | "degraded" | "pending";
  message?: string;
};
export type Chart = {
  from: string;
  to: string;
  bucketSeconds: number;
  points: ChartPoint[];
};
export type Ping = {
  receivedAt: string;
  kind: "success" | "start" | "fail" | "log";
  exitCode: number | null;
  durationMs: number | null;
  message: string;
  body: string;
  method: string;
};

export type Incident = {
  id: string;
  /** <PROJECT>-INC-<n>: shown, linked and accepted by the API like id. */
  shortId: string;
  project: string;
  monitorId: string;
  monitorName: string;
  monitorType: MonitorType;
  kind: "down" | "degraded";
  cause: string;
  startedAt: string;
  resolvedAt: string | null;
  durationSeconds: number;
  assignee: Person | null;
  /** Acknowledged: reminders stop until it is resolved or unacknowledged. */
  acknowledgedAt: string | null;
  /** Null when that user was deleted. */
  acknowledgedBy: Person | null;
};
export type TimelineEntry = {
  time: string;
  type: "started" | "check" | "alert" | "acknowledged" | "resolved";
  status: string;
  title: string;
  message: string;
};

export type MaintenanceWindow = {
  id: string;
  project: string;
  title: string;
  description: string;
  mode: "once" | "recurring" | "manual";
  startsAt: string;
  endsAt: string | null;
  cron: string;
  timezone: string;
  durationMinutes: number;
  monitorIds: string[];
  active: boolean;
  nextStart: string | null;
  nextEnd: string | null;
};

export type AlertRule = {
  channelIds: string[];
  onDegraded: boolean;
  onRecovery: boolean;
  remindMinutes: number;
  updatedAt: string | null;
};

export type PageMonitor = {
  monitorId: string;
  displayName: string;
  group: string;
};
type PostUpdate = {
  id?: string; // dashboard: for corrections (PUT .../updates/{id})
  status: "investigating" | "identified" | "monitoring" | "resolved" | "update";
  body: string;
  createdAt: string;
};
export type Post = {
  id: string;
  title: string;
  impact: "none" | "minor" | "major" | "maintenance";
  createdAt: string;
  resolvedAt: string | null;
  updates: PostUpdate[];
};
export type StatusPage = {
  id: string;
  project: string;
  slug: string;
  title: string;
  description: string;
  logoUrl: string;
  footer: string;
  showCertExpiry: boolean;
  published: boolean;
  /** Custom domain serving the page at its root; "" = none. */
  domain: string;
  /** Visitors may subscribe by email. */
  subscriptions: boolean;
  /** Who may see the published page: everyone with the link, visitors with the password, or signed-in users who may see Uptime in its project. */
  access: "public" | "password" | "members";
  /** Confirmed email subscribers. */
  subscribers: number;
  createdAt: string;
  updatedAt: string;
  monitors: PageMonitor[];
  posts?: Post[];
};

export type PublicStatus =
  "up" | "down" | "degraded" | "maintenance" | "pending" | "paused";
export type PublicPage = {
  title: string;
  description: string;
  logoUrl: string;
  footer: string;
  /** Needs a password or membership: no feed reader can follow it. */
  private?: boolean;
  status:
    | "operational"
    | "degraded"
    | "partial_outage"
    | "major_outage"
    | "maintenance";
  groups: {
    name: string;
    monitors: {
      name: string;
      status: PublicStatus;
      uptime90: number | null;
      days: { day: string; uptime: number | null }[];
      certDays?: number;
    }[];
  }[];
  posts: Post[];
  maintenance: {
    title: string;
    startsAt: string;
    endsAt: string | null;
    monitors: string[];
  }[];
  /** The page offers email subscriptions (mail is set up and the page allows it). */
  subscribe: boolean;
  generatedAt: string;
};

/** One page of a status page's incident history (public) or of its posts (editor), newest first. */
export type PostPage = {
  posts: Post[];
  nextCursor: string | null;
  title?: string;
  logoUrl?: string;
};

export type Subscriber = {
  id: string;
  email: string;
  confirmed: boolean;
  createdAt: string;
};
