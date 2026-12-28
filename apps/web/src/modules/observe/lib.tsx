// SPDX-License-Identifier: AGPL-3.0-only

import { type ReactNode } from "react";
import { Link, useLocation, useSearchParams } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
  ChartTooltip,
  ChartTooltipContent,
  chartVar,
  type ChartConfig,
} from "@a31labs/rax/chart";
import type { Column } from "@a31labs/rax/data-table";
import {
  Area,
  AreaChart,
  CartesianGrid,
  Line,
  LineChart,
  XAxis,
  YAxis,
} from "recharts";
import { orgPath, withQuery } from "@/kernel/api";
import { tickFormat, TimeBars } from "@/kernel/time-bars";
import { useTenant } from "@/kernel/context";
import { withProjectColumn } from "@/kernel/project-column";
import { fmt, timeFmt, capitalize } from "@/kernel/format";
export { fmt, timeFmt, capitalize } from "@/kernel/format";
import { useDebouncedParam } from "@/kernel/url-state";
export { useParam } from "@/kernel/url-state";
import {
  TIME_KEYS,
  useTimeRange as useKernelTimeRange,
} from "@/kernel/time-range";
import { clientFields } from "./client";
import { Copyable } from "@/kernel/copy";
import { OpenLink } from "@/kernel/entity-link";
import { GeoAttribution } from "@/kernel/geo";
import { entityHref } from "@/kernel/module";
import type { Context } from "./ai";
import type { Attributes, ClientInfo, MetricSeries, VolumeBucket } from "./types";
export { useApi, useCursorList, LoadMore, LoadError } from "@/kernel/data";

// Time range presets of Observe (kernel/time-range keeps the range in the URL).
const PRESETS = [
  { value: "15m", label: "Last 15 minutes", ms: 15 * 60e3 },
  { value: "1h", label: "Last hour", ms: 3600e3 },
  { value: "6h", label: "Last 6 hours", ms: 6 * 3600e3 },
  { value: "24h", label: "Last 24 hours", ms: 24 * 3600e3 },
  { value: "7d", label: "Last 7 days", ms: 7 * 24 * 3600e3 },
] as const;
// Metrics are kept longer than logs and traces.
const METRIC_PRESETS = [
  ...PRESETS,
  { value: "30d", label: "Last 30 days", ms: 30 * 24 * 3600e3 },
  { value: "90d", label: "Last 90 days", ms: 90 * 24 * 3600e3 },
];
export { TimeRangePicker } from "@/kernel/time-range";
/** A filter text box in query parameter `key`. */
export const useQueryParam = (key: string) => useDebouncedParam(key);

/**
 * Paths and links of the Observe module. The API is org-wide; the selected project
 * (`useTenant().project`, null = all projects) travels as `?project=`. `api` builds API paths with
 * env, project and the time range; `href` dashboard links keeping env and the time range.
 * `metrics` also offers the long time ranges only metrics have.
 */
export function useObserve({ metrics = false }: { metrics?: boolean } = {}) {
  const { org, project, environment, can, canIn } = useTenant();
  const { pathname } = useLocation();
  const aiContext = (filters?: Context["filters"]): Context => ({
    project: project
      ? `${org.slug}/${project.slug}`
      : `${org.slug} (all projects)`,
    from: range.from,
    to: range.to,
    environment,
    filters,
  });
  const [params] = useSearchParams();
  const range = useKernelTimeRange(metrics ? METRIC_PRESETS : PRESETS, "1h", { autoRefresh: true });
  const build = (
    path: string,
    params: Record<string, string | string[] | null | undefined>,
  ) => withQuery(path, { env: environment, ...params });
  const apiBase = `${orgPath(org.slug)}/observe`;
  // Dashboard links stay under whatever prefix the shell mounted the module at (/:org[/:project]/observe).
  const at = pathname.search(/\/observe(\/|$)/);
  const linkBase =
    at >= 0
      ? pathname.slice(0, at)
      : project
        ? `/${org.slug}/${project.slug}`
        : `/${org.slug}`;
  const keep = {
    ...Object.fromEntries(TIME_KEYS.map((k) => [k, params.get(k)])),
    project: project?.slug,
  };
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
    api: (
      path: string,
      p: Record<string, string | string[] | null | undefined> = {},
    ) =>
      build(`${apiBase}${path}`, {
        project: project?.slug,
        from: range.from,
        to: range.to,
        ...p,
      }),
    /** Dashboard link inside the module ("" = module home), keeping the time range. */
    href: (
      path: string,
      p: Record<string, string | string[] | null | undefined> = {},
    ) => build(`${linkBase}/observe${path}`, { ...keep, ...p }),
    /** Link into the selected project's pages (e.g. its settings), null without a selected project. */
    projectHref: (path: string) =>
      project ? build(`/${org.slug}/${project.slug}${path}`, {}) : null,
    aiContext,
  };
}

