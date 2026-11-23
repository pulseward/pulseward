import { useEffect, useRef, useState, type ReactNode } from "react";
import { Link, useLocation, useSearchParams } from "react-router";
import { RefreshCw } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { IconButton } from "@a31labs/rax/icon-button";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent, chartVar, type ChartConfig } from "@a31labs/rax/chart";
import { useMode } from "@a31labs/rax/theme-toggle";
import type { Column } from "@a31labs/rax/data-table";
import { Bar, BarChart, CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts";
import { api, orgPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { clientFields } from "./client";
import { Copyable } from "@/kernel/copy";
import { GeoAttribution } from "@/kernel/geo";
import { entityHref } from "@/kernel/module";
import type { Context } from "./ai";
import type { Attributes, ClientInfo, VolumeBucket } from "./types";

// Time range: a preset (`range`, default 1h) or an absolute `from`/`to` (ISO) in the URL, so every
// view can be shared and reloaded. A preset is anchored at the time it was chosen (or refreshed),
// so the API paths stay stable between renders.
export const PRESETS = [
  { value: "15m", label: "Last 15 minutes", ms: 15 * 60e3 },
  { value: "1h", label: "Last hour", ms: 3600e3 },
  { value: "6h", label: "Last 6 hours", ms: 6 * 3600e3 },
  { value: "24h", label: "Last 24 hours", ms: 24 * 3600e3 },
  { value: "7d", label: "Last 7 days", ms: 7 * 24 * 3600e3 },
] as const;
const DEFAULT_RANGE = "1h";
const TIME_KEYS = ["range", "from", "to"];

const nowSecond = () => Math.floor(Date.now() / 1000) * 1000;
const validISO = (s: string | null) => (s && !Number.isNaN(Date.parse(s)) ? new Date(s).toISOString() : null);

export function useTimeRange() {
  const [params, setParams] = useSearchParams();
  const absFrom = validISO(params.get("from"));
  const absTo = validISO(params.get("to"));
  const absolute = absFrom !== null && absTo !== null && absFrom < absTo;
  const preset = PRESETS.find((p) => p.value === params.get("range")) ?? PRESETS.find((p) => p.value === DEFAULT_RANGE)!;
  // The end of a preset range: when the page opened, a preset was picked or Refresh was pressed.
  const [anchor, setAnchor] = useState(nowSecond);
  const from = absolute ? absFrom : new Date(anchor - preset.ms).toISOString();
  const to = absolute ? absTo : new Date(anchor).toISOString();
  const update = (fn: (p: URLSearchParams) => void) =>
    setParams((p) => {
      for (const k of TIME_KEYS) p.delete(k);
      fn(p);
      return p;
    });
  return {
    from,
    to,
    absolute,
    preset: absolute ? "custom" : preset.value,
    setPreset: (v: string) => {
      setAnchor(nowSecond());
      update((p) => v !== DEFAULT_RANGE && p.set("range", v));
    },
    setAbsolute: (f: Date, t: Date) =>
      update((p) => {
        p.set("from", f.toISOString());
        p.set("to", t.toISOString());
      }),
    refresh: () => setAnchor(nowSecond()),
  };
}

export type TimeRange = ReturnType<typeof useTimeRange>;

const rangeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

/** Preset select (plus the custom range when one is set) and a refresh button. */
export function TimeRangePicker({ range }: { range: TimeRange }) {
  const items: { value: string; label: string }[] = PRESETS.map((p) => ({ value: p.value, label: p.label }));
  if (range.absolute) items.unshift({ value: "custom", label: `${rangeFmt.format(new Date(range.from))} – ${rangeFmt.format(new Date(range.to))}` });
  return (
    <div className="flex w-full items-center gap-2 sm:w-auto">
      <Select aria-label="Time range" className="min-w-0 flex-1 sm:w-52 sm:flex-none" value={range.preset} onValueChange={(v) => v !== "custom" && range.setPreset(v)} items={items} />
      <IconButton label="Refresh" icon={<RefreshCw aria-hidden />} onClick={range.refresh} disabled={range.absolute} />
    </div>
  );
}

/**
 * Paths and links of the Observe module. The API is org-wide; the selected project
 * (`useTenant().project`, null = all projects) travels as `?project=`. `api` builds API paths with
 * env, project and the time range; `href` dashboard links keeping env and the time range.
 */
export function useObserve() {
  const { org, project, environment, can, canIn } = useTenant();
  const { pathname } = useLocation();
  const aiContext = (filters?: Context["filters"]): Context => ({
    project: project ? `${org.slug}/${project.slug}` : `${org.slug} (all projects)`,
    from: range.from,
    to: range.to,
    environment,
    filters,
  });
  const [params] = useSearchParams();
  const range = useTimeRange();
  const build = (path: string, params: Record<string, string | string[] | null | undefined>) => {
    const q = new URLSearchParams();
    if (environment) q.set("env", environment);
    for (const [k, v] of Object.entries(params)) {
      if (Array.isArray(v)) for (const x of v) q.append(k, x);
      else if (v) q.set(k, v);
    }
    const s = q.toString();
    return s ? `${path}?${s}` : path;
  };
  const apiBase = `${orgPath(org.slug)}/observe`;
  // Dashboard links stay under whatever prefix the shell mounted the module at (/:org[/:project]/observe).
  const at = pathname.search(/\/observe(\/|$)/);
  const linkBase = at >= 0 ? pathname.slice(0, at) : project ? `/${org.slug}/${project.slug}` : `/${org.slug}`;
  const keep = Object.fromEntries(TIME_KEYS.map((k) => [k, params.get(k)]));
  return {
    org,
    /** The project filter, null = all projects of the organization. */
    project,
    /** True when rows of several projects are shown: lists then show each row's project. */
    allProjects: project === null,
    can,
    canIn,
    range,
    /** API path with env, project and the current time range; `params` may override from/to. */
    api: (path: string, p: Record<string, string | string[] | null | undefined> = {}) =>
      build(`${apiBase}${path}`, { project: project?.slug, from: range.from, to: range.to, ...p }),
    /** Dashboard link inside the module ("" = module home), keeping the time range. */
    href: (path: string, p: Record<string, string | null | undefined> = {}) => build(`${linkBase}/observe${path}`, { ...keep, ...p }),
    /** Link into the selected project's pages (e.g. its settings), null without a selected project. */
    projectHref: (path: string) => (project ? build(`/${org.slug}/${project.slug}${path}`, {}) : null),
    aiContext,
  };
}

/** Adds a Project column after the first one when rows of several projects are shown. */
export function withProject<T extends { project: string }>(o: { allProjects: boolean }, cols: Column<T>[]): Column<T>[] {
  if (!o.allProjects) return cols;
  const col: Column<T> = { id: "project", header: "Project", hideable: true, sortValue: (r) => r.project, cell: (r) => <Badge tone="neutral">{r.project}</Badge> };
  return [cols[0]!, col, ...cols.slice(1)];
}

/** Distinct service names (the same name can exist in several projects) as select items. */
export function serviceItems(all: { name: string }[] | undefined, current: string, allLabel = "All services") {
  const names = [...new Set((all ?? []).map((s) => s.name))];
  if (current && !names.includes(current)) names.push(current);
  return [{ value: "*", label: allLabel }, ...names.map((n) => ({ value: n, label: n }))];
}

/** Sets or clears query parameters (a value equal to its default is removed). */
export function useParam() {
  const [params, setParams] = useSearchParams();
  return {
    params,
    set: (values: Record<string, string | null>, replace = false) =>
      setParams(
        (p) => {
          for (const [k, v] of Object.entries(values)) {
            if (v) p.set(k, v);
            else p.delete(k);
          }
          return p;
        },
        { replace },
      ),
  };
}

/** A text box kept in query parameter `key`: the URL follows after a 400ms pause (replacing the entry). */
export function useQueryParam(key: string) {
  const { params, set } = useParam();
  const q = params.get(key) ?? "";
  const [text, setText] = useState(q);
  const [last, setLast] = useState(q);
  if (q !== last) {
    // The URL changed from outside (back button, link): follow it.
    setLast(q);
    setText(q);
  }
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const change = (v: string) => {
    setText(v);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => set({ [key]: v.trim() || null }, true), 400);
  };
  return [text, change, q] as const;
}

// ponytail: copy of errors/lib useApi, useCursorList and LoadMore (modules must not import each
// other); proposed as kernel hooks.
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
    /** The last data, also while the next path loads (charts do not flicker). */
    stale: state?.data,
    error: current?.error,
    state: (current?.error ? "error" : current?.data ? "ready" : "loading") as "ready" | "loading" | "error",
    reload: () => setN((x) => x + 1),
  };
}

