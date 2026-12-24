// SPDX-License-Identifier: AGPL-3.0-only

// "Copy for AI" texts of the Errors module (kernel/copy-for-ai.tsx caps and copies them).
import { commentsMarkdown } from "@/kernel/comments";
import { md, oneLine, truncate } from "@/kernel/copy-for-ai";
import { fmt, personName } from "@/kernel/format";
import type { Comment, Commit, ErrorEvent, Feedback, Frame, Issue, IssueDetail, Overview, ProjectEvent, Release, ReleaseDetail, Stacktrace, StatusDetails, SuspectCommits } from "./types";

const MAX_FRAMES = 40; // per stack, newest first
const MAX_CRUMBS = 30;
const MAX_BLOCK = 2_000; // bodies, extra data
const MAX_VARS = 500; // local variables of one in-app frame
const MAX_COMMITS = 20;
const CONTEXTS = ["runtime", "os", "client_os", "browser", "device", "app", "culture", "cloud_resource"];
const HIDDEN_HEADERS = /^(cookie|set-cookie|authorization|proxy-authorization)$/i;

/** An issue's short ID, its URL key: the upper-case project slug and the number (WEB-42). */
export const shortId = (project: string, n: number) => `${project.toUpperCase()}-${n}`;

const intro = (project: string) =>
  `An error from ${project} captured by Pulseward (Sentry-compatible). Help me find the root cause and a fix.`;

const json = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));
const pretty = (v: unknown) => truncate(typeof v === "string" ? v : JSON.stringify(v, null, 2), MAX_BLOCK);

function frameLine(f: Frame) {
  const file = f.filename || f.absPath || f.module || "?";
  const pos = [f.lineno, f.colno].filter((n) => n !== undefined).join(":");
  return oneLine(`- \`${f.function || "<anonymous>"}\` at ${file}${pos ? `:${pos}` : ""}${f.inApp ? " (in app)" : ""}`);
}

/** Context lines of a frame, numbered, the frame's own line marked with ">". */
function frameSource(f: Frame) {
  if (f.contextLine === undefined) return "";
  const pre = f.preContext ?? [];
  const first = (f.lineno ?? pre.length + 1) - pre.length;
  const lines = [...pre, f.contextLine, ...(f.postContext ?? [])];
  return md.code(lines.map((l, i) => `${i === pre.length ? ">" : " "} ${first + i} | ${l}`).join("\n"));
}

/** Frames newest call first, in-app ones with their source and local variables. */
function stack(trace: Stacktrace | undefined) {
  const frames = [...(trace?.frames ?? [])].reverse();
  if (!frames.length) return "No stack trace.";
  const shown = frames.slice(0, MAX_FRAMES).map((f) => {
    const vars = f.inApp && f.vars && Object.keys(f.vars).length ? `Local variables: ${truncate(JSON.stringify(f.vars), MAX_VARS)}` : "";
    const extra = [f.inApp ? frameSource(f) : "", vars].filter(Boolean).join("\n\n");
    return extra ? `${frameLine(f)}\n\n${extra.replace(/^/gm, "  ")}` : frameLine(f);
  });
  if (frames.length > MAX_FRAMES) shown.push(`- ... ${frames.length - MAX_FRAMES} older frames ${"[truncated]"}`);
  return `Frames, newest call first:\n\n${shown.join("\n")}`;
}

