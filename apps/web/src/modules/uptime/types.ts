// Mirrors apps/server/modules/uptime (api.go, api_more.go, alerts.go, status.go).
export type MonitorType = "http" | "tcp" | "dns" | "tls" | "heartbeat";
export type MonitorStatus = "pending" | "up" | "down" | "degraded";

export type MonitorConfig = {
  url?: string;
  method?: string;
  headers?: { name: string; value: string }[];
  body?: string;
  statusCodes?: string[];
  keyword?: string;
  keywordAbsent?: boolean;
  jsonPath?: string;
  jsonExpected?: string;
  maxResponseMs?: number;
  followRedirects?: boolean;
  host?: string;
  port?: number;
  recordType?: string;
  expected?: string;
  warnDays?: number;
  cron?: string;
  timezone?: string;
  graceSeconds?: number;
};

export type Day = { day: string; up: number; down: number; degraded: number; uptime: number | null };

export type Monitor = {
  id: string;
  project: string;
  name: string;
  type: MonitorType;
  target: string;
  config: MonitorConfig;
  /** Header values are write-only. */
  headers: { name: string; set: boolean }[];
  interval: number;
  timeout: number;
  retries: number;
  paused: boolean;
  status: MonitorStatus;
  statusSince: string;
  inMaintenance: boolean;
  lastCheckAt: string | null;
  lastResponseMs: number | null;
  lastMessage: string;
  tlsExpiresAt: string | null;
  pushPath?: string;
  lastPingAt: string | null;
  nextCheckAt: string;
  createdAt: string;
  updatedAt: string;
  uptime24h: number | null;
  days?: Day[];
  spark?: number[];
};

export type Counts = Record<"up" | "down" | "degraded" | "pending" | "paused" | "maintenance", number>;

export type Stats = {
  uptime: Record<"24h" | "7d" | "30d" | "90d", number | null>;
  avgMs: number | null;
  p50Ms: number | null;
  p95Ms: number | null;
  p99Ms: number | null;
  checks: number;
};

export type CheckResult = { checkedAt: string; status: "up" | "down" | "degraded"; responseMs: number | null; message: string };
export type ChartPoint = { t: string; avgMs: number | null; maxMs: number | null; up: number; down: number; degraded: number };

export type Incident = {
  id: string;
  project: string;
  monitorId: string;
  monitorName: string;
  monitorType: MonitorType;
  kind: "down" | "degraded";
  cause: string;
  startedAt: string;
  resolvedAt: string | null;
  durationSeconds: number;
};
export type TimelineEntry = { time: string; type: "started" | "check" | "alert" | "resolved"; status: string; title: string; message: string };

export type MaintenanceWindow = { id: string; project: string; title: string; startsAt: string; endsAt: string; monitorIds: string[]; active: boolean };

export type AlertRule = { channelIds: string[]; onDegraded: boolean; onRecovery: boolean; remindMinutes: number; updatedAt: string | null };

export type PageMonitor = { monitorId: string; displayName: string; group: string };
export type PostUpdate = { status: "investigating" | "identified" | "monitoring" | "resolved" | "update"; body: string; createdAt: string };
export type Post = { id: string; title: string; impact: "none" | "minor" | "major" | "maintenance"; createdAt: string; resolvedAt: string | null; updates: PostUpdate[] };
export type StatusPage = {
  id: string;
  project: string;
  slug: string;
  title: string;
  description: string;
  logoUrl: string;
  published: boolean;
  createdAt: string;
  updatedAt: string;
  monitors: PageMonitor[];
  posts?: Post[];
};

export type PublicStatus = "up" | "down" | "degraded" | "maintenance" | "pending" | "paused";
export type PublicPage = {
  title: string;
  description: string;
  logoUrl: string;
  status: "operational" | "degraded" | "partial_outage" | "major_outage" | "maintenance";
  groups: { name: string; monitors: { name: string; status: PublicStatus; uptime90: number | null; days: { day: string; uptime: number | null }[] }[] }[];
  posts: Post[];
  maintenance: { startsAt: string; endsAt: string; monitors: string[] }[];
  generatedAt: string;
};
