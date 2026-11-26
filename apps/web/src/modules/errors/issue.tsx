import { useState } from "react";
import { Link, Navigate, useNavigate, useParams, useSearchParams } from "react-router";
import { Activity, ChevronLeft, ChevronRight, ChevronsLeft, ChevronsRight, CircleAlert, Clock, FileText, History, Layers, ListChecks, Tag, Tags, UserRound, Users } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { BarList } from "@a31labs/rax/bar-list";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { EmptyState } from "@a31labs/rax/empty-state";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Spinner } from "@a31labs/rax/spinner";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { Timeline } from "@a31labs/rax/timeline";
import { api, ApiError, withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { useAction } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { eventOnlyMarkdown, issueMarkdown } from "./ai";
import { ClientPanel } from "./client";
import { CommentsPanel } from "./comments";
import { EventSections } from "./event";
import { IssueFeedbackPanel } from "./feedback";
import { AssigneeSelect, detailsText, StatusMenus, type StatusChange } from "./triage";
import { EventsChart, fmt, LevelBadge, LoadError, personName, ReleaseLink, searchTerm, StatusBadge, textLink, useApi, useErrors, useParam } from "./lib";
import type { Activity as ActivityEntry, ErrorEvent, EventDetail, IssueDetail } from "./types";

// URL values go into API paths (incl. PATCH and DELETE): accept only their real shapes, so a
// crafted link (e.g. an encoded "../") can never point a request at another endpoint.
const validIssue = (s: string | undefined) => (s && /^[a-z0-9][a-z0-9-]*-[1-9]\d*$/i.test(s) ? s.toUpperCase() : null);
const validEvent = (s: string | null) => (s === null ? "latest" : /^([0-9a-f]{32}|latest|oldest)$/.test(s) ? s : null);

export function IssuePage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const param = useParams().issue;
  const valid = validIssue(param);
  const number = valid ?? "";
  const res = useApi<IssueDetail>(valid && e.issueApi(number));
  const act = useAction();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const shortId = valid ?? "Issue";

  // A link of the project-first model (/:org/:project/errors/issues/42) arrives as 42?project=web.
  if (!valid && e.project && param && /^[1-9]\d*$/.test(param))
    return <Navigate to={e.href(`/issues/${e.project.slug.toUpperCase()}-${param}`, { event: params.get("event") })} replace />;
  if (!valid || (res.error instanceof ApiError && res.error.status === 404))
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<CircleAlert />} title={shortId} breadcrumbs={[{ label: "Issues", href: e.href("/issues") }, { label: shortId }]} />
        <Panel>
          <EmptyState
            title="Issue not found"
            description="It may have been deleted, or it belongs to a project you cannot see."
            action={
              <ButtonLink href={e.href("/issues")} variant="primary">
                Back to issues
              </ButtonLink>
            }
          />
        </Panel>
      </div>
    );
  if (res.error)
    return (
      <LoadError title="Could not load the issue" error={res.error} retry={res.reload} />
    );
  if (!res.data)
    return (
      <div className="grid place-items-center py-16">
        <Spinner />
      </div>
    );

  const { issue, environments, tags, daily } = res.data;
  const detail = res.data;
  // The event shown below (?event=, default latest), loaded again so the copy needs no lifted state.
  const copyIssue = async () => {
    const which = validEvent(params.get("event"));
    const ev = which ? await api<EventDetail>(e.issueApi(number, `/events/${which}`)).then((d) => d.event, () => undefined) : undefined;
    return issueMarkdown(issue.project, shortId, detail, ev);
  };
  const releaseLink = (v: string) => <ReleaseLink e={e} version={v} project={issue.project} />;
  const setStatus = (change: StatusChange) =>
    act.run(async () => {
      await api(e.issueApi(number), { method: "PATCH", body: change });
      res.reload();
    }, change.status);
  const condition = detailsText(issue.statusDetails) || (issue.status === "ignored" ? "forever" : "");

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<CircleAlert />}
        title={shortId}
        breadcrumbs={[{ label: "Issues", href: e.href("/issues") }, { label: shortId }]}
        actions={
          <div className="flex flex-wrap gap-2">
            <CopyForAI getText={copyIssue} />
            {e.canIn(issue.project, "errors.issues.manage") &&
              (issue.status === "unresolved" ? (
                <StatusMenus busy={act.running} onChange={(c) => void setStatus(c)} />
              ) : (
                <Button onClick={() => void setStatus({ status: "unresolved" })} loading={act.running === "unresolved"} disabled={act.busy}>
                  Reopen
                </Button>
              ))}
            {e.canIn(issue.project, "errors.settings.manage") && (
              <Button variant="danger" onClick={() => setConfirmDelete(true)}>
                Delete
              </Button>
            )}
          </div>
        }
      />
      <div className="flex min-w-0 flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Link to={e.href("/issues", { status: issue.status })} title={`${issue.status} issues`}>
            <StatusBadge status={issue.status} />
          </Link>
          {condition && <span className="text-sm text-ink-2">{condition}</span>}
          <Link to={e.href("/issues", { status: "all", level: issue.level })} title={`${issue.level} issues`}>
            <LevelBadge level={issue.level} />
          </Link>
          <Copyable value={shortId} what="short ID" mono display={<span className="text-sm text-ink-2">{shortId}</span>} />
          <Link to={e.href("/issues", { project: issue.project })} className={`text-sm ${textLink}`} title="Issues of this project">
            {issue.project}
          </Link>
        </div>
        <h2 className="m-0 line-clamp-3 text-lg font-bold break-words" title={issue.title}>
          {issue.title}
        </h2>
        {issue.culprit && <p className="m-0 font-mono text-sm break-all text-ink-2">{issue.culprit}</p>}
        {!!issue.sampledEvents && (
          <p className="m-0 text-sm text-ink-2">
            Sampled: {fmt(issue.sampledEvents)} {issue.sampledEvents === 1 ? "event was" : "events were"} counted but not stored, because the issue exceeded the
            hourly cap of stored events.
          </p>
        )}
      </div>
      {act.error && <Alert tone="danger">{act.error.message}</Alert>}

      <StatGrid separate>
        <Stat label="Events" value={fmt(issue.eventCount)} icon={<Activity />} />
        <Stat label="Users" value={fmt(issue.userCount)} icon={<Users />} />
        <Stat label="First seen" value={<RelativeTime date={issue.firstSeen} />} icon={<History />} iconTone="neutral" />
        <Stat label="Last seen" value={<RelativeTime date={issue.lastSeen} />} icon={<Clock />} iconTone="neutral" />
      </StatGrid>

      <div className="grid min-w-0 gap-6 lg:grid-cols-3">
        <div className="flex min-w-0 flex-col gap-6 lg:col-span-2">
          <Panel icon={<Activity />} title="Events, last 30 days">
            <EventsChart buckets={daily} unit="day" label="Events, last 30 days" />
          </Panel>
          <EventViewer issueId={number} shortId={shortId} title={issue.title} />
        </div>
        <div className="flex min-w-0 flex-col gap-6">
          <Panel icon={<UserRound />} title="Assignee">
            <AssigneeSelect issue={issue} issueId={number} onChanged={res.reload} />
          </Panel>
          <Panel icon={<ListChecks />} title="Activity">
            {detail.activity.length ? <Timeline items={detail.activity.map(activityItem)} /> : <p className="m-0 text-ink-2">No status changes yet.</p>}
          </Panel>
          <CommentsPanel issueId={number} project={issue.project} />
          <IssueFeedbackPanel issueId={number} />
          <Panel icon={<Tag />} title="Releases">
            <KeyValueList
              items={[
                { key: "First seen in", value: issue.firstRelease ? releaseLink(issue.firstRelease) : "–" },
                { key: "Last seen in", value: issue.lastRelease ? releaseLink(issue.lastRelease) : "–" },
              ]}
            />
          </Panel>
          <Panel icon={<Layers />} title="Environments">
            <BarList
              label="Events per environment"
              empty={{ title: "No environment reported" }}
              items={environments.map((env) => ({ label: env.name || "(none)", value: env.eventCount, href: env.name ? e.href(`/issues/${shortId}`, { env: env.name }) : undefined }))}
            />
          </Panel>
          <Panel icon={<Tags />} title="Tags" description="Top values over the most recent events.">
            {tags.length ? (
              <div className="flex flex-col gap-5">
                {tags.map((t) => (
                  <section key={t.key} className="flex flex-col gap-2">
                    <h3 className="m-0 truncate font-mono text-base font-semibold">{t.key}</h3>
                    <BarList
                      label={`Top values of ${t.key}`}
                      showShare
                      items={t.values.map((v) => ({
                        label: (
                          <Link to={e.href("/issues", { status: "all", q: searchTerm(t.key, v.value) })} title={`Issues with ${t.key} ${v.value}`}>
                            {v.value}
                          </Link>
                        ),
                        value: v.count,
                      }))}
                    />
                  </section>
                ))}
              </div>
            ) : (
              <p className="m-0 text-ink-2">No tags.</p>
            )}
          </Panel>
        </div>
      </div>

      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={`Delete ${shortId}?`}
        description="The issue and all its events are deleted for good. New events with the same fingerprint open a new issue."
        confirmLabel="Delete issue"
        onConfirm={async () => {
          await api(e.issueApi(number), { method: "DELETE" });
          navigate(e.href("/issues"));
        }}
      />
    </div>
  );
}

