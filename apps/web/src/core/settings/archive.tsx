// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { PasswordInput } from "@a31labs/rax/password-input";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useToast } from "@a31labs/rax/toast";
import { fmtBytes } from "@/core/usage/lib";
import { api, orgPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { Copyable } from "@/kernel/copy";
import { useAction, useApi } from "@/kernel/data";

type Storage = "s3" | "directory";
type Target = { storage: Storage; endpoint: string; region: string; bucket: string; prefix: string; accessKey: string; kinds: string[]; failingSince: string | null };
type Kind = { key: string; label: string; daily: boolean };
export type Archive = { target: Target | null; directory: boolean; kinds: Kind[]; stats: { files: number; bytes: number; pending: number; missed: number; last: string | null } };
export type ArchiveFile = {
  id: string;
  day: string;
  kind: string;
  project: string | null;
  status: "pending" | "done" | "missed";
  key: string;
  rows: number;
  bytes: number;
  error: string;
  nextTry: string;
  running: boolean;
  finishedAt: string | null;
};

/** /:org/settings/archive: where the organization's data is copied to, and what was. */
export function ArchivePage() {
  const { org } = useTenant();
  const path = `${orgPath(org.slug)}/archive`;
  const res = useApi<Archive>(path);
  const files = useApi<{ files: ArchiveFile[]; truncated: boolean }>(`${path}/files`);
  if (res.error) return <Alert tone="danger">{res.error.message}</Alert>;
  if (!res.data) return <Skeleton width="100%" className="h-64" />;
  const { target, directory, kinds, stats } = res.data;
  const reload = () => {
    res.reload();
    files.reload();
  };
  return (
    <div className="flex flex-col gap-6">
      <div className="flex max-w-3xl flex-col gap-6">
        {target?.failingSince && (
          <Alert tone="danger" title="Uploads fail">
            Since <RelativeTime date={target.failingSince} />. Data past its retention is kept for up to 7 days, then deleted without a copy. The reason is in the list below.
          </Alert>
        )}
        <TargetForm key={JSON.stringify({ ...target, failingSince: null })} path={path} target={target} directory={directory} kinds={kinds} onSaved={reload} />
      </div>
      {(target || stats.files > 0) && <Files path={path} kinds={kinds} stats={stats} files={files.data} error={files.error?.message} active={!!target} onRetried={reload} />}
    </div>
  );
}

function TargetForm({ path, target, directory, kinds, onSaved }: { path: string; target: Target | null; directory: boolean; kinds: Kind[]; onSaved: () => void }) {
  const [form, setForm] = useState({
    storage: target?.storage ?? ("s3" as Storage),
    endpoint: target?.endpoint ?? "",
    region: target?.region ?? "",
    bucket: target?.bucket ?? "",
    prefix: target?.prefix ?? "",
    accessKey: target?.accessKey ?? "",
    secretKey: "",
    kinds: target?.kinds ?? kinds.map((k) => k.key),
  });
  const [tested, setTested] = useState<{ ok: boolean; key: string; error?: string } | null>(null);
  const [removing, setRemoving] = useState(false);
  const act = useAction();
  const test = useAction();
  const toast = useToast();
  const set = (patch: Partial<typeof form>) => {
    setForm((f) => ({ ...f, ...patch }));
    setTested(null);
    act.reset();
    test.reset();
  };
  const error = (name: string) => act.field(name) ?? test.field(name);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      await api(path, { method: "PUT", body: form });
      toast.show({ title: "Archive saved", tone: "ok" });
      onSaved();
    });
  };
  const runTest = () =>
    void test.run(async () => {
      setTested(null);
      setTested(await api(`${path}/test`, { method: "POST", body: form }));
    });
  const s3 = form.storage === "s3";
  const savedKey = target?.storage === "s3";
  const message = act.message ?? test.message;
  return (
    <form onSubmit={submit} noValidate aria-label="Archive">
      <Panel
        title="Archive"
        description="Copies data to storage of your own before Pulseward deletes it: one compressed file (JSON Lines) per day."
        footer={
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" type="submit" loading={act.busy}>
              {target ? "Save" : "Start archiving"}
            </Button>
            <Button type="button" onClick={runTest} loading={test.busy}>
              Test connection
            </Button>
            {target && (
              <Button type="button" variant="ghost" onClick={() => setRemoving(true)}>
                Stop archiving…
              </Button>
            )}
          </div>
        }
      >
        <div className="flex flex-col gap-5">
          {message && <Alert tone="danger">{message}</Alert>}
          {(directory || target?.storage === "directory") && (
            <Field label="Storage" error={error("storage")}>
              <SegmentedControl
                label="Storage"
                value={form.storage}
                onValueChange={(storage) => set({ storage })}
                items={[
                  { value: "s3", label: "S3 bucket" },
                  { value: "directory", label: "Server directory" },
                ]}
              />
            </Field>
          )}
          {s3 ? (
            <>
              <Field label="Endpoint" hint="The URL without the bucket. AWS S3 or compatible storage such as Cloudflare R2, Hetzner or MinIO." error={error("endpoint")}>
                <Input type="url" mono value={form.endpoint} onChange={(e) => set({ endpoint: e.target.value })} placeholder="https://s3.eu-central-1.amazonaws.com" autoComplete="off" />
              </Field>
              <div className="grid gap-5 sm:grid-cols-2">
                <Field label="Bucket" error={error("bucket")}>
                  <Input mono value={form.bucket} onChange={(e) => set({ bucket: e.target.value })} placeholder="my-archive" autoComplete="off" />
                </Field>
                <Field label="Region" hint="Empty for us-east-1. Cloudflare R2: auto." error={error("region")}>
                  <Input mono value={form.region} onChange={(e) => set({ region: e.target.value })} placeholder="eu-central-1" autoComplete="off" />
                </Field>
                <Field label="Access key" error={error("accessKey")}>
                  <Input mono value={form.accessKey} onChange={(e) => set({ accessKey: e.target.value })} autoComplete="off" />
                </Field>
                <Field label="Secret key" hint={savedKey ? "Saved. Enter a new one to replace it." : "Stored encrypted and never shown again."} error={error("secretKey")}>
                  <PasswordInput value={form.secretKey} onChange={(e) => set({ secretKey: e.target.value })} placeholder={savedKey ? "Saved key" : undefined} autoComplete="new-password" />
                </Field>
              </div>
              <Field label="Folder" hint="Optional, inside the bucket. The organization's slug is added." error={error("prefix")}>
                <Input mono value={form.prefix} onChange={(e) => set({ prefix: e.target.value })} placeholder="pulseward" autoComplete="off" />
              </Field>
            </>
          ) : (
            <p className="text-sm text-ink-2">
              The files go to a folder of this organization in the archive directory of the Pulseward server, which can be a network drive. Only people with access to that server or drive can open them:
              ask whoever runs this instance.
            </p>
          )}
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-2 font-medium">What to archive</legend>
            {kinds.map((k) => (
              <Checkbox
                key={k.key}
                label={`${k.label}: ${k.daily ? "every night, the day before" : "each day, when its retention ends"}`}
                checked={form.kinds.includes(k.key)}
                onCheckedChange={(on) => set({ kinds: on ? [...form.kinds, k.key] : form.kinds.filter((x) => x !== k.key) })}
              />
            ))}
            {error("kinds") && <span className="text-sm text-danger">{error("kinds")}</span>}
          </fieldset>
          <p className="text-sm text-ink-2">
            The files hold personal data (names, email and IP addresses, log contents), and Pulseward never deletes them.{" "}
            {s3
              ? "The access key needs no right to read or delete. How long files stay is up to the bucket's lifecycle rules; Object Lock keeps them from being changed."
              : "How long they stay is up to whoever runs this instance."}
          </p>
          {tested && (
            <Alert tone={tested.ok ? "ok" : "danger"} title={tested.ok ? "The connection works" : "The connection fails"}>
              {tested.ok ? <>Wrote {tested.key}. Nothing is saved yet.</> : tested.error}
            </Alert>
          )}
        </div>
      </Panel>
      <ConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title="Stop archiving?"
        description="Data that reaches the end of its retention is then deleted without a copy, including what is waiting to be uploaded. Files already archived stay."
        confirmLabel="Stop archiving"
        onConfirm={() => {
          setRemoving(false);
          void act.run(async () => {
            await api(path, { method: "DELETE" });
            toast.show({ title: "Archiving stopped", tone: "ok" });
            onSaved();
          });
        }}
      />
    </form>
  );
}

