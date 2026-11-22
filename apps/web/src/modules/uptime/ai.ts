import { md } from "@/kernel/copy-for-ai";
import { fmtDuration, fmtInterval, fmtMs, fmtPct, shownStatus, TYPE_LABEL } from "./lib";
import type { CheckResult, Incident, Monitor, Stats, TimelineEntry } from "./types";

// "Copy for AI" texts. Header values are never in the API responses, so they cannot leak here.

const schedule = (m: Monitor) => (m.config.cron ? `cron ${m.config.cron} (${m.config.timezone ?? "UTC"})` : `every ${fmtInterval(m.interval)}`);

function settings(m: Monitor): [string, string | number | null | undefined][] {
  const c = m.config;
  return [
    ["Type", TYPE_LABEL[m.type]],
    ["Target", m.target],
    ["Schedule", schedule(m)],
    ["Timeout", m.type === "heartbeat" ? null : `${m.timeout} s`],
    ["Retries before down", m.retries],
    ["Method", c.method],
    ["Expected status", c.statusCodes?.join(", ") || (m.type === "http" ? "200-299" : null)],
    ["Keyword", c.keyword ? `${c.keywordAbsent ? "must not contain" : "must contain"} "${c.keyword}"` : null],
    ["JSON assertion", c.jsonPath ? `${c.jsonPath}${c.jsonExpected ? ` = "${c.jsonExpected}"` : " exists"}` : null],
    ["Degraded above", c.maxResponseMs ? `${c.maxResponseMs} ms` : null],
    ["Follows redirects", m.type === "http" ? (c.followRedirects ? "yes" : "no") : null],
    ["Request headers", m.headers.length ? m.headers.map((h) => h.name).join(", ") + " (values withheld)" : null],
    ["Grace period", m.type === "heartbeat" ? `${c.graceSeconds ?? 0} s` : null],
    ["Certificate warning", m.type === "tls" ? `${c.warnDays ?? 14} days` : null],
  ];
}

export function monitorMarkdown(m: Monitor, stats: Stats | undefined, results: CheckResult[], incidents: Incident[]) {
  return md.join(
    md.heading(1, `Uptime monitor: ${m.name}`),
    `A ${TYPE_LABEL[m.type]} monitor in Pulseward (project ${m.project}). Please analyse its availability and the failures below, suggest likely causes and what to check next.`,
    md.heading(2, "Status"),
    md.kv([
      ["Status", shownStatus(m)],
      ["Since", m.statusSince],
      ["In maintenance", m.inMaintenance ? "yes" : null],
      ["Last check", m.lastCheckAt],
      ["Last response time", fmtMs(m.lastResponseMs)],
      ["Last message", m.lastMessage],
      ["TLS certificate expires", m.tlsExpiresAt],
    ]),
    md.heading(2, "Settings"),
    md.kv(settings(m)),
    stats &&
      md.join(
        md.heading(2, "Statistics"),
        md.kv([
          ["Uptime 24h", fmtPct(stats.uptime["24h"])],
          ["Uptime 7d", fmtPct(stats.uptime["7d"])],
          ["Uptime 30d", fmtPct(stats.uptime["30d"])],
          ["Uptime 90d", fmtPct(stats.uptime["90d"])],
          ["Response time 24h (avg / p50 / p95 / p99)", [stats.avgMs, stats.p50Ms, stats.p95Ms, stats.p99Ms].map(fmtMs).join(" / ")],
          ["Checks in 24h", stats.checks],
        ]),
      ),
    incidents.length > 0 &&
      md.join(
        md.heading(2, "Recent incidents"),
        md.table(
          ["Started", "Kind", "Duration", "Cause"],
          incidents.slice(0, 20).map((i) => [i.startedAt, i.kind, `${fmtDuration(i.durationSeconds)}${i.resolvedAt ? "" : " (ongoing)"}`, i.cause]),
        ),
      ),
    results.length > 0 &&
      md.join(
        md.heading(2, "Recent checks"),
        md.table(
          ["Time", "Result", "Response", "Message"],
          results.slice(0, 50).map((r) => [r.checkedAt, r.status, fmtMs(r.responseMs), r.message]),
        ),
      ),
  );
}

export function monitorsMarkdown(title: string, list: Monitor[], f: { status: string; type: string; q: string; project?: string }) {
  const filters = [f.project ? `project ${f.project}` : "all projects", f.status && `status ${f.status}`, f.type && `type ${f.type}`, f.q && `search "${f.q}"`]
    .filter(Boolean)
    .join(", ");
  return md.join(
    md.heading(1, `Uptime ${title.toLowerCase()} (${filters})`),
    `${list.length} monitors from Pulseward Uptime. Please summarise their health, point out problems and patterns.`,
    md.table(
      ["Name", "Project", "Type", "Target", "Status", "Uptime 24h", "Last response", "Last message"],
      list.map((m) => [m.name, m.project, TYPE_LABEL[m.type], m.target, shownStatus(m), fmtPct(m.uptime24h), fmtMs(m.lastResponseMs), m.lastMessage]),
    ),
  );
}

export function incidentMarkdown(i: Incident, timeline: TimelineEntry[]) {
  return md.join(
    md.heading(1, `Uptime incident: ${i.monitorName} ${i.kind}`),
    `An incident of a ${TYPE_LABEL[i.monitorType]} monitor in Pulseward (project ${i.project}). Please explain the likely cause and suggest next steps.`,
    md.kv([
      ["Monitor", i.monitorName],
      ["Kind", i.kind],
      ["Cause", i.cause],
      ["Started", i.startedAt],
      ["Resolved", i.resolvedAt ?? "ongoing"],
      ["Duration", fmtDuration(i.durationSeconds)],
    ]),
    md.heading(2, "Timeline"),
    md.table(
      ["Time", "Event", "Status", "Details"],
      timeline.map((t) => [t.time, t.title, t.status, t.message]),
    ),
  );
}