/** One event of the issue, chosen by ?event=<id> (default: the latest), with oldest/older/newer/latest navigation. */
export function EventViewer({ issueId: number, shortId, title }: { issueId: string; shortId: string; title: string }) {
  const e = useErrors();
  const { params, set } = useParam();
  const selected = validEvent(params.get("event"));
  const res = useApi<EventDetail>(selected && e.issueApi(number, `/events/${selected}`));
  const go = (id: string) => set({ event: id === "latest" ? null : id });
  const d = res.data;
  const ev = d?.event;

  return (
    <>
      <Panel icon={<FileText />} title="Event" actions={ev && <CopyForAI size="sm" label="Copy event for AI" getText={() => eventOnlyMarkdown(shortId.slice(0, shortId.lastIndexOf("-")).toLowerCase(), shortId, title, ev)} />}>
        <div className="flex flex-col gap-4">
          <nav aria-label="Events" className="flex flex-wrap gap-2">
            <Button size="sm" disabled={!d?.prevEventId} onClick={() => go("oldest")}>
              <ChevronsLeft aria-hidden size={16} /> Oldest
            </Button>
            <Button size="sm" disabled={!d?.prevEventId} onClick={() => go(d!.prevEventId!)}>
              <ChevronLeft aria-hidden size={16} /> Older
            </Button>
            <Button size="sm" disabled={!d?.nextEventId} onClick={() => go(d!.nextEventId!)}>
              Newer <ChevronRight aria-hidden size={16} />
            </Button>
            <Button size="sm" disabled={!d?.nextEventId} onClick={() => go("latest")}>
              Latest <ChevronsRight aria-hidden size={16} />
            </Button>
          </nav>
          {!selected || res.error ? (
            <Alert tone="danger" title={!selected || (res.error instanceof ApiError && res.error.status === 404) ? "Event not found" : "Could not load the event"}>
              {res.error?.message}{" "}
              <Button size="sm" onClick={() => go("latest")}>
                Show the latest event
              </Button>
            </Alert>
          ) : !ev ? (
            <Skeleton width="60%" />
          ) : (
            <KeyValueList
              items={[
                { key: "Event ID", value: <Copyable value={ev.eventId} what="event ID" mono /> },
                { key: "Time", value: <RelativeTime date={ev.timestamp} /> },
                ...(ev.environment ? [{ key: "Environment", value: <Link to={e.href("/issues", { env: ev.environment })} className={textLink} title="Issues in this environment">{ev.environment}</Link> }] : []),
                ...(traceId(ev) ? [{ key: "Trace", value: <TraceLink traceId={traceId(ev)!} project={shortId.slice(0, shortId.lastIndexOf("-")).toLowerCase()} /> }] : []),
                ...(ev.release ? [{ key: "Release", value: <ReleaseLink e={e} version={ev.release} project={shortId.slice(0, shortId.lastIndexOf("-")).toLowerCase()} /> }] : []),
                ...(ev.transaction ? [{ key: "Transaction", value: ev.transaction, mono: true }] : []),
                ...(ev.serverName ? [{ key: "Server", value: ev.serverName, mono: true }] : []),
              ]}
            />
          )}
        </div>
      </Panel>
      {ev && <ClientPanel event={ev} />}
      {ev && <EventSections key={ev.eventId} event={ev} />}
    </>
  );
}

