// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate, useParams } from "react-router";
import { ButtonLink } from "@a31labs/rax/button";
import { Boxes, Gauge, ListTree, ScrollText, Timer, Waypoints } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { serviceMarkdown, servicesMarkdown } from "./ai";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { Copyable } from "@/kernel/copy";
import { FilterLink, fmt, fmtDuration, fmtPercent, LinesChart, LoadError, REQUEST_KINDS, TimeRangePicker, useApi, useObserve, VolumeChart, withProject } from "./lib";
import { DashboardSections } from "./dashboards";
import type { DashboardSummary, Operation, ServiceDetail, ServiceSummary } from "./types";

type Hrefs = { href: (path: string, p?: Record<string, string | null | undefined>) => string; allProjects: boolean };

/** RED columns; counts link to the traces or logs they count, in the row's project. */
export const serviceColumns = (o: Hrefs): Column<ServiceSummary>[] => withProject(o, [
  { id: "name", header: "Service", sortValue: (s) => s.name, cell: (s) => <span className="block max-w-56 truncate" title={s.name}>{s.name}</span> },
  { id: "rate", hideBelow: "md", header: "Req/s", hideable: true, numeric: true, sortValue: (s) => s.rate, firstSort: "desc", cell: (s) => (s.requests ? s.rate.toFixed(s.rate < 1 ? 3 : 1) : "–") },
  {
    id: "requests",
    hideBelow: "sm",
    header: "Requests", hideable: true,
    numeric: true,
    sortValue: (s) => s.requests,
    firstSort: "desc",
    cell: (s) => <FilterLink to={o.href("/traces", { service: s.name, spanKind: REQUEST_KINDS, project: s.project })}>{fmt(s.requests)}</FilterLink>,
  },
  {
    id: "errors",
    header: "Errors", hideable: true,
    numeric: true,
    sortValue: (s) => s.errorRate,
    firstSort: "desc",
    cell: (s) =>
      s.errors ? (
        <FilterLink to={o.href("/traces", { service: s.name, spanKind: REQUEST_KINDS, status: "error", project: s.project })} label={`${s.errors} failed requests`}>
          {fmtPercent(s.errorRate)}
        </FilterLink>
      ) : s.requests ? (
        "0%"
      ) : (
        "–"
      ),
  },
  { id: "p95", header: "p95", hideable: true, numeric: true, sortValue: (s) => s.p95Ms, firstSort: "desc", cell: (s) => (s.requests ? fmtDuration(s.p95Ms) : "–") },
  { id: "logs", hideBelow: "sm", header: "Logs", hideable: true, numeric: true, sortValue: (s) => s.logs, firstSort: "desc", cell: (s) => <FilterLink to={o.href("/logs", { service: s.name, project: s.project })}>{fmt(s.logs)}</FilterLink> },
]);

export function ServicesPage() {
  const o = useObserve();
  const navigate = useNavigate();
  const res = useApi<{ services: ServiceSummary[] }>(o.api("/services"));
  const rows = res.stale?.services ?? [];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Boxes />}
        title="Services"
        actions={
          <>
            <AiActions org={o.org.slug} prompt="analyze" />
            <CopyForAI getText={() => servicesMarkdown(rows, o.aiContext())} />
          </>
        }
      />
      <TimeRangePicker range={o.range} />
      <DataTable
        label="Services"
        description="Rate, errors and p95 duration of requests (server and consumer spans)."
        rows={rows}
        columns={serviceColumns(o)}
        getRowId={(s) => `${s.project}/${s.name}`}
        state={res.state === "loading" && res.stale ? "refreshing" : res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={100}
        rowHref={(s) => o.href(`/services/${encodeURIComponent(s.name)}`, { project: s.project })}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No services in this range", description: "Services appear once they send spans or logs." }}
      />
    </div>
  );
}

export function ServicePage() {
  const o = useObserve();
  const navigate = useNavigate();
  const name = useParams().name ?? "";
  const res = useApi<ServiceDetail>(o.api(`/services/${encodeURIComponent(name)}`));
  const d = res.stale;
  // Built-in dashboards of this service (runtime, HTTP metrics), shown as cards when its metrics arrive.
  const dash = useApi<{ dashboards: DashboardSummary[] }>(o.api("/dashboards", { service: name }));
  const opHref = (x: Operation, p: Record<string, string> = {}) => o.href("/traces", { service: name, spanName: x.name, spanKind: REQUEST_KINDS, ...p });
  const opColumns: Column<Operation>[] = [
    { id: "name", header: "Operation", sortValue: (x) => x.name, cell: (x) => <span className="block max-w-72 truncate" title={x.name}>{x.name}</span> },
    { id: "requests", hideBelow: "sm", header: "Requests", hideable: true, numeric: true, sortValue: (x) => x.requests, firstSort: "desc", cell: (x) => <FilterLink to={opHref(x)}>{fmt(x.requests)}</FilterLink> },
    {
      id: "errors",
      header: "Errors", hideable: true,
      numeric: true,
      sortValue: (x) => x.errors,
      firstSort: "desc",
      cell: (x) => (x.errors ? <FilterLink to={opHref(x, { status: "error" })}>{fmt(x.errors)}</FilterLink> : "0"),
    },
    { id: "p95", header: "p95", hideable: true, numeric: true, sortValue: (x) => x.p95Ms, firstSort: "desc", cell: (x) => fmtDuration(x.p95Ms) },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Boxes />}
        title={name}
        breadcrumbs={[{ label: "Services", href: o.href("/services") }, { label: name }]}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Copyable value={name} what="service name" display={<span className="sr-only">{name}</span>} />
            <AiActions org={o.org.slug} prompt="analyze" />
            {d && <CopyForAI getText={() => serviceMarkdown(d, o.aiContext({ service: name }))} />}
            <ButtonLink href={o.href("/traces", { service: name })}>
              <Waypoints aria-hidden className="size-4" /> Traces
            </ButtonLink>
            <ButtonLink href={o.href("/logs", { service: name })}>
              <ScrollText aria-hidden className="size-4" /> Logs
            </ButtonLink>
          </div>
        }
      />
      <TimeRangePicker range={o.range} />
      {res.error && <LoadError title="Could not load the service" error={res.error} retry={res.reload} />}
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
        <Panel icon={<Gauge />} title="Requests and errors">
          <VolumeChart
            buckets={d?.buckets.map((b) => ({ t: b.t, count: b.requests, errors: b.errors }))}
            interval={d?.interval ?? 60}
            label={`Requests of ${name}`}
            noun="requests"
            onZoom={o.range.setAbsolute}
          />
        </Panel>
        <Panel icon={<Timer />} title="p95 duration">
          {d && (
            <LinesChart
              rows={d.buckets.map((b) => ({ t: b.t, p95: b.p95Ms }))}
              config={{ p95: { label: "p95", color: 1 } }}
              interval={d.interval}
              label={`p95 duration of ${name}`}
              format={fmtDuration}
              height={180}
            />
          )}
        </Panel>
      </div>
      {!!dash.data?.dashboards.length && <DashboardSections dashboards={dash.data.dashboards} />}
      <DataTable
        label="Operations"
        icon={<ListTree />}
        title="Operations"
        description="The 20 busiest request span names."
        rows={d?.operations ?? []}
        columns={opColumns}
        getRowId={(x) => x.name}
        state={d ? "ready" : res.state}
        pageSize={100}
        rowHref={(x) => opHref(x)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No requests in this range", description: "This service sent no server or consumer spans here." }}
      />
    </div>
  );
}