/** Adds a Project column after the first one when rows of several projects are shown. */
export function withProject<T extends { project: string }>(
  o: { allProjects: boolean },
  cols: Column<T>[],
): Column<T>[] {
  return withProjectColumn(o.allProjects, cols);
}

/** Distinct service names (the same name can exist in several projects) as select items. */
export function serviceItems(
  all: { name: string }[] | undefined,
  current: string,
  allLabel = "All services",
) {
  const names = [...new Set((all ?? []).map((s) => s.name))];
  if (current && !names.includes(current)) names.push(current);
  return [
    { value: "", label: allLabel },
    ...names.map((n) => ({ value: n, label: n })),
  ];
}

export function fmtDuration(ms: number) {
  if (ms < 1) return `${(ms * 1000).toFixed(0)} µs`;
  if (ms < 1000)
    return `${ms < 10 ? ms.toFixed(2) : ms < 100 ? ms.toFixed(1) : ms.toFixed(0)} ms`;
  if (ms < 60e3) return `${(ms / 1000).toFixed(2)} s`;
  return `${(ms / 60e3).toFixed(1)} min`;
}

export const fmtPercent = (x: number) =>
  `${(x * 100).toFixed(x > 0 && x < 0.01 ? 2 : 1)}%`;

/** Short axis label for a bucket start, by bucket size (seconds). */

// Severity: OTLP SeverityNumber ranges (1-4 trace, 5-8 debug, 9-12 info, 13-16 warn, 17-20 error, 21-24 fatal).
export const SEVERITIES = [
  "trace",
  "debug",
  "info",
  "warn",
  "error",
  "fatal",
] as const;
export const severityName = (
  n: number,
): (typeof SEVERITIES)[number] | "unset" =>
  n <= 0
    ? "unset"
    : (SEVERITIES[Math.min(5, Math.floor((n - 1) / 4))] ?? "fatal");
const severityTone = {
  unset: "idle",
  trace: "idle",
  debug: "idle",
  info: "info",
  warn: "warn",
  error: "danger",
  fatal: "danger",
} as const;

export function SeverityBadge({ n, text }: { n: number; text?: string }) {
  const name = severityName(n);
  return (
    <Badge tone={severityTone[name]}>
      {text && n <= 0 ? text : capitalize(name)}
    </Badge>
  );
}

export function SpanStatusBadge({ code }: { code: number }) {
  return code === 2 ? (
    <Badge tone="danger">Error</Badge>
  ) : code === 1 ? (
    <Badge tone="ok">OK</Badge>
  ) : (
    <Badge tone="idle">Unset</Badge>
  );
}

/** Requests as on the Services page: server and consumer spans (api.go redSpans), as a spanKind filter. */
export const REQUEST_KINDS = "server,consumer";

export const SPAN_KINDS = [
  "Unspecified",
  "Internal",
  "Server",
  "Client",
  "Producer",
  "Consumer",
];

/** Class of the detail key-value lists (span and log details): compact rows and one key column width,
 * so the lists stacked in a detail line up. Long keys wrap. */
export const DETAIL_KV =
  "break-all items-baseline gap-y-1 sm:grid-cols-[14rem_minmax(0,1fr)]";

