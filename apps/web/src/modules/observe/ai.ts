import { clientFields } from "./client";
import type { Attributes, LogRecord, MetricSeries, ServiceSummary, Span, TraceSummary } from "./types";

// Markdown for "Copy for AI": self-contained texts to paste into an AI assistant. Each starts with
// one line saying what it is and asking for analysis. Pure functions (tested in observe.test.tsx).

export const MAX_AI_CHARS = 40_000;

/** Cuts text at max characters, saying so. */
export function cap(text: string, max = MAX_AI_CHARS) {
  if (text.length <= max) return text;
  const note = "\n\n[Truncated: the rest did not fit.]";
  return text.slice(0, max - note.length) + note;
}

export type Context = { project: string; from: string; to: string; environment?: string | null; filters?: Record<string, string | string[] | undefined> };

function header(title: string, ask: string, c: Context) {
  const lines = [`${title} from Pulseward Observe (OpenTelemetry data). ${ask}`, "", `- Project: ${c.project}`, `- Time range (UTC): ${c.from} to ${c.to}`];
  if (c.environment) lines.push(`- Environment: ${c.environment}`);
  for (const [k, v] of Object.entries(c.filters ?? {})) {
    const s = Array.isArray(v) ? v.join(", ") : v;
    if (s) lines.push(`- Filter ${k}: ${s}`);
  }
  return lines.join("\n");
}

const json = (v: unknown) => JSON.stringify(v, null, 2);
const cell = (s: string | number) => String(s).replace(/\|/g, "\\|").replace(/\n/g, " ");
const table = (head: string[], rows: (string | number)[][]) =>
  [`| ${head.join(" | ")} |`, `|${head.map(() => " --- ").join("|")}|`, ...rows.map((r) => `| ${r.map(cell).join(" | ")} |`)].join("\n");

const severity = (l: LogRecord) => l.severityText || `severity ${l.severityNumber}`;
const ms = (n: number) => `${n.toFixed(2)} ms`;

function attrsBlock(title: string, a: Attributes) {
  return Object.keys(a ?? {}).length ? `**${title}:**\n\`\`\`json\n${json(a)}\n\`\`\`` : "";
}

function clientBlock(a: Attributes, r: Attributes) {
  const f = clientFields(a, r);
  return f.length ? `**Client / request:** ${f.map((x) => `${x.label}: ${x.value}`).join("; ")}` : "";
}

export function logMarkdown(l: LogRecord, c: Context) {
  return cap(
    [
      header("A log record", "Please explain what it means and what likely caused it.", c),
      "",
      `**${l.timestamp}** ${severity(l)} from service \`${l.service}\`${l.environment ? ` (${l.environment})` : ""}`,
      l.traceId ? `Trace ${l.traceId}, span ${l.spanId || "-"}` : "",
      clientBlock(l.attributes, l.resource),
      "**Body:**\n```\n" + (l.bodyJson ? json(l.bodyJson) : l.body) + "\n```",
      attrsBlock("Attributes", l.attributes),
      attrsBlock("Resource", l.resource),
    ]
      .filter(Boolean)
      .join("\n\n"),
  );
}

export function logsMarkdown(logs: LogRecord[], c: Context) {
  const lines = logs.map((l) => `${l.timestamp} [${severity(l)}] ${l.service}: ${l.body.replace(/\n/g, " ")}${l.traceId ? ` (trace ${l.traceId})` : ""}`);
  return cap(
    [header(`${logs.length} log records, newest first,`, "Please summarize what is happening and point out errors, patterns and likely causes.", c), "", "```", ...lines, "```"].join(
      "\n",
    ),
  );
}

