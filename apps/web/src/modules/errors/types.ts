// SPDX-License-Identifier: AGPL-3.0-only

// Mirrors apps/server/modules/errors/model.go and the contract in api.go. Keep both in sync.

import type { RedactionRules } from "@/kernel/redaction-form";

export type Level = "fatal" | "error" | "warning" | "info" | "debug";
export type IssueStatus = "unresolved" | "resolved" | "ignored";

export type Issue = {
  id: string;
  /** Per project; the short ID <PROJECT SLUG>-<number> (e.g. WEB-42) is the URL key (shortId()). */
  number: number;
  /** Project slug. */
  project: string;
  /** <PROJECT SLUG>-<number>, e.g. WEB-42. */
  shortId: string;
  /** The issue's dashboard page: absolute with PULSEWARD_BASE_URL, else a path. */
  url: string;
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
  /** The condition of a resolved or ignored issue ({} without one); counts are what is left. */
  statusDetails: StatusDetails;
  /** Events counted but not stored: more than the per-issue hourly cap (PULSEWARD_ERRORS_ISSUE_HOURLY_CAP). */
  sampledEvents?: number;
  /** Issue list with `?trend=24h|14d`: events per UTC hour (24) or day (14), oldest first. */
  trend?: number[];
  /** External links (tickets), oldest first; always sent by the server. */
  links?: IssueLink[];
};

/** An external link of an issue (POST/DELETE /issues/{issue}/links). */
export type IssueLink = { id: string; url: string; title: string; createdAt: string };

/** GET/PUT /repository (Project route): the project's repository and code mapping. */
export type Repository = {
  url: string;
  provider: "github" | "gitlab" | "bitbucket" | "gitea";
  defaultBranch: string;
  /** Stack path prefix replaced by sourceRoot, e.g. /srv/app/. */
  stackRoot: string;
  sourceRoot: string;
};

/** Org-shared saved issue search (GET /searches): `query` is the issue list's URL query string. */
export type SavedSearch = { id: string; name: string; query: string; mine: boolean; createdAt: string };

/** Links of the event's in-app frames into the project's repository. */
export type SourceLinks = {
  /** The release's commit (commit true), else the default branch. */
  ref: string;
  commit: boolean;
  /** Appended with the line number: "#L" or "#lines-". */
  lineAnchor: string;
  /** Frame filename or absPath -> file URL. */
  files: Record<string, string>;
};

/** Commits of the event's release that touched files of its in-app frames (suspect), else the release's first commits. */
export type SuspectCommits = {
  release: string;
  suspect: boolean;
  /** Commits of the release. */
  total: number;
  commits: { id: string; repository: string; message: string; author: string; timestamp: string | null; files: string[] }[];
};

/** GET/PUT /filters (Project route): a project's inbound filters; matching events are dropped before storage. */
export type InboundFilters = {
  localhost: boolean;
  browserExtensions: boolean;
  legacyBrowsers: boolean;
  webCrawlers: boolean;
  /** Globs (* = any text), case-insensitive, against the message and "Type: value" of each exception. */
  errorMessages: string[];
  /** Globs against the event's release. */
  releases: string[];
};

/** GET/PUT /redaction (Project route): privacy rules at ingest; storeIp = the instance setting PULSEWARD_ERRORS_STORE_IP. */
export type Redaction = RedactionRules & { storeIp: boolean };

/** GET/PUT /auto-resolve (Project route): days without an event after which an unresolved issue is resolved, 0 = off. */
export type AutoResolve = { days: number };

/** GET/PUT /grouping (Project route): the first matching rule sets an event's fingerprint; parts are text or {{ default|message|type|transaction }}. */
export type GroupingRule = { attribute: "message" | "type" | "transaction"; pattern: string; fingerprint: string[] };

export type FilterName = "localhost" | "browser_extensions" | "legacy_browsers" | "web_crawlers" | "error_messages" | "releases";

/** GET/PUT /crons (Project route): whether Sentry Crons check-ins with monitor_config may create missing Uptime heartbeat monitors (default off). */
export type CronSettings = { createMonitors: boolean };

/** Dropped events per filter and UTC day, last 30 days. */
export type FilterStats = { filters: InboundFilters; stats: { day: string; filter: FilterName; count: number }[] };

/**
 * Sentry's status qualifiers, at most one. Sent with PATCH: resolved with inNextRelease or
 * inRelease (a version or "latest"); ignored with ignoreCount, ignoreUserCount, ignoreDuration
 * (minutes), ignoreUntil or ignoreUntilEscalating.
 */
export type StatusDetails = {
  inNextRelease?: boolean;
  inRelease?: string;
  ignoreCount?: number;
  ignoreUserCount?: number;
  ignoreDuration?: number;
  ignoreUntil?: string;
  ignoreUntilEscalating?: boolean;
};

/** A status change: by a user (resolved, ignored, unresolved) or automatic (regression, unignored). */
export type Activity = {
  kind: "resolved" | "ignored" | "unresolved" | "regression" | "unignored" | "link_added" | "link_removed";
  /** null for automatic entries and deleted users. */
  user: Person | null;
  /** resolved/ignored: their StatusDetails, inactiveDays when resolved automatically; regression: {release}; unignored: {reason}; link_added/link_removed: {url, title}. */
  data: StatusDetails & { inactiveDays?: number; release?: string; reason?: "until" | "events" | "users" | "escalating"; url?: string; title?: string };
  createdAt: string;
};

/** A user as the Errors API shows them (assignee, comment author). `former`: can no longer see the project; name withheld. */
/** GET /issues/{issue}/comments. `author` is null when the user was deleted. */
export type { Comment } from "@/kernel/comments";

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
  /** Status changes, newest first, at most 50. */
  activity: Activity[];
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

/** firstSeen: the first event or session, or the creation by sentry-cli; dateReleased: set by `releases finalize`; sessions: reported by the SDK, crashed = ended by a crash or unhandled error. */
export type Release = { project: string; version: string; firstSeen: string; lastSeen: string; eventCount: number; newIssues: number; dateReleased: string | null; sessions: number; crashedSessions: number };

export type Deploy = { id: string; project: string; environment: string; name?: string; url?: string; dateStarted: string | null; dateFinished: string };
export type Commit = { project: string; id: string; repository: string; message: string; author: string; timestamp: string | null };

/** GET /releases/{version}: the version in every project in view, its deploys (newest first) and commits (as sent). */
export type ReleaseDetail = {
  releases: Release[];
  environments: { name: string; eventCount: number; lastSeen: string }[];
  daily: Bucket[];
  deploys: Deploy[];
  commits: Commit[];
};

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
  /** What ingestion could not do, e.g. minified JavaScript frames without a matching source map. */
  processingNotes?: string[];
};

type Client = {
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

/** GET /issues/{issue}/events/{id}: position 1 = the latest; eventCount = the stored events (sampled ones are not); env applies to both. */
export type EventDetail = {
  event: ErrorEvent;
  prevEventId: string | null;
  nextEventId: string | null;
  position: number;
  eventCount: number;
  /** null without a repository setting of the project. */
  sourceLinks?: SourceLinks | null;
  /** null when the event has no release or the release no commits (sentry-cli set-commits). */
  suspectCommits?: SuspectCommits | null;
};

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
  /** The feedback widget's screenshot, at `GET /feedback/{id}/screenshot`. */
  hasScreenshot: boolean;
};
