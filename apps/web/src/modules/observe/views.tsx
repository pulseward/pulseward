import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { Bookmark, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { Popover } from "@a31labs/rax/popover";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { useApi, useObserve } from "./lib";
import type { SavedView } from "./types";

/** Saved searches of a page, shared within the organization: open one, save the current URL query, delete. */
export function SavedViews({ page }: { page: SavedView["page"] }) {
  const o = useObserve();
  const [params] = useSearchParams();
  const list = useApi<{ views: SavedView[] }>(o.api("/views", { page, from: null, to: null, project: null }));
  const [name, setName] = useState("");
  const act = useAction();
  const { busy } = act;
  const error = act.field("name") ?? act.error?.message;
  const [deleting, setDeleting] = useState<SavedView | null>(null);
  const [deleteError, setDeleteError] = useState<string>();
  const canManage = o.can("observe.views.manage");
  const canModerate = o.can("observe.settings.manage");
  const views = list.data?.views ?? [];

  const save = () =>
    act.run(async () => {
      // Saved for the selected project (or all projects): listed only to users who see them.
      await api(o.api("/views", { from: null, to: null }), {
        method: "POST",
        body: { page, name, query: params.toString() },
      });
      setName("");
      list.reload();
    });
  const remove = async (v: SavedView) => {
    setDeleteError(undefined);
    try {
      await api(o.api(`/views/${v.id}${v.mine ? "" : "/any"}`, { from: null, to: null, project: null }), { method: "DELETE" });
    } catch (e) {
      setDeleteError((e as Error).message);
    }
    list.reload();
  };

  return (
    <Popover
      aria-label="Saved views"
      trigger={
        <Button variant="outline">
          <Bookmark aria-hidden className="size-4" /> Saved views
          {views.length ? ` (${views.length})` : ""}
        </Button>
      }
    >
      <div className="flex w-72 max-w-[calc(100vw-48px)] flex-col gap-3">
        {deleteError && <Alert tone="danger">{deleteError}</Alert>}
        {views.length === 0 ? (
          <p className="m-0 text-sm text-ink-2">No saved views for this page yet.</p>
        ) : (
          <ul className="m-0 flex list-none flex-col gap-1 p-0" aria-label="Saved views">
            {views.map((v) => (
              <li key={v.id} className="flex items-center gap-2">
                <Link to={`${o.href(`/${page}`).split("?")[0]}?${v.query}`} className="min-w-0 flex-1 truncate text-accent-text hover:underline">
                  {v.name}
                </Link>
                {(v.mine ? canManage : canModerate) && <IconButton label={`Delete ${v.name}`} icon={<Trash2 aria-hidden />} onClick={() => setDeleting(v)} />}
              </li>
            ))}
          </ul>
        )}
        {canManage && (
          <form
            className="flex flex-col gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <Field label="Save the current view as" error={error}>
              <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. Checkout errors" maxLength={100} />
            </Field>
            <Button type="submit" size="sm" loading={busy} disabled={!name.trim()}>
              Save view
            </Button>
          </form>
        )}
      </div>
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={`Delete ${deleting?.name ?? "view"}?`}
        description={deleting?.mine ? "The saved view is removed for everyone in the organization." : "This view was saved by someone else. It is removed for everyone in the organization."}
        confirmLabel="Delete view"
        onConfirm={async () => {
          if (deleting) await remove(deleting);
          setDeleting(null);
        }}
      />
    </Popover>
  );
}
