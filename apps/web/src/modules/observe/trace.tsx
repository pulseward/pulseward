// SPDX-License-Identifier: AGPL-3.0-only

import { memo, useEffect, useMemo, useRef, useState, type CSSProperties, type MouseEvent } from "react";
import { ButtonLink } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { useParams } from "react-router";
import {
  Bug,
  Clock,
  Layers,
  ScrollText,
  TriangleAlert,
  Waypoints,
} from "lucide-react";
import { EmptyState } from "@a31labs/rax/empty-state";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Spinner } from "@a31labs/rax/spinner";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { Timeline } from "@a31labs/rax/timeline";
import { ApiError, withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { spanTree, traceMarkdown } from "./ai";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { AiActions } from "@/kernel/ai-actions";
import { Copyable } from "@/kernel/copy";
import {
  AttrList,
  DETAIL_KV,
  RawToggle,
  ClientSummary,
  FilterLink,
  fmt,
  fmtDuration,
  LoadError,
  SPAN_KINDS,
  SpanStatusBadge,
  timeFmt,
  useApi,
  useObserve,
  useParam,
} from "./lib";
import { LogRow } from "./logs";
import type { LogPage, Span, TraceDetail } from "./types";

const validTrace = (s: string | undefined) =>
  s && /^[0-9a-f]{32}$/.test(s) ? s : null;

/** One waterfall row; memoized, so selecting a span re-renders only the two rows that change. */
const SpanRow = memo(function SpanRow({ span: s, depth, t0, total, current }: { span: Span; depth: number; t0: number; total: number; current: boolean }) {
  const left = ((Date.parse(s.start) - t0) / total) * 100;
  const width = Math.max((s.durationMs / total) * 100, 0.3);
  return (
    <li className="[contain-intrinsic-size:auto_41px] [content-visibility:auto]">
      <button
        type="button"
        aria-current={current || undefined}
        data-span={s.spanId}
        className={`grid w-full cursor-pointer grid-cols-1 gap-1 border-0 border-b border-line px-4 py-2 text-left text-ink focus-visible:outline-offset-[-2px] sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] sm:items-center sm:gap-4 ${current ? "bg-accent-soft" : "bg-transparent hover:bg-surface-2"}`}
      >
        <span
          className="flex min-w-0 items-center gap-2 pl-[calc(var(--indent)*6px)] sm:pl-[calc(var(--indent)*12px)]"
          style={{ "--indent": `${Math.min(depth, 12)}` } as CSSProperties}
        >
          <span
            className="truncate text-sm font-semibold"
            title={s.name}
          >
            {s.name}
          </span>
          <span className="max-w-[40%] min-w-0 shrink-0 truncate text-sm text-ink-2" title={s.service}>
            {s.service}
          </span>
          {s.statusCode === 2 && (
            <TriangleAlert
              aria-label="Error"
              className="size-4 shrink-0 text-danger"
            />
          )}
        </span>
        <span className="flex items-center gap-3">
          <span
            className="relative h-3 flex-1 rounded-badge bg-surface-3"
            aria-hidden
          >
            <span
              className={`absolute inset-y-0 rounded-badge ${s.statusCode === 2 ? "bg-danger" : "bg-chart-1"}`}
              style={{
                left: `${Math.min(left, 99.7)}%`,
                width: `${Math.min(width, 100 - Math.min(left, 99.7))}%`,
              }}
            />
          </span>
          <span className="w-16 shrink-0 text-right text-sm text-ink-2 tabular-nums">
            {fmtDuration(s.durationMs)}
          </span>
        </span>
      </button>
    </li>
  );
});

/** Trace detail: waterfall, the selected span (`?span=` in the URL) and the trace's logs. */
export function TracePage() {
  const o = useObserve();
  const { can, moduleEnabled, environment } = useTenant();
  const traceId = validTrace(useParams().traceId);
  const { params, set } = useParam();
  const res = useApi<TraceDetail>(
    traceId && o.api(`/traces/${traceId}`, { from: null, to: null }),
  );
  // Once per trace, not per click (a trace has up to 10,000 spans).
  const { spans, tree, t0, t1 } = useMemo(() => {
    const spans = res.data?.spans ?? [];
    let t0 = Infinity;
    let t1 = -Infinity;
    for (const s of spans) {
      t0 = Math.min(t0, Date.parse(s.start));
      t1 = Math.max(t1, Date.parse(s.end));
    }
    return spans.length ? { spans, tree: spanTree(spans), t0, t1 } : { spans, tree: [], t0: 0, t1: 0 };
  }, [res.data]);
  // A span picked by click (not `?span=` on load) whose details sit below the viewport, as on
  // phones under a long waterfall: bring the details into view.
  const details = useRef<HTMLDivElement>(null);
  const clicked = useRef(false);
  const spanParam = params.get("span");
  useEffect(() => {
    if (!clicked.current) return;
    clicked.current = false;
    const el = details.current;
    if (el && el.getBoundingClientRect().top > window.innerHeight) el.scrollIntoView({ behavior: "smooth", block: "start" });
  }, [spanParam]);
  const logs = useApi<LogPage>(
    traceId && spans.length
      ? o.api("/logs", {
          traceId,
          from: new Date(t0 - 3600e3).toISOString(),
          to: new Date(t1 + 3600e3).toISOString(),
          limit: "200",
        })
      : null,
  );
  const [openLog, setOpenLog] = useState<string | null>(null);
  const crumbs = [
    { label: "Traces", href: o.href("/traces") },
    { label: traceId ? traceId.slice(0, 8) : "Trace" },
  ];

  if (!traceId || (res.error instanceof ApiError && res.error.status === 404))
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Waypoints />} title="Trace" breadcrumbs={crumbs} />
        <Panel>
          <EmptyState
            title="Trace not found"
            description="It may be past the retention period, or it belongs to another project."
            action={
              <ButtonLink href={o.href("/traces")} variant="primary">
                Back to traces
              </ButtonLink>
            }
          />
        </Panel>
      </div>
    );
  if (res.error)
    return (
      <LoadError
        title="Could not load the trace"
        error={res.error}
        retry={res.reload}
      />
    );
  if (!res.data)
    return (
      <div className="grid place-items-center py-16">
        <Spinner />
      </div>
    );

  const root = tree[0]?.span;
  const selected = spans.find((s) => s.spanId === params.get("span")) ?? root;
  const errors = spans.filter((s) => s.statusCode === 2).length;
  const firstError = tree.find((x) => x.span.statusCode === 2)?.span;
  const services = new Set(spans.map((s) => s.service));
  const total = Math.max(t1 - t0, 1);
  // The API lists the newest logs first; the panel reads oldest first, like the waterfall.
  const logRows = [...(logs.data?.logs ?? [])].reverse();
  const logsRange = { from: new Date(t0 - 3600e3).toISOString(), to: new Date(t1 + 3600e3).toISOString(), range: null };
  const logsHref = o.href("/logs", { traceId, ...logsRange });
  // Span attributes filter the traces, log attributes the logs.
  const spanFilterHref = (key: string, value: string) => o.href("/traces", { attr: `${key}=${value}` });
  const filterHref = (key: string, value: string) =>
    o.href("/logs", { attr: `${key}=${value}` });

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Waypoints />}
        title={root?.name ?? "Trace"}
        breadcrumbs={crumbs}
        description={<Copyable value={traceId} what="trace ID" mono />}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            {can("errors.overview.view") &&
              (moduleEnabled?.("errors") ?? true) && (
                <ButtonLink
                  href={withQuery(`/${o.org.slug}/errors/issues`, {
                    q: `trace:${traceId}`,
                    project: o.project?.slug,
                    env: environment,
                  })}
                >
                  <Bug aria-hidden className="size-4" /> Errors in this trace
                </ButtonLink>
              )}
            <AiActions org={o.org.slug} prompt="fix" target={`trace:${traceId}`} alternate />
            <CopyForAI
              getText={() =>
                traceMarkdown(traceId, spans, logRows, {
                  ...o.aiContext({ trace: traceId }),
                  // The trace's own time span, not the page's range.
                  from: new Date(t0).toISOString(),
                  to: new Date(t1).toISOString(),
                }, res.data?.total)
              }
            />
          </div>
        }
      />
      <StatGrid separate>
        <Stat
          label="Duration"
          value={fmtDuration(t1 - t0 || (root?.durationMs ?? 0))}
          hint={timeFmt.format(new Date(t0))}
          icon={<Clock />}
        />
        <Stat
          label="Spans"
          value={fmt(spans.length)}
          hint={`${services.size} ${services.size === 1 ? "service" : "services"}`}
          icon={<Layers />}
        />
        <Stat
          label="Errors"
          value={fmt(errors)}
          href={
            errors && firstError
              ? o.href(`/traces/${traceId}`, { span: firstError.spanId })
              : undefined
          }
          hint="spans with error status"
          icon={<TriangleAlert />}
          iconTone={errors ? "danger" : "neutral"}
        />
      </StatGrid>
      <Panel
        flush
        icon={<Waypoints />}
        title="Waterfall"
        description={
          spans.length < res.data.total ? `Showing the first ${fmt(spans.length)} of ${fmt(res.data.total)} spans.` : undefined
        }
      >
        {/* One click handler for all rows (data-span), so the memoized rows take no callback. */}
        <ul className="m-0 list-none p-0" aria-label="Spans" onClick={(e: MouseEvent) => {
          const id = (e.target as HTMLElement).closest<HTMLElement>("[data-span]")?.dataset.span;
          if (!id || id === spanParam) return;
          clicked.current = true;
          set({ span: id }, true);
        }}>
          {tree.map(({ span: s, depth }) => (
            <SpanRow key={s.spanId} span={s} depth={depth} t0={t0} total={total} current={s.spanId === selected?.spanId} />
          ))}
        </ul>
      </Panel>
      {selected && (
        <div ref={details}>
          <SpanDetails span={selected} filterHref={spanFilterHref} inTrace={(id) => spans.some((x) => x.spanId === id)} />
        </div>
      )}
      <Panel
        flush
        icon={<ScrollText />}
        title="Logs of this trace"
        description={
          logs.data && logRows.length >= 200
            ? "The last 200 log lines, oldest first. Open in Logs for all of them."
            : logRows.length > 1
              ? "Oldest first."
              : undefined
        }
        actions={
          <ButtonLink href={logsHref} size="sm" variant="ghost">
            Open in Logs
          </ButtonLink>
        }
      >
        {logs.error ? (
          <div className="p-4">
            <LoadError
              title="Could not load the logs"
              error={logs.error}
              retry={logs.reload}
            />
          </div>
        ) : !logs.data ? (
          <div className="grid place-items-center py-8">
            <Spinner />
          </div>
        ) : logRows.length === 0 ? (
          <p className="m-0 p-4 text-sm text-ink-2">
            No logs carry this trace ID.
          </p>
        ) : (
          <ul
            className="m-0 list-none divide-y divide-line p-0"
            aria-label="Logs of this trace"
          >
            {logRows.map((l) => (
              <LogRow
                key={l.id}
                log={l}
                open={openLog === l.id}
                onToggle={(id) => setOpenLog(openLog === id ? null : id)}
                filterHref={filterHref}
              />
            ))}
          </ul>
        )}
      </Panel>
    </div>
  );
}

