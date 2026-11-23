import { useEffect, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ChartContainer, ChartTooltip, ChartTooltipContent, chartVar } from "@a31labs/rax/chart";
import { useMode } from "@a31labs/rax/theme-toggle";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { api, ApiError, orgPath, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { Copyable } from "@/kernel/copy";
import { entityHref } from "@/kernel/module";
import type { Bucket, IssueStatus, Level } from "./types";

/**
 * Paths and links of the Errors module. Its views are org-wide: `project` is the project filter
 * (null = all projects the user may see). `api` builds org-wide API paths and `href` dashboard
 * links; both carry the filter (`project`) and the environment (`env`). Issues are addressed by
 * short ID (WEB-42), which names the project: `issueApi` therefore sends no filter.
 */
export function useErrors() {
  const { org, project, environment, can, canIn } = useTenant();
  const withQuery = (path: string, params: Record<string, string | null | undefined> = {}, filter = true) => {
    const q = new URLSearchParams();
    if (filter && project) q.set("project", project.slug);
    if (environment) q.set("env", environment);
    for (const [k, v] of Object.entries(params)) if (v) q.set(k, v);
    const s = q.toString();
    return s ? `${path}?${s}` : path;
  };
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
    api: (path: string, params?: Record<string, string | null | undefined>) => withQuery(`${apiBase}${path}`, params),
    /** API path of an issue (short ID) and its sub-resources, e.g. issueApi("WEB-1", "/events"). */
    issueApi: (id: string, path = "", params?: Record<string, string | null | undefined>) =>
      withQuery(`${apiBase}/issues/${encodeURIComponent(id)}${path}`, params, false),
    /** Dashboard link inside the module ("" = module home). */
    href: (path: string, params?: Record<string, string | null | undefined>) => withQuery(`/${org.slug}/errors${path}`, params),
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

// ponytail: copy of core/settings useApi (modules must not import core); proposed as a kernel hook.
/** GET path (null = skip). Keeps the last data while reloading. */
export function useApi<T>(path: string | null) {
  const [state, setState] = useState<{ key: string; data?: T; error?: Error }>();
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!path) return;
    const ac = new AbortController();
    const key = path;
    api<T>(path, { signal: ac.signal }).then(
      (data) => setState({ key, data }),
      (error: Error) => {
        if (!ac.signal.aborted) setState({ key, error });
      },
    );
    return () => ac.abort();
  }, [path, n]);
  const current = state?.key === path ? state : undefined;
  return {
    data: current?.data,
    error: current?.error,
    state: (current?.error ? "error" : current?.data ? "ready" : "loading") as "ready" | "loading" | "error",
    reload: () => setN((x) => x + 1),
  };
}

/**
 * A search box kept in the `q` query parameter: returns the box text, its setter and the applied
 * query. The URL follows the box after a 300ms pause (replacing the history entry).
 */
export function useUrlSearch() {
  const [params, setParams] = useSearchParams();
  const q = params.get("q") ?? "";
  const [query, setQuery] = useState(q);
  const [lastQ, setLastQ] = useState(q);
  if (q !== lastQ) {
    // The URL changed from outside (back button, link): follow it.
    setLastQ(q);
    if (q !== query.trim()) setQuery(q);
  }
  useEffect(() => {
    const v = query.trim();
    if (v === q) return;
    const t = setTimeout(
      () =>
        setParams(
          (p) => {
            if (v) p.set("q", v);
            else p.delete("q");
            return p;
          },
          { replace: true },
        ),
      300,
    );
    return () => clearTimeout(t);
  }, [query, q, setParams]);
  return [query, setQuery, q] as const;
}

