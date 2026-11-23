import { useEffect, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";
import { RefreshCw } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { IconButton } from "@a31labs/rax/icon-button";
import { Select } from "@a31labs/rax/select";
import { api, orgPath, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { Copyable } from "@/kernel/copy";
import { entityHref } from "@/kernel/module";
import type { FindingStatus, Person, Severity } from "./types";

// Time range: a preset in `range` (default 24h), anchored when the page opened or Refresh was hit.
export const RANGES = [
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
  const [params] = useSearchParams();
  const range = RANGES.find((r) => r.value === params.get("range")) ?? RANGES[1];
  const [anchor, setAnchor] = useState(() => Math.floor(Date.now() / 1000) * 1000);
  const from = new Date(anchor - range.ms).toISOString();
  const to = new Date(anchor).toISOString();
  const query = (p: Record<string, string | null | undefined>, filter = true) => {
    const q = new URLSearchParams();
    if (filter && project) q.set("project", project.slug);
    if (environment) q.set("env", environment);
    for (const [k, v] of Object.entries(p)) if (v) q.set(k, v);
    const s = q.toString();
    return s ? `?${s}` : "";
  };
  return {
    org,
    project,
    environment,
    can,
    canIn,
    /** Of `among` (default: the filter, else every project), those where the user holds `permission`. */
    projectsWith: (permission: string, among?: string[]) => (among ?? (project ? [project.slug] : projects.map((p) => p.slug))).filter((p) => canIn(p, permission)),
    /** What the view covers, for texts. */
    scopeName: project?.name ?? `${org.name} (all projects)`,
    range: { value: range.value, from, to, refresh: () => setAnchor(Math.floor(Date.now() / 1000) * 1000) },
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

/** Sets or clears query parameters. */
export function useParam() {
  const [params, setParams] = useSearchParams();
  return {
    params,
    set: (values: Record<string, string | null>) =>
      setParams((p) => {
        for (const [k, v] of Object.entries(values)) {
          if (v) p.set(k, v);
          else p.delete(k);
        }
        p.delete("cursor");
        return p;
      }),
  };
}

export function RangePicker({ s }: { s: Sec }) {
  const { params, set } = useParam();
  return (
    <div className="flex w-full items-center gap-2 sm:w-auto">
      <Select
        aria-label="Time range"
        className="min-w-0 flex-1 sm:w-48 sm:flex-none"
        value={params.get("range") ?? "24h"}
        onValueChange={(v) => set({ range: v === "24h" ? null : v })}
        items={RANGES.map((r) => ({ value: r.value, label: r.label }))}
      />
      <IconButton label="Refresh" icon={<RefreshCw aria-hidden />} onClick={s.range.refresh} />
    </div>
  );
}

// ponytail: copy of observe/lib useApi, useCursorList and LoadMore (modules must not import each
// other); proposed as kernel hooks.
/** GET path (null = skip). Keeps the last data while reloading. */
export function useApi<T>(path: string | null) {
  const [state, setState] = useState<{ key: string; data?: T; error?: Error }>();
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!path) return;
    const ac = new AbortController();
    api<T>(path, { signal: ac.signal }).then(
      (data) => setState({ key: path, data }),
      (error: Error) => {
        if (!ac.signal.aborted) setState({ key: path, error });
      },
    );
    return () => ac.abort();
  }, [path, n]);
  const current = state?.key === path ? state : undefined;
  return {
    data: current?.data,
    stale: state?.data,
    error: current?.error,
    state: (current?.error ? "error" : current?.data ? "ready" : "loading") as "ready" | "loading" | "error",
    reload: () => setN((x) => x + 1),
  };
}

/** A keyset-paginated list (`{<key>: T[], nextCursor}`) with "Load more". */
export function useCursorList<T>(path: string | null, key: string) {
  type Page = { nextCursor: string | null } & Record<string, unknown>;
  const first = useApi<Page>(path);
  const [more, setMore] = useState<{ for: string; rows: T[]; next: string | null } | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string>();
  const extra = more?.for === path ? more : null;
  const rows = [...((first.data?.[key] as T[] | undefined) ?? []), ...(extra?.rows ?? [])];
  const next = extra ? extra.next : (first.data?.nextCursor ?? null);
  const loadMore = async () => {
    if (!next || !path) return;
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

export function LoadMore({ list }: { list: { next: string | null; loadMore: () => Promise<void>; loadingMore: boolean; moreError?: string } }) {
  return (
    <>
      {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
      {list.next && (
        <div className="flex flex-wrap items-center gap-3">
          <Button onClick={() => void list.loadMore()} loading={list.loadingMore}>
            Load more
          </Button>
          <span className="text-sm text-ink-2">Column sorting applies to the loaded rows.</span>
        </div>
      )}
    </>
  );
}

export function LoadError({ title, error, retry }: { title: string; error: Error; retry: () => void }) {
  return (
    <Alert tone="danger" title={title}>
      {error.message}{" "}
      <Button size="sm" onClick={retry}>
        Retry
      </Button>
    </Alert>
  );
}

export const fmt = (n: number) => n.toLocaleString();
export const timeFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" });
export const fmtTime = (t: string | null | undefined) => (t ? timeFmt.format(new Date(t)) : "–");

export function fmtSeconds(s: number) {
  if (s % 86400 === 0) return `${s / 86400} d`;
  if (s % 3600 === 0) return `${s / 3600} h`;
  if (s % 60 === 0) return `${s / 60} min`;
  return `${s} s`;
}

const severityTone = { info: "idle", low: "neutral", medium: "warn", high: "danger", critical: "danger" } as const;
export const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1).replace(/_/g, " ");

/** Sort key of a severity: critical highest. */
export const severityRank = (s: Severity) => ["info", "low", "medium", "high", "critical"].indexOf(s);

export function SeverityBadge({ severity }: { severity: Severity }) {
  return <Badge tone={severityTone[severity] ?? "neutral"}>{capitalize(severity)}</Badge>;
}

const statusTone = { open: "danger", acknowledged: "warn", resolved: "ok", false_positive: "idle" } as const;
export const STATUS_LABEL: Record<FindingStatus, string> = { open: "Open", acknowledged: "Acknowledged", resolved: "Resolved", false_positive: "False positive" };

export function StatusBadge({ status }: { status: FindingStatus }) {
  return <Badge tone={statusTone[status]}>{STATUS_LABEL[status]}</Badge>;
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
  const id = ip || hash;
  if (!id) return <span className="text-ink-2">–</span>;
  return (
    <Copyable
      value={id}
      what={ip ? "IP" : "IP hash"}
      mono
      display={
        <Link to={ip ? entityHref(s.org.slug, "ip", ip, s.project?.slug) : s.href(`/ips/${encodeURIComponent(id)}`)} className="text-accent-text hover:underline" title={ip ? `IP ${ip}` : "IP hash (the address is not stored)"}>
          {ip || short(hash)}
        </Link>
      }
    />
  );
}

export const isHash = (s: string) => /^[0-9a-f]{64}$/.test(s);

/** An account linking to the user page (a user ID) or the Security profile (an email hash), with copy. */
export function AccountLink({ s, account }: { s: Sec; account: string }) {
  if (!account) return <span className="text-ink-2">–</span>;
  return (
    <Copyable
      value={account}
      what="account"
      mono
      display={
        <Link
          to={isHash(account) ? s.href(`/accounts/${encodeURIComponent(account)}`) : entityHref(s.org.slug, "user", account, s.project?.slug)}
          className="text-accent-text hover:underline"
          title={isHash(account) ? "Email hash" : `User ${account}`}
        >
          {short(account)}
        </Link>
      }
    />
  );
}

export function personName(p: Person | null | undefined) {
  if (!p) return "–";
  return p.former ? "Former member" : p.name || "Unnamed";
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
  ({ block: "Block", allow: "Allow", step_up: "Require step-up", lock_suggested: "Lock suggested", clear: "Lift local blocks of" })[a.type] + " " + (a.kind === "cidr" ? "range" : a.kind);

/** A country code for display: Cloudflare's T1 is Tor, not a country. */
export const countryName = (c: string) => (c === "T1" ? "Tor (T1)" : c);