/** The whole event as Markdown sections, headings starting at `level`. */
export function eventMarkdown(ev: ErrorEvent, level = 2): string {
  const h = (n: number, t: string) => md.heading(level + n, t);
  const chain = [...(ev.exceptions ?? [])].reverse();
  const crumbs = (ev.breadcrumbs ?? []).slice(-MAX_CRUMBS);
  const req = ev.request;
  const c = ev.client;
  const contexts = Object.entries(ev.contexts ?? {}).filter(([k]) => CONTEXTS.includes(k));
  const thread = !chain.length ? (ev.threads ?? []).find((t) => t.crashed || t.current) ?? ev.threads?.[0] : undefined;

  return md.join(
    h(0, `Event ${ev.eventId}`),
    md.kv([
      ["Time", ev.timestamp],
      ["Trace ID", traceId(ev)],
      ["Level", ev.level],
      ["Platform", ev.platform],
      ["Environment", ev.environment],
      ["Release", ev.release],
      ["Dist", ev.dist],
      ["Transaction", ev.transaction],
      ["Server", ev.serverName],
      ["Logger", ev.logger],
    ]),
    !!ev.processingNotes?.length && md.join(h(1, "Processing notes"), ev.processingNotes.map((n) => `- ${oneLine(n)}`).join("\n")),
    ev.message && md.join(h(1, "Message"), md.code(truncate(ev.message, MAX_BLOCK))),
    chain.length > 0 &&
      md.join(
        h(1, "Exception (the raised one first, then its causes)"),
        ...chain.map((ex, i) =>
          md.join(
            h(2, `${i > 0 ? "Caused by: " : ""}${ex.type}${ex.value ? `: ${ex.value}` : ""}`),
            ex.mechanism && md.kv([["Mechanism", ex.mechanism.type], ["Handled", ex.mechanism.handled === undefined ? undefined : String(ex.mechanism.handled)]]),
            stack(ex.stacktrace),
          ),
        ),
      ),
    thread && md.join(h(1, `Thread ${thread.name || thread.id || ""}${thread.crashed ? " (crashed)" : ""}`), stack(thread.stacktrace)),
    crumbs.length > 0 &&
      md.join(
        h(1, `Breadcrumbs (last ${crumbs.length}, oldest first)`),
        md.table(
          ["Time", "Category", "Level", "Message / data"],
          crumbs.map((b) => [b.timestamp, b.category || b.type || "default", b.level, truncate([b.message, b.data && Object.keys(b.data).length ? json(b.data) : ""].filter(Boolean).join(" "), 300)]),
        ),
      ),
    req &&
      md.join(
        h(1, "Request"),
        md.kv([["Method", req.method], ["URL", req.url], ["Query", req.queryString]]),
        !!req.headers?.length && md.kv(req.headers.filter(([k]) => !HIDDEN_HEADERS.test(k)).map(([k, v]) => [`Header ${k}`, v])),
        req.data !== undefined && req.data !== null && md.code(pretty(req.data), typeof req.data === "string" ? "" : "json"),
      ),
    c &&
      md.join(
        h(1, "Client"),
        md.kv([
          ["IP", c.ip],
          ["Location", [c.city, c.region, c.country && `${c.country}${c.countryCode ? ` (${c.countryCode})` : ""}`].filter(Boolean).join(", ")],
          ["ASN", c.asn],
          ["Browser", c.browser],
          ["OS", c.os],
          ["Device", [c.device, c.deviceType].filter(Boolean).join(", ")],
          ["User agent", c.userAgent],
        ]),
      ),
    ev.user && md.join(h(1, "User"), md.kv(Object.entries(ev.user).map(([k, v]) => [k, json(v)]))),
    contexts.length > 0 &&
      md.join(
        h(1, "Contexts"),
        md.kv(
          contexts.map(([k, v]) => [
            k,
            v && typeof v === "object" ? Object.entries(v as Record<string, unknown>).filter(([kk]) => kk !== "type").map(([kk, vv]) => `${kk}=${json(vv)}`).join(", ") : json(v),
          ]),
        ),
      ),
    !!ev.tags?.length && md.join(h(1, "Tags"), md.kv(ev.tags.map(([k, v]) => [k, v]))),
    ev.extra && md.join(h(1, "Additional data"), md.code(pretty(ev.extra), "json")),
    ev.sdk && md.join(h(1, "SDK"), oneLine(`${ev.sdk.name} ${ev.sdk.version}`)),
  );
}

