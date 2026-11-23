// Mirrors apps/server/modules/errors/model.go and the contract in api.go. Keep both in sync.

export type Level = "fatal" | "error" | "warning" | "info" | "debug";
export type IssueStatus = "unresolved" | "resolved" | "ignored";

export type Issue = {
  id: string;
  /** Per project; the short ID <PROJECT SLUG>-<number> (e.g. WEB-42) is the URL key (shortId()). */
  number: number;
  /** Project slug. */
  project: string;
  title: string;
  culprit: string;
  type: string;
  level: Level;
  platform: string;
  status: IssueStatus;
  firstSeen: string;
  lastSeen: string;
  /** In the selected environment, if one is selected. */
  eventCount: number;
  firstRelease: string;
  lastRelease: string;
  /** Distinct affected users (by user id, email, username or IP), all environments. */
  userCount: number;
  assignee: Person | null;
};

/** A user as the Errors API shows them (assignee, comment author). `former`: can no longer see the project; name withheld. */
/** GET /issues/{issue}/comments. `author` is null when the user was deleted. */
export type Comment = { id: string; author: Person | null; body: string; createdAt: string; updatedAt: string; mine: boolean };

import type { Person } from "@/kernel/format";
export type { Person };

export type Bucket = { t: string; count: number };

export type Overview = {
  /** Data ever arrived for the projects in scope (any time and environment): the setup shows only before that. */
  setUp: boolean;
  unresolved: number;
  newIssues24h: number;
  events24h: number;
  /** 24 hourly buckets, oldest first. */
  hourly: Bucket[];
  /** Up to 5 unresolved issues with the most events in the last 24 hours. */
  topIssues: Issue[];
};

export type IssueDetail = {
  issue: Issue;
  environments: { name: string; eventCount: number; lastSeen: string }[];
  /** Top 20 tag keys with their top 5 values, over the most recent 1000 events. */
  tags: { key: string; values: { value: string; count: number }[] }[];
  hourly: Bucket[]; // last 24 hours
  daily: Bucket[]; // last 30 days
};

export type EventSummary = {
  eventId: string;
  timestamp: string;
  level: Level;
  message: string;
  environment: string;
  release: string;
  /** Short label: user id, email, username or IP, whichever comes first. */
  user: string | null;
};

export type ProjectEvent = EventSummary & { project: string; issueNumber: number; issueTitle: string };

export type Release = { project: string; version: string; firstSeen: string; lastSeen: string; eventCount: number; newIssues: number };

/** GET /releases/{version}: the version in every project in view. */
export type ReleaseDetail = { releases: Release[]; environments: { name: string; eventCount: number; lastSeen: string }[]; daily: Bucket[] };

export type Page<K extends string, T> = { [key in K]: T[] } & { nextCursor: string | null };

export type Frame = {
  filename?: string;
  absPath?: string;
  module?: string;
  function?: string;
  lineno?: number;
  colno?: number;
  inApp: boolean;
  contextLine?: string;
  preContext?: string[];
  postContext?: string[];
  vars?: Record<string, unknown>;
  /** The minified location, set when a source map rewrote the frame. */
  rawFilename?: string;
  rawLineno?: number;
  rawColno?: number;
};
export type Stacktrace = { frames: Frame[] };

export type ErrorEvent = {
  eventId: string;
  timestamp: string;
  receivedAt: string;
  level: Level;
  platform?: string;
  environment?: string;
  release?: string;
  dist?: string;
  serverName?: string;
  transaction?: string;
  logger?: string;
  message?: string;
  /** Sentry order: the last one was raised, earlier ones are its causes. Frames: oldest call first. */
  exceptions?: { type: string; value?: string; module?: string; mechanism?: { type: string; handled?: boolean }; stacktrace?: Stacktrace }[];
  threads?: { id?: string; name?: string; crashed?: boolean; current?: boolean; stacktrace?: Stacktrace }[];
  breadcrumbs?: { timestamp: string; type?: string; category?: string; level?: string; message?: string; data?: Record<string, unknown> }[];
  request?: { method?: string; url?: string; queryString?: string; headers?: [string, string][]; data?: unknown };
  user?: Record<string, unknown>;
  /** Derived at ingestion from the client IP and user agent (enrich.go). */
  client?: Client;
  tags?: [string, string][];
  contexts?: Record<string, unknown>;
  extra?: Record<string, unknown>;
  sdk?: { name: string; version: string };
  fingerprint?: string[];
  modules?: Record<string, string>;
};

export type Client = {
  /** Missing when the server runs with PULSEWARD_ERRORS_STORE_IP=false. */
  ip?: string;
  country?: string;
  countryCode?: string;
  region?: string;
  city?: string;
  asn?: number;
  /** Name and version. */
  browser?: string;
  os?: string;
  /** Brand and model. */
  device?: string;
  deviceType?: "desktop" | "mobile" | "tablet" | "bot";
  userAgent?: string;
};

export type EventDetail = { event: ErrorEvent; prevEventId: string | null; nextEventId: string | null };

/** An uploaded artifact bundle (GET /sourcemaps). */
export type ArtifactBundle = {
  id: string;
  /** The bundle's own debug ID from its manifest. */
  bundleId: string;
  release: string;
  dist: string;
  /** Uploaded (compressed) bytes. */
  size: number;
  files: number;
  sourceMaps: number;
  debugIds: number;
  createdAt: string;
  lastUsedAt: string;
};

export type SourceMaps = { bundles: ArtifactBundle[]; quota: number; used: number };

/** User feedback (GET /feedback, /issues/{issue}/feedback). issueNumber: the linked event's issue, once received. */
export type Feedback = {
  id: string;
  eventId: string | null;
  name: string;
  email: string;
  comments: string;
  url: string;
  source: string;
  createdAt: string;
  issueNumber: number | null;
  issueTitle: string | null;
  /** Project slug. */
  project: string;
};
