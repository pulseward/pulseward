// SPDX-License-Identifier: AGPL-3.0-only

import { memo, useCallback, useEffect, useState } from "react";
import { useLocation, useSearchParams } from "react-router";
import {
  ChevronDown,
  ChevronRight,
  CircleHelp,
  Plus,
  ScrollText,
  X,
} from "lucide-react";
import { FilterChips } from "@a31labs/rax/chip-group";
import { Badge } from "@a31labs/rax/badge";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Accordion } from "@a31labs/rax/accordion";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Popover } from "@a31labs/rax/popover";
import { Select } from "@a31labs/rax/select";
import { Switch } from "@a31labs/rax/switch";
import { api, withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { ListSkeleton } from "@/kernel/data";
import { SavedViews } from "./views";
import { logMarkdown, logsMarkdown } from "./ai";
import { AiActions } from "@/kernel/ai-actions";
import { mcpTarget } from "@/kernel/mcp";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { Copyable, useCopy } from "@/kernel/copy";
import { contextPath, LogContextView, logHref } from "./log-context";
import { ExportMenu, GroupByPicker, TopValues } from "./explore";
import {
  AttrList,
  DETAIL_KV,
  RawToggle,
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
  serviceItems,
  alertFilters,
  VolumeChart,
} from "./lib";
import { clip } from "@/kernel/format";
import type {
  FieldList,
  Histogram,
  LogContext,
  LogPage,
  LogRecord,
  ServiceSummary,
  TopField,
} from "./types";

/** Built-in fields of logs for Group by (logtools.go logFields). */
const LOG_FIELDS = [
  { value: "service.name", label: "Service" },
  { value: "severity", label: "Severity" },
];

/** `key="value"` added to a search (an OR search grouped first, so the condition applies to all of it). */
export function withCondition(q: string, cond: string) {
  if (!q) return cond;
  return /\bOR\b/.test(q) ? `(${q}) ${cond}` : `${q} ${cond}`;
}

/** One attribute condition of the attr filter (search.go): key=value, key!=value, key>N, key>=N, key<N, key<=N or key:*. */
const ATTR_RE = /^[^\s=!<>]+(?:(?:!=|>=|<=|=|>|<).*|:\*)$/;

const SEARCH_HELP: [string, string][] = [
  ["timeout", "the body contains the word (any case)"],
  ['"connection reset"', "the body contains the phrase"],
  ["a b", "both (same as a AND b)"],
  ["a OR b", "either; ( ) groups"],
  ["-a  or  NOT a", "excludes"],
  [
    "key=value  key!=value",
    "a record or resource attribute equals, or differs or is missing",
  ],
  ["key>500  >=  <  <=", "numeric comparison"],
  ["key:*", "the attribute exists"],
  ['"id=1"', "quote text with = or other operators to search the body"],
];

function SearchHelp() {
  return (
    <Popover
      aria-label="Search syntax"
      trigger={
        <IconButton
          label="Search syntax"
          icon={<CircleHelp aria-hidden />}
          variant="ghost"
        />
      }
    >
      <div className="flex w-96 max-w-[calc(100vw-48px)] flex-col gap-2 text-sm">
        <p className="m-0 font-semibold">Search syntax</p>
        <dl className="m-0 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
          {SEARCH_HELP.map(([q, what]) => (
            <div key={q} className="contents">
              <dt className="font-mono whitespace-pre">{q}</dt>
              <dd className="m-0 text-ink-2">{what}</dd>
            </div>
          ))}
        </dl>
        <p className="m-0 text-ink-2">
          Free text searches the body only. The attribute filter beside the
          search takes one key condition.
        </p>
      </div>
    </Popover>
  );
}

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
  const [attrBad, setAttrBad] = useState(false); // Enter on a filter that is not key=value, key>N or key:*

  const filters = { q, severity, service, traceId, attr: attrs };
  const list = useCursorList<LogRecord>(
    o.api("/logs", { ...filters, limit: "100" }),
    "logs",
  );
  const hist = useApi<Histogram>(o.api("/logs/histogram", filters));
  const services = useApi<{ services: ServiceSummary[] }>(o.api("/services"));
  const [open, setOpen] = useState<string | null>(null);
  const [live, setLive] = useState(false);
  const tail = useLiveTail(
    live,
    o.api("/logs", { ...filters, from: null, to: null, limit: "100" }),
  );
  const fields = useApi<FieldList>(
    live ? null : o.api("/logs/fields", filters),
  );
  const rows = live ? tail.rows : list.rows;
  const groupBy = params.get("groupBy") ?? "";
  const top = useApi<TopField>(
    groupBy ? o.api("/logs/top", { ...filters, field: groupBy }) : null,
  );
  const { pathname } = useLocation();
  // The current page with changed parameters (filters keep the rest of the URL).
  const hrefWith = (changes: Record<string, string>) => {
    const p = new URLSearchParams(params);
    for (const [k, v] of Object.entries(changes)) p.set(k, v);
    p.delete("cursor");
    return `${pathname}?${p}`;
  };
  const valueHref = (v: string | null) => {
    if (groupBy === "service.name") return v ? hrefWith({ service: v }) : undefined;
    if (groupBy === "severity")
      return v && v !== "unset" ? hrefWith({ severity: v }) : undefined;
    if (v === null) return hrefWith({ q: withCondition(q, `-${groupBy}:*`) });
    if (v.includes('"')) return undefined;
    return hrefWith({ q: withCondition(q, `${groupBy}="${v}"`) });
  };
  const linkId = params.get("log");
  const linkAt = params.get("at");
  const linked = useApi<LogContext>(
    linkId && linkAt
      ? contextPath(o, { id: linkId, timestamp: linkAt }, 0, 0)
      : null,
  );
  const closeLinked = () => set({ log: null, at: null });

  // Stable between renders (LogRow is memoized, the live tail re-renders every 2 s): o.href's inputs all show in its result.
  const hrefKey = o.href("/logs");
  // eslint-disable-next-line react-hooks/exhaustive-deps -- hrefKey covers o.href's inputs
  const filterHref = useCallback((key: string, value: string) => o.href("/logs", { attr: `${key}=${value}` }), [hrefKey]);
  const toggle = useCallback((id: string) => setOpen((cur) => (cur === id ? null : id)), []);
  const addAttr = () => {
    const v = draft.trim();
    setAttrBad(v !== "" && !ATTR_RE.test(v));
    if (!ATTR_RE.test(v) || attrs.includes(v)) return;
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

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<ScrollText />}
        title="Logs"
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Switch
              label="Live tail"
              checked={live}
              onCheckedChange={setLive}
            />
            <SavedViews page="logs" />
            {o.can("observe.alerts.manage") && (
              <ButtonLink
                href={o.href("/alerts", {
                  signal: "logs",
                  filters: alertFilters(params),
                  project: o.project?.slug,
                })}
                variant="outline"
              >
                Create alert
              </ButtonLink>
            )}
            <AiActions org={o.org.slug} prompt="analyze" />
            <CopyForAI
              getText={() =>
                logsMarkdown(
                  rows,
                  o.aiContext({
                    query: q,
                    severity,
                    service,
                    traceId,
                    attr: attrs,
                  }),
                )
              }
            />
          </div>
        }
      />
      <FilterBar
        query={text}
        onQueryChange={setText}
        placeholder='Search: words, "phrase", -word, a OR b, key=value'
        searchLabel="Search logs"
        active={[o.range.param || o.range.absolute, severity, service].filter(Boolean).length}
      >
        <SearchHelp />
        <TimeRangePicker range={o.range} paused={live} />
        <Select
          aria-label="Minimum severity"
          className="w-[calc(50%-6px)] sm:w-36"
          value={severity}
          onValueChange={(v) => set({ severity: v || null })}
          items={[
            { value: "", label: "All severities" },
            ...SEVERITIES.map((s) => ({
              value: s,
              label: `${capitalize(s)}+`,
            })),
          ]}
        />
        <Select
          aria-label="Service"
          className="w-[calc(50%-6px)] sm:w-36"
          value={service}
          onValueChange={(v) => set({ service: v || null })}
          items={serviceItems(services.stale?.services, service)}
        />
        <form
          className="flex w-full flex-wrap items-center gap-2 sm:w-auto"
          onSubmit={(e) => {
            e.preventDefault();
            addAttr();
          }}
        >
          <Input
            aria-label="Attribute filter"
            placeholder="key=value, key>N, key:*"
            className="min-w-0 flex-1 sm:w-44 sm:flex-none"
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value);
              setAttrBad(false);
            }}
            aria-invalid={attrBad || undefined}
            aria-describedby={attrBad ? "logs-attr-error" : undefined}
            mono
          />
          <IconButton
            type="submit"
            label="Add filter"
            icon={<Plus aria-hidden />}
          />
          {attrBad && (
            <p id="logs-attr-error" className="m-0 w-full text-sm text-danger-ink">
              Use key=value, key!=value, key&gt;N or key:*.
            </p>
          )}
        </form>
        <FilterChips
          items={[
            ...(traceId
              ? [{ value: "", label: `trace ${traceId.slice(0, 8)}…` }]
              : []),
            ...attrs.map((a) => ({ value: a, label: clip(a) })),
          ]}
          onRemove={(a) =>
            a
              ? setAttrParams(attrs.filter((x) => x !== a))
              : set({ traceId: null })
          }
        />
        <ExportMenu
          href={(format) => o.api("/logs/export", { ...filters, format })}
        />
      </FilterBar>
      {linkId && (
        <Panel
          flush
          title="Linked log record"
          actions={
            <IconButton
              label="Close the linked record"
              icon={<X aria-hidden />}
              variant="ghost"
              onClick={closeLinked}
            />
          }
        >
          {linked.error ? (
            <div className="p-4">
              <LoadError
                title="Could not load the linked log record"
                error={linked.error}
                retry={linked.reload}
              />
            </div>
          ) : linked.data ? (
            <ul className="m-0 list-none p-0" aria-label="Linked log record">
              <LogRow
                log={linked.data.log}
                open
                onToggle={closeLinked}
                filterHref={filterHref}
              />
            </ul>
          ) : (
            <ListSkeleton rows={1} />
          )}
        </Panel>
      )}
      <Panel
        actions={
          <GroupByPicker
            value={groupBy}
            onChange={(v) => set({ groupBy: v || null })}
            builtins={LOG_FIELDS}
            fields={fields.stale}
          />
        }
        title={groupBy ? `Logs by ${groupBy}` : "Log volume"}
      >
        {groupBy ? (
          <TopValues
            top={top.stale}
            error={top.error}
            retry={top.reload}
            noun="logs"
            valueHref={valueHref}
            onZoom={o.range.setAbsolute}
          />
        ) : hist.error ? (
          <LoadError
            title="Could not load the histogram"
            error={hist.error}
            retry={hist.reload}
          />
        ) : (
          <VolumeChart
            buckets={hist.stale?.buckets}
            interval={hist.stale?.interval ?? 60}
            label="Log volume"
            noun="logs"
            onZoom={o.range.setAbsolute}
          />
        )}
      </Panel>
      {fields.data && fields.data.fields.length > 0 && (
        // Collapsed by default, so the log lines stay on the first screen.
        <Accordion
          items={[
            {
              value: "fields",
              title: `Fields (${Math.min(fields.data.fields.length, 12)})`,
              content: (
                <div className="flex flex-col gap-3">
                  <p className="m-0 text-sm text-ink-2">
                    Keys of the newest {fields.data.sampled.toLocaleString()}{" "}
                    matching records; pick a value to filter by it.
                  </p>
                  <ul
                    className="m-0 grid list-none grid-cols-1 gap-x-6 gap-y-3 p-0 sm:grid-cols-2 xl:grid-cols-3"
                    aria-label="Fields"
                  >
                    {fields.data.fields.slice(0, 12).map((f) => (
                      <li key={f.key} className="flex min-w-0 flex-col gap-1">
                        <span
                          className="truncate font-mono text-sm font-semibold"
                          title={f.key}
                        >
                          {f.key}{" "}
                          <span className="font-normal text-ink-2">
                            {Math.round((f.count / fields.data!.sampled) * 100)}
                            %
                          </span>
                        </span>
                        <span className="flex flex-wrap gap-1">
                          {f.values.map((v) => (
                            <Button
                              key={v.value}
                              size="sm"
                              variant="ghost"
                              onClick={() =>
                                setAttrParams([...attrs, `${f.key}=${v.value}`])
                              }
                              aria-label={`Filter by ${f.key}=${v.value}`}
                            >
                              <span className="max-w-40 truncate font-mono" title={v.value}>
                                {v.value}
                              </span>{" "}
                              <span className="text-ink-2">{v.count}</span>
                            </Button>
                          ))}
                        </span>
                      </li>
                    ))}
                  </ul>
                </div>
              ),
            },
          ]}
        />
      )}
      {(live ? tail.error : list.error) ? (
        <LoadError
          title="Could not load logs"
          error={(live ? tail.error : list.error)!}
          retry={list.reload}
        />
      ) : !live && list.state === "loading" && list.rows.length === 0 ? (
        <Panel flush>
          <ListSkeleton rows={6} />
        </Panel>
      ) : rows.length === 0 ? (
        <Panel>
          <EmptyState
            title={live ? "Waiting for new logs" : "No logs in this range"}
            description={
              live
                ? "New records matching the filters appear here as they arrive."
                : "Widen the time range or change the filters."
            }
          />
        </Panel>
      ) : (
        <Panel
          flush
          title={
            live
              ? `Live: ${rows.length.toLocaleString()} newest records`
              : `${rows.length.toLocaleString()}${list.next ? "+" : ""} log records`
          }
        >
          <ul
            className="m-0 list-none divide-y divide-line p-0"
            aria-label="Log records"
          >
            {rows.map((l) => (
              <LogRow
                key={l.id}
                log={l}
                open={open === l.id}
                onToggle={toggle}
                filterHref={filterHref}
              />
            ))}
          </ul>
        </Panel>
      )}
      {!live && <LoadMore list={list} />}
    </div>
  );
}

