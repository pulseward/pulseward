import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { ChevronDown, ChevronRight, ScrollText, X } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { EmptyState } from "@a31labs/rax/empty-state";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Input } from "@a31labs/rax/input";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { logMarkdown, logsMarkdown } from "./ai";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { Copyable } from "@/kernel/copy";
import {
  AttrList,
  capitalize,
  ClientSummary,
  FilterLink,
  LoadError,
  LoadMore,
  SEVERITIES,
  SeverityBadge,
  TimeRangePicker,
  timeFmt,
  useApi,
  useCursorList,
  useObserve,
  useParam,
  useQueryParam,
  VolumeChart,
} from "./lib";
import type { Histogram, LogRecord, ServiceSummary } from "./types";

const ALL = "*";

export function LogsPage() {
  const o = useObserve();
  const { params, set } = useParam();
  const [, setParams] = useSearchParams();
  const [text, setText, q] = useQueryParam("q");
  const severity = params.get("severity") ?? "";
  const service = params.get("service") ?? "";
  const traceId = params.get("traceId") ?? "";
  const attrs = params.getAll("attr");
  const [draft, setDraft] = useState("");

  const filters = { q, severity, service, traceId, attr: attrs };
  const list = useCursorList<LogRecord>(o.api("/logs", { ...filters, limit: "100" }), "logs");
  const hist = useApi<Histogram>(o.api("/logs/histogram", filters));
  const services = useApi<{ services: ServiceSummary[] }>(o.api("/services"));
  const [open, setOpen] = useState<string | null>(null);

  const filterHref = (key: string, value: string) => o.href("/logs", { attr: `${key}=${value}` });
  const addAttr = () => {
    const v = draft.trim();
    if (!/^[^=]+=.*$/.test(v) || attrs.includes(v)) return;
    setDraft("");
    setAttrParams([...attrs, v]);
  };
  function setAttrParams(next: string[]) {
    setParams((p) => {
      p.delete("attr");
      for (const a of next) p.append("attr", a);
      return p;
    });
  }

  const serviceItems = [{ value: ALL, label: "All services" }, ...(services.stale?.services ?? []).map((s) => ({ value: s.name, label: s.name }))];
  if (service && !serviceItems.some((s) => s.value === service)) serviceItems.push({ value: service, label: service });

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<ScrollText />}
        title="Logs"
        actions={<CopyForAI size="sm" getText={() => logsMarkdown(list.rows, o.aiContext({ query: q, severity, service, traceId, attr: attrs }))} />}
      />
      <div className="flex flex-col gap-3">
        <TimeRangePicker range={o.range} />
        <FilterBar query={text} onQueryChange={setText} placeholder="Search log bodies">
          <Select
            aria-label="Minimum severity"
            className="w-full sm:w-40"
            value={severity || ALL}
            onValueChange={(v) => set({ severity: v === ALL ? null : v })}
            items={[{ value: ALL, label: "All severities" }, ...SEVERITIES.map((s) => ({ value: s, label: `${capitalize(s)}+` }))]}
          />
          <Select aria-label="Service" className="w-full sm:w-48" value={service || ALL} onValueChange={(v) => set({ service: v === ALL ? null : v })} items={serviceItems} />
        </FilterBar>
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            addAttr();
          }}
        >
          <Input aria-label="Attribute filter" placeholder="key=value, e.g. http.route=/cart" className="min-w-0 flex-1 sm:max-w-80" value={draft} onChange={(e) => setDraft(e.target.value)} mono />
          <Button type="submit" disabled={!/^[^=]+=.*$/.test(draft.trim())}>
            Add filter
          </Button>
          {traceId && (
            <Button size="sm" variant="outline" onClick={() => set({ traceId: null })} aria-label={`Remove trace filter ${traceId}`}>
              trace {traceId.slice(0, 8)}… <X aria-hidden className="size-4" />
            </Button>
          )}
          {attrs.map((a) => (
            <Button key={a} size="sm" variant="outline" onClick={() => setAttrParams(attrs.filter((x) => x !== a))} aria-label={`Remove filter ${a}`}>
              <span className="max-w-60 truncate font-mono">{a}</span> <X aria-hidden className="size-4" />
            </Button>
          ))}
        </form>
      </div>
      <Panel>
        {hist.error ? (
          <LoadError title="Could not load the histogram" error={hist.error} retry={hist.reload} />
        ) : (
          <VolumeChart buckets={hist.stale?.buckets} interval={hist.stale?.interval ?? 60} label="Log volume" noun="logs" onZoom={o.range.setAbsolute} />
        )}
      </Panel>
      {list.error ? (
        <LoadError title="Could not load logs" error={list.error} retry={list.reload} />
      ) : list.state === "loading" && list.rows.length === 0 ? (
        <Panel flush>
          <div className="flex flex-col gap-2 p-4">
            {Array.from({ length: 6 }, (_, i) => (
              <Skeleton key={i} width="100%" />
            ))}
          </div>
        </Panel>
      ) : list.rows.length === 0 ? (
        <Panel>
          <EmptyState title="No logs in this range" description="Widen the time range or change the filters." />
        </Panel>
      ) : (
        <Panel flush title={`${list.rows.length.toLocaleString()}${list.next ? "+" : ""} log records`}>
          <ul className="m-0 list-none divide-y divide-line p-0" aria-label="Log records">
            {list.rows.map((l) => (
              <LogRow key={l.id} log={l} open={open === l.id} onToggle={() => setOpen(open === l.id ? null : l.id)} filterHref={filterHref} />
            ))}
          </ul>
        </Panel>
      )}
      <LoadMore list={list} />
    </div>
  );
}

