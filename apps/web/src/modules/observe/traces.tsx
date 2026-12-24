// SPDX-License-Identifier: AGPL-3.0-only

import { useLocation, useNavigate, useSearchParams } from "react-router";
import { ButtonLink } from "@a31labs/rax/button";
import { FilterChips } from "@a31labs/rax/chip-group";
import { Panel } from "@a31labs/rax/panel";
import { clip } from "@/kernel/format";
import { ExportMenu, GroupByPicker, TopValues } from "./explore";
import { Waypoints } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Select } from "@a31labs/rax/select";
import { tracesMarkdown } from "./ai";
import { SavedViews } from "./views";
import { Copyable } from "@/kernel/copy";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { fmt, fmtDuration, LoadMore, serviceItems, TimeRangePicker, timeFmt, traceAlertFilters, useApi, useCursorList, useObserve, useParam, useQueryParam, withProject } from "./lib";
import type { FieldList, ServiceSummary, TopField, TraceSummary } from "./types";

/** Built-in fields of spans for Group by (logtools.go spanFields). */
const SPAN_FIELDS = [
  { value: "service.name", label: "Service" },
  { value: "name", label: "Span name" },
  { value: "status", label: "Status" },
];


const buildTraceColumns = (o: { allProjects: boolean }): Column<TraceSummary>[] => withProject(o, [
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
          {(t.services?.length ?? 0) > 1 && ` +${t.services.length - 1}`} · <Copyable value={t.traceId} what="trace ID" display={t.traceId.slice(0, 8)} mono />
        </span>
      </span>
    ),
  },
  { id: "status", header: "Status", hideable: true, sortValue: (t) => t.errorCount, firstSort: "desc", cell: (t) => (t.errorCount > 0 ? <Badge tone="danger">{t.errorCount === 1 ? "1 error" : `${t.errorCount} errors`}</Badge> : <Badge tone="ok">OK</Badge>) },
  { id: "duration", header: "Duration", numeric: true, hideable: true, sortValue: (t) => t.durationMs, firstSort: "desc", cell: (t) => fmtDuration(t.durationMs) },
  { id: "spans", hideBelow: "sm", header: "Spans", numeric: true, hideable: true, sortValue: (t) => t.spanCount, firstSort: "desc", cell: (t) => fmt(t.spanCount) },
  { id: "start", header: "Start", hideable: true, sortValue: (t) => t.start, firstSort: "desc", cell: (t) => <time dateTime={t.start} className="whitespace-nowrap">{timeFmt.format(new Date(t.start))}</time> },
]);
// Two fixed variants, built once: a new columns array per render makes DataTable rebuild its row models.
const traceColumnSets = { true: buildTraceColumns({ allProjects: true }), false: buildTraceColumns({ allProjects: false }) };
export const traceColumns = (o: { allProjects: boolean }) => traceColumnSets[`${o.allProjects}`];