/** Switch of a detail view between its fields and the raw record as JSON. */
export function RawToggle({
  raw,
  onChange,
}: {
  raw: boolean;
  onChange: (raw: boolean) => void;
}) {
  return (
    <SegmentedControl
      label="Show as"
      value={raw ? "json" : "fields"}
      onValueChange={(v) => onChange(v === "json")}
      items={[
        { value: "fields", label: "Fields" },
        { value: "json", label: "JSON" },
      ]}
    />
  );
}

const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));

/** Attributes as a key-value list, sorted by key. Values can be copied; scalar values link to the logs filtered by them. */
export function AttrList({
  attrs,
  empty = "None",
  filterHref,
}: {
  attrs: Attributes;
  empty?: string;
  filterHref?: (key: string, value: string) => string;
}) {
  const keys = Object.keys(attrs ?? {}).sort();
  if (keys.length === 0)
    return <p className="m-0 text-sm text-ink-2">{empty}</p>;
  return (
    <KeyValueList
      className={DETAIL_KV}
      items={keys.map((k) => {
        const v = show(attrs[k]);
        const scalar = attrs[k] === null || typeof attrs[k] !== "object";
        return {
          key: k,
          mono: true,
          value: (
            <span className="flex min-w-0 items-center gap-1">
              <Copyable
                value={v}
                what={k}
                display={
                  filterHref && scalar ? (
                    <FilterLink to={filterHref(k, v)} label={`Filter by ${k}`}>
                      {v}
                    </FilterLink>
                  ) : (
                    v
                  )
                }
              />
              {typeof attrs[k] === "string" && <OpenLink url={v} what={k} />}
            </span>
          ),
        };
      })}
    />
  );
}

/** A value that opens a filtered list. */
export function FilterLink({
  to,
  label,
  children,
}: {
  to: string;
  label?: string;
  children: ReactNode;
}) {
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
  const total = (buckets ?? []).reduce((s, b) => s + b.count, 0);
  const errors = (buckets ?? []).reduce((s, b) => s + b.errors, 0);
  return (
    <TimeBars
      rows={buckets?.map((b) => ({
        t: b.t,
        ok: b.count - b.errors,
        errors: b.errors,
      }))}
      series={[
        { key: "ok", label: capitalize(noun), color: "primary" },
        { key: "errors", label: "Errors", color: "danger" },
      ]}
      interval={interval}
      label={`${label}: ${fmt(total)} ${noun}, ${fmt(errors)} errors`}
      caption={`${fmt(total)} ${noun}, ${fmt(errors)} errors${onZoom && total > 0 ? " · click a bar to zoom in" : ""}`}
      onZoom={onZoom}
    />
  );
}

/**
 * Chart rows and config of a metric query: `s<i>` per series and, with `compare=previous`, `p<i>`
 * for its previous period in the same colour, labelled "(previous)" and listed in `dashed`.
 */
export function metricChart(s: MetricSeries | undefined, label: (group: string | null) => string) {
  const series = s?.series ?? [];
  const prev = s?.previous ?? [];
  const config: ChartConfig = Object.fromEntries([
    ...series.map((x, i) => [`s${i}`, { label: label(x.group) }]),
    ...prev.map((x, i) => [`p${i}`, { label: `${label(x.group)} (previous)`, color: chartVar(`s${i}`) }]),
  ]);
  const col = (key: string, list: MetricSeries["series"], j: number) => list.map((x, i) => [`${key}${i}`, x.points[j]?.value ?? null]);
  const rows = series[0]?.points.map((p, j) => ({ t: p.t, ...Object.fromEntries([...col("s", series, j), ...col("p", prev, j)]) })) ?? [];
  return { rows, config, dashed: prev.map((_, i) => `p${i}`) };
}

