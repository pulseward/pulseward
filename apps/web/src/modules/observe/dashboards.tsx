// SPDX-License-Identifier: AGPL-3.0-only

import { memo, useCallback, useEffect, useRef } from "react";
import { useParams, useSearchParams } from "react-router";
import { ChartLine, LayoutGrid } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { ButtonLink } from "@a31labs/rax/button";
import { Card, CardGrid } from "@a31labs/rax/card";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field } from "@a31labs/rax/field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Progress } from "@a31labs/rax/progress";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Sparkline } from "@a31labs/rax/sparkline";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { Copyable } from "@/kernel/copy";
import { dashboardMarkdown } from "./ai";
import { fmtDuration, fmtPercent, LinesChart, LoadError, metricChart, TimeRangePicker, useApi, useObserve } from "./lib";
import { Switch } from "@a31labs/rax/switch";
import type { DashboardSummary, DashDetail, DashFigure, DashInstance, DashPanel, DashUnit, MetricSeries, ServiceSummary } from "./types";

// Built-in dashboards (GET /dashboards): templates the server ships, shown for the hosts and services
// whose metrics arrive. Each panel is one GET /metrics/query; nothing here is configurable.

const bytes = (n: number) => {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (Math.abs(n) >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(i === 0 || n >= 100 ? 0 : 1)} ${units[i]}`;
};
// Small non-zero values keep two significant digits (0.0003 cores, not 0 cores).
const num = (n: number) =>
  n !== 0 && Math.abs(n) < 0.01 ? n.toLocaleString(undefined, { maximumSignificantDigits: 2 }) : n.toLocaleString(undefined, { maximumFractionDigits: n < 10 ? 2 : 0 });

/** A dashboard value in its display unit. */
export function fmtDash(v: number, unit?: DashUnit) {
  switch (unit) {
    case "percent":
      return fmtPercent(v);
    case "bytes":
      return bytes(v);
    case "bytes/s":
      return `${bytes(v)}/s`;
    case "s":
      return fmtDuration(v * 1000);
    case "ms":
      return fmtDuration(v);
    case "cores":
      return `${num(v)} cores`;
    case "/s":
      return `${num(v)}/s`;
    default:
      return num(v);
  }
}

/**
 * The summary figures of an instance: a share (percent, or an amount with its capacity) as a bar in
 * the threshold colour ("33.7% of 7.8 GiB"), everything else as label, last-hour sparkline and value.
 */
function Figures({ summary }: { summary: DashFigure[] }) {
  const shown = summary.filter((f) => f.value !== null);
  if (shown.length === 0) return <span className="text-sm text-ink-2">No recent values</span>;
  return (
    <div className="flex w-full flex-col gap-3">
      {shown.map((f) => {
        const v = f.value!;
        // Without thresholds a share is neutral (info): the accent would read as a warning.
        const tone = f.tone === "ok" || f.tone === "warn" || f.tone === "danger" ? f.tone : "info";
        if (f.unit === "percent")
          return <Progress key={f.label} label={f.label} value={v * 100} tone={tone} valueLabel={`${fmtDash(v, f.unit)}${f.max ? ` of ${fmtDash(f.max, "bytes")}` : ""}`} />;
        if (f.max) return <Progress key={f.label} label={f.label} value={v} max={f.max} tone={tone} valueLabel={`${fmtDash(v, f.unit)} of ${fmtDash(f.max, "bytes")}`} />;
        return <FigureRow key={f.label} label={f.label} value={fmtDash(v, f.unit)} trend={f.trend} tone={f.tone} />;
      })}
    </div>
  );
}

/** One figure as a row: label, the last hour as a sparkline (when there are at least two points), value. */
function FigureRow({ label, value, trend, tone }: { label: string; value: string; trend?: (number | null)[]; tone?: string }) {
  const data = (trend ?? []).filter((x): x is number => x !== null);
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-3 text-sm">
      <span className="truncate font-medium">{label}</span>
      {data.length > 1 ? <Sparkline data={data} width={96} height={20} label={`${label}, last hour`} className="text-info" /> : <span />}
      <span className={`tabular-nums ${tone === "danger" ? "font-semibold text-danger-ink" : tone === "warn" ? "font-semibold text-warn-ink" : "text-ink-2"}`}>{value}</span>
    </div>
  );
}

/** Link to one instance's dashboard; `in` is the instance's project (the project filter stays as it is). */
const instanceHref = (o: ReturnType<typeof useObserve>, id: string, d: DashInstance) => o.href(`/dashboards/${id}`, { key: d.key, value: d.value, in: d.project });

/** One section per template with a card per instance. */
export function DashboardSections({ dashboards, headingLevel = 2 }: { dashboards: DashboardSummary[]; headingLevel?: 2 | 3 }) {
  const o = useObserve();
  const H = headingLevel === 2 ? "h2" : "h3";
  return (
    <>
      {dashboards.map((d) => (
        <section key={d.id} className="flex flex-col gap-3" aria-label={d.title}>
          <div>
            <H className="m-0 text-base font-semibold">{d.title}</H>
            <p className="m-0 text-sm text-ink-2">{d.description}</p>
          </div>
          <CardGrid>
            {d.instances.map((i) => (
              <Card
                key={`${i.project}/${i.key}/${i.value}`}
                title={i.value}
                description={o.allProjects ? i.project : undefined}
                href={instanceHref(o, d.id, i)}
                meta={<Figures summary={i.summary} />}
              />
            ))}
          </CardGrid>
        </section>
      ))}
    </>
  );
}

export function DashboardsPage() {
  const o = useObserve();
  const res = useApi<{ dashboards: DashboardSummary[] }>(o.api("/dashboards"));
  const services = useApi<{ services: ServiceSummary[] }>(o.api("/services"));
  const list = res.stale?.dashboards;
  const svc = (services.stale?.services ?? []).filter((s) => s.requests > 0);
  const loading = !list && !res.error;
  return (
    <div className="flex flex-col gap-8">
      <PageHeader
        icon={<LayoutGrid />}
        title="Dashboards"
        description="Built in and set up by themselves: they appear for the hosts and services whose metrics arrive."
      />
      {res.error && <LoadError title="Could not load the dashboards" error={res.error} retry={res.reload} />}
      {/* One tile grid like a dashboard: every service and instance a tile leading to its page. Wider
          than CardGrid's 260px so the figure labels next to their sparklines are not cut. */}
      {loading ? (
        <Skeleton width="100%" className="h-40" />
      ) : (
        <div className="grid grid-cols-[repeat(auto-fill,minmax(min(320px,100%),1fr))] gap-4">
          {svc.map((s) => (
            <Card
              key={`svc/${s.project}/${s.name}`}
              title={s.name}
              description={o.allProjects ? `Service · ${s.project}` : "Service"}
              href={o.href(`/services/${encodeURIComponent(s.name)}`, { project: s.project })}
              meta={
                <div className="flex w-full flex-col gap-3">
                  <FigureRow label="Requests" value={`${num(s.rate)}/s`} />
                  <FigureRow label="Errors" value={fmtPercent(s.errorRate)} tone={s.errorRate >= 0.05 ? "danger" : s.errorRate > 0 ? "warn" : undefined} />
                  <FigureRow label="Latency p95" value={fmtDuration(s.p95Ms)} />
                </div>
              }
            />
          ))}
          {list?.flatMap((d) =>
            d.instances.map((i) => (
              <Card
                key={`${d.id}/${i.project}/${i.key}/${i.value}`}
                title={i.value}
                description={o.allProjects ? `${d.title} · ${i.project}` : d.title}
                href={instanceHref(o, d.id, i)}
                meta={<Figures summary={i.summary} />}
              />
            )),
          )}
        </div>
      )}
      {list && list.length === 0 && svc.length === 0 && !services.error && (
        <Panel>
          <EmptyState
            title="No dashboards yet"
            description="Dashboards appear by themselves once metrics of hosts, Docker containers, PostgreSQL, MySQL, Redis, nginx, Traefik, the Node.js runtime or HTTP servers arrive."
            action={<ButtonLink href={o.href("/connect")}>Connect</ButtonLink>}
          />
        </Panel>
      )}
    </div>
  );
}

/** One instance's dashboard: its panels over the selected range, the instance switchable. */
export function DashboardPage() {
  const o = useObserve({ metrics: true });
  const id = useParams().id ?? "";
  const [params, setParams] = useSearchParams();
  const key = params.get("key") ?? "";
  const value = params.get("value") ?? "";
  const project = params.get("in") ?? o.project?.slug ?? null;
  const detail = useApi<DashDetail>(key && value ? o.api(`/dashboards/${id}`, { key, value, project }) : null);
  const list = useApi<{ dashboards: DashboardSummary[] }>(o.api("/dashboards"));
  const d = detail.stale;
  const instances = [...(list.data?.dashboards.find((x) => x.id === id)?.instances ?? [])];
  const sel = (i: Pick<DashInstance, "project" | "key" | "value">) => JSON.stringify([i.project, i.key, i.value]);
  const current = { project: project ?? "", key, value };
  if (!instances.some((i) => sel(i) === sel(current))) instances.push({ ...current, summary: [] });
  // Read only by Copy for AI: a ref, so a panel's data arriving does not re-render the page and every other panel.
  // Keyed by instance too: after switching instance, Copy for AI never reads the previous instance's series.
  const inst = `${project ?? ""}|${key}|${value}`;
  const data = useRef<Record<string, MetricSeries>>({});
  const report = useCallback((panel: string, s: MetricSeries) => void (data.current[`${inst}|${panel}`] = s), [inst]);
  const title = d?.title ?? "Dashboard";
  const missing = d?.panels.filter((p) => !p.metric) ?? [];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<LayoutGrid />}
        title={value || title}
        description={d ? `${d.instance} · ${d.title}${o.allProjects && project ? ` · ${project}` : ""}` : undefined}
        breadcrumbs={[{ label: "Dashboards", href: o.href("/dashboards") }, { label: title }, { label: value }]}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            {value && <Copyable value={value} what={d?.instance.toLowerCase() ?? "name"} display={<span className="sr-only">{value}</span>} />}
            <AiActions org={o.org.slug} prompt="analyze" />
            {d && (
              <CopyForAI
                getText={() => dashboardMarkdown(d, value, d.panels.map((p) => ({ panel: p, series: data.current[`${inst}|${p.id}`] })), o.aiContext({ [key]: value }))}
              />
            )}
          </div>
        }
      />
      <div className="flex flex-col gap-4 lg:flex-row lg:flex-wrap lg:items-end">
        <Field label={d?.instance ?? "Instance"} className="min-w-0 lg:w-80">
          <Select
            value={sel(current)}
            onValueChange={(v) => {
              const [p, k, val] = JSON.parse(v) as string[];
              setParams((prev) => {
                const n = new URLSearchParams(prev);
                n.set("key", k!);
                n.set("value", val!);
                if (p) n.set("in", p);
                return n;
              });
            }}
            items={instances.map((i) => ({ value: sel(i), label: o.allProjects && i.project ? `${i.value} (${i.project})` : i.value }))}
          />
        </Field>
        <TimeRangePicker range={o.range} />
        <Switch
          label="Compare to previous period"
          checked={params.get("compare") === "previous"}
          onCheckedChange={(v) =>
            setParams((prev) => {
              const n = new URLSearchParams(prev);
              if (v) n.set("compare", "previous");
              else n.delete("compare");
              return n;
            })
          }
          className="lg:pb-2"
        />
      </div>
      {detail.error && <LoadError title="Could not load the dashboard" error={detail.error} retry={detail.reload} />}
      {d && missing.length > 0 && missing.length < d.panels.length && (
        <Alert tone="info">
          No data for {missing.map((p) => p.title).join(", ")}. {[...new Set(missing.map((p) => p.hint).filter(Boolean))].join(" ") || d.setup}
        </Alert>
      )}
      {d && missing.length === d.panels.length && (
        <Panel>
          <EmptyState title={`No ${d.title.toLowerCase()} metrics for ${value}`} description={d.setup} action={<ButtonLink href={o.href("/connect")}>Connect</ButtonLink>} />
        </Panel>
      )}
      {!d && !detail.error ? (
        <Skeleton width="100%" className="h-72" />
      ) : (
        <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
          {d?.panels.filter((p) => p.metric).map((p) => <DashChart key={`${id}/${key}/${value}/${p.id}`} panel={p} project={project} from={o.range.from} to={o.range.to} onData={report} />)}
        </div>
      )}
    </div>
  );
}

/** The query string of an alert rule's filters for a panel (service and attribute filters, env). */
const alertFilters = (p: DashPanel, env: string | null) => {
  const f = new URLSearchParams();
  if (p.service) f.set("service", p.service);
  for (const a of p.attr) f.append("attr", a);
  if (env) f.set("env", env);
  return f.toString();
};

type DashChartProps = { panel: DashPanel; project: string | null; from: string; to: string; onData: (panel: string, s: MetricSeries) => void };

/** The page's range comes in as `from`/`to`: the panel's own useObserve range would stay anchored at its mount, so Refresh and auto-refresh never reached it. */
const DashChart = memo(function DashChart({ panel: p, project, from, to, onData }: DashChartProps) {
  const o = useObserve();
  const [params] = useSearchParams();
  const q = { name: p.metric, agg: p.agg, groupBy: p.groupBy, service: p.service, attr: p.attr };
  // Stacked areas show parts of a whole: a previous period would stack onto them, so they never compare.
  const compare = params.get("compare") === "previous" && p.kind !== "stacked" ? "previous" : null;
  const res = useApi<MetricSeries>(o.api("/metrics/query", { ...q, project, compare, from, to }));
  const s = res.stale;
  useEffect(() => {
    if (res.data) onData(p.id, res.data);
  }, [res.data, onData, p.id]);
  const { rows, config, dashed } = metricChart(s, (g) => g ?? (p.groupBy ? "(none)" : p.title));
  const fmt = (v: number) => fmtDash(v, p.unit);
  return (
    <Panel
      icon={<ChartLine />}
      title={p.title}
      description={`${p.metric}, ${p.agg}${p.groupBy ? ` by ${p.groupBy}` : ""}`}
      footer={
        <div className="flex flex-wrap justify-end gap-2">
          <ButtonLink size="sm" variant="ghost" href={o.href("/metrics", q)}>
            Open in Metrics
          </ButtonLink>
          {project && o.canIn(project, "observe.alerts.manage") && (
            <ButtonLink
              size="sm"
              variant="ghost"
              href={o.href("/alerts", { signal: "metrics", metric: p.metric, agg: p.agg, filters: alertFilters(p, params.get("env")), project })}
            >
              Create alert
            </ButtonLink>
          )}
        </div>
      }
    >
      {res.error ? (
        <LoadError title="Could not query the metric" error={res.error} retry={res.reload} />
      ) : !s ? (
        <Skeleton width="100%" className="h-[200px]" />
      ) : s.series.length === 0 ? (
        <EmptyState title="No data points in this range" description="Widen the time range." />
      ) : (
        <LinesChart rows={rows} config={config} dashed={dashed} interval={s.interval} label={`${p.title}: ${p.metric}, ${p.agg}`} format={fmt} height={200} stacked={p.kind === "stacked"} />
      )}
    </Panel>
  );
});
