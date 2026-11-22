import { useState, type FormEvent } from "react";
import { useSearchParams } from "react-router";
import { Plus, Trash2, Wrench } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Combobox } from "@a31labs/rax/combobox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { api, ApiError } from "@/kernel/api";
import { useApi, useUptime } from "./lib";
import type { MaintenanceWindow, Monitor } from "./types";

/** datetime-local value (local wall clock) <-> ISO instant. */
const toLocal = (iso: string) => {
  const d = new Date(iso);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
};
const fromLocal = (v: string) => (v ? new Date(v).toISOString() : null);
const when = (iso: string) => new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

export function MaintenancePage() {
  const u = useUptime();
  const [params, setParams] = useSearchParams();
  const res = useApi<{ windows: MaintenanceWindow[] }>(u.api("/maintenance"));
  const monitors = useApi<{ monitors: Monitor[] }>(u.api("/monitors"));
  const names = new Map((monitors.data?.monitors ?? []).map((m) => [m.id, m.name]));
  const can = u.can("uptime.maintenance.manage");
  const open = params.get("window");
  const editing = open === "new" ? null : res.data?.windows.find((w) => w.id === open);
  const setOpen = (id: string | null) =>
    setParams((p) => {
      if (id) p.set("window", id);
      else p.delete("window");
      return p;
    });
  const columns: Column<MaintenanceWindow>[] = [
    {
      id: "title",
      header: "Window",
      cell: (w) => (
        <span className="flex max-w-64 min-w-0 flex-col">
          <span className="truncate">{w.title}</span>
          {!u.project && <span className="truncate text-sm font-normal text-ink-2">{w.project}</span>}
        </span>
      ),
    },
    {
      id: "status",
      header: "Status",
      cell: (w) => (w.active ? <Badge tone="info">Active</Badge> : new Date(w.endsAt) < new Date() ? <Badge tone="idle">Ended</Badge> : <Badge tone="neutral">Scheduled</Badge>),
    },
    { id: "time", header: "When", cell: (w) => `${when(w.startsAt)} – ${when(w.endsAt)}` },
    {
      id: "monitors",
      header: "Monitors",
      cell: (w) => (w.monitorIds.length === 0 ? "All monitors" : <span className="block max-w-64 truncate">{w.monitorIds.map((id) => names.get(id) ?? id).join(", ")}</span>),
    },
  ];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Wrench />}
        title="Maintenance"
        actions={
          can && (
            <Button variant="primary" onClick={() => setOpen("new")}>
              <Plus aria-hidden size={16} /> New window
            </Button>
          )
        }
      />
      <DataTable
        description="During a window checks keep running and incidents are recorded, but no alerts are sent. Status pages show the window."
        label="Maintenance windows"
        rows={res.data?.windows ?? []}
        columns={columns}
        getRowId={(w) => w.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={50}
        rowHref={can ? (w) => `?window=${w.id}` : undefined}
        onRowNavigate={(h) => setOpen(new URLSearchParams(h.slice(1)).get("window"))}
        empty={{ title: "No maintenance windows", description: "Schedule one before planned work to silence alerts." }}
      />
      {can && (open === "new" || editing) && (
        <WindowDrawer
          key={open}
          window={editing ?? null}
          monitors={monitors.data?.monitors ?? []}
          onClose={() => setOpen(null)}
          onSaved={() => {
            res.reload();
            setOpen(null);
          }}
        />
      )}
    </div>
  );
}

function WindowDrawer({ window: w, monitors, onClose, onSaved }: { window: MaintenanceWindow | null; monitors: Monitor[]; onClose: () => void; onSaved: () => void }) {
  const u = useUptime();
  const now = new Date();
  const [title, setTitle] = useState(w?.title ?? "");
  const [project, setProject] = useState(u.project?.slug ?? "");
  const [start, setStart] = useState(toLocal(w?.startsAt ?? now.toISOString()));
  const [end, setEnd] = useState(toLocal(w?.endsAt ?? new Date(now.getTime() + 3600_000).toISOString()));
  const [ids, setIds] = useState<string[]>(w?.monitorIds ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | null>(null);
  const [confirm, setConfirm] = useState(false);
  const f = error instanceof ApiError ? error.fields : {};
  const projectSlug = w?.project ?? project;
  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api(w ? `${u.apiBase}/maintenance/${w.id}` : `${u.apiBase}/maintenance`, {
        method: w ? "PUT" : "POST",
        body: { ...(!w && { project }), title, startsAt: fromLocal(start), endsAt: fromLocal(end), monitorIds: ids },
      });
      onSaved();
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Drawer
      size="lg"
      open
      onOpenChange={(o) => !o && onClose()}
      title={w ? "Edit maintenance window" : "New maintenance window"}
      description="Times are in your browser's time zone."
      footer={
        <div className="flex w-full items-center gap-2">
          {w && <IconButton label="Delete window" icon={<Trash2 />} variant="ghost" onClick={() => setConfirm(true)} className="mr-auto" />}
          <Button variant="primary" type="submit" form="window-form" loading={busy}>
            Save window
          </Button>
        </div>
      }
    >
      <form id="window-form" onSubmit={(ev) => void save(ev)} className="flex flex-col gap-5" noValidate>
        {!w && !u.project && (
          <Field label="Project" hint="Project slug" error={f.project}>
            <Input mono value={project} onChange={(e) => setProject(e.target.value)} />
          </Field>
        )}
        <Field label="Title" error={f.title}>
          <Input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} placeholder="Database upgrade" autoFocus />
        </Field>
        <Field label="Starts" error={f.startsAt}>
          <Input type="datetime-local" value={start} onChange={(e) => setStart(e.target.value)} />
        </Field>
        <Field label="Ends" error={f.endsAt}>
          <Input type="datetime-local" value={end} onChange={(e) => setEnd(e.target.value)} />
        </Field>
        <Field label="Monitors" hint="Leave empty for every monitor of the project." error={f.monitorIds}>
          <Combobox
            multiple
            value={ids}
            onValueChange={(v) => setIds(v as string[])}
            items={monitors.filter((m) => !projectSlug || m.project === projectSlug).map((m) => ({ value: m.id, label: m.name }))}
            placeholder="All monitors"
          />
        </Field>
        {error && Object.keys(f).length === 0 && <Alert tone="danger">{error.message}</Alert>}
      </form>
      {w && (
        <ConfirmDialog
          open={confirm}
          onOpenChange={setConfirm}
          title={`Delete "${w.title}"?`}
          description="Alerts for its monitors are no longer suppressed during this time."
          confirmLabel="Delete window"
          onConfirm={async () => {
            await api(`${u.apiBase}/maintenance/${w.id}`, { method: "DELETE" });
            onSaved();
          }}
        />
      )}
    </Drawer>
  );
}
