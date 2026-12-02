// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { MessageSquare } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Field } from "@a31labs/rax/field";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Textarea } from "@a31labs/rax/textarea";
import { api } from "./api";
import { md, truncate } from "./copy-for-ai";
import { LoadError, useAction, useApi } from "./data";
import { personName, type Person } from "./format";
import { Markdown } from "./markdown";

/** A comment as the server's internal/comments package returns it. */
export type Comment = { id: string; author: Person | null; body: string; createdAt: string; updatedAt: string; mine: boolean };

/** A comment form (new comment or an edit) with a Markdown preview. Server field errors show next to the field. */
function CommentForm({ initial = "", submitLabel, onSubmit, onCancel }: { initial?: string; submitLabel: string; onSubmit: (body: string) => Promise<void>; onCancel?: () => void }) {
  const [body, setBody] = useState(initial);
  const [mode, setMode] = useState<"write" | "preview">("write");
  const act = useAction();
  const error = act.field("body") ?? act.error?.message;
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    void act.run(async () => {
      await onSubmit(body);
      setBody("");
      setMode("write");
    });
  };
  return (
    <form onSubmit={(ev) => void submit(ev)} className="flex flex-col gap-2">
      <SegmentedControl
        label="Comment view"
        value={mode}
        onValueChange={setMode}
        items={[
          { value: "write", label: "Write" },
          { value: "preview", label: "Preview", disabled: !body.trim() },
        ]}
      />
      {mode === "preview" ? (
        <div className="rounded border border-line p-3">
          <Markdown text={body} />
        </div>
      ) : (
        <Field label={initial ? "Edit comment" : "Add a comment"} hint="Markdown works: **bold**, `code`, lists, links, tables." error={error}>
          <Textarea value={body} onChange={(ev) => setBody(ev.target.value)} rows={4} maxLength={10000} autoFocus={!!initial} />
        </Field>
      )}
      {mode === "preview" && error && <p className="m-0 text-sm text-danger">{error}</p>}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" variant="primary" loading={act.busy} disabled={!body.trim()}>
          {submitLabel}
        </Button>
        {onCancel && (
          <Button size="sm" onClick={onCancel}>
            Cancel
          </Button>
        )}
      </div>
    </form>
  );
}

/**
 * Comments on an entity (an Errors issue, a Security finding, an Uptime incident), oldest first, in
 * Markdown. `path` is the comments API (`.../comments`); `canWrite` = the module's write permission
 * in the entity's project (authors edit and delete their own), `canModerate` = may delete others'.
 */
export function CommentsPanel({ path, canWrite, canModerate }: { path: string; canWrite: boolean; canModerate: boolean }) {
  const res = useApi<{ comments: Comment[] }>(path);
  const [editing, setEditing] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<Comment | null>(null);
  const url = (id: string) => `${path}/${id}`;
  const comments = res.data?.comments;

  return (
    <Panel icon={<MessageSquare />} title="Comments">
      <div className="flex flex-col gap-4">
        {res.error && <LoadError title="Could not load comments" error={res.error} retry={res.reload} />}
        {!comments && !res.error && <Skeleton width="80%" />}
        {comments?.length === 0 && <p className="m-0 text-ink-2">No comments yet.</p>}
        {comments && comments.length > 0 && (
          <ol className="m-0 flex list-none flex-col gap-4 p-0">
            {comments.map((c) => (
              <li key={c.id} className="flex min-w-0 flex-col gap-1">
                <div className="flex flex-wrap items-baseline gap-x-2 text-sm text-ink-2">
                  <span className="font-semibold text-ink">{c.author ? personName(c.author) : "Deleted user"}</span>
                  <RelativeTime date={c.createdAt} />
                  {c.updatedAt !== c.createdAt && <span>(edited)</span>}
                </div>
                {editing === c.id ? (
                  <CommentForm
                    initial={c.body}
                    submitLabel="Save"
                    onCancel={() => setEditing(null)}
                    onSubmit={async (body) => {
                      await api(url(c.id), { method: "PATCH", body: { body } });
                      setEditing(null);
                      res.reload();
                    }}
                  />
                ) : (
                  <Markdown text={c.body} />
                )}
                {editing !== c.id && canWrite && (c.mine || canModerate) && (
                  <div className="flex gap-2">
                    {c.mine && (
                      <Button size="sm" variant="ghost" onClick={() => setEditing(c.id)}>
                        Edit
                      </Button>
                    )}
                    <Button size="sm" variant="ghost" onClick={() => setDeleting(c)}>
                      Delete
                    </Button>
                  </div>
                )}
              </li>
            ))}
          </ol>
        )}
        {canWrite && (
          <CommentForm
            submitLabel="Comment"
            onSubmit={async (body) => {
              await api(path, { method: "POST", body: { body } });
              res.reload();
            }}
          />
        )}
      </div>
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title="Delete this comment?"
        description="The comment is removed for everyone."
        confirmLabel="Delete comment"
        onConfirm={async () => {
          await api(url(deleting!.id), { method: "DELETE" });
          setDeleting(null);
          res.reload();
        }}
      />
    </Panel>
  );
}

/** The last 5 comments as a section for Copy for AI (false without comments, which md.join skips). */
export function commentsMarkdown(all: Comment[] | undefined) {
  const comments = (all ?? []).slice(-5);
  return (
    comments.length > 0 &&
    md.join(
      md.heading(2, `Comments (last ${comments.length}, oldest first)`),
      md.table(["Time", "Author", "Comment"], comments.map((c) => [c.createdAt, c.author ? personName(c.author) : "deleted user", truncate(c.body, 1000)])),
    )
  );
}
