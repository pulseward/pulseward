// SPDX-License-Identifier: AGPL-3.0-only

// Mirrors the contract in apps/server/modules/observe/api.go. Keep both in sync.
// Times are RFC 3339 strings, ids lowercase hex, durations milliseconds. The API is org-wide
// (?project=<slug> narrows it); rows carry their project's slug.

export type Attributes = Record<string, unknown>;

/** Derived at query time from client.address and user_agent.original (server clientinfo). */
import type { ClientInfo } from "@/kernel/geo";
export type { ClientInfo };

export type VolumeBucket = { t: string; count: number; errors: number };

export type Overview = {
  /** Data ever arrived for the projects in scope (any time and environment): the setup shows only before that. */
  setUp: boolean;
  /** Bucket size in seconds. */
  interval: number;
  logs: VolumeBucket[];
  spans: VolumeBucket[];
  logCount: number;
  errorLogs: number;
  spanCount: number;
  errorSpans: number;
};

export type LogRecord = {
  /** Project slug. */
  project: string;
  id: string;
  timestamp: string;
  observedAt: string;
  /** OTLP SeverityNumber, 0 (unset) to 24. */
  severityNumber: number;
  severityText: string;
  /** Strings as is, structured bodies as JSON text (and in bodyJson). */
  body: string;
  bodyJson: unknown;
  traceId: string;
  spanId: string;
  service: string;
  environment: string;
  scope: string;
  resource: Attributes;
  attributes: Attributes;
  client?: ClientInfo;
};

export type LogPage = { logs: LogRecord[]; nextCursor: string | null };
export type Histogram = { interval: number; buckets: VolumeBucket[] };

export type TraceSummary = {
  project: string;
  traceId: string;
  rootName: string;
  service: string;
  start: string;
  durationMs: number;
  spanCount: number;
  errorCount: number;
  services: string[];
};

export type TracePage = { traces: TraceSummary[]; nextCursor: string | null };

type SpanEvent = { time: string; name: string; attributes: Attributes };
type SpanLink = { traceId: string; spanId: string; attributes: Attributes };

export type Span = {
  project: string;
  traceId: string;
  spanId: string;
  /** "" for root spans. */
  parentSpanId: string;
  name: string;
  /** 0 unspecified, 1 internal, 2 server, 3 client, 4 producer, 5 consumer. */
  kind: number;
  start: string;
  end: string;
  durationMs: number;
  /** 0 unset, 1 ok, 2 error. */
  statusCode: number;
  statusMessage: string;
  service: string;
  environment: string;
  scope: string;
  resource: Attributes;
  attributes: Attributes;
  events: SpanEvent[];
  links: SpanLink[];
  client?: ClientInfo;
};

/** `total`: all spans of the trace (the answer holds at most 10,000, or fewer with `status`, `service`, `spanName`, `limit`). */
export type TraceDetail = { traceId: string; spans: Span[]; total: number };

type MetricType = "gauge" | "sum" | "histogram" | "exponential_histogram" | "summary";

export type MetricInfo = {
  name: string;
  type: MetricType;
  unit: string;
  description: string;
  temporality: "" | "delta" | "cumulative";
  monotonic: boolean;
  services: string[];
  attributeKeys: string[];
  lastSeen: string;
  /** Slugs of the projects reporting it (the catalog is merged by name). */
  projects: string[];
  /** Aggregations /metrics/query and alert rules accept, the default first. */
  aggs: Agg[];
};

export type Agg = "avg" | "sum" | "min" | "max" | "count" | "rate" | "increase" | "p50" | "p95" | "p99";

/** A sample of a metric point linked to the trace that produced it. */
export type Exemplar = { time: string; value: number | null; traceId: string; spanId: string; attributes: Attributes; service: string; project: string };

export type MetricSeries = {
  metric: MetricInfo;
  agg: Agg;
  /** Available aggregations, the default first. rate/increase/count use per-series deltas (cumulative points converted). */
  aggs: Agg[];
  groupBy: string;
  interval: number;
  /** At most 10 groups; group is null without groupBy (or where the attribute is missing). */
  series: { group: string | null; points: { t: string; value: number | null }[] }[];
  /** Newest first, at most 50. */
  exemplars: Exemplar[];
  /** With `compare=previous`: `previous[i]` is `series[i]` (at most 5) over the preceding range, on the current timestamps. */
  previous?: MetricSeries["series"];
};

export type ServiceSummary = {
  /** A service is a name within a project. */
  project: string;
  name: string;
  /** Server and consumer spans. */
  requests: number;
  errors: number;
  /** 0..1 */
  errorRate: number;
  /** Requests per second over the range. */
  rate: number;
  p95Ms: number;
  spans: number;
  logs: number;
};

type REDBucket = { t: string; requests: number; errors: number; p95Ms: number | null };
export type Operation = { name: string; requests: number; errors: number; p95Ms: number };
export type ServiceDetail = { name: string; interval: number; buckets: REDBucket[]; operations: Operation[] };

/** A saved search: a page's URL query string, shared within the organization. */
export type SavedView = { id: string; /** Created by the current user. */ mine: boolean; page: "logs" | "traces" | "metrics" | "services" | "servicemap"; name: string; query: string; createdAt: string };