/** The condition of a resolved or ignored issue as words ("in the next release", "until 10 more events"), "" without one. */
export function detailsText(d: StatusDetails | undefined): string {
  if (!d) return "";
  if (d.inNextRelease) return "in the next release";
  if (d.inRelease) return `in release ${d.inRelease}`;
  if (d.ignoreUntilEscalating) return "until it escalates";
  if (d.ignoreUntil) return `until ${new Date(d.ignoreUntil).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}`;
  if (d.ignoreCount) return `until ${fmt(d.ignoreCount)} more ${d.ignoreCount === 1 ? "event" : "events"}`;
  if (d.ignoreUserCount) return `until ${fmt(d.ignoreUserCount)} more ${d.ignoreUserCount === 1 ? "user" : "users"}`;
  return "";
}

/** The event's trace ID (contexts.trace.trace_id), if the SDK sent one. */
export const traceId = (ev: ErrorEvent) => {
  const t = (ev.contexts?.trace as { trace_id?: unknown } | undefined)?.trace_id;
  return typeof t === "string" ? t : undefined;
};

const activityText = (a: IssueDetail["activity"][number]) =>
  ({
    resolved: a.data.inactiveDays ? `resolved automatically (no event for ${a.data.inactiveDays} days)` : `resolved ${detailsText(a.data)}`.trim(),
    ignored: `ignored ${detailsText(a.data) || "forever"}`,
    unresolved: "reopened",
    regression: `regression${a.data.release ? ` in release ${a.data.release}` : ""}`,
    unignored: `back from ignored (${a.data.reason ?? "condition met"})`,
    link_added: `linked ${a.data.url ?? ""}`,
    link_removed: `unlinked ${a.data.url ?? ""}`,
  })[a.kind];

/** What the issue page loads besides the detail, for its Copy for AI. */
export type IssueExtras = { url?: string; comments?: Comment[]; feedback?: Feedback[]; commits?: Commit[]; commitsRelease?: string; suspects?: SuspectCommits | null };

/** One issue and, if given, the event shown with it. */
export function issueMarkdown(project: string, shortId: string, d: IssueDetail, ev?: ErrorEvent, x: IssueExtras = {}): string {
  const i = d.issue;
  const feedback = (x.feedback ?? []).slice(0, 5);
  const commits = (x.commits ?? []).slice(0, MAX_COMMITS);
  return md.join(
    intro(project),
    md.heading(1, `Issue ${shortId}: ${i.title}`),
    md.kv([
      ["Dashboard", x.url],
      ["Status", i.status],
      ["Status condition", detailsText(i.statusDetails) || (i.status === "ignored" ? "forever" : undefined)],
      ["Level", i.level],
      ["Type", i.type],
      ["Platform", i.platform],
      ["Culprit", i.culprit],
      ["Events", i.eventCount],
      ["Events counted but not stored (hourly cap per issue)", i.sampledEvents || undefined],
      ["Affected users", i.userCount],
      ["First seen", i.firstSeen],
      ["Last seen", i.lastSeen],
      ["First release", i.firstRelease],
      ["Last release", i.lastRelease],
      ["Environments", d.environments.map((e) => `${e.name} (${e.eventCount} ${e.eventCount === 1 ? "event" : "events"})`).join(", ")],
      ["Assignee", i.assignee ? personName(i.assignee) : "unassigned"],
      ["External links", (i.links ?? []).map((l) => (l.title ? `${l.title} (${l.url})` : l.url)).join(", ") || undefined],
    ]),
    d.activity.length > 0 &&
      md.join(md.heading(2, "Activity (newest first)"), md.table(["Time", "Change", "By"], d.activity.slice(0, 10).map((a) => [a.createdAt, activityText(a), a.user ? personName(a.user) : "automatic"]))),
    commentsMarkdown(x.comments),
    feedback.length > 0 &&
      md.join(
        md.heading(2, `User feedback (newest ${feedback.length})`),
        md.table(["Time", "URL", "Comments"], feedback.map((f) => [f.createdAt, f.url, truncate(f.comments, 500)])),
      ),
    x.suspects && suspectsMarkdown(x.suspects),
    !x.suspects &&
      commits.length > 0 &&
      md.join(
        md.heading(2, `Commits of release ${x.commitsRelease}${x.commits!.length > commits.length ? ` (first ${commits.length})` : ""}`),
        md.table(["Commit", "Repository", "Author", "Message"], commits.map((c) => [c.id.slice(0, 12), c.repository, c.author, truncate(c.message.split("\n")[0] ?? "", 200)])),
      ),
    d.tags.length > 0 &&
      md.join(
        md.heading(2, "Top tags (most recent events)"),
        md.table(
          ["Tag", "Top values (count)"],
          d.tags.map((t) => [t.key, t.values.map((v) => `${v.value} (${v.count})`).join(", ")]),
        ),
      ),
    ev && eventMarkdown(ev, 2),
    ev && rawJson(ev),
  );
}