/** Spans in tree order with depth. */
export function spanTree(spans: Span[]) {
  const ids = new Set(spans.map((s) => s.spanId));
  const children = new Map<string, Span[]>();
  for (const s of spans) {
    const p = s.parentSpanId && ids.has(s.parentSpanId) ? s.parentSpanId : "";
    children.set(p, [...(children.get(p) ?? []), s]);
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

export function traceMarkdown(traceId: string, spans: Span[], logs: LogRecord[], c: Context) {
  const tree = spanTree(spans);
  const root = tree[0]?.span;
  const errors = spans.filter((s) => s.statusCode === 2);
  const slowest = [...spans].sort((a, b) => b.durationMs - a.durationMs).slice(0, 5);
  const detail = (s: Span) =>
    [
      `### ${s.name} (${s.service}, ${ms(s.durationMs)}${s.statusCode === 2 ? `, ERROR${s.statusMessage ? `: ${s.statusMessage}` : ""}` : ""})`,
      clientBlock(s.attributes, s.resource),
      attrsBlock("Attributes", s.attributes),
      s.events.length ? `**Events:**\n\`\`\`json\n${json(s.events)}\n\`\`\`` : "",
    ]
      .filter(Boolean)
      .join("\n\n");
  const parts = [
    header(`A distributed trace (${traceId})`, "Please analyze where the time goes and why it failed or was slow.", c),
    root ? `Root: **${root.name}** in \`${root.service}\`, ${ms(root.durationMs)}, started ${root.start}. ${spans.length} spans, ${errors.length} with errors.` : "",
    "## Waterfall\n```\n" +
      tree.map(({ span: s, depth }) => `${"  ".repeat(depth)}${s.name} [${s.service}] ${ms(s.durationMs)}${s.statusCode === 2 ? " ERROR" : ""}`).join("\n") +
      "\n```",
    errors.length ? "## Spans with errors\n\n" + errors.slice(0, 10).map(detail).join("\n\n") : "",
    "## Slowest spans\n\n" + slowest.filter((s) => !errors.includes(s)).map(detail).join("\n\n"),
    logs.length ? "## Correlated logs\n```\n" + logs.map((l) => `${l.timestamp} [${severity(l)}] ${l.service}: ${l.body.replace(/\n/g, " ")}`).join("\n") + "\n```" : "",
  ];
  return cap(parts.filter(Boolean).join("\n\n"));
}

export function tracesMarkdown(traces: TraceSummary[], c: Context) {
  return cap(
    [
      header(`${traces.length} traces, newest first,`, "Please point out slow or failing requests and patterns.", c),
      "",
      table(
        ["Start", "Root span", "Service", "Duration", "Spans", "Errors", "Trace ID"],
        traces.map((t) => [t.start, t.rootName, t.service, ms(t.durationMs), t.spanCount, t.errorCount, t.traceId]),
      ),
    ].join("\n"),
  );
}

export function servicesMarkdown(services: ServiceSummary[], c: Context) {
  return cap(
    [
      header("Service health (RED: rate, errors, duration from server and consumer spans)", "Please assess which services need attention and why.", c),
      "",
      table(
        ["Service", "Requests", "Req/s", "Errors", "Error rate", "p95", "Spans", "Logs"],
        services.map((s) => [s.name, s.requests, s.rate.toFixed(3), s.errors, `${(s.errorRate * 100).toFixed(2)}%`, ms(s.p95Ms), s.spans, s.logs]),
      ),
    ].join("\n"),
  );
}

export function metricMarkdown(m: MetricSeries, c: Context) {
  const groups = m.series.map((s) => s.group ?? "(all)");
  const times = m.series[0]?.points.map((p) => p.t) ?? [];
  const rows = times.map((t, i) => [t, ...m.series.map((s) => (s.points[i]?.value == null ? "" : Number(s.points[i]!.value!.toPrecision(6))))]);
  return cap(
    [
      header(
        `Metric \`${m.metric.name}\` (${m.metric.type}${m.metric.unit ? `, unit ${m.metric.unit}` : ""}${m.metric.temporality ? `, ${m.metric.temporality}` : ""}), ${m.agg} per ${m.interval}s${m.groupBy ? ` grouped by ${m.groupBy}` : ""},`,
        "Please describe the trend and any anomalies.",
        c,
      ),
      m.metric.description ? `\nDescription: ${m.metric.description}` : "",
      "",
      table(["Time", ...groups], rows.filter((r) => r.slice(1).some((v) => v !== ""))),
    ].join("\n"),
  );
}
