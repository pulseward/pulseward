import { md } from "@/kernel/copy-for-ai";
import type { AccountProfile, Action, Finding, IpProfile, SecurityEvent } from "./types";

// "Copy for AI" texts: self-contained Markdown with the data and a request for analysis. Account
// keys are user IDs or email hashes (never emails); IPs appear only where the server stores them.

const eventRows = (events: SecurityEvent[]) =>
  md.table(
    ["Time", "Project", "Type", "Outcome", "Account", "IP", "Country", "Request", "Attributes"],
    events.map((e) => [
      e.timestamp,
      e.project,
      e.type,
      e.outcome,
      e.emailHash ? `email:${e.emailHash.slice(0, 12)}` : e.actorId,
      e.ip || (e.ipHash ? `hash:${e.ipHash.slice(0, 12)}` : ""),
      e.country,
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

export function findingMarkdown(f: Finding, evidence: SecurityEvent[], actions: Action[]) {
  return md.join(
    md.heading(1, `Security finding: ${f.title}`),
    md.kv([
      ["Rule", f.rule],
      ["Severity", f.severity],
      ["Status", f.status],
      ["Subject", `${f.subjectKind} ${f.subjectKind === "ip" ? f.ip || f.subject : f.subject}`],
      ["Country", f.country],
      ["Projects", f.projects.join(", ")],
      ["Measured", f.details.measured !== undefined ? `${f.details.measured} ${f.details.unit ?? ""} (limit ${f.details.limit} in ${f.details.windowSeconds} s)` : undefined],
      ["Events", f.eventCount],
      ["First seen", f.firstSeen],
      ["Last seen", f.lastSeen],
    ]),
    md.heading(2, "Response actions"),
    actions.length
      ? md.table(["Action", "Value", "Active", "Expires", "Automatic", "Reason"], actions.map((a) => [`${a.type} ${a.kind}`, a.value, a.active ? "yes" : "no", a.expiresAt ?? "never", a.automatic ? "yes" : "no", a.reason]))
      : "None yet.",
    md.heading(2, `Evidence (${evidence.length} events)`),
    evidence.length ? eventRows(evidence) : "No evidence kept.",
    md.heading(2, "Request"),
    "Assess this finding: real attack or false positive? Explain the evidence, recommend a response (temporary block, step-up, account lock, nothing) and changes to the app or the detection thresholds.",
  );
}

export function profileMarkdown(kind: "IP" | "account", id: string, p: IpProfile | AccountProfile, events: SecurityEvent[]) {
  const st = p.stats;
  return md.join(
    md.heading(1, `Security profile of ${kind} ${id}`),
    md.kv([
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
