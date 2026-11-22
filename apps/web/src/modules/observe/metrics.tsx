import { useNavigate } from "react-router";
import { ChartLine, List } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Combobox } from "@a31labs/rax/combobox";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field } from "@a31labs/rax/field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { metricMarkdown } from "./ai";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { LinesChart, LoadError, TimeRangePicker, useApi, useObserve, useParam } from "./lib";
import type { Agg, MetricInfo, MetricSeries } from "./types";

const NONE = "*";
const histogram = (m: MetricInfo) => m.type === "histogram" || m.type === "exponential_histogram";

export function aggsFor(m: MetricInfo): { value: Agg; label: string }[] {
  const base: { value: Agg; label: string }[] = [
    { value: "avg", label: "Average" },
    { value: "sum", label: "Sum" },
    { value: "min", label: "Minimum" },
    { value: "max", label: "Maximum" },
  ];
  if (!histogram(m)) return base;
  return [...base, { value: "count", label: "Count" }, { value: "p50", label: "p50" }, { value: "p95", label: "p95" }, { value: "p99", label: "p99" }];
}

const typeLabel: Record<MetricInfo["type"], string> = { gauge: "Gauge", sum: "Sum", histogram: "Histogram", exponential_histogram: "Exp. histogram" };

/** Metric explorer: the selected metric, aggregation and group by live in the URL. */
export function MetricsPage() {
  const o = useObserve();
  const navigate = useNavigate();
  const { params, set } = useParam();
  const catalog = useApi<{ metrics: MetricInfo[] }>(o.api("/metrics", { from: null, to: null }));
  const metrics = catalog.data?.metrics ?? [];
  const name = params.get("name") ?? "";
  const metric = metrics.find((m) => m.name === name);
  const aggs = metric ? aggsFor(metric) : [];
  const agg = aggs.find((a) => a.value === params.get("agg"))?.value ?? "";
  const groupBy = params.get("groupBy") ?? "";
  const series = useApi<MetricSeries>(metric ? o.api("/metrics/query", { name, agg, groupBy }) : null);
  const s = series.stale?.metric.name === name ? series.stale : undefined;

  const keys = s?.series.map((_, i) => `s${i}`) ?? [];
  const config = Object.fromEntries((s?.series ?? []).map((x, i) => [`s${i}`, { label: x.group ?? (groupBy ? "(none)" : name) }]));
  const rows =
    s?.series[0]?.points.map((p, j) => ({ t: p.t, ...Object.fromEntries(keys.map((k, i) => [k, s.series[i]!.points[j]?.value ?? null])) })) ?? [];
  const unit = metric?.unit && metric.unit !== "1" ? ` ${metric.unit}` : "";
  const fmtValue = (v: number) => `${v.toLocaleString(undefined, { maximumFractionDigits: 3 })}${unit}`;

  const columns: Column<MetricInfo>[] = [
    { id: "name", header: "Metric", sortValue: (m) => m.name, cell: (m) => <span className="block max-w-72 truncate font-mono text-sm">{m.name}</span> },
    { id: "type", header: "Type", sortValue: (m) => m.type, cell: (m) => <Badge tone="neutral">{typeLabel[m.type]}</Badge> },
    { id: "unit", header: "Unit", cell: (m) => m.unit || "–" },
    ...(o.allProjects ? [{ id: "projects", header: "Projects", cell: (m: MetricInfo) => <span className="block max-w-40 truncate">{m.projects.join(", ")}</span> }] : []),
    { id: "services", header: "Services", cell: (m) => <span className="block max-w-56 truncate">{m.services.join(", ")}</span> },
    { id: "lastSeen", header: "Last seen", sortValue: (m) => m.lastSeen, firstSort: "desc", cell: (m) => <RelativeTime date={m.lastSeen} /> },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<ChartLine />} title="Metrics" actions={s && <CopyForAI size="sm" getText={() => metricMarkdown(s, o.aiContext({ service: params.get("service") ?? undefined }))} />} />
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
            value={groupBy || NONE}
            onValueChange={(v) => set({ groupBy: v === NONE ? null : v })}
            items={[{ value: NONE, label: "None" }, { value: "service.name", label: "service.name" }, ...(metric?.attributeKeys ?? []).map((k) => ({ value: k, label: k }))]}
            disabled={!metric}
          />
        </Field>
        <TimeRangePicker range={o.range} />
      </div>
      {metric ? (
        <Panel
          icon={<ChartLine />}
          title={metric.name}
          description={[metric.description, `${typeLabel[metric.type]}${metric.temporality ? `, ${metric.temporality}` : ""}${metric.monotonic ? ", monotonic" : ""}`].filter(Boolean).join(" · ")}
        >
          <div className="flex flex-col gap-3">
            {metric.temporality === "cumulative" && (
              <Alert tone="info">Cumulative values are shown as reported (totals since the process started), not as rates.</Alert>
            )}
            {series.error ? (
              <LoadError title="Could not query the metric" error={series.error} retry={series.reload} />
            ) : !s ? (
              <Skeleton width="100%" className="h-[260px]" />
            ) : s.series.length === 0 ? (
              <EmptyState title="No data points in this range" description="Widen the time range." />
            ) : (
              <>
                <LinesChart rows={rows} config={config} interval={s.interval} label={`${metric.name}, ${s.agg}${groupBy ? ` by ${groupBy}` : ""}`} format={fmtValue} height={260} />
                <p className="m-0 text-sm text-ink-2">
                  {s.agg} per {s.interval >= 60 ? `${s.interval / 60} min` : `${s.interval} s`}
                  {groupBy && `, the ${s.series.length} largest groups by ${groupBy}`}
                </p>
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
        rows={metrics}
        columns={columns}
        getRowId={(m) => m.name}
        state={catalog.state}
        pageSize={50}
        rowHref={(m) => o.href("/metrics", { name: m.name })}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No metrics yet", description: "Metrics appear once an app exports them over OTLP." }}
      />
    </div>
  );
}