/** Lines over time, one per series key (rows: {t, [key]: number | null}); `stacked` stacks them as areas (parts of a whole); `dashed` keys are drawn dashed and muted (a previous period). */
export function LinesChart({
  rows,
  config,
  interval,
  label,
  format = (v) => v.toLocaleString(undefined, { maximumFractionDigits: 3 }),
  height = 220,
  stacked = false,
  dashed = [],
}: {
  dashed?: string[];
  rows: Record<string, string | number | null>[];
  config: ChartConfig;
  interval: number;
  label: string;
  format?: (v: number) => string;
  height?: number;
  stacked?: boolean;
}) {
  const tick = tickFormat(interval);
  const keys = Object.keys(config);
  const parts = (
    <>
      <CartesianGrid vertical={false} />
      <XAxis
        dataKey="t"
        tickFormatter={tick}
        tickLine={false}
        axisLine={false}
        minTickGap={24}
      />
      <YAxis
        tickLine={false}
        axisLine={false}
        width="auto"
        tickFormatter={(v: number) => format(v)}
      />
      <ChartTooltip
        content={(p) => (
          <ChartTooltipContent
            active={p.active}
            payload={p.payload}
            label={
              p.active ? timeFmt.format(new Date(String(p.label))) : undefined
            }
            formatter={(v) => (typeof v === "number" ? format(v) : String(v))}
          />
        )}
      />
      {keys.length > 1 && <ChartLegend content={<ChartLegendContent />} />}
    </>
  );
  return (
    <ChartContainer config={config} height={height} label={label}>
      {stacked ? (
        <AreaChart
          data={rows}
          margin={{ top: 4, right: 8, bottom: 0, left: 0 }}
        >
          {parts}
          {keys.map((k) => (
            <Area
              key={k}
              dataKey={k}
              stackId="1"
              stroke={chartVar(k)}
              strokeWidth={2}
              fill={chartVar(k)}
              fillOpacity={0.25}
              isAnimationActive={false}
            />
          ))}
        </AreaChart>
      ) : (
        <LineChart
          data={rows}
          margin={{ top: 4, right: 8, bottom: 0, left: 0 }}
        >
          {parts}
          {keys.map((k) => (
            <Line
              key={k}
              dataKey={k}
              stroke={chartVar(k)}
              strokeWidth={2}
              {...(dashed.includes(k)
                ? { strokeDasharray: "5 4", strokeOpacity: 0.6, dot: false }
                : { dot: { r: 2, strokeWidth: 0, fill: chartVar(k) } })}
              connectNulls={false}
              isAnimationActive={false}
            />
          ))}
        </LineChart>
      )}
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
      <h3 className="m-0 text-sm font-semibold text-ink-2">
        Client and request
      </h3>
      <KeyValueList
        className={DETAIL_KV}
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
                  <FilterLink
                    to={
                      f.label === "Client IP" || f.label === "User"
                        ? entityHref(
                            org,
                            f.label === "User" ? "user" : "ip",
                            f.value,
                          )
                        : filterHref(f.key, f.value)
                    }
                    label={
                      f.label === "Client IP"
                        ? `IP ${f.value}`
                        : f.label === "User"
                          ? `User ${f.value}`
                          : `Filter by ${f.key}`
                    }
                  >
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

/** A list page's filters (env included; not the time range, project, paging, grouping or an opened record) as an alert rule's filters. */
export function alertFilters(params: URLSearchParams) {
  const p = new URLSearchParams(params);
  for (const k of ["range", "from", "to", "refresh", "project", "cursor", "groupBy", "log", "at"]) p.delete(k);
  return p.toString();
}

/**
 * The Traces page's filters as a span rule's (spanFilter checks each span on its own), counting
 * what the list shows as far as one span can: with spanName or spanKind, one span matches them
 * with service, status and attr, in the list and the rule (q and minDuration, which refer to the
 * root span, are dropped); without, the rule counts root spans (root=true) by q and minDuration,
 * and service, status and attr, which may match any span of a trace, are dropped. `dropped`
 * names what was left out, for the rule form to say.
 */
export function traceAlertFilters(params: URLSearchParams) {
  const p = new URLSearchParams(alertFilters(params));
  const perSpan = p.has("spanName") || p.has("spanKind");
  const dropped = (perSpan ? ["q", "minDuration"] : ["service", "status", "attr"]).filter((k) => p.has(k));
  for (const k of dropped) p.delete(k);
  if (!perSpan) p.set("root", "true");
  return { filters: p.toString(), dropped };
}