/** The event's suspect commits (or, when none touched the stack's files, the release's first commits). */
const suspectsMarkdown = (s: SuspectCommits) =>
  md.join(
    md.heading(2, s.suspect ? `Suspect commits of release ${s.release} (they changed files of the stack's in-app frames)` : `Commits of release ${s.release} (none changed files of the stack; first ${s.commits.length} of ${s.total})`),
    md.table(
      ["Commit", "Repository", "Author", "Message", ...(s.suspect ? ["Files"] : [])],
      s.commits.map((c) => [c.id.slice(0, 12), c.repository, c.author, truncate(c.message.split("\n")[0] ?? "", 200), ...(s.suspect ? [c.files.join(", ")] : [])]),
    ),
  );

// The full stored event last, so the AI has every field; if the text hits the size cap, the
// truncation cuts this part and keeps the readable summary above.
// Cookie and authorization headers are dropped (their values are already filtered server-side).
const rawJson = (ev: ErrorEvent) => {
  const request = ev.request && { ...ev.request, headers: ev.request.headers?.filter(([k]) => !/^(cookie|set-cookie|authorization|proxy-authorization)$/i.test(k)) };
  return md.join(md.heading(2, "Raw event JSON"), md.code(JSON.stringify({ ...ev, request }, null, 2), "json"));
};

/** A single event without its issue (the event panel). */
export const eventOnlyMarkdown = (project: string, shortId: string, title: string, ev: ErrorEvent) =>
  md.join(intro(project), md.heading(1, `${shortId}: ${title}`), eventMarkdown(ev, 2), rawJson(ev));

const issueRows = (issues: Issue[]) =>
  md.table(
    ["ID", "Title", "Culprit", "Level", "Status", "Events", "Last seen", "First seen"],
    issues.map((i) => [shortId(i.project, i.number), i.title, i.culprit, i.level, i.status, i.eventCount, i.lastSeen, i.firstSeen]),
  );

/** The visible page of the issue list. */
export function issuesMarkdown(project: string, filter: string, issues: Issue[]): string {
  return md.join(
    `Issues of ${project} from Pulseward (Sentry-compatible error tracking). Help me prioritize them and spot related ones.`,
    md.heading(1, `Issues (${filter})`),
    issues.length ? issueRows(issues) : "No issues match.",
  );
}

export function overviewMarkdown(project: string, environment: string | null, o: Overview): string {
  return md.join(
    `The error overview of ${project} from Pulseward (Sentry-compatible error tracking). Help me judge the error health and what to look at first.`,
    md.heading(1, `Errors overview${environment ? ` (environment ${environment})` : ""}`),
    md.kv([
      ["Unresolved issues", o.unresolved],
      ["New issues, last 24 hours", o.newIssues24h],
      ["Events, last 24 hours", o.events24h],
    ]),
    md.heading(2, "Events per hour, last 24 hours (hours without events left out)"),
    o.hourly.some((b) => b.count) ? md.table(["Hour starting", "Events"], o.hourly.filter((b) => b.count).map((b) => [b.t, b.count])) : "No events.",
    md.heading(2, "Top unresolved issues, last 24 hours"),
    o.topIssues.length ? issueRows(o.topIssues) : "None.",
  );
}

const eventRows = (events: ProjectEvent[]) =>
  md.table(
    ["Event ID", "Issue", "Message", "Level", "Environment", "Release", "User", "Time"],
    events.map((ev) => [ev.eventId, shortId(ev.project, ev.issueNumber), ev.message || ev.issueTitle, ev.level, ev.environment, ev.release, ev.user, ev.timestamp]),
  );

