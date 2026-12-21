// SPDX-License-Identifier: AGPL-3.0-only

import { md, oneLine } from "@/kernel/copy-for-ai";
import { clientFields } from "./client";
import type { AlertHistoryEntry, AlertRule, Attributes, ClientInfo, DashDetail, DashPanel, LogRecord, MetricSeries, Overview, ServiceDetail, ServiceSummary, Span, TraceSummary } from "./types";

// Markdown for "Copy for AI": self-contained texts to paste into an AI assistant. Each starts with
// one line saying what it is and asking for analysis; the kernel CopyForAI caps the length.
// Pure functions (tested in observe.test.tsx).

export type Context = { project: string; from: string; to: string; environment?: string | null; filters?: Record<string, string | string[] | undefined> };

function header(title: string, ask: string, c: Context) {
  return md.join(
    `${oneLine(title)} from Pulseward Observe (OpenTelemetry data). ${ask}`,
    md.kv([
      ["Project", c.project],
      ["Time range (UTC)", `${c.from} to ${c.to}`],
      ["Environment", c.environment],
      ...Object.entries(c.filters ?? {}).map(([k, v]): [string, string | undefined] => [`Filter ${k}`, Array.isArray(v) ? v.join(", ") : v]),
    ]),
  );
}

const json = (v: unknown) => JSON.stringify(v, null, 2);
const severity = (l: LogRecord) => l.severityText || `severity ${l.severityNumber}`;
const ms = (n: number) => `${n.toFixed(2)} ms`;

const attrsBlock = (title: string, a: Attributes) => (Object.keys(a ?? {}).length ? md.join(`**${title}:**`, md.code(json(a), "json")) : "");

function clientBlock(a: Attributes, r: Attributes, info?: ClientInfo) {
  const f = clientFields(a, r, info);
  return f.length ? md.join("**Client / request:**", md.kv(f.map((x) => [x.label, x.value]))) : "";
}

const logLine = (l: LogRecord) => `${l.timestamp} [${severity(l)}] ${l.service}: ${oneLine(l.body)}${l.traceId ? ` (trace ${l.traceId})` : ""}`;

/** `permalink`: the dashboard link of the record (logs page `?log=&at=`). */
export function logMarkdown(l: LogRecord, c: Context, permalink?: string) {
  return md.join(
    header("A log record", "Please explain what it means and what likely caused it.", c),
    md.kv([
      ["Project", l.project],
      ["Log ID", l.id],
      ["Time", l.timestamp],
      ["Link", permalink],
      ["Severity", severity(l)],
      ["Service", l.service],
      ["Environment", l.environment],
      ["Trace", l.traceId],
      ["Span", l.spanId],
    ]),
    clientBlock(l.attributes, l.resource, l.client),
    md.join("**Body:**", md.code(l.bodyJson ? json(l.bodyJson) : l.body)),
    attrsBlock("Attributes", l.attributes),
    attrsBlock("Resource", l.resource),
  );
}

export function logsMarkdown(logs: LogRecord[], c: Context) {
  return md.join(
    header(`${logs.length} log records, newest first,`, "Please summarize what is happening and point out errors, patterns and likely causes.", c),
    md.code(logs.map(logLine).join("\n")),
  );
}

/** Spans in tree order with depth. */
export function spanTree(spans: Span[]) {
  const ids = new Set(spans.map((s) => s.spanId));
  const children = new Map<string, Span[]>();
  for (const s of spans) {
    const p = s.parentSpanId && ids.has(s.parentSpanId) ? s.parentSpanId : "";
    const list = children.get(p);
    if (list) list.push(s);
    else children.set(p, [s]);
  }
  const out: { span: Span; depth: number }[] = [];
  const walk = (parent: string, depth: number) => {
    for (const s of (children.get(parent) ?? []).sort((a, b) => a.start.localeCompare(b.start))) {
      out.push({ span: s, depth });
      if (depth < 64) walk(s.spanId, depth + 1);
    }
  };
  walk("", 0);
  return out;
}

/** Waterfall rows in the trace's Copy for AI: errors, logs and the slowest spans come first, the tree last and capped. */
const MAX_WATERFALL = 300;