/** Trace list. Filters and the time range live in the URL. */
export function TracesPage() {
  const o = useObserve();
  const navigate = useNavigate();
  const { params, set } = useParam();
  const [, setParams] = useSearchParams();
  const [text, setText, q] = useQueryParam("q");
  const [minText, setMinText, minDuration] = useQueryParam("minDuration");
  const service = params.get("service") ?? "";
  const status = params.get("status") ?? "";
  const attr = params.getAll("attr");
  // Span filters (Services links set them): one span of the trace matches them with service, status and attr.
  const spanName = params.get("spanName") ?? "";
  const spanKind = params.get("spanKind") ?? "";
  const filters = { q, service, status, minDuration: /^\d+(\.\d+)?$/.test(minDuration) ? minDuration : "", attr, spanName, spanKind };
  const minBad = !/^(\d+(\.\d*)?)?$/.test(minText.trim()); // ignored by the filter above: say so
  const list = useCursorList<TraceSummary>(o.api("/traces", filters), "traces");
  const services = useApi<{ services: ServiceSummary[] }>(o.api("/services"));
  const groupBy = params.get("groupBy") ?? "";
  const fields = useApi<FieldList>(o.api("/spans/fields", { service, attr }));
  const top = useApi<TopField>(groupBy ? o.api("/spans/top", { ...filters, field: groupBy }) : null);
  const { pathname } = useLocation();
  const trace = traceAlertFilters(params);
  const alertLink = { filters: trace.filters, dropped: trace.dropped.join(",") || undefined, origin: "traces" };
  // Spans have filters for the service, span name, error status and attributes; other statuses none.
  const valueHref = (v: string | null) => {
    if (v === null || (groupBy === "status" && v !== "error")) return undefined;
    const p = new URLSearchParams(params);
    p.delete("cursor");
    if (groupBy === "service.name") p.set("service", v);
    else if (groupBy === "name") p.set("spanName", v);
    else if (groupBy === "status") p.set("status", v);
    else if (!attr.includes(`${groupBy}=${v}`)) p.append("attr", `${groupBy}=${v}`);
    return `${pathname}?${p}`;
  };

  return (
    <div className="flex flex-col gap-4">
      <PageHeader icon={<Waypoints />} title="Traces" actions={
          <div className="flex flex-wrap items-center gap-2">
            <SavedViews page="traces" />
            {o.can("observe.alerts.manage") && (
              <ButtonLink href={o.href("/alerts", { signal: "spans", ...alertLink, project: o.project?.slug })} variant="outline">
                Create alert
              </ButtonLink>
            )}
            <AiActions org={o.org.slug} prompt="analyze" />
            <CopyForAI getText={() => tracesMarkdown(list.rows, o.aiContext(filters))} />
          </div>
        }
      />
      <FilterBar query={text} onQueryChange={setText} placeholder="Search root span names" active={[o.range.param || o.range.absolute, service, status, minText].filter(Boolean).length}>
        <TimeRangePicker range={o.range} />
        <Select aria-label="Service" className="w-[calc(50%-6px)] sm:w-48" value={service} onValueChange={(v) => set({ service: v || null })} items={serviceItems(services.stale?.services, service)} />
        <Select
          aria-label="Status"
          className="w-[calc(50%-6px)] sm:w-36"
          value={status}
          onValueChange={(v) => set({ status: v || null })}
          items={[
            { value: "", label: "All statuses" },
            { value: "error", label: "With errors" },
            { value: "ok", label: "Without errors" },
          ]}
        />
        <div className="flex w-full flex-col gap-1 sm:w-28">
          <Input
            aria-label="Minimum duration (ms)"
            placeholder="Min ms"
            inputMode="decimal"
            value={minText}
            onChange={(e) => setMinText(e.target.value)}
            aria-invalid={minBad || undefined}
            aria-describedby={minBad ? "traces-min-error" : undefined}
          />
          {minBad && (
            <p id="traces-min-error" className="m-0 text-sm text-danger-ink">
              Enter a number of milliseconds.
            </p>
          )}
        </div>
        <GroupByPicker value={groupBy} onChange={(v) => set({ groupBy: v || null })} builtins={SPAN_FIELDS} fields={fields.stale} />
        <FilterChips
          items={[
            ...(spanName ? [{ value: "spanName", label: clip(`span name = ${spanName}`) }] : []),
            ...(spanKind ? [{ value: "spanKind", label: `span kind: ${spanKind.replaceAll(",", ", ")}` }] : []),
            ...attr.map((a) => ({ value: a, label: clip(a) })),
          ]}
          onRemove={(a) => setParams((p) => {
            p.delete("cursor");
            if (a === "spanName" || a === "spanKind") {
              p.delete(a);
              return p;
            }
            p.delete("attr");
            for (const x of attr) if (x !== a) p.append("attr", x);
            return p;
          })}
        />
        <ExportMenu href={(format) => o.api("/traces/export", { ...filters, format })} />
      </FilterBar>
      {groupBy && (
        <Panel title={`Spans by ${groupBy}`} description="Counts every span matching the filters, not only root spans.">
          <TopValues top={top.stale} error={top.error} retry={top.reload} noun="spans" valueHref={valueHref} onZoom={o.range.setAbsolute} />
        </Panel>
      )}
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
        empty={{ title: "No traces in this range", description: "Traces are listed by their root span, or by their first server or consumer span while the root is missing. Widen the time range or change the filters." }}
      />
      <LoadMore list={list} />
    </div>
  );
}