/** A keyset-paginated list (`{<key>: T[], nextCursor}`) with "Load more"; pages reset when `path` changes. */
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

/** Error alert with a retry button. */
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

export function fmtDuration(ms: number) {
  if (ms < 1) return `${(ms * 1000).toFixed(0)} µs`;
  if (ms < 1000) return `${ms < 10 ? ms.toFixed(2) : ms < 100 ? ms.toFixed(1) : ms.toFixed(0)} ms`;
  if (ms < 60e3) return `${(ms / 1000).toFixed(2)} s`;
  return `${(ms / 60e3).toFixed(1)} min`;
}

export const fmtPercent = (x: number) => `${(x * 100).toFixed(x > 0 && x < 0.01 ? 2 : 1)}%`;

export const timeFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" });

/** Short axis label for a bucket start, by bucket size (seconds). */
export function tickFormat(interval: number) {
  const opts: Intl.DateTimeFormatOptions =
    interval >= 86400 ? { month: "short", day: "numeric" } : interval >= 3600 ? { month: "short", day: "numeric", hour: "numeric" } : { hour: "numeric", minute: "2-digit" };
  const f = new Intl.DateTimeFormat(undefined, opts);
  return (t: string | number) => f.format(new Date(t));
}

// Severity: OTLP SeverityNumber ranges (1-4 trace, 5-8 debug, 9-12 info, 13-16 warn, 17-20 error, 21-24 fatal).
export const SEVERITIES = ["trace", "debug", "info", "warn", "error", "fatal"] as const;
export const severityName = (n: number): (typeof SEVERITIES)[number] | "unset" => (n <= 0 ? "unset" : (SEVERITIES[Math.min(5, Math.floor((n - 1) / 4))] ?? "fatal"));
const severityTone = { unset: "idle", trace: "idle", debug: "idle", info: "neutral", warn: "warn", error: "danger", fatal: "danger" } as const;
export const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