/** A trace for an AI: errors and their logs first (the kernel cuts the end of long texts), the waterfall last. `logs` oldest first. */
export function traceMarkdown(traceId: string, spans: Span[], logs: LogRecord[], c: Context, total = spans.length) {
  const tree = spanTree(spans);
  const root = tree[0]?.span;
  const errors = spans.filter((s) => s.statusCode === 2);
  const slowest = [...spans].sort((a, b) => b.durationMs - a.durationMs).slice(0, 5).filter((s) => !errors.includes(s));
  const detail = (s: Span) =>
    md.join(
      md.heading(3, `${s.name} (${s.service}, ${ms(s.durationMs)}${s.statusCode === 2 ? `, ERROR${s.statusMessage ? `: ${s.statusMessage}` : ""}` : ""})`),
      `Span ${s.spanId}${s.parentSpanId ? `, parent ${s.parentSpanId}` : ""}, started ${s.start}.`,
      clientBlock(s.attributes, s.resource, s.client),
      attrsBlock("Attributes", s.attributes),
      s.events.length > 0 && md.join("**Events:**", md.code(json(s.events), "json")),
    );
  const shown = tree.slice(0, MAX_WATERFALL);
  return md.join(
    header(`A distributed trace (${traceId})`, "Please analyze where the time goes and why it failed or was slow.", c),
    root &&
      `Root: **${oneLine(root.name)}** in \`${oneLine(root.service)}\`, ${ms(root.durationMs)}, started ${root.start}. ${total} spans${total > spans.length ? ` (${spans.length} loaded)` : ""}, ${errors.length} with errors.`,
    errors.length > 0 && md.join(md.heading(2, `Spans with errors${errors.length > 10 ? ` (first 10 of ${errors.length})` : ""}`), ...errors.slice(0, 10).map(detail)),
    logs.length > 0 && md.join(md.heading(2, "Correlated logs (oldest first)"), md.code(logs.map(logLine).join("\n"))),
    slowest.length > 0 && md.join(md.heading(2, "Slowest spans"), ...slowest.map(detail)),
    md.heading(2, shown.length < tree.length ? `Waterfall (first ${shown.length} of ${tree.length} spans)` : "Waterfall"),
    md.code(shown.map(({ span: s, depth }) => `${"  ".repeat(depth)}${oneLine(s.name)} [${oneLine(s.service)}] ${ms(s.durationMs)}${s.statusCode === 2 ? " ERROR" : ""}`).join("\n")),
  );
}

export function tracesMarkdown(traces: TraceSummary[], c: Context) {
  return md.join(
    header(`${traces.length} traces, newest first,`, "Please point out slow or failing requests and patterns.", c),
    md.table(
      ["Start", "Root span", "Service", "Duration", "Spans", "Errors", "Trace ID"],
      traces.map((t) => [t.start, t.rootName, t.service, ms(t.durationMs), t.spanCount, t.errorCount, t.traceId]),
    ),
  );
}

export function servicesMarkdown(services: ServiceSummary[], c: Context) {
  return md.join(
    header("Service health (RED: rate, errors, duration from server and consumer spans)", "Please assess which services need attention and why.", c),
    md.table(
      ["Service", "Requests", "Req/s", "Errors", "Error rate", "p95", "Spans", "Logs"],
      services.map((s) => [s.name, s.requests, s.rate.toFixed(3), s.errors, `${(s.errorRate * 100).toFixed(2)}%`, ms(s.p95Ms), s.spans, s.logs]),
    ),
  );
}

export function metricMarkdown(m: MetricSeries, c: Context) {
  const groups = m.series.map((s) => s.group ?? "(all)");
  const times = m.series[0]?.points.map((p) => p.t) ?? [];
  const rows = times
    .map((t, i) => [t, ...m.series.map((s) => (s.points[i]?.value == null ? "" : Number(s.points[i]!.value!.toPrecision(6))))])
    .filter((r) => r.slice(1).some((v) => v !== ""));
  const what = `${m.metric.type}${m.metric.unit ? `, unit ${m.metric.unit}` : ""}${m.metric.temporality ? `, ${m.metric.temporality}` : ""}`;
  return md.join(
    header(`Metric \`${m.metric.name}\` (${what}), ${m.agg} per ${m.interval}s${m.groupBy ? ` grouped by ${m.groupBy}` : ""},`, "Please describe the trend and any anomalies.", c),
    m.metric.description && `Description: ${oneLine(m.metric.description)}`,
    md.table(["Time", ...groups], rows),
  );
}

/** A built-in dashboard of one instance: each panel's series as a table (panels still loading or without data say so). */
export function dashboardMarkdown(d: DashDetail, instance: string, panels: { panel: DashPanel; series?: MetricSeries }[], c: Context) {
  return md.join(
    header(`Dashboard "${d.title}" of ${d.instance.toLowerCase()} \`${instance}\``, "Please assess its health: saturation, anomalies, trends, and what to look at first.", c),
    ...panels.map(({ panel: p, series: s }) => {
      const title = md.heading(2, p.title);
      if (!p.metric) return md.join(title, `No data source: ${p.hint || "metric not reported"}.`);
      const what = `\`${p.metric}\`, ${p.agg}${p.groupBy ? ` by ${p.groupBy}` : ""}${p.unit ? `, unit ${p.unit === "percent" ? "ratio 0..1" : p.unit}` : ""}`;
      if (!s) return md.join(title, `${what}: not loaded.`);
      const times = s.series[0]?.points.map((x) => x.t) ?? [];
      const rows = times
        .map((t, i) => [t, ...s.series.map((x) => (x.points[i]?.value == null ? "" : Number(x.points[i]!.value!.toPrecision(6))))])
        .filter((r) => r.slice(1).some((v) => v !== ""));
      return md.join(title, `${what}, per ${s.interval}s.`, rows.length ? md.table(["Time", ...s.series.map((x) => x.group ?? "(all)")], rows) : "No data points.");
    }),
  );
}

