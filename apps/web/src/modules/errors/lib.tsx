import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Sparkline } from "@a31labs/rax/sparkline";
import { api, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import type { Bucket, IssueStatus, Level } from "./types";

/**
 * Paths and links of the current project's Errors module. `api` builds API paths, `href` dashboard
 * links; both carry the selected environment (`env`).
 */
export function useErrors() {
  const { org, project, environment, can } = useTenant();
  if (!project) throw new Error("errors pages outside a project route");
  const withQuery = (path: string, params: Record<string, string | null | undefined> = {}) => {
    const q = new URLSearchParams();
    if (environment) q.set("env", environment);
    for (const [k, v] of Object.entries(params)) if (v) q.set(k, v);
    const s = q.toString();
    return s ? `${path}?${s}` : path;
  };
  const apiBase = `${projectPath(org.slug, project.slug)}/errors`;
  const linkBase = `/${org.slug}/${project.slug}`;
  return {
    org,
    project,
    can,
    apiBase,
    api: (path: string, params?: Record<string, string | null | undefined>) => withQuery(`${apiBase}${path}`, params),
    /** Dashboard link inside the module ("" = module home). */
    href: (path: string, params?: Record<string, string | null | undefined>) => withQuery(`${linkBase}/errors${path}`, params),
    /** Dashboard link outside the module, e.g. "/settings/keys". */
    projectHref: (path: string) => withQuery(`${linkBase}${path}`),
    shortId: (n: number) => `${project.slug.toUpperCase()}-${n}`,
  };
}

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

/** "Load more" below a cursor list, with its error. */
export function LoadMore({ list }: { list: { next: string | null; loadMore: () => Promise<void>; loadingMore: boolean; moreError?: string } }) {
  return (
    <>
      {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
      {list.next && (
        <div>
          <Button onClick={() => void list.loadMore()} loading={list.loadingMore}>
            Load more
          </Button>
        </div>
      )}
    </>
  );
}

const levelTone: Record<Level, "danger" | "warn" | "neutral" | "idle"> = {
  fatal: "danger",
  error: "danger",
  warning: "warn",
  info: "neutral",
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
export const linkButton = { primary: "rax-btn rax-btn--primary", secondary: "rax-btn rax-btn--secondary", ghostSm: "rax-btn rax-btn--ghost rax-btn--sm" };

export const fmt = (n: number) => n.toLocaleString();

// ponytail: rax Chart needs recharts (not installed, new dependency); a stretched Sparkline with
// axis labels does the job until recharts is agreed.
/** Event counts over time: a full-width line with start/end labels and a text summary. */
export function EventsChart({ buckets, unit, label }: { buckets: Bucket[] | undefined; unit: "hour" | "day"; label: string }) {
  if (!buckets) return <Skeleton width="100%" />;
  const total = buckets.reduce((s, b) => s + b.count, 0);
  const peak = buckets.reduce((m, b) => Math.max(m, b.count), 0);
  const tick = (t: string | undefined) =>
    t ? new Date(t).toLocaleString(undefined, unit === "hour" ? { hour: "numeric", minute: "2-digit" } : { month: "short", day: "numeric" }) : "";
  return (
    <figure className="m-0 flex flex-col gap-2">
      <Sparkline
        data={buckets.map((b) => b.count)}
        width={600}
        height={96}
        area
        preserveAspectRatio="none"
        // With the pale yellow accent, light mode draws the line in chart slot 1 (rax DESIGN.md, Chart).
        className="h-24 w-full [[data-mode=light]_&]:text-chart-1 [[data-mode=light]_&_polygon]:fill-current [[data-mode=light]_&_polygon]:opacity-15"
        label={`${label}: ${fmt(total)} events, peak ${fmt(peak)} per ${unit}`}
      />
      <div className="flex justify-between gap-2 text-sm text-ink-2">
        <span>{tick(buckets[0]?.t)}</span>
        <span>{buckets.length ? "now" : ""}</span>
      </div>
      <figcaption className="text-sm text-ink-2">
        {fmt(total)} events, peak {fmt(peak)} per {unit}
      </figcaption>
    </figure>
  );
}
