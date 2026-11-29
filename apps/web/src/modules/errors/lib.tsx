// SPDX-License-Identifier: AGPL-3.0-only

import { Link } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { ApiError, orgPath, projectPath, withQuery } from "@/kernel/api";
import { TimeBars } from "@/kernel/time-bars";
import { useTenant } from "@/kernel/context";
import { EntityLink, textLink } from "@/kernel/entity-link";
import { capitalize, fmt } from "@/kernel/format";
export { capitalize, fmt } from "@/kernel/format";
/** A person's display name; people who lost access show as "Former member". */
export { personName } from "@/kernel/format";
import { useDebouncedParam } from "@/kernel/url-state";
export { useParam } from "@/kernel/url-state";
import { Copyable } from "@/kernel/copy";
import type { Bucket, IssueStatus, Level } from "./types";
export { useApi, useCursorList, LoadMore, LoadError } from "@/kernel/data";
/** The list search box in `?q=`. */
export const useUrlSearch = () => useDebouncedParam("q");

/**
 * Paths and links of the Errors module. Its views are org-wide: `project` is the project filter
 * (null = all projects the user may see). `api` builds org-wide API paths and `href` dashboard
 * links; both carry the filter (`project`) and the environment (`env`). Issues are addressed by
 * short ID (WEB-42), which names the project: `issueApi` therefore sends no filter.
 */
export function useErrors() {
  const { org, project, environment, can, canIn } = useTenant();
  const build = (path: string, params: Record<string, string | null | undefined> = {}, filter = true) =>
    withQuery(path, { project: filter && project?.slug, env: environment, ...params });
  const apiBase = `${orgPath(org.slug)}/errors`;
  return {
    org,
    project,
    environment,
    can,
    canIn,
    /** What the view covers, for texts: the project's name or the organization's. */
    scopeName: project?.name ?? `${org.name} (all projects)`,
    /** Project routes (alerts, source maps, keys): only on pages that require a project (nav `project`). */
    projectApi: project ? `${projectPath(org.slug, project.slug)}/errors` : "",
    api: (path: string, params?: Record<string, string | null | undefined>) => build(`${apiBase}${path}`, params),
    /** API path of an issue (short ID) and its sub-resources, e.g. issueApi("WEB-1", "/events"). */
    issueApi: (id: string, path = "", params?: Record<string, string | null | undefined>) =>
      build(`${apiBase}/issues/${encodeURIComponent(id)}${path}`, params, false),
    /** Dashboard link inside the module ("" = module home). */
    href: (path: string, params?: Record<string, string | null | undefined>) => build(`/${org.slug}/errors${path}`, params),
    /** Dashboard link to the project settings, e.g. "/settings/keys" (needs a project). */
    projectHref: (path: string) => (project ? `/${org.slug}/${project.slug}${path}` : `/${org.slug}`),
  };
}

/** useErrors on per-project pages (nav `project`): the shell asks for a project before rendering them. */
export function useProjectErrors() {
  const e = useErrors();
  if (!e.project) throw new Error("errors page without a project filter");
  return { ...e, project: e.project };
}

export { shortId } from "./ai";

// rax DESIGN.md, Badge: log levels map onto status tones, so every level carries a glyph
const levelTone: Record<Level, "danger" | "warn" | "info" | "idle"> = {
  fatal: "danger",
  error: "danger",
  warning: "warn",
  info: "info",
  debug: "idle",
};
export const LEVELS: Level[] = ["fatal", "error", "warning", "info", "debug"];

export function LevelBadge({ level }: { level: Level }) {
  return <Badge tone={levelTone[level] ?? "neutral"}>{capitalize(level)}</Badge>;
}

const statusTone: Record<IssueStatus, "danger" | "ok" | "idle"> = { unresolved: "danger", resolved: "ok", ignored: "idle" };
export function StatusBadge({ status }: { status: IssueStatus }) {
  return <Badge tone={statusTone[status]}>{capitalize(status)}</Badge>;
}

/** rax button look for router links (navigation must stay a link). */

/** Inline text link (underlined: colour alone does not mark a link). */
export { textLink } from "@/kernel/entity-link";

/** A release version linking to its page (in `project`, else the current filter), with copy. */
export function ReleaseLink({ e, version, project }: { e: ReturnType<typeof useErrors>; version: string; project?: string }) {
  return (
    <Copyable
      value={version}
      what="release"
      mono
      display={
        <Link to={e.href(`/releases/${encodeURIComponent(version)}`, { project })} className={`break-all ${textLink}`} title="Release page">
          {version}
        </Link>
      }
    />
  );
}

/** An end user (id or email) linking to the user page, with copy. Sentry's `ip:`/`username:` labels are not users. */
export function UserLink({ org, user, className = "" }: { org: string; user: string; className?: string }) {
  return <EntityLink org={org} kind="user" value={user} className={`block truncate ${className}`} />;
}

export const isIp = (s: string) => /^[0-9a-f.:]{2,45}$/i.test(s) && (/^\d+\.\d+\.\d+\.\d+$/.test(s) || s.includes(":"));

/** An IP address linking to the IP page, with copy. */
export function IpLink({ org, ip }: { org: string; ip: string }) {
  return <EntityLink org={org} kind="ip" value={ip} />;
}

/** Event counts per hour or day as bars, with a text summary. */
export function EventsChart({ buckets, unit, label }: { buckets: Bucket[] | undefined; unit: "hour" | "day"; label: string }) {
  const total = (buckets ?? []).reduce((s, b) => s + b.count, 0);
  const peak = (buckets ?? []).reduce((m, b) => Math.max(m, b.count), 0);
  const summary = `${fmt(total)} events, peak ${fmt(peak)} per ${unit}`;
  return (
    <TimeBars rows={buckets} series={[{ key: "count", label: "Events", color: "primary" }]} interval={unit === "hour" ? 3600 : 86400} label={`${label}: ${summary}`} caption={summary} />
  );
}

/** One issue search term (server search.go): `key:value`, quoted when the value has spaces or quotes. */
export const searchTerm = (key: string, value: string) => `${key}:${/[\s"]/.test(value) ? `"${value.replaceAll('"', "")}"` : value}`;

/** The message of a failed request, preferring the server's per-field message for `field`. */
export const errorText = (err: Error | undefined, field: string) => (err instanceof ApiError && err.fields[field]) || err?.message;
