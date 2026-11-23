import { Link, useNavigate } from "react-router";
import { MessageSquareText } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { LoadMore, shortId, textLink, useApi, useCursorList, useErrors, UserLink } from "./lib";
import type { Feedback } from "./types";

const who = (f: Feedback) => [f.name, f.email].filter(Boolean).join(" · ") || "Anonymous";

/** User feedback of the projects in view, newest first. Rows open the linked event in its issue. */
export function FeedbackPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const list = useCursorList<Feedback>(e.api("/feedback"), "feedback");
  const columns: Column<Feedback>[] = [
    {
      id: "comments",
      header: "Feedback",
      sortValue: (f) => f.comments,
      cell: (f) => (
        <span className="flex max-w-72 min-w-0 flex-col sm:max-w-md lg:max-w-xl">
          <span className="truncate" title={f.comments}>
            {f.comments}
          </span>
          <span className="truncate text-sm font-normal text-ink-2">{who(f)}</span>
        </span>
      ),
    },
    {
      id: "issue",
      header: "Issue",
      sortValue: (f) => (f.issueNumber !== null ? shortId(f.project, f.issueNumber) : null),
      hideable: true,
      cell: (f) =>
        f.issueNumber !== null && (
          <Link to={e.href(`/issues/${shortId(f.project, f.issueNumber)}`)} className={`block max-w-56 truncate font-mono ${textLink}`} title={f.issueTitle ?? ""}>
            {shortId(f.project, f.issueNumber)}
          </Link>
        ),
    },
    { id: "email", header: "User", sortValue: (f) => f.email, hideable: true, cell: (f) => f.email && <UserLink org={e.org.slug} user={f.email} className="max-w-56" /> },
    { id: "source", header: "Source", cell: (f) => f.source.replaceAll("_", " "), sortValue: (f) => f.source, hideable: true },
    { id: "time", header: "Received", cell: (f) => <RelativeTime date={f.createdAt} />, sortValue: (f) => f.createdAt, firstSort: "desc", hideable: true },
  ];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader icon={<MessageSquareText />} title="Feedback" />
      <DataTable
        label="User feedback"
        rows={list.rows}
        columns={columns}
        getRowId={(f) => f.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(f) => (f.issueNumber !== null && f.eventId ? e.href(`/issues/${shortId(f.project, f.issueNumber)}`, { event: f.eventId }) : undefined)}
        onRowNavigate={(h) => navigate(h)}
        empty={{
          title: "No feedback yet",
          description: "Feedback from the Sentry feedback widget, Sentry.captureFeedback or the crash report dialog shows up here.",
        }}
      />
      <LoadMore list={list} />
    </div>
  );
}

/** Feedback users sent about events of this issue. */
export function IssueFeedbackPanel({ issueId }: { issueId: string }) {
  const e = useErrors();
  const res = useApi<{ feedback: Feedback[] }>(e.issueApi(issueId, "/feedback"));
  const list = res.data?.feedback;
  return (
    <Panel icon={<MessageSquareText />} title="User feedback">
      {res.error ? (
        <Alert tone="danger" title="Could not load feedback">
          {res.error.message}{" "}
          <Button size="sm" onClick={res.reload}>
            Retry
          </Button>
        </Alert>
      ) : !list ? (
        <Skeleton width="70%" />
      ) : list.length === 0 ? (
        <p className="m-0 text-ink-2">No feedback from users.</p>
      ) : (
        <ol className="m-0 flex list-none flex-col gap-4 p-0">
          {list.map((f) => (
            <li key={f.id} className="flex min-w-0 flex-col gap-1">
              <div className="flex flex-wrap items-baseline gap-x-2 text-sm text-ink-2">
                {f.email ? <UserLink org={e.org.slug} user={f.email} /> : <span className="min-w-0 truncate font-semibold text-ink">{who(f)}</span>}
                <RelativeTime date={f.createdAt} />
              </div>
              <p className="m-0 break-words whitespace-pre-wrap">{f.comments}</p>
              {f.eventId && (
                <Link to={e.href(`/issues/${issueId}`, { event: f.eventId })} className={`text-sm ${textLink}`}>
                  Show the event
                </Link>
              )}
            </li>
          ))}
        </ol>
      )}
    </Panel>
  );
}
