// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { ButtonLink } from "@a31labs/rax/button";
import { useNavigate } from "react-router";
import { ScrollText, Waypoints } from "lucide-react";
import { DataTable } from "@a31labs/rax/data-table";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { api, orgPath } from "@/kernel/api";
import type { EntityContext } from "@/kernel/module";
import { md } from "@/kernel/copy-for-ai";
import { LoadError, useApi, useObserve } from "./lib";
import { LogRow } from "./logs";
import { traceColumns } from "./traces";
import type { LogPage, LogRecord, TracePage, TraceSummary } from "./types";

// Sections of the core entity pages (ModuleDef.entities): logs and traces of one IP or user over
// the last 7 days, matched by OpenTelemetry semantic-convention attributes.

const WEEK = 7 * 86400e3;
/** One attribute filter per request (attr filters are AND-combined): several keys mean several requests. */
const ipKeys = ["client.address"];
const userKeys = (v: string) => (v.includes("@") ? ["user.email"] : ["user.id", "enduser.id"]);

const newestFirst = <T extends { id?: string; traceId?: string }>(lists: T[][], key: (x: T) => string, time: (x: T) => string, max: number) => {
  const seen = new Set<string>();
  return lists
    .flat()
    .filter((x) => !seen.has(key(x)) && !!seen.add(key(x)))
    .sort((a, b) => time(b).localeCompare(time(a)))
    .slice(0, max);
};

/** Fetches the first page for each key and merges them (ponytail: at most two keys today). */
function useMerged<T>(paths: string[], key: string) {
  const a = useApi<Record<string, T[]>>(paths[0] ?? null);
  const b = useApi<Record<string, T[]>>(paths[1] ?? null);
  const parts = paths.length > 1 ? [a, b] : [a];
  const error = parts.find((p) => p.error)?.error;
  const ready = parts.every((p) => p.data);
  return { rows: ready ? parts.map((p) => p.data![key] ?? []) : undefined, error, reload: () => parts.forEach((p) => p.reload()) };
}

function Section({ keys, value, what }: { keys: string[]; value: string; what: string }) {
  const o = useObserve();
  const navigate = useNavigate();
  const [range] = useState(() => {
    const to = Math.floor(Date.now() / 1000) * 1000;
    return { from: new Date(to - WEEK).toISOString(), to: new Date(to).toISOString() };
  });
  const logs = useMerged<LogRecord>(keys.map((k) => o.api("/logs", { attr: `${k}=${value}`, ...range, limit: "20" })), "logs");
  const traces = useMerged<TraceSummary>(keys.map((k) => o.api("/traces", { attr: `${k}=${value}`, ...range, limit: "10" })), "traces");
  const [open, setOpen] = useState<string | null>(null);
  const logRows = logs.rows && newestFirst(logs.rows, (l) => l.id, (l) => l.timestamp, 20);
  const traceRows = traces.rows && newestFirst(traces.rows, (t) => t.traceId, (t) => t.start, 10);
  const listHref = (page: string) => o.href(page, { attr: `${keys[0]}=${value}`, range: "7d", from: null, to: null });
  const filterHref = (k: string, v: string) => o.href("/logs", { attr: `${k}=${v}`, range: "7d", from: null, to: null });
  const keyText = keys.join(" or ");
  return (
    <>
      <Panel
        flush
        icon={<ScrollText />}
        title="Logs, last 7 days"
        description={`Records with ${keyText} = this ${what}, newest 20.`}
        actions={<ButtonLink href={listHref("/logs")} variant="ghost" size="sm">All logs</ButtonLink>}
      >
        {logs.error ? (
          <div className="p-4">
            <LoadError title="Could not load logs" error={logs.error} retry={logs.reload} />
          </div>
        ) : !logRows ? (
          <div className="p-4">
            <Skeleton width="100%" />
          </div>
        ) : logRows.length === 0 ? (
          <p className="m-0 p-4 text-sm text-ink-2">No log record carries {keyText} = {value}.</p>
        ) : (
          <ul className="m-0 list-none divide-y divide-line p-0" aria-label={`Logs of this ${what}`}>
            {logRows.map((l) => (
              <LogRow key={l.id} log={l} open={open === l.id} onToggle={(id) => setOpen(open === id ? null : id)} filterHref={filterHref} />
            ))}
          </ul>
        )}
      </Panel>
      <DataTable
        label={`Traces of this ${what}`}
        icon={<Waypoints />}
        title="Traces, last 7 days"
        description={`Traces with a span where ${keyText} = this ${what}.`}
        actions={<ButtonLink href={listHref("/traces")} variant="ghost" size="sm">All traces</ButtonLink>}
        rows={traceRows ?? []}
        columns={traceColumns(o)}
        getRowId={(t) => t.traceId}
        state={traces.error ? "error" : traceRows ? "ready" : "loading"}
        error={traces.error?.message}
        onRetry={traces.reload}
        pageSize={1000}
        rowHref={(t) => o.href(`/traces/${t.traceId}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No traces", description: `No span carries ${keyText} = ${value}.` }}
      />
    </>
  );
}

export const IpSection = ({ value }: { value: string }) => <Section keys={ipKeys} value={value} what="IP" />;
export const UserSection = ({ value }: { value: string }) => <Section keys={userKeys(value)} value={value} what="user" />;


async function markdown(keys: string[], what: string, ctx: EntityContext) {
  const to = new Date();
  const from = new Date(to.getTime() - WEEK);
  const path = (p: string, k: string, limit: string) => {
    const q = new URLSearchParams({ attr: `${k}=${ctx.value}`, from: from.toISOString(), to: to.toISOString(), limit });
    if (ctx.project) q.set("project", ctx.project);
    if (ctx.environment) q.set("env", ctx.environment);
    return `${orgPath(ctx.org)}/observe${p}?${q}`;
  };
  const [logs, traces] = await Promise.all([
    Promise.all(keys.map((k) => api<LogPage>(path("/logs", k, "50")).then((r) => r.logs))),
    Promise.all(keys.map((k) => api<TracePage>(path("/traces", k, "20")).then((r) => r.traces))),
  ]);
  const l = newestFirst(logs, (x) => x.id, (x) => x.timestamp, 50);
  const t = newestFirst(traces, (x) => x.traceId, (x) => x.start, 20);
  return md.join(
    md.heading(2, `Observe (OpenTelemetry logs and traces): ${what}, last 7 days`),
    `Matched by the attributes ${keys.join(", ")}.`,
    md.heading(3, "Logs"),
    l.length ? md.table(["Time", "Project", "Service", "Severity", "Body", "Trace"], l.map((x) => [x.timestamp, x.project, x.service, x.severityText || x.severityNumber, md.truncate(x.body, 300), x.traceId])) : "None.",
    md.heading(3, "Traces"),
    t.length ? md.table(["Trace ID", "Project", "Root", "Service", "Duration ms", "Spans", "Errors", "Start"], t.map((x) => [x.traceId, x.project, x.rootName, x.service, x.durationMs, x.spanCount, x.errorCount, x.start])) : "None.",
  );
}

export const ipMarkdown = (ctx: EntityContext) => markdown(ipKeys, `IP ${ctx.value}`, ctx);
export const userMarkdown = (ctx: EntityContext) => markdown(userKeys(ctx.value), `user ${ctx.value}`, ctx);