export function SeverityBadge({ n, text }: { n: number; text?: string }) {
  const name = severityName(n);
  return <Badge tone={severityTone[name]}>{text && n <= 0 ? text : capitalize(name)}</Badge>;
}

export function SpanStatusBadge({ code }: { code: number }) {
  return code === 2 ? <Badge tone="danger">Error</Badge> : code === 1 ? <Badge tone="ok">OK</Badge> : <Badge tone="idle">Unset</Badge>;
}

export const SPAN_KINDS = ["Unspecified", "Internal", "Server", "Client", "Producer", "Consumer"];

const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));

/** Attributes as a key-value list, sorted by key. Values can be copied; scalar values link to the logs filtered by them. */
export function AttrList({ attrs, empty = "None", filterHref }: { attrs: Attributes; empty?: string; filterHref?: (key: string, value: string) => string }) {
  const keys = Object.keys(attrs ?? {}).sort();
  if (keys.length === 0) return <p className="m-0 text-sm text-ink-2">{empty}</p>;
  return (
    <KeyValueList
      className="break-all"
      items={keys.map((k) => {
        const v = show(attrs[k]);
        const scalar = attrs[k] === null || typeof attrs[k] !== "object";
        return {
          key: k,
          mono: true,
          value: <Copyable value={v} what={k} display={filterHref && scalar ? <FilterLink to={filterHref(k, v)} label={`Filter by ${k}`}>{v}</FilterLink> : v} />,
        };
      })}
    />
  );
}

/** A value that opens a filtered list. */
export function FilterLink({ to, label, children }: { to: string; label?: string; children: ReactNode }) {
  return (
    <Link to={to} className="text-accent-text hover:underline" title={label}>
      {children}
    </Link>
  );
}