/** One log line; expands in place to the full record. */
export function LogRow({ log: l, open, onToggle, filterHref }: { log: LogRecord; open: boolean; onToggle: () => void; filterHref: (k: string, v: string) => string }) {
  const o = useObserve();
  return (
    <li>
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        className="flex w-full cursor-pointer items-start gap-3 bg-transparent px-4 py-2 text-left text-ink hover:bg-surface-2 focus-visible:outline-offset-[-2px]"
      >
        {open ? <ChevronDown aria-hidden className="mt-0.5 size-4 shrink-0 text-ink-2" /> : <ChevronRight aria-hidden className="mt-0.5 size-4 shrink-0 text-ink-2" />}
        <span className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-start sm:gap-3">
          <span className="flex shrink-0 items-center gap-2">
            <time dateTime={l.timestamp} className="text-sm whitespace-nowrap text-ink-2 tabular-nums">
              {timeFmt.format(new Date(l.timestamp))}
            </time>
            <SeverityBadge n={l.severityNumber} text={l.severityText} />
            <span className="max-w-32 truncate text-sm text-ink-2">{l.service}</span>
          </span>
          <span className={open ? "min-w-0 font-mono text-sm break-all" : "min-w-0 truncate font-mono text-sm"}>{l.body}</span>
        </span>
      </button>
      {open && (
        <div className="flex flex-col gap-4 border-t border-line bg-surface-2 px-4 py-4 sm:pl-11">
          <div className="flex flex-wrap items-center gap-2">
            {l.traceId && (
              <Link to={o.href(`/traces/${l.traceId}`, l.spanId ? { span: l.spanId } : {})} className="rax-btn rax-btn--secondary rax-btn--sm">
                View trace
              </Link>
            )}
            <CopyForAI size="sm" getText={() => logMarkdown(l, o.aiContext())} />
          </div>
          <ClientSummary attrs={l.attributes} resource={l.resource} info={l.client} filterHref={filterHref} />
          {l.bodyJson != null && <CodeBlock title="Body" language="json" code={JSON.stringify(l.bodyJson, null, 2)} wrap />}
          <KeyValueList
            className="break-all"
            items={[
              { key: "Time", value: l.timestamp, mono: true },
              { key: "Observed", value: l.observedAt, mono: true },
              { key: "Severity", value: `${l.severityText || "-"} (${l.severityNumber})` },
              { key: "Service", value: <Copyable value={l.service} what="service name" display={<FilterLink to={o.href("/logs", { service: l.service })}>{l.service}</FilterLink>} /> },
              { key: "Environment", value: l.environment || "-" },
              { key: "Scope", value: l.scope || "-" },
              {
                key: "Trace ID",
                mono: true,
                value: l.traceId ? <Copyable value={l.traceId} what="trace ID" mono display={<FilterLink to={o.href(`/traces/${l.traceId}`, l.spanId ? { span: l.spanId } : {})}>{l.traceId}</FilterLink>} /> : "-",
              },
              { key: "Span ID", mono: true, value: l.spanId ? <Copyable value={l.spanId} what="span ID" mono /> : "-" },
            ]}
          />
          <section className="flex flex-col gap-2">
            <h3 className="m-0 text-sm font-semibold text-ink-2">Attributes</h3>
            <AttrList attrs={l.attributes} filterHref={filterHref} />
          </section>
          <section className="flex flex-col gap-2">
            <h3 className="m-0 text-sm font-semibold text-ink-2">Resource</h3>
            <AttrList attrs={l.resource} filterHref={filterHref} />
          </section>
        </div>
      )}
    </li>
  );
}