/** Attribute and resource keys of the newest (at most 2000) matching records, with top values. */
export type FieldList = { sampled: number; fields: { key: string; count: number; values: { value: string; count: number }[] }[] };

/** GET /logs/context: records of the same source around `log`, oldest first, read within `window` seconds of it. */
export type LogContext = { log: LogRecord; before: LogRecord[]; after: LogRecord[]; moreBefore: boolean; moreAfter: boolean; window: number };

/** GET /logs/top and /spans/top: the top values of `field` (null = attribute missing) with exact counts, the rest as `other`, and per bucket. */
export type TopField = {
  field: string;
  interval: number;
  total: number;
  values: { value: string | null; count: number }[];
  other: number;
  /** `counts` follow the order of `values`. */
  buckets: { t: string; counts: number[]; other: number }[];
};

export type MapNode = { name: string; requests: number; errors: number; p95Ms: number };
/** Calls from source to target: spans of target whose parent span belongs to source. */
export type MapEdge = { source: string; target: string; calls: number; errors: number; p95Ms: number };
export type ServiceMap = { nodes: MapNode[]; edges: MapEdge[] };

/** An alert rule on a log, span or metric query; it notifies notification channels of the organization (core/notify). */
export type AlertRule = {
  id: string;
  project: string;
  name: string;
  enabled: boolean;
  signal: "logs" | "spans" | "metrics";
  /** The list page's query string. */
  filters: string;
  metric: string;
  agg: string;
  op: ">" | ">=" | "<" | "<=";
  /** The warning level; null when the rule has only a critical level. */
  threshold: number | null;
  /** The critical level, beyond `threshold` in the operator's direction. */
  critical: number | null;
  windowMinutes: number;
  cooldownMinutes: number;
  /** Without data (an aggregation over no rows): resolve, alert (state no_data) or keep the state. */
  noData: "ok" | "alert" | "keep";
  /** Notification channel IDs. */
  channels: string[];
  state: "ok" | "firing" | "no_data" | "error";
  /** The level a firing rule's value holds ("" otherwise). */
  level: "" | "warning" | "critical";
  lastValue: number | null;
  lastError: string;
  lastEvalAt: string | null;
  lastFiredAt: string | null;
  createdAt: string;
  updatedAt: string;
  /** "" = one value for the rule; else service.name or an attribute key: each group (value of it) alerts on its own. */
  groupBy: string;
  /** Groups beyond the 50 evaluated at the last evaluation. */
  groupsOver: number;
  /** The groups firing or without data, the most severe first (groupBy rules). */
  groups: AlertGroup[];
  /** Fires once the condition has held this long (0 = at once). */
  forMinutes: number;
  /** The condition holds since then, but not yet for `forMinutes`. */
  pendingSince: string | null;
};

/** A group of a groupBy rule that is firing or without data. */
export type AlertGroup = {
  /** The group's value; "" when the attribute is missing. */
  group: string;
  state: "firing" | "no_data";
  level: "" | "warning" | "critical";
  value: number | null;
  lastFiredAt: string | null;
};

/** A state transition of an alert rule (newest first). */
export type AlertHistoryEntry = {
  id: string;
  at: string;
  kind: "firing" | "escalated" | "deescalated" | "no_data" | "resolved";
  level: "" | "warning" | "critical";
  value: number | null;
  /** The threshold of the level. */
  threshold: number | null;
  /** groupBy rules: the group's value. */
  group: string;
};

/** Display unit of a built-in dashboard value (percent: a 0..1 value). */
export type DashUnit = "percent" | "cores" | "bytes" | "bytes/s" | "s" | "ms" | "/s" | "count";

/** A summary figure of an instance over the last 5 minutes; value null without data. */
/** A card figure: the newest value, its trend over the last hour (nulls = no data) and the capacity behind it in bytes (e.g. total memory). */
export type DashFigure = { label: string; unit: DashUnit; value: number | null; tone?: "ok" | "warn" | "danger"; trend?: (number | null)[]; max?: number };

/** One host, service, ... of a built-in dashboard: `key` is the attribute naming it (service.name = the service). */
export type DashInstance = { project: string; key: string; value: string; summary: DashFigure[] };

/** GET /dashboards: the templates whose metrics arrive, with their instances (last hour of the range). */
export type DashboardSummary = { id: string; title: string; description: string; instance: string; instances: DashInstance[] };

/** A panel resolved for one instance: the GET /metrics/query parameters, or only a hint when its metrics are missing. */
export type DashPanel = {
  id: string;
  title: string;
  kind: "line" | "stacked";
  unit?: DashUnit;
  metric?: string;
  agg?: Agg;
  groupBy?: string;
  service?: string;
  attr: string[];
  hint?: string;
};

/** GET /dashboards/{id}?key=&value= */
export type DashDetail = { id: string; title: string; description: string; instance: string; setup: string; panels: DashPanel[] };

/** A project's redaction at ingest (GET/PUT /projects/{project}/observe/redaction). */
export type Redaction = {
  /** Attribute keys dropped before storage: exact, or globs with `*`. */
  dropKeys: string[];
  /** Built-in masks for log bodies and string attribute values. */
  mask: ("email" | "card" | "iban" | "token" | "ip")[];
  /** Instance setting PULSEWARD_OBSERVE_STORE_IP; when false, `ipKeys` are dropped everywhere. */
  storeIp: boolean;
  ipKeys: string[];
};