function Files({ path, kinds, stats, files, error, active, onRetried }: {
  path: string;
  kinds: Kind[];
  stats: Archive["stats"];
  files?: { files: ArchiveFile[]; truncated: boolean };
  error?: string;
  active: boolean;
  onRetried: () => void;
}) {
  const act = useAction();
  const toast = useToast();
  if (error) return <Alert tone="danger">{error}</Alert>;
  if (!files) return <Skeleton width="100%" className="h-64" />;
  const label = (key: string) => kinds.find((k) => k.key === key)?.label ?? key;
  const columns: Column<ArchiveFile>[] = [
    { id: "day", header: "Day", cell: (f) => f.day, sortValue: (f) => f.day, firstSort: "desc" },
    { id: "kind", header: "Data", cell: (f) => label(f.kind), sortValue: (f) => label(f.kind), hideable: true },
    { id: "project", header: "Project", cell: (f) => f.project ?? "Organization", sortValue: (f) => f.project ?? "", hideable: true },
    {
      id: "status",
      header: "Status",
      cell: (f) =>
        f.status === "done" ? (
          <Badge tone="ok">Archived</Badge>
        ) : f.status === "missed" ? (
          <span className="flex flex-col items-start gap-1">
            <Badge tone="danger">Deleted without a copy</Badge>
            {f.error && <span className="text-sm text-ink-2">{f.error}</span>}
          </span>
        ) : f.running ? (
          <Badge>Writing</Badge>
        ) : f.error ? (
          <span className="flex flex-col items-start gap-1">
            <Badge tone="danger">Failed</Badge>
            <span className="text-sm text-ink-2">
              {f.error}. Next try <RelativeTime date={f.nextTry} />
            </span>
          </span>
        ) : (
          <Badge>Waiting</Badge>
        ),
      sortValue: (f) => (f.error ? 0 : f.status === "pending" ? 1 : 2),
      hideable: true,
    },
    { id: "rows", header: "Rows", cell: (f) => (f.status === "done" ? f.rows.toLocaleString() : "–"), sortValue: (f) => f.rows, firstSort: "desc", hideable: true },
    { id: "bytes", header: "Size", cell: (f) => (f.status === "done" ? fmtBytes(f.bytes) : "–"), sortValue: (f) => f.bytes, firstSort: "desc", hideable: true },
    { id: "key", header: "File", cell: (f) => (f.key ? <Copyable value={f.key} what="File name" mono /> : "–"), hideable: true },
  ];
  const retry = () =>
    void act.run(async () => {
      await api(`${path}/retry`, { method: "POST" });
      toast.show({ title: "Trying again", tone: "ok" });
      onRetried();
    });
  return (
    <>
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      <DataTable
        label="Archived files"
        title="Archived files"
        description={`${stats.files.toLocaleString()} ${stats.files === 1 ? "file" : "files"}, ${fmtBytes(stats.bytes)} compressed${stats.pending ? `, ${stats.pending.toLocaleString()} waiting` : ""}${stats.missed ? `, ${stats.missed.toLocaleString()} days deleted without a copy` : ""}.${files.truncated ? ` The latest ${files.files.length} are listed.` : ""} Days are UTC; days without data have no file.`}
        toolbar={
          active && files.files.some((f) => f.status === "pending" && f.error) ? (
            <Button size="sm" onClick={retry} loading={act.busy}>
              Try again now
            </Button>
          ) : undefined
        }
        rows={files.files}
        columns={columns}
        getRowId={(f) => f.id}
        empty={{ title: "Nothing archived yet", description: "The audit log follows within minutes of starting, other data when its retention ends." }}
      />
    </>
  );
}
