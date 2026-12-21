// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link, Navigate, useNavigate, useParams, useSearchParams } from "react-router";
import { Activity, CircleAlert, Clock, History, Layers, ListChecks, Tag, Tags, UserRound, Users } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { BarList } from "@a31labs/rax/bar-list";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { Timeline } from "@a31labs/rax/timeline";
import { api, ApiError } from "@/kernel/api";
import { DetailFallback, useAction } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { AiActions } from "@/kernel/ai-actions";
import { issueMarkdown } from "./ai";
import { CommentsPanel } from "@/kernel/comments";
import { EventViewer, useEventDetail, validEvent } from "./event-viewer";
import { IssueFeedbackPanel } from "./feedback";
import { LinksPanel, linkLabel } from "./links";
import { MergedPanel } from "./merged";
import { SuspectCommitsPanel } from "./suspects";
import { AssigneeSelect, detailsText, StatusMenus, type StatusChange } from "./triage";
import { EventsChart, fmt, LevelBadge, personName, ReleaseLink, searchTerm, StatusBadge, textLink, useApi, useErrors } from "./lib";
import type { Activity as ActivityEntry, Comment, EventDetail, Feedback, IssueDetail, ReleaseDetail } from "./types";

// URL values go into API paths (incl. PATCH and DELETE): accept only their real shapes, so a
// crafted link (e.g. an encoded "../") can never point a request at another endpoint.
const validIssue = (s: string | undefined) => (s && /^[a-z0-9][a-z0-9-]*-[1-9]\d*$/i.test(s) ? s.toUpperCase() : null);