/** One log line; expands in place to the full record. Memoized: pass a stable `onToggle(id)` and `filterHref` in long lists. */
export const LogRow = memo(function LogRow({
  log: l,
  open,
  onToggle,
  filterHref,
}: {
  log: LogRecord;
  open: boolean;
  onToggle: (id: string) => void;
  filterHref: (k: string, v: string) => string;
}) {
  const o = useObserve();
  const { can, moduleEnabled, environment } = useTenant();
  const copy = useCopy();
  const [raw, setRaw] = useState(false);
  const [context, setContext] = useState(false);
  const permalink = () => `${window.location.origin}${logHref(o, l)}`;
  return (
    <li>
      <button
        type="button"
        onClick={() => onToggle(l.id)}
        aria-expanded={open}
        className="flex w-full cursor-pointer items-start gap-3 bg-transparent px-4 py-2 text-left text-ink hover:bg-surface-2 focus-visible:outline-offset-[-2px]"
      >
        {open ? (
          <ChevronDown
            aria-hidden
            className="mt-0.5 size-4 shrink-0 text-ink-2"
          />
        ) : (
          <ChevronRight
            aria-hidden
            className="mt-0.5 size-4 shrink-0 text-ink-2"
          />
        )}
        <span className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-start sm:gap-3">
          <span className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1">
            <time
              dateTime={l.timestamp}
              className="text-sm whitespace-nowrap text-ink-2 tabular-nums"
            >
              {timeFmt.format(new Date(l.timestamp))}
            </time>
            <SeverityBadge n={l.severityNumber} text={l.severityText} />
            {o.allProjects && <Badge tone="neutral">{l.project}</Badge>}
            <span className="max-w-32 truncate text-sm text-ink-2" title={l.service}>
              {l.service}
            </span>
          </span>
          <span
            className={
              open
                ? "min-w-0 font-mono text-sm break-all"
                : "min-w-0 truncate font-mono text-sm"
            }
          >
            {l.body}
          </span>
        </span>
      </button>
      {open && (
        <div className="flex flex-col gap-4 border-t border-line bg-surface-2 px-4 py-4 sm:pl-11">
          <div className="flex flex-wrap items-center gap-2">
            {l.traceId && (
              <ButtonLink
                href={o.href(
                  `/traces/${l.traceId}`,
                  l.spanId ? { span: l.spanId } : {},
                )}
                size="sm"
              >
                View trace
              </ButtonLink>
            )}
            {/* Like the trace page: a link only, no Errors data read here. */}
            {l.traceId && can("errors.overview.view") && (moduleEnabled?.("errors") ?? true) && (
              <ButtonLink href={withQuery(`/${o.org.slug}/errors/issues`, { q: `trace:${l.traceId}`, project: o.project?.slug, env: environment })} size="sm" variant="outline">
                Errors in this trace
              </ButtonLink>
            )}
            <Button
              size="sm"
              variant="outline"
              aria-pressed={context}
              onClick={() => setContext(!context)}
            >
              {context ? "Hide context" : "Show context"}
            </Button>
            <Button
              size="sm"
              variant="outline"
              onClick={() =>
                void copy(permalink(), "Link to the log record copied")
              }
            >
              Copy link
            </Button>
            <AiActions org={o.org.slug} prompt="analyze" target={mcpTarget(permalink())} size="sm" />
            <CopyForAI
              size="sm"
              getText={() => logMarkdown(l, o.aiContext(), permalink())}
            />
            <span className="ml-auto">
              <RawToggle raw={raw} onChange={setRaw} />
            </span>
          </div>
          {context && <LogContextView log={l} />}
          {raw ? (
            <CodeBlock
              title="Log record"
              language="json"
              code={JSON.stringify(l, null, 2)}
              wrap
            />
          ) : (
            <>
              <ClientSummary
                org={o.org.slug}
                attrs={l.attributes}
                resource={l.resource}
                info={l.client}
                filterHref={filterHref}
              />
              {l.bodyJson != null && (
                <CodeBlock
                  title="Body"
                  language="json"
                  code={JSON.stringify(l.bodyJson, null, 2)}
                  wrap
                />
              )}
              <KeyValueList
                className={DETAIL_KV}
                items={[
                  { key: "Project", value: l.project },
                  { key: "Time", value: l.timestamp, mono: true },
                  { key: "Observed", value: l.observedAt, mono: true },
                  {
                    key: "Severity",
                    value: `${l.severityText || "-"} (${l.severityNumber})`,
                  },
                  {
                    key: "Service",
                    value: (
                      <Copyable
                        value={l.service}
                        what="service name"
                        display={
                          <FilterLink
                            to={o.href("/logs", { service: l.service })}
                          >
                            {l.service}
                          </FilterLink>
                        }
                      />
                    ),
                  },
                  { key: "Environment", value: l.environment || "-" },
                  { key: "Scope", value: l.scope || "-" },
                  {
                    key: "Trace ID",
                    mono: true,
                    value: l.traceId ? (
                      <Copyable
                        value={l.traceId}
                        what="trace ID"
                        mono
                        display={
                          <FilterLink
                            to={o.href(
                              `/traces/${l.traceId}`,
                              l.spanId ? { span: l.spanId } : {},
                            )}
                          >
                            {l.traceId}
                          </FilterLink>
                        }
                      />
                    ) : (
                      "-"
                    ),
                  },
                  {
                    key: "Span ID",
                    mono: true,
                    value: l.spanId ? (
                      <Copyable value={l.spanId} what="span ID" mono />
                    ) : (
                      "-"
                    ),
                  },
                ]}
              />
              <section className="flex flex-col gap-2">
                <h3 className="m-0 text-sm font-semibold text-ink-2">
                  Attributes
                </h3>
                <AttrList attrs={l.attributes} filterHref={filterHref} />
              </section>
              <section className="flex flex-col gap-2">
                <h3 className="m-0 text-sm font-semibold text-ink-2">
                  Resource
                </h3>
                <AttrList attrs={l.resource} filterHref={filterHref} />
              </section>
            </>
          )}
        </div>
      )}
    </li>
  );
});

