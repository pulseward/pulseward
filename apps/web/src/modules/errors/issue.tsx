import { useState } from "react";
import { Link, Navigate, useNavigate, useParams, useSearchParams } from "react-router";
import { Activity, ChevronLeft, ChevronRight, ChevronsLeft, ChevronsRight, CircleAlert, Clock, FileText, History, Layers, Tag, Tags, UserRound, Users } from "lucide-react";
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
import { api, ApiError } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { eventOnlyMarkdown, issueMarkdown } from "./ai";
import { ClientPanel } from "./client";
import { CommentsPanel } from "./comments";
import { EventSections } from "./event";
import { IssueFeedbackPanel } from "./feedback";
import { AssigneeSelect } from "./triage";
import { EventsChart, fmt, LevelBadge, LoadError, ReleaseLink, searchTerm, StatusBadge, textLink, useApi, useErrors } from "./lib";
import type { EventDetail, IssueDetail, IssueStatus } from "./types";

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
  const [busy, setBusy] = useState<IssueStatus | null>(null);
  const [actionError, setActionError] = useState<string>();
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
  const setStatus = async (status: IssueStatus) => {
    setBusy(status);
    setActionError(undefined);
    try {
      await api(e.issueApi(number), { method: "PATCH", body: { status } });
      res.reload();
    } catch (err) {
      setActionError((err as Error).message);
    } finally {
      setBusy(null);
    }
  };
  const statusButton = (status: IssueStatus, label: string) => (
    <Button onClick={() => void setStatus(status)} loading={busy === status} disabled={busy !== null && busy !== status}>
      {label}
    </Button>
  );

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
                <>
                  {statusButton("resolved", "Resolve")}
                  {statusButton("ignored", "Ignore")}
                </>
              ) : (
                statusButton("unresolved", "Reopen")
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
        {issue.culprit && <p className="m-0 truncate font-mono text-sm text-ink-2">{issue.culprit}</p>}
      </div>
      {actionError && <Alert tone="danger">{actionError}</Alert>}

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
            {environments.length ? (
              <BarList label="Events per environment" items={environments.map((env) => ({ label: env.name || "(none)", value: env.eventCount, href: env.name ? e.href(`/issues/${shortId}`, { env: env.name }) : undefined }))} />
            ) : (
              <p className="m-0 text-ink-2">No environment reported.</p>
            )}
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
                      // ponytail: rax BarList rows grow with long labels (grid item min-width: auto); min-w-0 restores the ellipsis.
                      className="[&_li]:min-w-0"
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
  const [params, setParams] = useSearchParams();
  const selected = validEvent(params.get("event"));
  const res = useApi<EventDetail>(selected && e.issueApi(number, `/events/${selected}`));
  const go = (id: string) =>
    setParams((p) => {
      if (id === "latest") p.delete("event");
      else p.set("event", id);
      return p;
    });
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
