// SPDX-License-Identifier: AGPL-3.0-only

import { type ReactNode } from "react";
import { Link } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { orgPath, projectPath, withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { EntityLink, textLink } from "@/kernel/entity-link";
import { timeFmt, capitalize, fmt, fmtDateTime } from "@/kernel/format";
export { fmt, capitalize, personName } from "@/kernel/format";
export { useParam } from "@/kernel/url-state";
import { TimeRangePicker, useTimeRange } from "@/kernel/time-range";
import { Copyable } from "@/kernel/copy";
import { Alert } from "@a31labs/rax/alert";
import type { Finding, FindingDetail, FindingResponse, FindingStatus, RuleAction, SdkStatus, Severity } from "./types";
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
  const { org, project, environment, can, canIn, canOrg, projects } = useTenant();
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
    /** Whether the user may act org-wide with `permission` (org-wide actions). */
    canAll: canOrg,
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

const statusTone = { open: "danger", auto_handled: "ok", acknowledged: "warn", resolved: "ok", false_positive: "idle", dismissed: "idle" } as const;
export const STATUS_LABEL: Record<FindingStatus, string> = { open: "Open", auto_handled: "Auto-handled", acknowledged: "Acknowledged", resolved: "Resolved", false_positive: "False positive", dismissed: "Dismissed" };

export function StatusBadge({ status }: { status: FindingStatus }) {
  return <Badge tone={statusTone[status]}>{STATUS_LABEL[status]}</Badge>;
}

export const RESPONSE_LABEL: Record<FindingResponse, string> = { blocked: "Blocked", app_blocked: "Blocked in app", would_block: "Would block", none: "Detected only" };
const responseTone: Record<FindingResponse, "ok" | "warn" | "idle"> = { blocked: "ok", app_blocked: "ok", would_block: "warn", none: "idle" };

/** What was done about a finding, next to its status (blocked by Pulseward, by the app's SDK, would have been, nothing). */
export function ResponseBadge({ response }: { response: FindingResponse }) {
  return <Badge tone={responseTone[response]}>{RESPONSE_LABEL[response]}</Badge>;
}

/**
 * One line on what was done about a finding: the block that covers it (its own, automatic or from the
 * dashboard, or an earlier one on the same subject) with the requests refused since, the app's local
 * block, or why nothing was blocked.
 */
export function responseText(f: Finding, d: Pick<FindingDetail, "actions" | "appRefused">): string {
  const refused = (n: number | null | undefined) => (n == null ? "" : n > 0 ? ` ${fmt(n)} ${n === 1 ? "request" : "requests"} refused since.` : " No refused requests reported yet (needs SDK 0.6.0).");
  const subject = f.subjectKind === "ip" ? "IP" : "account";
  switch (f.response) {
    case "blocked": {
      const blocks = d.actions.filter((a) => a.type === "block");
      const b = blocks.find((a) => a.id === f.details.blockedBy) ?? blocks[0];
      if (!b) return `Blocked.`;
      const state = b.active ? "in force" : b.revokedAt ? "revoked" : "expired";
      const how = b.id === f.details.blockedBy ? `Already blocked by an earlier action (${state})` : `${b.automatic ? "Blocked automatically" : b.byAgent ? "Blocked by an agent" : "Blocked from the dashboard"} (${state})`;
      const counted = blocks.filter((a) => a.refused !== undefined);
      return `${how}.${refused(counted.length ? counted.reduce((n, a) => n + (a.refused ?? 0), 0) : undefined)}`;
    }
    case "app_blocked":
      return `The app's SDK blocked the ${subject} locally (rule ${f.details.appBlocked}).${refused(d.appRefused)}`;
    case "would_block":
      return "Not blocked: the rule was on Monitor when it raised this finding.";
    default:
      return "Nothing was blocked: the rule does not block, or its action was not Block.";
  }
}

const outcomeTone: Record<string, "ok" | "danger" | "warn" | "idle" | "neutral"> = { succeeded: "ok", failed: "danger", denied: "warn", blocked: "danger", detected: "warn" };

export function OutcomeBadge({ outcome }: { outcome: string }) {
  if (!outcome) return null;
  return <Badge tone={outcomeTone[outcome] ?? "neutral"}>{capitalize(outcome)}</Badge>;
}

/** Shortens a hash for display: the first 10 characters. */
export const short = (s: string) => (/^[0-9a-f]{32,}$/.test(s) ? `${s.slice(0, 10)}…` : s);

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

/** A count with its plural noun, as the API's `unit` gives it: "1 SDK detection", "3 countries". */
export const count = (n: number, plural: string) => `${fmt(n)} ${n === 1 ? plural.replace(/ies$/, "y").replace(/s$/, "") : plural}`;

export const describeAction = (a: { type: string; kind: string }) =>
  ({ block: "Block", allow: "Allow", step_up: "Require new sign-in of", lock_suggested: "Lock suggested", clear: "Lift local blocks of" })[a.type] + " " + ({ cidr: "range", ip: "IP" }[a.kind] ?? a.kind);

/** What a rule or list action does, one line each. */
export const ACTION_TEXT = {
  off: "Not evaluated.",
  monitor: "Reported as would block, never blocks.",
  block: "Refused in the app; findings block the IP or account automatically.",
} as const;

const ACTIONS = ["off", "monitor", "block"] as const;

/** Off | Monitor | Block of one rule or list (`off={false}`: Monitor | Block only; `block={false}`: Off | Monitor only). */
export function ActionControl({ label, value, onChange, disabled, off = true, block = true }: { label: string; value: RuleAction; onChange: (a: RuleAction) => void; disabled?: boolean; off?: boolean; block?: boolean }) {
  return (
    <SegmentedControl
      label={label}
      // rax's surface-3 is hard to see on phones, and its hover (which sticks after a tap) covers it.
      className="[&_[data-pressed]]:bg-accent [&_[data-pressed]]:text-accent-ink"
      value={value}
      onValueChange={onChange}
      disabled={disabled}
      items={ACTIONS.filter((a) => (off || a !== "off") && (block || a !== "block")).map((a) => ({ value: a, label: capitalize(a), title: ACTION_TEXT[a] }))}
    />
  );
}

/** A category's action from the block and monitor lists of a policy (block wins). */
export const categoryAction = (c: string, block: string[], monitor: string[]): RuleAction => (block.includes(c) ? "block" : monitor.includes(c) ? "monitor" : "off");

/** The block and monitor lists with category `c` set to action `a`. */
export function withCategoryAction(c: string, a: RuleAction, block: string[], monitor: string[]): [string[], string[]] {
  const rest = (l: string[]) => l.filter((x) => x !== c);
  return [a === "block" ? [...rest(block), c] : rest(block), a === "monitor" ? [...rest(monitor), c] : rest(monitor)];
}

/**
 * Whether settings block: `enforce` of `of` projects have a rule or list on Block (the others only
 * monitor; manual blocks apply everywhere). With `action`: one rule's action instead. Links to the Policy.
 */
export function ModeNote({ s, enforce, of, project, action }: { s: Sec; enforce: number; of: number; project?: string; action?: RuleAction }) {
  const [tone, label, text]: ["warn" | "ok" | "info" | "idle", string, string] = action
    ? [action === "block" ? "ok" : action === "monitor" ? "warn" : "idle", capitalize(action), ACTION_TEXT[action]]
    : enforce === 0
      ? ["warn", "Monitor", "No setting is on Block: detected, not blocked; manual blocks still apply."]
      : enforce >= of
        ? ["ok", "Blocking", "Settings on Block refuse requests in real time; the others only report."]
        : ["info", "Mixed", `${enforce} of ${of} projects have settings on Block; the others only report. Manual blocks apply everywhere.`];
  return (
    <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
      <Badge tone={tone}>{label}</Badge>
      <span>{text}</span>
      <FilterLink to={s.href("/policies", project ? { project } : {})}>Policy</FilterLink>
    </span>
  );
}

/** Splits a search box value into an IP (address, IPv6 or IP hash) or an account filter. */
export function subjectQuery(v: string): { ip: string | null; account: string | null } {
  const q = v.trim();
  // A dotted quad, hex with colons (IPv6) or 32 hex (IP hash): a numeric user ID stays an account.
  const ip = /^\d{1,3}(\.\d{1,3}){3}$|^[0-9a-f.]*:[0-9a-f:.]*$|^[0-9a-f]{32}$/i.test(q);
  return { ip: ip && q ? q : null, account: !ip && q ? q : null };
}

/**
 * What a block or allow of `ip` covers: an IPv6 address its /64 (the platform and the SDKs track IPv6
 * by /64, and a host can move freely inside it), IPv4 and IPv4-mapped addresses the address alone.
 */
export function ipTarget(ip: string): { kind: "ip" | "cidr"; value: string } {
  if (!ip.includes(":")) return { kind: "ip", value: ip };
  // The URL parser validates and compresses IPv6, and writes an embedded IPv4 in hex.
  const canonical = (a: string) => new URL(`http://[${a}]`).hostname.slice(1, -1);
  let addr: string;
  try {
    addr = canonical(ip.split("%")[0]!); // without a zone
  } catch {
    return { kind: "ip", value: ip };
  }
  const [head = [], tail = []] = addr.split("::").map((p) => p.split(":").filter(Boolean));
  const groups = [...head, ...Array<string>(8 - head.length - tail.length).fill("0"), ...tail];
  if (addr.startsWith("::ffff:") && tail.length === 3) {
    const [hi, lo] = tail.slice(1).map((g) => parseInt(g, 16)) as [number, number];
    return { kind: "ip", value: [hi >> 8, hi & 255, lo >> 8, lo & 255].join(".") };
  }
  return { kind: "cidr", value: `${canonical(`${groups.slice(0, 4).join(":")}::`)}/64` };
}

/** The event types failed sign-ins count (the server's failedAuthSQL): with outcome=failed exactly those events. */
export const FAILED_AUTH_TYPES = "auth.*,api.key.invalid";

/** A country code for display: Cloudflare's T1 is Tor, not a country. */
export const countryName = (c: string) => (c === "T1" ? "Tor (T1)" : c);

export const SDK_RELEASES = "https://www.npmjs.com/package/@pulseward/security?activeTab=versions";

/** "SDK 0.3.1 in use, 0.4.0 available: update to get ..." for an outdated project, or how far a detected update is. */
export function sdkUpdateText(sdk: SdkStatus) {
  if (sdk.clearsAt) return `SDK ${sdk.current} detected, ${sdk.running} no longer reports. This notice clears on ${fmtDateTime(sdk.clearsAt)} if no instance reports an older version until then.`;
  if (sdk.current) return `SDK ${sdk.current} detected, but ${sdk.running} reported in the last few minutes too. The update is done once every instance runs the new version.`;
  const missing = sdk.missing.length ? `: update to get ${sdk.missing.join(", ")}` : "";
  return `SDK ${sdk.running} in use, ${sdk.latest} available${missing}.`;
}

export function SdkNotice({ sdk, project }: { sdk: SdkStatus | null | undefined; project?: string }) {
  if (!sdk?.outdated) return null;
  return (
    <Alert tone={sdk.clearsAt ? "info" : "warn"} title={`Security SDK update${sdk.current ? " in progress" : ""}${project ? ` for ${project}` : ""}`}>
      {sdkUpdateText(sdk)}{" "}
      <a href={SDK_RELEASES} target="_blank" rel="noreferrer" className={textLink}>
        @pulseward/security releases
      </a>
    </Alert>
  );
}