const TAIL_EVERY = 2000;
const TAIL_KEEP = 500;

const TAIL_OVERLAP = 30e3;
const TAIL_PAGES = 3; // of 200: more than TAIL_KEEP

/**
 * Live tail by polling `base` (a /logs path without a range): every 2s the newest records, newest first,
 * at most 500 kept. Each poll reads the last 30s before the newest record again (apps send in batches, so
 * records arrive late and out of order), at most TAIL_PAGES pages.
 */
export function useLiveTail(enabled: boolean, base: string) {
  const [state, setState] = useState<{
    base: string;
    rows: LogRecord[];
    error?: Error;
  }>({ base: "", rows: [] });
  useEffect(() => {
    if (!enabled) return;
    const start = Date.now() - 60e3;
    const at = (l: LogRecord) => Date.parse(l.timestamp);
    let rows: LogRecord[] = [];
    let first = true;
    let stop = false;
    let timer: ReturnType<typeof setTimeout>;
    const ac = new AbortController();
    const tick = async () => {
      const range = {
        from: new Date(rows[0] ? at(rows[0]) - TAIL_OVERLAP : start).toISOString(),
        to: new Date(Date.now() + 1000).toISOString(),
      };
      try {
        const seen = new Set(rows.map((l) => l.id));
        // Older than a full list: already dropped from it, not new.
        const oldest = rows.length < TAIL_KEEP ? 0 : at(rows.at(-1)!);
        const fresh: LogRecord[] = [];
        let cursor: string | null = null;
        for (let n = 0; n === 0 || (cursor && n < TAIL_PAGES); n++) {
          const query = withQuery("", { ...range, limit: 200, cursor });
          const page: LogPage = await api<LogPage>(
            base.includes("?") ? `${base}&${query.slice(1)}` : `${base}${query}`,
            { signal: ac.signal },
          );
          fresh.push(...page.logs.filter((l) => !seen.has(l.id) && at(l) > oldest));
          cursor = page.nextCursor;
        }
        // Nothing new: keep the state (no re-render of the 500 rows), only clear an earlier error.
        if (!fresh.length && !first)
          setState((prev) => (prev.error ? { ...prev, error: undefined } : prev));
        else {
          rows = [...fresh, ...rows].sort((a, b) => at(b) - at(a)).slice(0, TAIL_KEEP);
          setState({ base, rows });
        }
        first = false;
      } catch (e) {
        if (!ac.signal.aborted)
          setState({ base, rows, error: e as Error });
      }
      if (!stop) timer = setTimeout(tick, TAIL_EVERY);
    };
    void tick();
    return () => {
      stop = true;
      ac.abort();
      clearTimeout(timer);
    };
  }, [enabled, base]);
  const current = enabled && state.base === base;
  return {
    rows: current ? state.rows : [],
    error: current ? state.error : undefined,
  };
}