const unignoredBy: Record<string, string> = {
  until: "its ignore time ran out",
  events: "it got the events it was ignored for",
  users: "it affected the users it was ignored for",
  escalating: "it escalated",
};

/** One status change as a Timeline item. */
function activityItem(a: ActivityEntry, i: number) {
  const by = a.user ? `by ${personName(a.user)}` : "";
  const item = (title: string, description: string, tone: "ok" | "neutral" | "danger" | "warn") => ({
    id: `${a.createdAt}-${i}`,
    title,
    time: <RelativeTime date={a.createdAt} />,
    description,
    tone,
  });
  switch (a.kind) {
    case "resolved":
      return item(`Resolved ${detailsText(a.data)}`.trim(), by, "ok");
    case "ignored":
      return item(`Ignored ${detailsText(a.data) || "forever"}`, by, "neutral");
    case "unresolved":
      return item("Reopened", by, "neutral");
    case "regression":
      return item("Regression", a.data.release ? `A new event in release ${a.data.release} reopened it.` : "A new event reopened it.", "danger");
    default:
      return item("Back from ignored", `Unresolved again: ${unignoredBy[a.data.reason ?? ""] ?? "its ignore condition was met"}.`, "warn");
  }
}

/** The event's trace ID (contexts.trace.trace_id), if it carries one. */
const traceId = (ev: ErrorEvent) => {
  const id = (ev.contexts?.trace as { trace_id?: unknown } | undefined)?.trace_id;
  return typeof id === "string" && /^[0-9a-f]{32}$/i.test(id) ? id.toLowerCase() : null;
};

/** The trace ID with copy, linking to the Observe trace where the user may see Observe, else to the issues of the trace. */
function TraceLink({ traceId, project }: { traceId: string; project: string }) {
  const e = useErrors();
  const t = useTenant();
  const observe = (t.moduleEnabled?.("observe") ?? true) && e.canIn(project, "observe.overview.view");
  const href = observe
    ? withQuery(`/${e.org.slug}/observe/traces/${traceId}`, { project: e.project?.slug, env: e.environment })
    : e.href("/issues", { q: `trace:${traceId}` });
  return (
    <Copyable
      value={traceId}
      what="trace ID"
      mono
      display={
        <Link to={href} className={`break-all ${textLink}`} title={observe ? "Open the trace in Observe" : "Issues of this trace"}>
          {traceId}
        </Link>
      }
    />
  );
}