/** The visible page of the event list. */
export function eventsMarkdown(project: string, filter: string, events: ProjectEvent[]): string {
  return md.join(
    `Error events of ${project} from Pulseward (Sentry-compatible error tracking). Help me see patterns: which issues, releases, environments and users they concentrate on.`,
    md.heading(1, `Events (${filter})`),
    events.length ? eventRows(events) : "No events match.",
  );
}

/** Share of sessions without a crash or unhandled error ("99.95%"), "" without sessions. Never rounded up to 100%. */
export function crashFree(r: { sessions: number; crashedSessions: number }): string {
  if (!r.sessions) return "";
  const share = Math.max(0, 1 - r.crashedSessions / r.sessions);
  return `${(Math.floor(share * 10000) / 100).toLocaleString("en-US", { maximumFractionDigits: 2 })}%`;
}

/** The release list. */
export function releasesMarkdown(project: string, environment: string | null, releases: Release[]): string {
  return md.join(
    `Releases of ${project} from Pulseward (Sentry-compatible error tracking). Help me judge which releases introduced problems.`,
    md.heading(1, `Releases${environment ? ` (environment ${environment})` : ""}`),
    releases.length
      ? md.table(["Version", "Project", "Crash-free sessions", "Sessions", "Events", "New issues", "First seen", "Last seen"], releases.map((r) => [r.version, r.project, crashFree(r), r.sessions, r.eventCount, r.newIssues, r.firstSeen, r.lastSeen]))
      : "No releases.",
  );
}

/** One release: its projects, environments, daily events, deploys, commits and the issues new in it. */
export function releaseMarkdown(version: string, environment: string | null, d: ReleaseDetail, issues: Issue[]): string {
  return md.join(
    `A release of our app as seen by Pulseward (Sentry-compatible error tracking). Help me judge whether this release is healthy and which new issues it introduced.`,
    md.heading(1, `Release ${version}${environment ? ` (environment ${environment})` : ""}`),
    md.table(["Project", "Crash-free sessions", "Sessions", "Events", "New issues", "First seen", "Last seen"], d.releases.map((r) => [r.project, crashFree(r), r.sessions, r.eventCount, r.newIssues, r.firstSeen, r.lastSeen])),
    md.heading(2, "Events per environment"),
    d.environments.length ? md.table(["Environment", "Events", "Last seen"], d.environments.map((x) => [x.name || "(none)", x.eventCount, x.lastSeen])) : "None.",
    md.heading(2, "Events per day, last 30 days (days without events left out)"),
    d.daily.some((b) => b.count) ? md.table(["Day", "Events"], d.daily.filter((b) => b.count).map((b) => [b.t.slice(0, 10), b.count])) : "No events.",
    md.heading(2, "Deploys (newest first)"),
    d.deploys.length ? md.table(["Project", "Environment", "Finished", "Name"], d.deploys.slice(0, 20).map((x) => [x.project, x.environment, x.dateFinished, x.name])) : "None recorded.",
    md.heading(2, "Commits"),
    d.commits.length
      ? md.table(["Project", "Commit", "Repository", "Author", "Message"], d.commits.slice(0, 50).map((c) => [c.project, c.id.slice(0, 12), c.repository, c.author, truncate(c.message.split("\n")[0] ?? "", 200)]))
      : "None recorded.",
    md.heading(2, "Issues first seen in this release"),
    issues.length ? issueRows(issues) : "None.",
  );
}

/** The Errors part of an entity page (IP or user): the issues and recent events of that subject. */
export function entityMarkdown(what: string, issues: Issue[], events: ProjectEvent[]): string {
  return md.join(
    md.heading(2, `Errors (Sentry-compatible error tracking): ${what}`),
    md.heading(3, "Issues"),
    issues.length ? issueRows(issues) : "None.",
    md.heading(3, "Recent events"),
    events.length ? eventRows(events) : "None.",
  );
}
