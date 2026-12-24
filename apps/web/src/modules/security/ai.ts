// SPDX-License-Identifier: AGPL-3.0-only

import { commentsMarkdown, type Comment } from "@/kernel/comments";
import { md } from "@/kernel/copy-for-ai";
import { ACTION_TEXT, count, sdkUpdateText } from "./lib";
import type { AccountProfile, Action, Finding, IpProfile, Overview, SecurityEvent } from "./types";

// "Copy for AI" texts: self-contained Markdown with the data and a request for analysis. Account
// keys are user IDs or email hashes (never emails); IPs appear only where the server stores them.

const eventRows = (events: SecurityEvent[]) =>
  md.table(
    ["Time", "Project", "Type", "Outcome", "Account", "IP", "Country", "Reputation", "AI agent", "Request", "Attributes"],
    events.map((e) => [
      e.timestamp,
      e.project,
      e.type,
      e.outcome,
      e.emailHash ? `email:${e.emailHash.slice(0, 12)}` : e.actorId,
      e.ip || (e.ipHash ? `hash:${e.ipHash.slice(0, 12)}` : ""),
      e.country,
      (e.reputation ?? []).join(", "),
      e.client?.agent ? `${e.client.agent} (${e.client.agentCategory ?? ""})` : "",
      [e.method, e.route, e.status].filter(Boolean).join(" "),
      Object.keys(e.attributes ?? {}).length ? JSON.stringify(e.attributes) : "",
    ]),
  );

export function eventsMarkdown(events: SecurityEvent[], ctx: { scope: string; from: string; to: string; filters: Record<string, string> }) {
  return md.join(
    md.heading(1, "Pulseward Security: events"),
    md.kv([
      ["Scope", ctx.scope],
      ["Time range", `${ctx.from} to ${ctx.to}`],
      ...Object.entries(ctx.filters).filter(([, v]) => v).map(([k, v]) => [`Filter ${k}`, v] as [string, string]),
      ["Events shown", events.length],
    ]),
    "Security events reported by our apps through the Pulseward security SDK (sign-ins, denials, rate limits, admin actions, local detections).",
    events.length ? eventRows(events) : "No events.",
    md.heading(2, "Request"),
    "Analyse these events: are they an attack (brute force, credential stuffing, enumeration, abuse) or normal use? Name the accounts and IPs involved, what to do now, and what to change in the apps to prevent it.",
  );
}

export function eventMarkdown(e: SecurityEvent) {
  return md.join(
    md.heading(1, `Pulseward Security: event ${e.type}`),
    md.kv([["Event ID", e.id], ["Project", e.project], ["Severity", e.severity]]),
    "One security event reported by our app through the Pulseward security SDK.",
    eventRows([e]),
    md.heading(2, "Request"),
    "Explain what happened: attack or normal use? Did the app handle it right, and what should change in the app (a missing check, a leaking error, a route that should be guarded)?",
  );
}

export function findingMarkdown(f: Finding, evidence: SecurityEvent[], actions: Action[], ctx: { rule?: { title: string; description: string }; policy?: { action: string }; comments?: Comment[]; response?: string } = {}) {
  return md.join(
    md.heading(1, `Security finding: ${f.title}`),
    md.kv([
      ["ID", f.shortId],
      ["Rule", f.rule],
      ["Rule description", ctx.rule?.description],
      ["Response", ctx.response ?? f.response],
      ["Rule action now in the raising project", ctx.policy && (`${ctx.policy.action} (${ACTION_TEXT[ctx.policy.action as keyof typeof ACTION_TEXT] ?? ""})`)],
      ["Severity", f.severity],
      ["Status", f.status],
      ["Subject", `${f.subjectKind} ${f.subjectKind === "ip" ? f.ip || f.subject : f.subject}`],
      ["Country", f.country],
      ["Projects", f.projects.join(", ")],
      ["Measured", f.details.measured !== undefined ? `${count(f.details.measured, f.details.unit ?? "")} (limit ${f.details.limit} in ${f.details.windowSeconds} s)` : undefined],
      ["Would have blocked", f.details.wouldBlock ? `${f.details.wouldBlock.kind} ${f.details.wouldBlock.value} for ${f.details.wouldBlock.seconds} s (rule on Block)` : undefined],
      ["Events", f.eventCount],
      ["First seen", f.firstSeen],
      ["Last seen", f.lastSeen],
    ]),
    md.heading(2, "Response actions"),
    actions.length
      ? md.table(["Action", "Value", "Active", "Expires", "Automatic", "Refused requests", "Reason"], actions.map((a) => [`${a.type} ${a.kind}`, a.value, a.active ? "yes" : "no", a.expiresAt ?? "never", a.automatic ? "yes" : "no", a.refused ?? "", a.reason]))
      : "None yet.",
    md.heading(2, `Evidence (${count(evidence.length, "events")})`),
    evidence.length ? eventRows(evidence) : "No evidence kept.",
    commentsMarkdown(ctx.comments),
    md.heading(2, "Request"),
    "Assess this finding: real attack or false positive? Explain the evidence, recommend a response (temporary block, require new sign-in, account lock, nothing) and changes to the app or the detection thresholds.",
  );
}