function SpanDetails({
  span: s,
  filterHref,
  inTrace,
}: {
  span: Span;
  filterHref: (k: string, v: string) => string;
  /** Whether a span of this ID was loaded (the parent may not have arrived). */
  inTrace: (spanId: string) => boolean;
}) {
  const o = useObserve();
  const [raw, setRaw] = useState(false);
  return (
    <Panel
      title={s.name}
      description={`${SPAN_KINDS[s.kind] ?? "Unspecified"} span of ${s.service}`}
      actions={
        <>
          <SpanStatusBadge code={s.statusCode} />
          <RawToggle raw={raw} onChange={setRaw} />
        </>
      }
    >
      {raw ? (
        <CodeBlock
          title="Span"
          language="json"
          code={JSON.stringify(s, null, 2)}
          wrap
        />
      ) : (
        <div className="flex flex-col gap-6">
          <ClientSummary
            org={o.org.slug}
            attrs={s.attributes}
            resource={s.resource}
            info={s.client}
            filterHref={filterHref}
          />
          <KeyValueList
            className={DETAIL_KV}
            items={[
              { key: "Project", value: s.project },
              { key: "Duration", value: fmtDuration(s.durationMs) },
              { key: "Start", value: s.start, mono: true },
              {
                key: "Status",
                value: s.statusMessage
                  ? `${["Unset", "OK", "Error"][s.statusCode]}: ${s.statusMessage}`
                  : ["Unset", "OK", "Error"][s.statusCode],
              },
              {
                key: "Service",
                value: (
                  <Copyable
                    value={s.service}
                    what="service name"
                    display={
                      <FilterLink
                        to={o.href(
                          `/services/${encodeURIComponent(s.service)}`,
                        )}
                      >
                        {s.service}
                      </FilterLink>
                    }
                  />
                ),
              },
              {
                key: "Span ID",
                value: <Copyable value={s.spanId} what="span ID" mono />,
                mono: true,
              },
              {
                key: "Parent",
                value: s.parentSpanId ? (
                  <Copyable
                    value={s.parentSpanId}
                    what="parent span ID"
                    mono
                    display={
                      inTrace(s.parentSpanId) ? (
                        <FilterLink to={o.href(`/traces/${s.traceId}`, { span: s.parentSpanId })} label="Show the parent span">
                          {s.parentSpanId}
                        </FilterLink>
                      ) : undefined
                    }
                  />
                ) : (
                  "-"
                ),
                mono: true,
              },
              {
                key: "Trace ID",
                value: <Copyable value={s.traceId} what="trace ID" mono />,
                mono: true,
              },
              { key: "Scope", value: s.scope || "-" },
              { key: "Environment", value: s.environment || "-" },
            ]}
          />
          <section className="flex flex-col gap-2">
            <h3 className="m-0 text-sm font-semibold text-ink-2">Attributes</h3>
            <AttrList attrs={s.attributes} filterHref={filterHref} />
          </section>
          {s.events.length > 0 && (
            <section className="flex flex-col gap-2">
              <h3 className="m-0 text-sm font-semibold text-ink-2">Events</h3>
              <Timeline
                items={s.events.map((e, i) => ({
                  id: String(i),
                  // Exception events (OTel semantic conventions) name their type; message and stack are in the attributes.
                  title:
                    e.name === "exception" && e.attributes["exception.type"]
                      ? `Exception: ${String(e.attributes["exception.type"])}`
                      : e.name,
                  time: timeFmt.format(new Date(e.time)),
                  tone:
                    e.name === "exception"
                      ? ("danger" as const)
                      : ("neutral" as const),
                  description: Object.keys(e.attributes).length ? (
                    <AttrList attrs={e.attributes} />
                  ) : undefined,
                }))}
              />
            </section>
          )}
          {s.links.length > 0 && (
            <section className="flex flex-col gap-2">
              <h3 className="m-0 text-sm font-semibold text-ink-2">Links</h3>
              <ul
                className="m-0 flex list-none flex-col gap-3 p-0"
                aria-label="Span links"
              >
                {s.links.map((l, i) => (
                  <li key={i} className="flex flex-col gap-1">
                    <Copyable
                      value={l.traceId}
                      what="linked trace ID"
                      mono
                      display={
                        <FilterLink
                          to={o.href(
                            `/traces/${l.traceId}`,
                            l.spanId ? { span: l.spanId } : {},
                          )}
                          label="Open the linked trace"
                        >
                          trace {l.traceId.slice(0, 8)} · span{" "}
                          {l.spanId.slice(0, 8)}
                        </FilterLink>
                      }
                    />
                    {Object.keys(l.attributes ?? {}).length > 0 && (
                      <AttrList attrs={l.attributes} />
                    )}
                  </li>
                ))}
              </ul>
            </section>
          )}
          <section className="flex flex-col gap-2">
            <h3 className="m-0 text-sm font-semibold text-ink-2">Resource</h3>
            <AttrList attrs={s.resource} filterHref={filterHref} />
          </section>
        </div>
      )}
    </Panel>
  );
}
