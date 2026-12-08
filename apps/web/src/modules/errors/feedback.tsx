// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { MessageSquareText, Trash2 } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { api, orgPath } from "@/kernel/api";
import { LoadError, LoadMore, shortId, textLink, useApi, useCursorList, useErrors, UserLink } from "./lib";
import type { Feedback } from "./types";

const who = (f: Feedback) => [f.name, f.email].filter(Boolean).join(" · ") || "Anonymous";

/** User feedback of the projects in view, newest first. Rows open a detail drawer (?feedback=<id>). */
export function FeedbackPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const withFeedback = (id: string | null) => {
    const n = new URLSearchParams(params);
    if (id) n.set("feedback", id);
    else n.delete("feedback");
    return n;
  };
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
    { id: "email", hideBelow: "sm", header: "User", sortValue: (f) => f.email, hideable: true, cell: (f) => f.email && <UserLink org={e.org.slug} user={f.email} className="max-w-56" /> },
    { id: "source", hideBelow: "md", header: "Source", cell: (f) => f.source.replaceAll("_", " "), sortValue: (f) => f.source, hideable: true },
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
        rowHref={(f) => `?${withFeedback(f.id)}`}
        onRowNavigate={(h) => navigate(h)}
        empty={{
          title: "No feedback yet",
          description: "Feedback from the Sentry feedback widget, Sentry.captureFeedback or the crash report dialog shows up here.",
        }}
      />
      <LoadMore list={list} />
      <FeedbackDrawer
        f={list.rows?.find((f) => f.id === params.get("feedback"))}
        open={params.has("feedback")}
        onClose={() => setParams(withFeedback(null))}
        onDeleted={() => {
          setParams(withFeedback(null));
          list.reload();
        }}
      />
    </div>
  );
}

// ponytail: resolves the ID among the loaded pages only; a by-ID route when shared links to old feedback matter.
function FeedbackDrawer({ f, open, onClose, onDeleted }: { f: Feedback | undefined; open: boolean; onClose: () => void; onDeleted: () => void }) {
  const e = useErrors();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const issue = f && f.issueNumber !== null ? shortId(f.project, f.issueNumber) : null;
  return (
    <Drawer
      size="lg"
      open={open}
      onOpenChange={(o) => !o && onClose()}
      title="Feedback"
      description={f ? new Date(f.createdAt).toLocaleString() : undefined}
      footer={
        f &&
        e.canIn(f.project, "errors.settings.manage") && (
          <Button variant="ghost" onClick={() => setConfirmDelete(true)}>
            <Trash2 aria-hidden /> Delete feedback
          </Button>
        )
      }
    >
      {!f ? (
        <p className="m-0 text-ink-2">This feedback is not in the loaded list.</p>
      ) : (
        <div className="flex flex-col gap-4">
          <p className="m-0 break-words whitespace-pre-wrap">{f.comments}</p>
          {f.hasScreenshot && <Screenshot src={e.api(`/feedback/${f.id}/screenshot`)} />}
          <KeyValueList
            items={[
              { key: "From", value: f.email ? <span className="flex flex-col">{f.name && <span>{f.name}</span>}<UserLink org={e.org.slug} user={f.email} /></span> : who(f) },
              ...(f.url ? [{ key: "Page", value: <span className="break-all">{f.url}</span> }] : []),
              { key: "Source", value: f.source.replaceAll("_", " ") },
              { key: "Project", value: f.project, mono: true },
              ...(issue
                ? [{ key: "Issue", value: <Link to={e.href(`/issues/${issue}`, f.eventId ? { event: f.eventId } : {})} className={textLink}>{issue}{f.issueTitle ? `: ${f.issueTitle}` : ""}</Link> }]
                : [{ key: "Issue", value: <span className="text-ink-2">{f.eventId ? "The linked event was not received." : "Not linked to an event."}</span> }]),
            ]}
          />
        </div>
      )}
      {f && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title="Delete this feedback?"
          description="For spam and abuse: the feedback is deleted for good."
          confirmLabel="Delete feedback"
          onConfirm={async () => {
            await api(`${orgPath(e.org.slug)}/errors/feedback/${f.id}`, { method: "DELETE" });
            onDeleted();
          }}
        />
      )}
    </Drawer>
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
        <LoadError title="Could not load feedback" error={res.error} retry={res.reload} />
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

/** The widget's screenshot, opened full size in a new tab. */
function Screenshot({ src }: { src: string }) {
  return (
    <a href={src} target="_blank" rel="noreferrer" className="block overflow-hidden rounded-md border border-line" title="Open the screenshot full size">
      <img src={src} alt="Screenshot sent with the feedback" loading="lazy" className="block h-auto w-full" />
    </a>
  );
}