/** Log or span volume per bucket: ok and error counts stacked. Clicking a bar zooms into it. */
export function VolumeChart({
  buckets,
  interval,
  label,
  noun,
  onZoom,
}: {
  buckets: VolumeBucket[] | undefined;
  interval: number;
  label: string;
  noun: string;
  onZoom?: (from: Date, to: Date) => void;
}) {
  // The pale accent is under 3:1 on a light surface: light mode uses chart slot 1 (rax DESIGN.md, Chart).
  const { resolved } = useMode();
  if (!buckets) return <Skeleton width="100%" className="h-[180px]" />;
  const total = buckets.reduce((s, b) => s + b.count, 0);
  const errors = buckets.reduce((s, b) => s + b.errors, 0);
  const data = buckets.map((b) => ({ t: b.t, ok: b.count - b.errors, errors: b.errors }));
  const tick = tickFormat(interval);
  return (
    <figure className="m-0 flex flex-col gap-2">
      <ChartContainer
        config={{ ok: { label: capitalize(noun), color: resolved === "light" ? 1 : "accent" }, errors: { label: "Errors", color: "danger" } }}
        height={180}
        label={`${label}: ${fmt(total)} ${noun}, ${fmt(errors)} errors`}
      >
        <BarChart
          data={data}
          margin={{ top: 4, right: 4, bottom: 0, left: 0 }}
          onClick={(s) => {
            const i = typeof s?.activeTooltipIndex === "number" ? s.activeTooltipIndex : Number(s?.activeTooltipIndex);
            const b = buckets[i];
            if (onZoom && b) onZoom(new Date(b.t), new Date(Date.parse(b.t) + interval * 1000));
          }}
          className={onZoom ? "cursor-pointer" : undefined}
        >
          <CartesianGrid vertical={false} />
          <XAxis dataKey="t" tickFormatter={tick} tickLine={false} axisLine={false} minTickGap={24} />
          <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={48} />
          <ChartTooltip cursor content={<ChartTooltipContent />} labelFormatter={(t) => timeFmt.format(new Date(String(t)))} />
          <Bar dataKey="ok" stackId="v" fill={chartVar("ok")} maxBarSize={28} />
          <Bar dataKey="errors" stackId="v" fill={chartVar("errors")} radius={[3, 3, 0, 0]} maxBarSize={28} />
        </BarChart>
      </ChartContainer>
      <figcaption className="text-sm text-ink-2">
        {fmt(total)} {noun}, {fmt(errors)} errors{onZoom && total > 0 ? " · click a bar to zoom in" : ""}
      </figcaption>
    </figure>
  );
}

/** Lines over time, one per series key (rows: {t, [key]: number | null}). */
export function LinesChart({
  rows,
  config,
  interval,
  label,
  format = (v) => v.toLocaleString(undefined, { maximumFractionDigits: 3 }),
  height = 220,
}: {
  rows: Record<string, string | number | null>[];
  config: ChartConfig;
  interval: number;
  label: string;
  format?: (v: number) => string;
  height?: number;
}) {
  const tick = tickFormat(interval);
  const keys = Object.keys(config);
  return (
    <ChartContainer config={config} height={height} label={label}>
      <LineChart data={rows} margin={{ top: 4, right: 8, bottom: 0, left: 0 }}>
        <CartesianGrid vertical={false} />
        <XAxis dataKey="t" tickFormatter={tick} tickLine={false} axisLine={false} minTickGap={24} />
        <YAxis tickLine={false} axisLine={false} width={64} tickFormatter={(v: number) => format(v)} />
        <ChartTooltip content={<ChartTooltipContent formatter={(v) => (typeof v === "number" ? format(v) : String(v))} />} labelFormatter={(t) => timeFmt.format(new Date(String(t)))} />
        {keys.length > 1 && <ChartLegend content={<ChartLegendContent />} />}
        {keys.map((k) => (
          <Line key={k} dataKey={k} stroke={chartVar(k)} strokeWidth={2} dot={{ r: 2, strokeWidth: 0, fill: chartVar(k) }} connectNulls={false} isAnimationActive={false} />
        ))}
      </LineChart>
    </ChartContainer>
  );
}

/** Client/request fields of a record as a compact list; values can be copied and link to the logs filtered by them. */
export function ClientSummary({
  org,
  attrs,
  resource,
  info,
  filterHref,
}: {
  org: string;
  attrs: Attributes;
  resource?: Attributes;
  info?: ClientInfo;
  filterHref: (key: string, value: string) => string;
}) {
  const fields = clientFields(attrs, resource, info);
  if (fields.length === 0) return null;
  return (
    <section className="flex flex-col gap-2">
      <h3 className="m-0 text-sm font-semibold text-ink-2">Client and request</h3>
      <KeyValueList
        className="break-all"
        items={fields.map((f) => ({
          key: f.label,
          value:
            f.key === "" ? (
              f.value
            ) : (
              <Copyable
                value={f.value}
                what={f.label.toLowerCase()}
                display={
                  // The client IP and the user open their entity pages (all products); other fields filter the logs.
                  <FilterLink to={f.label === "Client IP" || f.label === "User" ? entityHref(org, f.label === "User" ? "user" : "ip", f.value) : filterHref(f.key, f.value)} label={f.label === "Client IP" ? `IP ${f.value}` : f.label === "User" ? `User ${f.value}` : `Filter by ${f.key}`}>
                    {f.value}
                  </FilterLink>
                }
              />
            ),
        }))}
      />
      {info?.country && <GeoAttribution />}
    </section>
  );
}

/** A list page's filters (env included, not the time range or project) as an alert rule's filters. */
export function alertFilters(params: URLSearchParams) {
  const p = new URLSearchParams(params);
  for (const k of ["range", "from", "to", "project", "cursor"]) p.delete(k);
  return p.toString();
}
