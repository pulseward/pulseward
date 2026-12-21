// SPDX-License-Identifier: AGPL-3.0-only

import { commentsMarkdown, type Comment } from "@/kernel/comments";
import { md, oneLine } from "@/kernel/copy-for-ai";
import { personName } from "@/kernel/format";
import { fmtDuration, fmtInterval, fmtMs, fmtPct, shownStatus, TYPE_LABEL } from "./lib";
import type { CheckResult, ContentChange, Incident, Monitor, Ping, Post, Stats, StatusPage, TimelineEntry } from "./types";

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
    ["JSON assertion", c.jsonPath ? `${c.jsonPath}${c.jsonExpected ? ` ${c.jsonOp || "=="} "${c.jsonExpected}"` : " exists"}` : null],
    ["Degraded above", c.maxResponseMs ? `${c.maxResponseMs} ms` : null],
    ["Follows redirects", m.type === "http" ? (c.followRedirects ? "yes" : "no") : null],
    ["Request headers", m.headers.length ? m.headers.map((h) => h.name).join(", ") + " (values withheld)" : null],
    ["Grace period", m.type === "heartbeat" ? `${c.graceSeconds ?? 0} s` : null],
    ["Certificate warning", m.type === "tls" ? `${c.warnDays ?? 14} days` : null],
  ];
}

export function monitorMarkdown(m: Monitor, stats: Stats | undefined, results: CheckResult[], incidents: Incident[], pings: Ping[] = []) {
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
    !!m.tlsFindings?.length &&
      md.join(md.heading(2, "TLS findings"), m.tlsFindings.map((f) => `- [${f.level}] ${oneLine(f.message)}`).join("\n")),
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
    pings.length > 0 &&
      md.join(
        md.heading(2, "Recent pings"),
        md.table(
          ["Received", "Kind", "Exit code", "Duration", "Message"],
          pings.slice(0, 30).map((p) => [p.receivedAt, p.kind, p.exitCode, fmtMs(p.durationMs), p.message]),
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

/** The incidents list as shown (filters named), newest first. */
export function incidentsMarkdown(list: Incident[], filters: string) {
  return md.join(
    md.heading(1, `Uptime incidents (${filters})`),
    `${list.length} incidents from Pulseward Uptime. Please point out monitors that fail repeatedly, shared causes and what to look at first.`,
    md.table(
      ["Monitor", "Project", "Type", "Kind", "Cause", "Started", "Resolved", "Duration", "Acknowledged", "Assignee"],
      list.map((i) => [i.monitorName, i.project, TYPE_LABEL[i.monitorType], i.kind, i.cause, i.startedAt, i.resolvedAt ?? "ongoing", fmtDuration(i.durationSeconds), i.acknowledgedAt ? "yes" : "no", i.assignee ? personName(i.assignee) : ""]),
    ),
  );
}

export function incidentMarkdown(i: Incident, timeline: TimelineEntry[], comments?: Comment[]) {
  const multiline = i.cause.includes("\n"); // a table cell or list item would flatten it into one line
  return md.join(
    md.heading(1, `Uptime incident: ${i.monitorName} ${i.kind}`),
    `An incident of a ${TYPE_LABEL[i.monitorType]} monitor in Pulseward (project ${i.project}). Please explain the likely cause and suggest next steps.`,
    md.kv([
      ["ID", i.shortId],
      ["Monitor", i.monitorName],
      ["Kind", i.kind],
      ["Cause", multiline ? "see below" : i.cause],
      ["Started", i.startedAt],
      ["Resolved", i.resolvedAt ?? "ongoing"],
      ["Duration", fmtDuration(i.durationSeconds)],
      ["Acknowledged", i.acknowledgedAt ? `${i.acknowledgedAt}${i.acknowledgedBy?.name ? ` by ${i.acknowledgedBy.name}` : ""}${i.resolvedAt ? "" : " (reminders stopped)"}` : "no"],
    ]),
    multiline && md.join(md.heading(2, "Cause"), md.code(i.cause)),
    md.heading(2, "Timeline"),
    md.table(
      ["Time", "Event", "Status", "Details"],
      timeline.map((t) => [t.time, t.title, t.status, t.message === i.cause && multiline ? "the cause above" : t.message]),
    ),
    commentsMarkdown(comments),
  );
}

/** What a content change monitor saw change, newest first. */
export function changesMarkdown(m: Pick<Monitor, "name" | "project" | "target">, changes: ContentChange[]) {
  return md.join(
    md.heading(1, `Content changes: ${m.name}`),
    `The changes a Pulseward content change monitor (project ${m.project}) detected on a page or file, newest first, as line diffs (- before, + after). Summarize what changed and whether it looks intentional (a release, content edit) or like a problem (an error page, defacement, a broken deploy).`,
    md.kv([["URL", m.target]]),
    ...changes.map((c) =>
      md.join(
        md.heading(2, `${c.detectedAt}: ${c.diff ? `${c.added} added, ${c.removed} removed` : `binary content, ${c.sizeBytes} bytes`}`),
        c.diff && md.code(md.truncate(c.diff, 8000), "diff"),
      ),
    ),
  );
}

/**
 * The request to draft a status page post: the page's open incidents (monitors by their public display
 * names) and its recent posts as the tone to match. The user pastes the answer into the post form.
 */
export function statusPostMarkdown(page: Pick<StatusPage, "title" | "monitors">, incidents: Incident[], posts: Post[]) {
  const names = new Map(page.monitors.map((m) => [m.monitorId, m.displayName]));
  const open = incidents.filter((i) => names.has(i.monitorId) && !i.resolvedAt);
  return md.join(
    md.heading(1, `Draft a status page post: ${page.title}`),
    "Write a short post for the public status page below, for its visitors (customers, not engineers): a title of a few words, the impact (minor, major), the status (investigating, identified, monitoring, resolved) and a message of two or three calm, plain sentences: what is affected, since when, what we are doing. Use only the public component names below; no internal hostnames, IP addresses, error codes or blame. Match the tone of the earlier posts.",
    md.heading(2, "Open incidents"),
    open.length
      ? md.table(
          ["Component", "Kind", "Since (UTC)", "Technical cause (do not quote)"],
          open.map((i) => [names.get(i.monitorId), i.kind, i.startedAt, i.cause]),
        )
      : "None right now: the post is an announcement or a follow-up.",
    md.heading(2, "Components on the page"),
    md.kv(page.monitors.map((m) => [m.group || "Component", m.displayName])),
    posts.length > 0 && md.heading(2, "Earlier posts"),
    ...posts.slice(0, 5).map((p) =>
      md.join(
        md.heading(3, `${p.title} (${p.impact}, ${p.createdAt})`),
        md.kv(p.updates.map((u) => [u.status, u.body])),
      ),
    ),
  );
}