export function serviceMarkdown(d: ServiceDetail, c: Context) {
  const total = d.buckets.reduce((s, b) => s + b.requests, 0);
  const errors = d.buckets.reduce((s, b) => s + b.errors, 0);
  return md.join(
    header(`Service \`${d.name}\` (RED from server and consumer spans, buckets of ${d.interval}s)`, "Please assess its health: error hot spots, slow operations, trends.", c),
    md.kv([["Requests", total], ["Errors", errors]]),
    md.heading(2, "Busiest operations"),
    d.operations.length ? md.table(["Operation", "Requests", "Errors", "p95"], d.operations.map((x) => [x.name, x.requests, x.errors, ms(x.p95Ms)])) : "None.",
    md.heading(2, "Per bucket (buckets without requests left out)"),
    md.table(["Start", "Requests", "Errors", "p95"], d.buckets.filter((b) => b.requests).map((b) => [b.t, b.requests, b.errors, b.p95Ms == null ? "" : ms(b.p95Ms)])),
  );
}

export function overviewMarkdown(o: Overview, c: Context) {
  return md.join(
    header("Telemetry overview", "Please judge the health of our apps from the log and span volume and errors.", c),
    md.kv([["Logs", o.logCount], ["Error logs", o.errorLogs], ["Spans", o.spanCount], ["Failed spans", o.errorSpans]]),
    md.heading(2, `Volume per ${o.interval}s (buckets without data left out)`),
    md.table(
      ["Start", "Logs", "Error logs", "Spans", "Failed spans"],
      o.logs.map((l, i) => [l.t, l.count, l.errors, o.spans[i]?.count ?? 0, o.spans[i]?.errors ?? 0]).filter((r) => (r[1] as number) + (r[3] as number) > 0),
    ),
  );
}

/** A group of a groupBy alert rule, e.g. "api" or "(no http.route)". */
export const groupName = (groupBy: string, group: string) => group || `(no ${groupBy})`;

/** The alert rules list as shown: state, condition and firing groups of each rule. */
export function alertsMarkdown(rules: AlertRule[], condition: (r: AlertRule) => string, filters: string) {
  return md.join(
    md.heading(1, `Observe alert rules (${filters})`),
    `${rules.length} alert rules of Pulseward Observe. Which ones fire or lack data, what do they have in common, and what should I look at first?`,
    md.table(
      ["Name", "Project", "Condition", "State", "Level", "Last value", "Last fired", "Firing groups"],
      rules.map((r) => [r.name, r.project, condition(r), r.enabled ? r.state : "disabled", r.level, r.lastValue, r.lastFiredAt, r.groups.map((g) => `${groupName(r.groupBy, g.group)} (${g.state})`).join(", ")]),
    ),
  );
}

/** An alert rule's transitions, for tuning: is it flapping, are threshold, window and no-data setting right? */
export function alertHistoryMarkdown(rule: AlertRule, condition: string, entries: AlertHistoryEntry[]) {
  return md.join(
    md.heading(1, `Alert rule history: ${rule.name}`),
    `The transitions of an alert rule in Pulseward Observe (project ${rule.project}), newest first. Is the rule flapping or too noisy, or does it miss problems? Suggest a better threshold, critical level, window, minutes it must hold, cooldown and no-data setting, with reasons.`,
    md.kv([
      ["Condition", condition],
      ["Signal", rule.signal],
      ["Filters", rule.filters],
      ["Warning threshold", rule.threshold],
      ["Critical level", rule.critical],
      ["Window", `${rule.windowMinutes} min`],
      ["Must hold for", rule.forMinutes ? `${rule.forMinutes} min` : "fires at once"],
      ["Cooldown", `${rule.cooldownMinutes} min`],
      ["Without data", rule.noData],
      ["Alert per", rule.groupBy || "whole rule"],
      ["Current state", rule.level ? `${rule.state} (${rule.level})` : rule.state],
    ]),
    entries.length
      ? md.table(
          ["Time (UTC)", ...(rule.groupBy ? ["Group"] : []), "Event", "Level", "Value", "Threshold"],
          entries.map((h) => [h.at, ...(rule.groupBy ? [groupName(rule.groupBy, h.group)] : []), h.kind, h.level, h.value, h.threshold]),
        )
      : "No transitions recorded yet.",
  );
}