export function IssuePage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const param = useParams().issue;
  const valid = validIssue(param);
  const number = valid ?? "";
  const res = useApi<IssueDetail>(valid && e.issueApi(number));
  const event = useEventDetail(valid);
  const act = useAction();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const shortId = valid ?? "Issue";

  // A link of the project-first model (/:org/:project/errors/issues/42) arrives as 42?project=web.
  if (!valid && e.project && param && /^[1-9]\d*$/.test(param))
    return <Navigate to={e.href(`/issues/${e.project.slug.toUpperCase()}-${param}`, { event: params.get("event") })} replace />;
  if (!valid || !res.data)
    return (
      <DetailFallback
        res={valid ? res : { error: new ApiError(404, "not_found", "Issue not found."), reload: res.reload }}
        header={<PageHeader icon={<CircleAlert />} title={shortId} breadcrumbs={[{ label: "Issues", href: e.href("/issues") }, { label: shortId }]} />}
        what="issue"
        description="It may have been deleted, or it belongs to a project you cannot see."
        back={{ label: "Back to issues", href: e.href("/issues") }}
      />
    );

  const { issue, environments, tags, daily } = res.data;
  const detail = res.data;
  // The event shown below (?event=, default latest), loaded again so the copy needs no lifted state,
  // plus comments, feedback and the commits of the event's release; a part that fails is left out.
  const copyIssue = async () => {
    const which = validEvent(params.get("event"));
    const opt = <T,>(p: Promise<T>) => p.then((v) => v, () => undefined);
    const [evd, comments, feedback] = await Promise.all([
      which ? opt(api<EventDetail>(e.issueApi(number, `/events/${which}`))) : undefined,
      opt(api<{ comments: Comment[] }>(e.issueApi(number, "/comments")).then((d) => d.comments)),
      opt(api<{ feedback: Feedback[] }>(e.issueApi(number, "/feedback")).then((d) => d.feedback)),
    ]);
    const ev = evd?.event;
    const suspects = evd?.suspectCommits;
    const release = ev?.release || issue.lastRelease;
    const commits = release && !suspects
      ? await opt(api<ReleaseDetail>(e.api(`/releases/${encodeURIComponent(release)}`, { project: issue.project })).then((d) => d.commits.filter((c) => c.project === issue.project)))
      : undefined;
    const url = new URL(issue.url || e.href(`/issues/${shortId}`), window.location.origin).href;
    return issueMarkdown(issue.project, shortId, detail, ev, { url, comments, feedback, commits, commitsRelease: release, suspects });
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
            <AiActions org={e.org.slug} prompt="fix" target={shortId} alternate />
            <CopyForAI getText={copyIssue} />
            {e.canIn(issue.project, "errors.settings.manage") && (
              <ButtonLink href={e.href("/filters", { project: issue.project, message: filterPattern(issue.title) })} title="Drop new events like this one with an inbound filter of the project">
                Filter like this
              </ButtonLink>
            )}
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
        {issue.culprit && (
          <p className="m-0 text-sm text-ink-2">
            <Copyable value={issue.culprit} what="culprit" mono />
          </p>
        )}
        {!!issue.sampledEvents && (
          <p className="m-0 text-sm text-ink-2">
            Sampled: {fmt(issue.sampledEvents)} {issue.sampledEvents === 1 ? "event was" : "events were"} counted but not stored, because the issue exceeded the
            hourly cap of stored events.
          </p>
        )}
      </div>
      {act.error && <Alert tone="danger">{act.error.message}</Alert>}

      <StatGrid separate>
        <Stat label="Events" value={fmt(issue.eventCount)} icon={<Activity />} href={e.href("/events", { issue: shortId })} />
        <Stat label="Users" value={fmt(issue.userCount)} icon={<Users />} hint="the events show who" href={e.href("/events", { issue: shortId })} />
        <Stat label="First seen" value={<RelativeTime date={issue.firstSeen} />} icon={<History />} iconTone="neutral" />
        <Stat label="Last seen" value={<RelativeTime date={issue.lastSeen} />} icon={<Clock />} iconTone="neutral" />
      </StatGrid>

      <div className="grid min-w-0 gap-6 lg:grid-cols-3">
        {/* phones: one column ordered chart, assignee, activity, event, the rest (the columns are display: contents) */}
        <div className="contents lg:col-span-2 lg:flex lg:min-w-0 lg:flex-col lg:gap-6">
          <Panel icon={<Activity />} title="Events, last 30 days">
            <EventsChart buckets={daily} unit="day" label="Events, last 30 days" />
          </Panel>
          <div className="order-1 flex min-w-0 flex-col gap-6 lg:order-none">
            <EventViewer issueId={number} shortId={shortId} title={issue.title} event={event} />
          </div>
        </div>
        <div className="contents lg:flex lg:min-w-0 lg:flex-col lg:gap-6">
          <Panel icon={<UserRound />} title="Assignee">
            <AssigneeSelect issue={issue} issueId={number} onChanged={res.reload} />
          </Panel>
          <LinksPanel issue={issue} issueId={number} onChanged={res.reload} />
          <Panel icon={<ListChecks />} title="Activity">
            {detail.activity.length ? <Timeline items={detail.activity.map(activityItem)} /> : <p className="m-0 text-ink-2">No status changes yet.</p>}
          </Panel>
          <div className="order-2 flex min-w-0 flex-col gap-6 lg:order-none">
          {event.data?.suspectCommits && <SuspectCommitsPanel suspects={event.data.suspectCommits} project={issue.project} />}
          <CommentsPanel path={e.issueApi(number, "/comments")} canWrite={e.canIn(issue.project, "errors.issues.manage")} canModerate={e.canIn(issue.project, "errors.settings.manage")} />
          <IssueFeedbackPanel issueId={number} />
          <MergedPanel key={number} issue={issue} />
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
                    <h3 className="m-0 truncate font-mono text-base font-semibold" title={t.key}>{t.key}</h3>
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

/**
 * The issue title as an inbound filter pattern: messages starting with it (the title holds only the first
 * line of the first 200 characters of the message, and a pattern must match the whole message).
 */
const filterPattern = (title: string) => `${title.slice(0, 199)}*`;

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
      if (a.data.inactiveDays) return item("Resolved automatically", `No new event for ${a.data.inactiveDays} days.`, "ok");
      return item(`Resolved ${detailsText(a.data)}`.trim(), by, "ok");
    case "ignored":
      return item(`Ignored ${detailsText(a.data) || "forever"}`, by, "neutral");
    case "unresolved":
      return item("Reopened", by, "neutral");
    case "link_added":
      return item(`Linked ${linkLabel({ url: a.data.url ?? "", title: a.data.title ?? "" })}`, by, "neutral");
    case "link_removed":
      return item(`Unlinked ${linkLabel({ url: a.data.url ?? "", title: a.data.title ?? "" })}`, by, "neutral");
    case "regression":
      return item("Regression", a.data.release ? `A new event in release ${a.data.release} reopened it.` : "A new event reopened it.", "danger");
    default:
      return item("Back from ignored", `Unresolved again: ${unignoredBy[a.data.reason ?? ""] ?? "its ignore condition was met"}.`, "warn");
  }
}