export function profileMarkdown(kind: "IP" | "account", id: string, p: IpProfile | AccountProfile, events: SecurityEvent[]) {
  const st = p.stats;
  return md.join(
    md.heading(1, `Security profile of ${kind} ${id}`),
    md.kv([
      ["IP reputation", "reputation" in p && p.reputation.length ? `${p.reputation.join(", ")} (public lists: Tor exit nodes, Spamhaus DROP, abuse.ch Feodo Tracker botnet C2; datacenter = a hosting network's ASN)` : undefined],
      ["Blocked by the app's SDK until", p.appBlockedUntil ?? undefined],
      ["First seen", st.firstSeen],
      ["Last seen", st.lastSeen],
      ["Events", st.events],
      ["Failed sign-ins", st.failedAuth],
      ["Successful sign-ins", st.logins],
      ["Denied", st.denied],
      ["Blocked", st.blocked],
      ["Projects", st.projects.join(", ")],
      ["Countries", st.countries.map((c) => `${c.key} (${c.count})`).join(", ")],
      ["Event types", st.types.map((t) => `${t.key} (${t.count})`).join(", ")],
    ]),
    md.heading(2, "Findings"),
    p.findings.length ? md.table(["Title", "Severity", "Status", "Last seen"], p.findings.map((f) => [f.title, f.severity, f.status, f.lastSeen])) : "None.",
    md.heading(2, "Actions"),
    p.actions.length ? md.table(["Action", "Value", "Active", "Expires"], p.actions.map((a) => [`${a.type} ${a.kind}`, a.value, a.active ? "yes" : "no", a.expiresAt ?? "never"])) : "None.",
    md.heading(2, "Recent events"),
    events.length ? eventRows(events) : "None.",
    md.heading(2, "Request"),
    `Is this ${kind} malicious, compromised or legitimate? Explain the pattern and recommend a response.`,
  );
}

const findingRows = (findings: Finding[]) =>
  md.table(
    ["Title", "Rule", "Severity", "Status", "Response", "Subject", "Projects", "Events", "Last seen"],
    findings.map((f) => [f.title, f.rule, f.severity, f.status, f.response, `${f.subjectKind} ${f.subjectKind === "ip" ? f.ip || f.subject : f.subject}`, f.projects.join(", ") || f.project, f.eventCount, f.lastSeen]),
  );

export function findingsMarkdown(findings: Finding[], ctx: { scope: string; filters: Record<string, string> }) {
  return md.join(
    md.heading(1, "Pulseward Security: findings"),
    md.kv([["Scope", ctx.scope], ...Object.entries(ctx.filters).filter(([, v]) => v).map(([k, v]) => [`Filter ${k}`, v] as [string, string]), ["Findings shown", findings.length]]),
    "Detections of the Pulseward security platform rules over events our apps report.",
    findings.length ? findingRows(findings) : "No findings.",
    md.heading(2, "Request"),
    "Prioritize these findings: which are likely real attacks, which look related (same IP, account or time), and what should we respond with first?",
  );
}

export function actionsMarkdown(actions: Action[], scope: string) {
  return md.join(
    md.heading(1, "Pulseward Security: response actions"),
    md.kv([["Scope", scope], ["Actions shown", actions.length]]),
    actions.length
      ? md.table(["Action", "Value", "Project", "Active", "Expires", "Automatic", "Refused requests", "Reason", "Created"], actions.map((a) => [`${a.type} ${a.kind}`, a.value, a.orgWide ? "all projects" : a.project, a.active ? "yes" : "no", a.expiresAt ?? "never", a.automatic ? "yes" : "no", a.refused ?? "", a.reason, a.createdAt]))
      : "None.",
    md.heading(2, "Request"),
    "Review these blocks and other responses: are any too broad, stale or missing? Suggest what to revoke or extend.",
  );
}

export function overviewMarkdown(o: Overview, ctx: { scope: string; from: string; to: string }) {
  return md.join(
    md.heading(1, "Pulseward Security: overview"),
    md.kv([
      ["Scope", ctx.scope],
      ["Time range", `${ctx.from} to ${ctx.to}`],
      ["Events", o.totals.events],
      ["Failed sign-ins", o.totals.failedAuth],
      ["Sign-ins", o.totals.logins],
      ["Blocked", o.totals.blocked],
      ["Denied", o.totals.denied],
      ["Open findings", o.totals.openFindings],
      ["Active blocks (now)", o.totals.activeBlocks],
      ["Projects with a setting on Block", `${o.enforce.length} of ${o.projects}`],
      ...(o.wouldBlock && o.enforce.length < o.projects
        ? ([["Enforce would have blocked", `${o.wouldBlock.requests} requests by SDK rules, ${o.wouldBlock.findings} findings automatically, ${o.wouldBlock.subjects} IPs and accounts`]] as [string, string][])
        : []),
    ]),
    ...(o.sdk?.length ? [md.heading(2, "Outdated security SDK"), md.kv(o.sdk.map((p) => [p.project, sdkUpdateText(p)]))] : []),
    md.heading(2, "Top attacked accounts"),
    o.topAccounts.length ? md.table(["Account", "Failed", "Events"], o.topAccounts.map((a) => [a.account, a.failed, a.total])) : "None.",
    md.heading(2, "Top IPs"),
    o.topIps.length ? md.table(["IP", "Country", "Suspicious", "Events"], o.topIps.map((r) => [r.ip || `hash:${r.ipHash.slice(0, 12)}`, r.country, r.failed, r.total])) : "None.",
    md.heading(2, "Open findings"),
    o.recentFindings.length ? findingRows(o.recentFindings) : "None.",
    md.heading(2, "Request"),
    "Summarize our security posture in this range: anything under attack, what needs a response now?",
  );
}

/** The Security part of an entity page: the profile, one heading level down. */
export const entityMarkdown = (kind: "IP" | "account", id: string, p: IpProfile | AccountProfile) =>
  profileMarkdown(kind, id, p, [])
    .replace(/^## /gm, "### ")
    .replace(/^# Security profile of/m, "## Security (attack detection):")
    .replace(/\n### Recent events\n\nNone\./, "");
