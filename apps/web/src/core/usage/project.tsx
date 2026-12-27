// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { useParams } from "react-router";
import { ArrowLeft } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useToast } from "@a31labs/rax/toast";
import { api, orgPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { useAction, useApi } from "@/kernel/data";
import { fmtApprox, type ProjectData, type StoredKind } from "./lib";

type Target = { module: string; moduleLabel: string; kind: StoredKind };

/** /:org/settings/usage/:project: the data a project stores per product, each kind deletable. */
export function UsageProjectPage() {
  const { org, can } = useTenant();
  const slug = useParams().project ?? "";
  const path = `${orgPath(org.slug)}/usage/projects/${encodeURIComponent(slug)}`;
  const res = useApi<ProjectData>(path);
  const [target, setTarget] = useState<Target | null>(null);
  const canDelete = can("usage.data.delete");

  const back = (
    <div>
      <ButtonLink href={`/${org.slug}/settings/usage`} variant="ghost" size="sm">
        <ArrowLeft aria-hidden /> Usage
      </ButtonLink>
    </div>
  );
  const data = res.data;
  if (!data)
    return (
      <div className="flex flex-col gap-6">
        {back}
        {res.state === "error" ? <Alert tone="danger">{res.error?.message}</Alert> : <Skeleton width="100%" className="h-64" />}
      </div>
    );

  return (
    <div className="flex flex-col gap-6">
      {back}
      <p className="max-w-3xl text-ink-2">
        Sizes are estimates from a sample of this project's rows. They include indexes and what belongs to a kind, such as the files of source map bundles. Configuration, alert history and daily uptime
        statistics are not listed.
      </p>
      {data.modules.map((m) => {
        const columns: Column<StoredKind>[] = [
          { id: "label", header: "Data", cell: (k) => k.label, sortValue: (k) => k.label },
          { id: "size", header: "Size", cell: (k) => fmtApprox(k.bytes), sortValue: (k) => k.bytes, numeric: true, firstSort: "desc", hideable: true },
          { id: "rows", header: "Rows", cell: (k) => k.rows.toLocaleString(), sortValue: (k) => k.rows, numeric: true, firstSort: "desc", hideable: true },
          ...(canDelete
            ? [
                {
                  id: "actions",
                  header: "Actions",
                  actions: true,
                  cell: (k: StoredKind) =>
                    k.rows > 0 && (
                      <Button size="sm" variant="danger" onClick={() => setTarget({ module: m.id, moduleLabel: m.label, kind: k })}>
                        Delete…
                      </Button>
                    ),
                },
              ]
            : []),
        ];
        return (
          <DataTable
            key={m.id}
            label={`${m.label} data of ${data.project.name}`}
            title={`${m.label}: ${data.project.name}`}
            description={`${fmtApprox(m.kinds.reduce((s, k) => s + k.bytes, 0))} in total`}
            rows={m.kinds}
            columns={columns}
            getRowId={(k) => k.kind}
          />
        );
      })}
      {target && <PurgeDialog path={path} slug={data.project.slug} target={target} onClose={() => setTarget(null)} onDone={res.reload} />}
    </div>
  );
}

function PurgeDialog({ path, slug, target, onClose, onDone }: { path: string; slug: string; target: Target; onClose: () => void; onDone: () => void }) {
  const [before, setBefore] = useState("");
  const [confirm, setConfirm] = useState("");
  const act = useAction();
  const toast = useToast();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      const q = before ? `?before=${before}` : "";
      const res = await api<{ deleted: number }>(`${path}/${target.module}/${target.kind.kind}${q}`, { method: "DELETE" });
      toast.show({ title: `Deleted ${res.deleted.toLocaleString()} ${target.kind.label.toLowerCase()}`, tone: "ok", duration: 4000 });
      onDone();
      onClose();
    });
  };
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Delete ${target.moduleLabel} ${target.kind.label.toLowerCase()}?`}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="danger" type="submit" form="purge-form" loading={act.busy} disabled={confirm !== slug}>
            Delete
          </Button>
        </>
      }
    >
      <form id="purge-form" onSubmit={submit} className="flex flex-col gap-5">
        {act.message && <Alert tone="danger">{act.message}</Alert>}
        <p className="text-ink-2">
          This deletes the data for good. {target.kind.note} Usage already counted this month stays counted. Large deletes can take minutes and go on even if this page loses the connection.
        </p>
        <Field label="Older than" hint={before ? "Deletes what is dated before this day (UTC)." : "Leave empty to delete all of it."} error={act.field("before")}>
          <Input type="date" value={before} onChange={(e) => setBefore(e.target.value)} />
        </Field>
        <Field label={`Type ${slug} to confirm`}>
          <Input mono value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" />
        </Field>
      </form>
    </Dialog>
  );
}
