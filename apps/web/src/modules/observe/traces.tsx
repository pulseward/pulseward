import { useNavigate } from "react-router";
import { ButtonLink } from "@a31labs/rax/button";
import { Waypoints } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Select } from "@a31labs/rax/select";
import { tracesMarkdown } from "./ai";
import { SavedViews } from "./views";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { alertFilters, fmt, fmtDuration, LoadMore, serviceItems, TimeRangePicker, timeFmt, useApi, useCursorList, useObserve, useParam, useQueryParam, withProject } from "./lib";
import type { ServiceSummary, TraceSummary } from "./types";

const ALL = "*";

export const traceColumns = (o: { allProjects: boolean }): Column<TraceSummary>[] => withProject(o, [
  {
    id: "root",
    header: "Trace",
    sortValue: (t) => t.rootName,
    cell: (t) => (
      <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
        <span className="truncate" title={t.rootName}>
          {t.rootName}
        </span>
        <span className="truncate text-sm font-normal text-ink-2">
          {t.service}
          {t.services.length > 1 && ` +${t.services.length - 1}`} · <span className="font-mono">{t.traceId.slice(0, 8)}</span>
        </span>
      </span>
    ),
  },
  { id: "status", header: "Status", hideable: true, sortValue: (t) => t.errorCount, firstSort: "desc", cell: (t) => (t.errorCount > 0 ? <Badge tone="danger">{t.errorCount === 1 ? "1 error" : `${t.errorCount} errors`}</Badge> : <Badge tone="ok">OK</Badge>) },
  { id: "duration", header: "Duration", numeric: true, hideable: true, sortValue: (t) => t.durationMs, firstSort: "desc", cell: (t) => fmtDuration(t.durationMs) },
  { id: "spans", header: "Spans", numeric: true, hideable: true, sortValue: (t) => t.spanCount, firstSort: "desc", cell: (t) => fmt(t.spanCount) },
  { id: "start", header: "Start", hideable: true, sortValue: (t) => t.start, firstSort: "desc", cell: (t) => <time dateTime={t.start} className="whitespace-nowrap">{timeFmt.format(new Date(t.start))}</time> },
]);

/** Trace list. Filters and the time range live in the URL. */
export function TracesPage() {
  const o = useObserve();
  const navigate = useNavigate();
  const { params, set } = useParam();
  const [text, setText, q] = useQueryParam("q");
  const [minText, setMinText, minDuration] = useQueryParam("minDuration");
  const service = params.get("service") ?? "";
  const status = params.get("status") ?? "";
  const attr = params.getAll("attr");
  const filters = { q, service, status, minDuration: /^\d+(\.\d+)?$/.test(minDuration) ? minDuration : "", attr };
  const list = useCursorList<TraceSummary>(o.api("/traces", filters), "traces");
  const services = useApi<{ services: ServiceSummary[] }>(o.api("/services"));

  return (
    <div className="flex flex-col gap-4">
      <PageHeader icon={<Waypoints />} title="Traces" actions={
          <div className="flex flex-wrap items-center gap-2">
            <SavedViews page="traces" />
            {o.project && o.canIn(o.project.slug, "observe.alerts.manage") && (
              <ButtonLink href={o.href("/alerts", { signal: "spans", filters: alertFilters(params) })} variant="outline" size="sm">
                Create alert
              </ButtonLink>
            )}
            <CopyForAI size="sm" getText={() => tracesMarkdown(list.rows, o.aiContext(filters))} />
          </div>
        }
      />
      <FilterBar query={text} onQueryChange={setText} placeholder="Search root span names">
        <TimeRangePicker range={o.range} />
        <Select aria-label="Service" className="w-full sm:w-48" value={service || ALL} onValueChange={(v) => set({ service: v === ALL ? null : v })} items={serviceItems(services.stale?.services, service)} />
        <Select
          aria-label="Status"
          className="w-full sm:w-36"
          value={status || ALL}
          onValueChange={(v) => set({ status: v === ALL ? null : v })}
          items={[
            { value: ALL, label: "Any status" },
            { value: "error", label: "With errors" },
            { value: "ok", label: "Without errors" },
          ]}
        />
        <Input aria-label="Minimum duration (ms)" placeholder="Min ms" inputMode="decimal" className="w-full sm:w-28" value={minText} onChange={(e) => setMinText(e.target.value)} />
      </FilterBar>
      <DataTable
        label="Traces"
        rows={list.rows}
        columns={traceColumns(o)}
        getRowId={(t) => t.traceId}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(t) => o.href(`/traces/${t.traceId}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No traces in this range", description: "Traces are listed once their root span has arrived. Widen the time range or change the filters." }}
      />
      <LoadMore list={list} />
    </div>
  );
}
