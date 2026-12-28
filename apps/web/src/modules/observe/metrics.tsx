// SPDX-License-Identifier: AGPL-3.0-only

import { useMemo, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { ChartLine, List } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { ButtonLink } from "@a31labs/rax/button";
import { Combobox } from "@a31labs/rax/combobox";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { FilterChips } from "@a31labs/rax/chip-group";
import { Field } from "@a31labs/rax/field";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { metricMarkdown } from "./ai";
import { SavedViews } from "./views";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { Copyable } from "@/kernel/copy";
import { clip } from "@/kernel/format";
import { alertFilters, FilterLink, LinesChart, LoadError, metricChart, serviceItems, TimeRangePicker, timeFmt, useApi, useObserve, useParam, useQueryParam } from "./lib";
import { Switch } from "@a31labs/rax/switch";
import type { Agg, Exemplar, MetricInfo, MetricSeries } from "./types";


/** The metric page's filters an alert rule can use (service, attr, env): without the metric, aggregation, grouping and catalog search. */
const metricAlertFilters = (params: URLSearchParams) => {
  const p = new URLSearchParams(alertFilters(params));
  for (const k of ["name", "agg", "groupBy", "compare", "q"]) p.delete(k);
  return p.toString();
};

const AGG_LABELS: Record<Agg, string> = {
  avg: "Average",
  sum: "Sum",
  min: "Minimum",
  max: "Maximum",
  count: "Count",
  rate: "Rate per second",
  increase: "Increase",
  p50: "p50",
  p95: "p95",
  p99: "p99",
};

/** The aggregations a metric offers, the default first: the catalog's `aggs` (api.go aggsFor). */
export function aggsFor(m: MetricInfo): { value: Agg; label: string }[] {
  return m.aggs.map((value) => ({ value, label: AGG_LABELS[value] }));
}

const typeLabel: Record<MetricInfo["type"], string> = { gauge: "Gauge", sum: "Sum", histogram: "Histogram", exponential_histogram: "Exp. histogram", summary: "Summary" };

/** Metric explorer: the selected metric, aggregation and group by live in the URL. */
export function MetricsPage() {
  const o = useObserve({ metrics: true });
  const navigate = useNavigate();
  const { params, set } = useParam();
  const [, setSearch] = useSearchParams();
  const setAttrs = (next: string[]) =>
    setSearch((prev) => {
      const n = new URLSearchParams(prev);
      n.delete("attr");
      for (const a of next) n.append("attr", a);
      return n;
    });
  const catalog = useApi<{ metrics: MetricInfo[] }>(o.api("/metrics", { from: null, to: null }));
  const metrics = catalog.data?.metrics ?? [];
  // The catalog table's search; the metric picker keeps the whole catalog.
  const [text, setText, search] = useQueryParam("q");
  const [attrText, setAttrText] = useState("");
  const attrBad = attrText.trim() !== "" && !/^[^=!]+!?=/.test(attrText.trim());
  const name = params.get("name") ?? "";
  const metric = metrics.find((m) => m.name === name);
  const aggs = metric ? aggsFor(metric) : [];
  const agg = aggs.find((a) => a.value === params.get("agg"))?.value ?? "";
  const groupBy = params.get("groupBy") ?? "";
  // service and attr (key=value, key!=value) narrow the series; dashboards link here with them.
  const service = params.get("service") ?? "";
  const attrs = params.getAll("attr");
  const compare = params.get("compare") === "previous";
  const series = useApi<MetricSeries>(metric ? o.api("/metrics/query", { name, agg, groupBy, service, attr: attrs, compare: compare ? "previous" : null }) : null);
  const s = series.stale?.metric.name === name ? series.stale : undefined;
  const { rows, config, dashed } = metricChart(s, (g) => g ?? (groupBy ? "(none)" : name));
  const unit = metric?.unit && metric.unit !== "1" ? ` ${metric.unit}` : "";
  const fmtValue = (v: number) => `${v.toLocaleString(undefined, { maximumFractionDigits: 3 })}${unit}`;

  const shown = metrics.filter(
    (m) => (!service || m.services.includes(service)) && (!search || `${m.name} ${m.description}`.toLowerCase().includes(search.toLowerCase())),
  );
  const addAttr = () => {
    const a = attrText.trim();
    if (!a || attrBad) return;
    if (!attrs.includes(a)) setAttrs([...attrs, a]);
    setAttrText("");
  };

  const allProjects = o.allProjects;
  const columns = useMemo<Column<MetricInfo>[]>(() => [
    { id: "name", header: "Metric", sortValue: (m) => m.name, cell: (m) => <span className="block max-w-72 truncate font-mono text-sm" title={m.name}>{m.name}</span> },
    { id: "type", header: "Type", hideable: true, sortValue: (m) => m.type, cell: (m) => <Badge tone="neutral">{typeLabel[m.type]}</Badge> },
    { id: "unit", header: "Unit", hideable: true, sortValue: (m) => m.unit, cell: (m) => m.unit || "–" },
    ...(allProjects ? [{ id: "projects", header: "Projects", hideable: true, sortValue: (m: MetricInfo) => m.projects.join(", "), cell: (m: MetricInfo) => <span className="block max-w-40 truncate" title={m.projects.join(", ")}>{m.projects.join(", ")}</span> }] : []),
    { id: "services", header: "Services", hideable: true, sortValue: (m) => m.services.join(", "), cell: (m) => <span className="block max-w-56 truncate" title={m.services.join(", ")}>{m.services.join(", ")}</span> },
    { id: "lastSeen", header: "Last seen", hideable: true, sortValue: (m) => m.lastSeen, firstSort: "desc", cell: (m) => <RelativeTime date={m.lastSeen} /> },
  ], [allProjects]);

  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<ChartLine />} title="Metrics" actions={
          <div className="flex flex-wrap items-center gap-2">
            <SavedViews page="metrics" />
            {metric && o.can("observe.alerts.manage") && (
              <ButtonLink
                href={o.href("/alerts", { signal: "metrics", metric: name, agg: agg || aggs[0]?.value, filters: metricAlertFilters(params), project: o.project?.slug })}
                variant="outline"
              >
                Create alert
              </ButtonLink>
            )}
            <AiActions org={o.org.slug} prompt="analyze" />
            {s && (
              <CopyForAI
                getText={() => metricMarkdown(s, o.aiContext({ service: service || undefined, attr: attrs, compare: compare ? "previous period (dashed series)" : undefined }))}
              />
            )}
          </div>
        }
      />
      {catalog.error && <LoadError title="Could not load the metric catalog" error={catalog.error} retry={catalog.reload} />}
      <div className="flex flex-col gap-4 lg:flex-row lg:flex-wrap lg:items-end">
        <Field label="Metric" className="min-w-0 lg:w-96">
          <Combobox
            value={name}
            onValueChange={(v) => set({ name: v || null, agg: null, groupBy: null })}
            items={metrics.map((m) => ({ value: m.name, label: m.name, keywords: [m.description] }))}
            placeholder={catalog.data ? "Search metrics" : "Loading…"}
            emptyText="No matching metric"
          />
        </Field>
        <Field label="Aggregation" className="lg:w-40">
          <Select value={agg || aggs[0]?.value || "avg"} onValueChange={(v) => set({ agg: v })} items={aggs.length ? aggs : [{ value: "avg", label: "Average" }]} disabled={!metric} />
        </Field>
        <Field label="Group by" className="lg:w-56">
          <Select
            value={groupBy}
            onValueChange={(v) => set({ groupBy: v || null })}
            items={[{ value: "", label: "None" }, { value: "service.name", label: "service.name" }, ...(metric?.attributeKeys ?? []).map((k) => ({ value: k, label: k }))]}
            disabled={!metric}
          />
        </Field>
      </div>
      <FilterBar query={text} onQueryChange={setText} placeholder="Search the catalog" active={o.range.param || o.range.absolute ? 1 : 0}>
        <TimeRangePicker range={o.range} />
        <Select
          aria-label="Service"
          className="w-full sm:w-48"
          value={service}
          onValueChange={(v) => set({ service: v || null })}
          items={serviceItems((metric?.services ?? metrics.flatMap((m) => m.services)).map((n) => ({ name: n })), service)}
        />
        <div className="flex w-full flex-col gap-1 sm:w-48">
          <Input
            aria-label="Attribute filter (key=value or key!=value, Enter adds it)"
            placeholder="key=value, Enter"
            value={attrText}
            onChange={(e) => setAttrText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                addAttr();
              }
            }}
            aria-invalid={attrBad || undefined}
            aria-describedby={attrBad ? "metrics-attr-error" : undefined}
          />
          {attrBad && (
            <p id="metrics-attr-error" className="m-0 text-sm text-danger-ink">
              Enter key=value or key!=value.
            </p>
          )}
        </div>
        <Switch label="Compare to previous period" checked={compare} onCheckedChange={(v) => set({ compare: v ? "previous" : null })} disabled={!metric} />
        <FilterChips
          items={[...(service ? [{ value: "service", label: `service.name = ${clip(service)}` }] : []), ...attrs.map((a, i) => ({ value: `attr${i}`, label: clip(a.replace("!=", " ≠ ").replace("=", " = "), 60) }))]}
          onRemove={(v) => {
            if (v === "service") return set({ service: null });
            const i = Number(v.slice(4));
            setAttrs(attrs.filter((_, j) => j !== i));
          }}
        />
      </FilterBar>
      {metric ? (
        <Panel
          icon={<ChartLine />}
          title={metric.name}
          actions={<Copyable value={metric.name} what="metric name" display={<span className="sr-only">{metric.name}</span>} />}
          description={[metric.description, `${typeLabel[metric.type]}${metric.temporality ? `, ${metric.temporality}` : ""}${metric.monotonic ? ", monotonic" : ""}`].filter(Boolean).join(" · ")}
        >
          <div className="flex flex-col gap-3">
            {metric.temporality === "cumulative" && ["avg", "sum", "min", "max"].includes(s?.agg ?? "") && metric.type !== "gauge" && (
              <Alert tone="info">Cumulative values are shown as reported (totals since the process started). Rate, increase and count are converted per series.</Alert>
            )}
            {series.error ? (
              <LoadError title="Could not query the metric" error={series.error} retry={series.reload} />
            ) : !s ? (
              <Skeleton width="100%" className="h-[260px]" />
            ) : s.series.length === 0 ? (
              <EmptyState title="No data points in this range" description="Widen the time range." />
            ) : (
              <>
                <LinesChart rows={rows} config={config} dashed={dashed} interval={s.interval} label={`${metric.name}, ${s.agg}${groupBy ? ` by ${groupBy}` : ""}`} format={fmtValue} height={260} />
                <p className="m-0 text-sm text-ink-2">
                  {s.agg} per {s.interval >= 60 ? `${s.interval / 60} min` : `${s.interval} s`}
                  {groupBy && `, the ${s.series.length} largest groups by ${groupBy}`}
                  {dashed.length > 0 && `; dashed: the period before${dashed.length < s.series.length ? `, for the ${dashed.length} largest` : ""}`}
                </p>
                {s.exemplars.length > 0 && <Exemplars rows={s.exemplars} format={fmtValue} />}
              </>
            )}
          </div>
        </Panel>
      ) : (
        catalog.data &&
        metrics.length > 0 && (
          <Panel>
            <EmptyState title="Pick a metric" description="Choose one above or from the catalog below." />
          </Panel>
        )
      )}
      <DataTable
        label="Metric catalog"
        icon={<List />}
        title="Catalog"
        rows={shown}
        columns={columns}
        getRowId={(m) => m.name}
        state={catalog.state}
        pageSize={50}
        rowHref={(m) => o.href("/metrics", { name: m.name, compare: compare ? "previous" : null })}
        onRowNavigate={(h) => navigate(h)}
        empty={metrics.length ? { title: "No matching metrics", description: "Change the search or the service." } : { title: "No metrics yet", description: "Metrics appear once an app exports them over OTLP." }}
      />
    </div>
  );
}

/** Exemplars of the range: sample points linked to the traces that produced them. */
function Exemplars({ rows, format }: { rows: Exemplar[]; format: (v: number) => string }) {
  const o = useObserve();
  return (
    <section className="flex flex-col gap-2">
      <h3 className="m-0 text-sm font-semibold text-ink-2">Exemplars</h3>
      <ul className="m-0 flex list-none flex-col gap-1 p-0" aria-label="Exemplars">
        {rows.map((e, i) => (
          <li key={i} className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
            <time dateTime={e.time} className="text-ink-2 tabular-nums">
              {timeFmt.format(new Date(e.time))}
            </time>
            <span className="tabular-nums">{e.value === null ? "–" : format(e.value)}</span>
            {e.service && <FilterLink to={o.href(`/services/${encodeURIComponent(e.service)}`)}>{e.service}</FilterLink>}
            {e.traceId ? (
              <Copyable
                value={e.traceId}
                what="trace ID"
                mono
                display={<FilterLink to={o.href(`/traces/${e.traceId}`, e.spanId ? { span: e.spanId } : {})}>trace {e.traceId.slice(0, 8)}</FilterLink>}
              />
            ) : (
              <span className="text-ink-2">no trace</span>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}
