import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { Activity, Boxes, LayoutDashboard, ScrollText, TriangleAlert, Waypoints } from "lucide-react";
import { DataTable } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { overviewMarkdown } from "./ai";
import { FilterLink, fmt, LoadError, TimeRangePicker, useApi, useObserve } from "./lib";
import { LogRow } from "./logs";
import { serviceColumns } from "./services";
import { traceColumns } from "./traces";
import { VolumeChart } from "./lib";
import type { LogPage, Overview, ServiceSummary, TracePage } from "./types";

export function OverviewPage() {
  const o = useObserve();
  const navigate = useNavigate();
  const res = useApi<Overview>(o.api("/overview"));
  const services = useApi<{ services: ServiceSummary[] }>(o.api("/services"));
  const errorLogs = useApi<LogPage>(o.api("/logs", { severity: "error", limit: "5" }));
  const errorTraces = useApi<TracePage>(o.api("/traces", { status: "error", limit: "5" }));
  const [open, setOpen] = useState<string | null>(null);
  const d = res.stale;
  const noData = res.data && d && d.logCount === 0 && d.spanCount === 0 && (services.data?.services.length ?? 0) === 0;
  const filterHref = (key: string, value: string) => o.href("/logs", { attr: `${key}=${value}` });
  const stat = (n: number | undefined, to: string) => (n === undefined ? "–" : <FilterLink to={to}>{fmt(n)}</FilterLink>);

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<LayoutDashboard />}
        title="Overview"
        actions={
          <div className="flex w-full flex-wrap items-center gap-2 sm:w-auto">
            <TimeRangePicker range={o.range} />
            {d && <CopyForAI size="sm" getText={() => overviewMarkdown(d, o.aiContext())} />}
          </div>
        }
      />
      {res.error && <LoadError title="Could not load the overview" error={res.error} retry={res.reload} />}
      {noData ? (
        <Panel>
          <EmptyState
            title="No telemetry in this range"
            description="Point your app's OpenTelemetry exporter at Pulseward, or widen the time range."
            action={
              <Link to={o.href("/connect")} className="rax-btn rax-btn--primary">
                Connect your app
              </Link>
            }
          />
        </Panel>
      ) : (
        <>
          <StatGrid separate>
            <Stat label="Logs" value={stat(d?.logCount, o.href("/logs"))} icon={<ScrollText />} />
            <Stat label="Error logs" value={stat(d?.errorLogs, o.href("/logs", { severity: "error" }))} icon={<TriangleAlert />} iconTone="danger" />
            <Stat label="Spans" value={stat(d?.spanCount, o.href("/traces"))} icon={<Waypoints />} />
            <Stat label="Failed spans" value={stat(d?.errorSpans, o.href("/traces", { status: "error" }))} icon={<TriangleAlert />} iconTone="danger" />
          </StatGrid>
          <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
            <Panel icon={<ScrollText />} title="Log volume">
              <VolumeChart buckets={d?.logs} interval={d?.interval ?? 60} label="Log volume" noun="logs" onZoom={o.range.setAbsolute} />
            </Panel>
            <Panel icon={<Activity />} title="Span volume">
              <VolumeChart buckets={d?.spans} interval={d?.interval ?? 60} label="Span volume" noun="spans" onZoom={o.range.setAbsolute} />
            </Panel>
          </div>
          <DataTable
            label="Top services"
            icon={<Boxes />}
            title="Top services"
            description="By requests (server and consumer spans) in the range."
            actions={
              <Link to={o.href("/services")} className="rax-btn rax-btn--ghost rax-btn--sm">
                All services
              </Link>
            }
            rows={(services.data?.services ?? []).slice(0, 5)}
            columns={serviceColumns(o)}
            getRowId={(s) => `${s.project}/${s.name}`}
            state={services.state}
            error={services.error?.message}
            onRetry={services.reload}
            pageSize={1000}
            rowHref={(s) => o.href(`/services/${encodeURIComponent(s.name)}`)}
            onRowNavigate={(h) => navigate(h)}
            empty={{ title: "No services yet", description: "Services appear once they send spans or logs." }}
          />
          <DataTable
            label="Recent failing traces"
            icon={<Waypoints />}
            iconTone="danger"
            title="Recent failing traces"
            actions={
              <Link to={o.href("/traces", { status: "error" })} className="rax-btn rax-btn--ghost rax-btn--sm">
                All failing traces
              </Link>
            }
            rows={errorTraces.data?.traces ?? []}
            columns={traceColumns(o)}
            getRowId={(t) => t.traceId}
            state={errorTraces.state}
            error={errorTraces.error?.message}
            onRetry={errorTraces.reload}
            pageSize={1000}
            rowHref={(t) => o.href(`/traces/${t.traceId}`)}
            onRowNavigate={(h) => navigate(h)}
            empty={{ title: "No failing traces", description: "No trace in this range has an error span." }}
          />
          <Panel
            flush
            icon={<TriangleAlert />}
            iconTone="danger"
            title="Recent error logs"
            actions={
              <Link to={o.href("/logs", { severity: "error" })} className="rax-btn rax-btn--ghost rax-btn--sm">
                All error logs
              </Link>
            }
          >
            {errorLogs.error ? (
              <div className="p-4">
                <LoadError title="Could not load error logs" error={errorLogs.error} retry={errorLogs.reload} />
              </div>
            ) : (errorLogs.data?.logs.length ?? 0) === 0 ? (
              <p className="m-0 p-4 text-sm text-ink-2">{errorLogs.data ? "No error logs in this range." : "Loading…"}</p>
            ) : (
              <ul className="m-0 list-none divide-y divide-line p-0" aria-label="Recent error logs">
                {errorLogs.data!.logs.map((l) => (
                  <LogRow key={l.id} log={l} open={open === l.id} onToggle={() => setOpen(open === l.id ? null : l.id)} filterHref={filterHref} />
                ))}
              </ul>
            )}
          </Panel>
        </>
      )}
    </div>
  );
}
