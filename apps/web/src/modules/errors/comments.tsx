import { useState, type FormEvent } from "react";
import { MessageSquare } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Field } from "@a31labs/rax/field";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Textarea } from "@a31labs/rax/textarea";
import { api, ApiError } from "@/kernel/api";
import { useApi, useErrors } from "./lib";
import { personName } from "./triage";
import type { Comment } from "./types";

/** A comment form: new comment or an edit. Server field errors show next to the field. */
function CommentForm({ initial = "", submitLabel, onSubmit, onCancel }: { initial?: string; submitLabel: string; onSubmit: (body: string) => Promise<void>; onCancel?: () => void }) {
  const [body, setBody] = useState(initial);
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      await onSubmit(body);
      setBody("");
    } catch (err) {
      setError((err instanceof ApiError && err.fields.body) || (err as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form onSubmit={(ev) => void submit(ev)} className="flex flex-col gap-2">
      <Field label={initial ? "Edit comment" : "Add a comment"} error={error}>
        <Textarea value={body} onChange={(ev) => setBody(ev.target.value)} rows={3} maxLength={10000} />
      </Field>
      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" variant="primary" loading={busy} disabled={!body.trim()}>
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

/** Comments on an issue, oldest first. Members write; authors edit and delete their own; admins delete any. */
export function CommentsPanel({ number }: { number: string }) {
  const e = useErrors();
  const path = e.api(`/issues/${number}/comments`);
  const res = useApi<{ comments: Comment[] }>(path);
  const [editing, setEditing] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<Comment | null>(null);
  const url = (id: string) => e.api(`/issues/${number}/comments/${id}`);
  const comments = res.data?.comments;

  return (
    <Panel icon={<MessageSquare />} title="Comments">
      <div className="flex flex-col gap-4">
        {res.error && (
          <Alert tone="danger" title="Could not load comments">
            {res.error.message}{" "}
            <Button size="sm" onClick={res.reload}>
              Retry
            </Button>
          </Alert>
        )}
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
                  <p className="m-0 break-words whitespace-pre-wrap">{c.body}</p>
                )}
                {editing !== c.id && (c.mine || e.can("errors.settings.manage")) && e.can("errors.issues.manage") && (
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
        {e.can("errors.issues.manage") && (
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
