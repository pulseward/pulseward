import { type ReactNode } from "react";
import { Link } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { orgPath, projectPath, withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { EntityLink, textLink } from "@/kernel/entity-link";
import { timeFmt, capitalize } from "@/kernel/format";
export { fmt, capitalize, personName } from "@/kernel/format";
export { useParam } from "@/kernel/url-state";
import { TimeRangePicker, useTimeRange } from "@/kernel/time-range";
import { Copyable } from "@/kernel/copy";
import type { FindingStatus, Severity } from "./types";
export { useApi, useCursorList, LoadMore, LoadError } from "@/kernel/data";

// Time range presets of Security (kernel/time-range keeps the range in the URL).
const RANGES = [
  { value: "1h", label: "Last hour", ms: 3600e3 },
  { value: "24h", label: "Last 24 hours", ms: 86400e3 },
  { value: "7d", label: "Last 7 days", ms: 7 * 86400e3 },
  { value: "30d", label: "Last 30 days", ms: 30 * 86400e3 },
] as const;

/**
 * Paths and links of Security. Product views are org-wide: `api` calls /orgs/{org}/security/...
 * with the selected project as filter; `projectApi` the per-project routes (actions, policy, alerts).
 */
export function useSecurity() {
  const { org, project, environment, can, canIn, projects } = useTenant();
  const range = useTimeRange(RANGES, "24h");
  const query = (p: Record<string, string | null | undefined>, filter = true) => withQuery("", { project: filter && project?.slug, env: environment, ...p });
  return {
    org,
    project,
    environment,
    can,
    canIn,
    /** Of `among` (default: the filter, else every project), those where the user holds `permission`. */
    projectsWith: (permission: string, among?: string[]) => (among ?? (project ? [project.slug] : projects.map((p) => p.slug))).filter((p) => canIn(p, permission)),
    // ponytail: held in every project stands in for held org-wide (what org-wide actions need); grants on
    // each single project pass here too, and the server then answers 404.
    /** Whether the user may act org-wide with `permission` (org-wide actions). */
    canAll: (permission: string) => projects.length > 0 && projects.every((p) => canIn(p.slug, permission)),
    /** What the view covers, for texts. */
    scopeName: project?.name ?? `${org.name} (all projects)`,
    range,
    /** Org-wide API path with the project filter and environment. */
    api: (path: string, p: Record<string, string | null | undefined> = {}) => `${orgPath(org.slug)}/security${path}${query(p)}`,
    /** Org-wide API path of an entity addressed by ID (a finding): no project filter. */
    entityApi: (path: string) => `${orgPath(org.slug)}/security${path}`,
    /** Per-project API path (configuration and actions). */
    projectApi: (slug: string, path: string) => `${projectPath(org.slug, slug)}/security${path}`,
    /** Dashboard link inside the module ("" = home), keeping project and env. */
    href: (path: string, p: Record<string, string | null | undefined> = {}) => `/${org.slug}/security${path}${query(p)}`,
    /** Project settings link (keys), needs a project. */
    settingsHref: (slug: string, path: string) => `/${org.slug}/${slug}${path}`,
  };
}

export type Sec = ReturnType<typeof useSecurity>;

export function RangePicker({ s }: { s: Sec }) {
  return <TimeRangePicker range={s.range} />;
}

export const fmtTime = (t: string | null | undefined) => (t ? timeFmt.format(new Date(t)) : "–");

export function fmtSeconds(s: number) {
  if (s % 86400 === 0) return `${s / 86400} d`;
  if (s % 3600 === 0) return `${s / 3600} h`;
  if (s % 60 === 0) return `${s / 60} min`;
  return `${s} s`;
}

// rax DESIGN.md, Badge: severity scales map onto status tones (with glyphs), never neutral; info is the lowest.
const severityTone = { info: "idle", low: "info", medium: "warn", high: "danger", critical: "danger" } as const;

/** Sort key of a severity: critical highest. */
export const severityRank = (s: Severity) => ["info", "low", "medium", "high", "critical"].indexOf(s);

export function SeverityBadge({ severity }: { severity: Severity }) {
  return <Badge tone={severityTone[severity] ?? "idle"}>{capitalize(severity)}</Badge>;
}

const statusTone = { open: "danger", acknowledged: "warn", resolved: "ok", false_positive: "idle", dismissed: "idle" } as const;
export const STATUS_LABEL: Record<FindingStatus, string> = { open: "Open", acknowledged: "Acknowledged", resolved: "Resolved", false_positive: "False positive", dismissed: "Dismissed" };

export function StatusBadge({ status }: { status: FindingStatus }) {
  return <Badge tone={statusTone[status]}>{STATUS_LABEL[status]}</Badge>;
}

const outcomeTone: Record<string, "ok" | "danger" | "warn" | "idle" | "neutral"> = { succeeded: "ok", failed: "danger", denied: "warn", blocked: "danger", detected: "warn" };

export function OutcomeBadge({ outcome }: { outcome: string }) {
  if (!outcome) return null;
  return <Badge tone={outcomeTone[outcome] ?? "neutral"}>{capitalize(outcome)}</Badge>;
}

/** Shortens a hash for display: the first 10 characters. */
const short = (s: string) => (/^[0-9a-f]{32,}$/.test(s) ? `${s.slice(0, 10)}…` : s);

/** An IP linking to the IP page (all products), or its hash (address not stored) to the Security profile, with copy. */
export function IpLink({ s, ip, hash }: { s: Sec; ip: string; hash: string }) {
  if (ip) return <EntityLink org={s.org.slug} kind="ip" value={ip} project={s.project?.slug} />;
  if (!hash) return <span className="text-ink-2">–</span>;
  return (
    <Copyable
      value={hash}
      what="IP hash"
      mono
      display={
        <Link to={s.href(`/ips/${encodeURIComponent(hash)}`)} className={textLink} title="IP hash (the address is not stored)">
          {short(hash)}
        </Link>
      }
    />
  );
}

const isHash = (s: string) => /^[0-9a-f]{64}$/.test(s);

/** An account linking to the user page (a user ID) or the Security profile (an email hash), with copy. */
export function AccountLink({ s, account }: { s: Sec; account: string }) {
  if (!account) return <span className="text-ink-2">–</span>;
  if (!isHash(account)) return <EntityLink org={s.org.slug} kind="user" value={account} project={s.project?.slug} display={short(account)} />;
  return (
    <Copyable
      value={account}
      what="account"
      mono
      display={
        <Link to={s.href(`/accounts/${encodeURIComponent(account)}`)} className={textLink} title="Email hash">
          {short(account)}
        </Link>
      }
    />
  );
}


/** A value that opens a filtered list. */
export function FilterLink({ to, children }: { to: string; children: ReactNode }) {
  return (
    <Link to={to} className="text-accent-text hover:underline">
      {children}
    </Link>
  );
}

export const describeAction = (a: { type: string; kind: string }) =>
  ({ block: "Block", allow: "Allow", step_up: "Require new sign-in of", lock_suggested: "Lock suggested", clear: "Lift local blocks of" })[a.type] + " " + (a.kind === "cidr" ? "range" : a.kind);

/** A country code for display: Cloudflare's T1 is Tor, not a country. */
export const countryName = (c: string) => (c === "T1" ? "Tor (T1)" : c);
