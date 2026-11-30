// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { Bookmark, Pencil, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { Popover } from "@a31labs/rax/popover";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { useApi, useErrors } from "./lib";
import type { SavedSearch } from "./types";

/** The issue list parameters a saved search keeps. */
const KEYS = ["q", "status", "level", "env", "sort", "order", "project"];

/** The current issue list's query string as a saved search stores it. */
export function searchQuery(params: URLSearchParams): string {
  const out = new URLSearchParams();
  for (const k of KEYS) for (const v of params.getAll(k)) if (v) out.append(k, v);
  return out.toString();
}

/** Saved issue searches of the organization: open one, save the current list, rename, delete. */
export function SavedSearches() {
  const e = useErrors();
  const [params] = useSearchParams();
  // All of the org's searches the user may see, whatever the current project filter.
  const listPath = e.api("/searches", { project: null, env: null });
  const list = useApi<{ searches: SavedSearch[] }>(listPath);
  const searches = list.data?.searches ?? [];
  const canManage = e.can("errors.views.manage");
  const [name, setName] = useState("");
  const [renaming, setRenaming] = useState<{ id: string; name: string } | null>(null);
  const [deleting, setDeleting] = useState<SavedSearch | null>(null);
  const save = useAction();
  const edit = useAction();
  const del = useAction();
  const one = (id: string) => e.api(`/searches/${id}`, { project: null, env: null });

  return (
    <Popover
      aria-label="Saved searches"
      trigger={
        <Button variant="outline">
          <Bookmark aria-hidden className="size-4" /> Saved searches
          {searches.length ? ` (${searches.length})` : ""}
        </Button>
      }
    >
      <div className="flex w-80 max-w-[calc(100vw-48px)] flex-col gap-3">
        {list.error && <Alert tone="danger">{list.error.message}</Alert>}
        {del.error && <Alert tone="danger">{del.error.message}</Alert>}
        {searches.length === 0 ? (
          <p className="m-0 text-sm text-ink-2">No saved searches yet.</p>
        ) : (
          <ul className="m-0 flex list-none flex-col gap-1 p-0" aria-label="Saved searches">
            {searches.map((s) =>
              renaming?.id === s.id ? (
                <li key={s.id}>
                  <form
                    className="flex flex-col gap-2"
                    onSubmit={(ev) => {
                      ev.preventDefault();
                      void edit.run(async () => {
                        await api(one(s.id), { method: "PATCH", body: { name: renaming.name } });
                        setRenaming(null);
                        list.reload();
                      });
                    }}
                  >
                    <Field label={`Rename ${s.name}`} error={edit.field("name") ?? edit.message}>
                      <Input value={renaming.name} onChange={(ev) => setRenaming({ id: s.id, name: ev.target.value })} maxLength={100} autoFocus />
                    </Field>
                    <div className="flex gap-2">
                      <Button type="submit" size="sm" loading={edit.busy} disabled={!renaming.name.trim()}>
                        Save
                      </Button>
                      <Button size="sm" variant="ghost" onClick={() => setRenaming(null)}>
                        Cancel
                      </Button>
                    </div>
                  </form>
                </li>
              ) : (
                <li key={s.id} className="flex items-center gap-1">
                  <Link to={`/${e.org.slug}/errors/issues?${s.query}`} className="min-w-0 flex-1 truncate text-accent-text hover:underline" title={s.name}>
                    {s.name}
                  </Link>
                  {canManage && (
                    <>
                      <IconButton size="sm" variant="ghost" label={`Rename ${s.name}`} icon={<Pencil aria-hidden />} onClick={() => setRenaming({ id: s.id, name: s.name })} />
                      <IconButton size="sm" variant="ghost" label={`Delete ${s.name}`} icon={<Trash2 aria-hidden />} onClick={() => setDeleting(s)} />
                    </>
                  )}
                </li>
              ),
            )}
          </ul>
        )}
        {canManage && (
          <form
            className="flex flex-col gap-2"
            onSubmit={(ev) => {
              ev.preventDefault();
              void save.run(async () => {
                // Saved for the selected project (or all projects): listed only to users who see them all.
                await api(e.api("/searches"), { method: "POST", body: { name, query: searchQuery(params) } });
                setName("");
                list.reload();
              });
            }}
          >
            <Field label="Save the current search as" error={save.field("name") ?? save.field("query") ?? save.message}>
              <Input value={name} onChange={(ev) => setName(ev.target.value)} placeholder="e.g. Checkout regressions" maxLength={100} />
            </Field>
            <Button type="submit" size="sm" className="self-start" loading={save.busy} disabled={!name.trim()}>
              Save search
            </Button>
          </form>
        )}
      </div>
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={`Delete ${deleting?.name ?? "search"}?`}
        description="The saved search is removed for everyone in the organization."
        confirmLabel="Delete search"
        onConfirm={async () => {
          const s = deleting;
          setDeleting(null);
          if (s)
            await del.run(async () => {
              await api(one(s.id), { method: "DELETE" });
              list.reload();
            });
        }}
      />
    </Popover>
  );
}