/** A keyset-paginated list (`{<key>: T[], nextCursor}`) with "Load more"; pages reset when `path` changes. */
export function useCursorList<T>(path: string, key: string) {
  type Page = { nextCursor: string | null } & Record<string, unknown>;
  const first = useApi<Page>(path);
  const [more, setMore] = useState<{ for: string; rows: T[]; next: string | null } | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string>();
  const extra = more?.for === path ? more : null; // pages loaded for older filters are dropped
  const rows = [...((first.data?.[key] as T[] | undefined) ?? []), ...(extra?.rows ?? [])];
  const next = extra ? extra.next : (first.data?.nextCursor ?? null);
  const loadMore = async () => {
    if (!next) return;
    setLoading(true);
    setError(undefined);
    try {
      const page = await api<Page>(`${path}${path.includes("?") ? "&" : "?"}cursor=${encodeURIComponent(next)}`);
      setMore({ for: path, rows: [...(extra?.rows ?? []), ...((page[key] as T[]) ?? [])], next: page.nextCursor });
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  };
  return { ...first, rows, next, loadMore, loadingMore: loading, moreError: error };
}

/** "Load more" below a cursor list, with its error. `serverSort`: the table sorts on the server, so no hint that sorting covers only the loaded rows. */
export function LoadMore({ list, serverSort }: { list: { next: string | null; loadMore: () => Promise<void>; loadingMore: boolean; moreError?: string }; serverSort?: boolean }) {
  return (
    <>
      {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
      {list.next && (
        <div className="flex flex-wrap items-center gap-3">
          <Button onClick={() => void list.loadMore()} loading={list.loadingMore}>
            Load more
          </Button>
          {!serverSort && <span className="text-sm text-ink-2">Column sorting applies to the loaded rows.</span>}
        </div>
      )}
    </>
  );
}

// rax DESIGN.md, Badge: log levels map onto status tones, so every level carries a glyph
const levelTone: Record<Level, "danger" | "warn" | "info" | "idle"> = {
  fatal: "danger",
  error: "danger",
  warning: "warn",
  info: "info",
  debug: "idle",
};
export const LEVELS: Level[] = ["fatal", "error", "warning", "info", "debug"];
export const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

export function LevelBadge({ level }: { level: Level }) {
  return <Badge tone={levelTone[level] ?? "neutral"}>{capitalize(level)}</Badge>;
}

const statusTone: Record<IssueStatus, "danger" | "ok" | "idle"> = { unresolved: "danger", resolved: "ok", ignored: "idle" };
export function StatusBadge({ status }: { status: IssueStatus }) {
  return <Badge tone={statusTone[status]}>{capitalize(status)}</Badge>;
}

/** rax button look for router links (navigation must stay a link). */

/** Inline text link (underlined: colour alone does not mark a link). */
export const textLink = "text-accent-text underline underline-offset-2";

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
  return (
    <Copyable
      value={user}
      what="user"
      display={
        <Link to={entityHref(org, "user", user)} className={`block truncate ${textLink} ${className}`} title={`User ${user}`}>
          {user}
        </Link>
      }
    />
  );
}

export const isIp = (s: string) => /^[0-9a-f.:]{2,45}$/i.test(s) && (/^\d+\.\d+\.\d+\.\d+$/.test(s) || s.includes(":"));

/** An IP address linking to the IP page, with copy. */
export function IpLink({ org, ip }: { org: string; ip: string }) {
  return <Copyable value={ip} what="IP address" mono display={<Link to={entityHref(org, "ip", ip)} className={textLink} title={`IP ${ip}`}>{ip}</Link>} />;
}

export const fmt = (n: number) => n.toLocaleString();

// ponytail: rax Chart needs recharts (not installed, new dependency); a stretched Sparkline with
// axis labels does the job until recharts is agreed.
/** Event counts over time: a full-width line with start/end labels and a text summary. */
export function EventsChart({ buckets, unit, label }: { buckets: Bucket[] | undefined; unit: "hour" | "day"; label: string }) {
  // The pale yellow accent is under 3:1 on a light surface: light mode uses chart slot 1 (rax DESIGN.md, Chart).
  const { resolved } = useMode();
  if (!buckets) return <Skeleton width="100%" className="h-[180px]" />;
  const total = buckets.reduce((s, b) => s + b.count, 0);
  const peak = buckets.reduce((m, b) => Math.max(m, b.count), 0);
  const tick = (t: string) =>
    new Date(t).toLocaleString(undefined, unit === "hour" ? { hour: "numeric", minute: "2-digit" } : { month: "short", day: "numeric" });
  return (
    <figure className="m-0 flex flex-col gap-2">
      <ChartContainer
        config={{ count: { label: "Events", color: resolved === "light" ? 1 : "accent" } }}
        height={180}
        label={`${label}: ${fmt(total)} events, peak ${fmt(peak)} per ${unit}`}
      >
        <BarChart data={buckets} margin={{ top: 4, right: 4, bottom: 0, left: -16 }}>
          <CartesianGrid vertical={false} />
          <XAxis dataKey="t" tickFormatter={tick} tickLine={false} axisLine={false} minTickGap={24} />
          <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={48} />
          <ChartTooltip cursor={false} content={<ChartTooltipContent />} labelFormatter={(t) => tick(String(t))} />
          <Bar dataKey="count" fill={chartVar("count")} radius={[3, 3, 0, 0]} maxBarSize={28} />
        </BarChart>
      </ChartContainer>
      <figcaption className="text-sm text-ink-2">
        {fmt(total)} events, peak {fmt(peak)} per {unit}
      </figcaption>
    </figure>
  );
}

/** One issue search term (server search.go): `key:value`, quoted when the value has spaces or quotes. */
export const searchTerm = (key: string, value: string) => `${key}:${/[\s"]/.test(value) ? `"${value.replaceAll('"', "")}"` : value}`;

/** The message of a failed request, preferring the server's per-field message for `field`. */
export const errorText = (err: Error | undefined, field: string) => (err instanceof ApiError && err.fields[field]) || err?.message;
