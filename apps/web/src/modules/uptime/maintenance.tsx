// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router";
import { Plus, Trash2, Wrench } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { NumberInput } from "@a31labs/rax/number-input";
import { Badge } from "@a31labs/rax/badge";
import { ChipGroup } from "@a31labs/rax/chip-group";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { Switch } from "@a31labs/rax/switch";
import { Textarea } from "@a31labs/rax/textarea";
import { Button } from "@a31labs/rax/button";
import { Combobox } from "@a31labs/rax/combobox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { useUnsaved } from "@/kernel/unsaved";
import { api } from "@/kernel/api";
import { DurationField } from "@/kernel/duration-field";
import { fmtDateTime, fromLocalInput, numOrNull, numText, toLocalInput } from "@/kernel/format";
import { withProjectColumn } from "@/kernel/project-column";
import { useAction } from "@/kernel/data";
import { ProjectField, textLink, TimezoneField, useApi, useDefaultProject, useUptime } from "./lib";
import type { MaintenanceWindow, Monitor } from "./types";

const toLocal = toLocalInput;
const fromLocal = fromLocalInput;

/** "Daily at 02:00 (Europe/Vienna), 60 min · next ..." etc. */
export function describeWindow(w: MaintenanceWindow) {
  const next = w.nextStart ? ` · ${w.active ? "now until" : "next"} ${fmtDateTime(w.active && w.nextEnd ? w.nextEnd : w.nextStart)}` : "";
  if (w.mode === "manual") return w.active ? `Manual, on since ${fmtDateTime(w.nextStart ?? w.startsAt)}` : "Manual, off";
  if (w.mode === "recurring") return `${cronText(w.cron)} (${w.timezone}), ${w.durationMinutes} min${next}`;
  return `${fmtDateTime(w.startsAt)} – ${w.endsAt ? fmtDateTime(w.endsAt) : "open"}`;
}

export const DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
/** A readable form of the cron expressions the window editor builds; other expressions as they are. */
export function cronText(cron: string) {
  const [mi = "", h = "", dom = "", mon = "", dow = ""] = cron.split(" ");
  if (!/^\d+$/.test(mi ?? "") || !/^\d+$/.test(h ?? "") || mon !== "*") return `cron ${cron}`;
  const at = `${h.padStart(2, "0")}:${mi.padStart(2, "0")}`;
  if (dom === "*" && dow === "*") return `Daily at ${at}`;
  if (dom === "*" && /^[\d,]+$/.test(dow)) return `${dow.split(",").map((d) => DAYS[+d % 7]).join(", ")} at ${at}`;
  if (/^\d+$/.test(dom) && dow === "*") return `Monthly on day ${dom} at ${at}`;
  return `cron ${cron}`;
}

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
  const columns: Column<MaintenanceWindow>[] = withProjectColumn(!u.project, [
    {
      id: "title",
      header: "Window",
      sortValue: (w) => w.title,
      cell: (w) => (
        <span className="flex max-w-64 min-w-0 flex-col">
          <span className="truncate" title={w.title}>
            {w.title}
          </span>
        </span>
      ),
    },
    {
      id: "status",
      header: "Status",
      sortValue: (w) => (w.active ? "Active" : !w.nextStart ? (w.mode === "manual" ? "Off" : "Ended") : "Scheduled"),
      hideable: true,
      cell: (w) =>
        w.active ? <Badge tone="info">Active</Badge> : !w.nextStart ? <Badge tone="idle">{w.mode === "manual" ? "Off" : "Ended"}</Badge> : <Badge tone="neutral">Scheduled</Badge>,
    },
    { id: "time", header: "When", cell: (w) => describeWindow(w), sortValue: (w) => w.nextStart ?? undefined, hideable: true },
    {
      id: "monitors",
      header: "Monitors",
      sortValue: (w) => (w.monitorIds.length === 0 ? "All monitors" : w.monitorIds.map((id) => names.get(id) ?? id).join(", ")),
      hideable: true,
      cell: (w) =>
        w.monitorIds.length === 0 ? (
          "All monitors"
        ) : (
          <span className="block max-w-64 whitespace-normal">
            {w.monitorIds.map((id, i) => (
              <span key={id}>
                {i > 0 && ", "}
                <Link to={u.href(`/monitors/${id}`)} className={textLink}>
                  {names.get(id) ?? id}
                </Link>
              </span>
            ))}
          </span>
        ),
    },
  ]);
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
        description="During a window checks keep running and incidents are recorded, but only recoveries of earlier alerts are sent. Status pages show the window."
        label="Maintenance windows"
        rows={res.data?.windows ?? []}
        columns={columns}
        getRowId={(w) => w.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={50}
        rowHref={(w) => (u.canIn(w.project, "uptime.maintenance.manage") ? `?window=${w.id}` : undefined)}
        onRowNavigate={(h) => setOpen(new URLSearchParams(h.slice(1)).get("window"))}
        empty={{ title: "No maintenance windows", description: "Schedule one before planned work to silence alerts." }}
      />
      {((can && open === "new") || (editing && u.canIn(editing.project, "uptime.maintenance.manage"))) && (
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

export type Repeat = "daily" | "weekly" | "monthly" | "cron";

/** Parses what the editor built back into its fields. */
export function fromCron(cron: string): { repeat: Repeat; time: string; days: string[]; dom: string } {
  const [mi = "", h = "", dom = "", mon = "", dow = ""] = cron.split(" ");
  const timed = /^\d+$/.test(mi) && /^\d+$/.test(h);
  const base = { time: timed ? `${h.padStart(2, "0")}:${mi.padStart(2, "0")}` : "02:00", days: ["0"], dom: "1" };
  if (!cron) return { repeat: "daily", ...base };
  if (!timed) return { repeat: "cron", ...base }; // several times a day: no "Starts at" field can hold it
  if (mon === "*" && dom === "*" && dow === "*") return { repeat: "daily", ...base };
  if (mon === "*" && dom === "*" && /^[\d,]+$/.test(dow ?? "")) return { repeat: "weekly", ...base, days: dow.split(",") };
  if (mon === "*" && /^\d+$/.test(dom ?? "") && dow === "*") return { repeat: "monthly", ...base, dom };
  return { repeat: "cron", ...base };
}

export function toCron(repeat: Repeat, time: string, days: string[], dom: string, cron: string) {
  const [h, mi] = (time || "00:00").split(":").map((x) => String(Number(x)));
  if (repeat === "daily") return `${mi} ${h} * * *`;
  if (repeat === "weekly") return `${mi} ${h} * * ${[...days].sort().join(",") || "0"}`;
  if (repeat === "monthly") return `${mi} ${h} ${dom || "1"} * *`;
  return cron;
}

function WindowDrawer({ window: w, monitors, onClose, onSaved }: { window: MaintenanceWindow | null; monitors: Monitor[]; onClose: () => void; onSaved: () => void }) {
  const u = useUptime();
  const now = new Date();
  const parsed = fromCron(w?.cron ?? "");
  const [title, setTitle] = useState(w?.title ?? "");
  const [description, setDescription] = useState(w?.description ?? "");
  const [mode, setMode] = useState<MaintenanceWindow["mode"]>(w?.mode ?? "once");
  const [project, setProject] = useState(useDefaultProject("uptime.maintenance.manage"));
  const [start, setStart] = useState(toLocal(w?.startsAt ?? now.toISOString()));
  const [end, setEnd] = useState(toLocal(w?.mode === "once" && w.endsAt ? w.endsAt : new Date(now.getTime() + 3600_000).toISOString()));
  // Separate from `end`: the default end of a one-time window must not become the last day of a recurring one.
  const [until, setUntil] = useState(w?.mode === "recurring" && w.endsAt ? toLocal(w.endsAt) : "");
  const [repeat, setRepeat] = useState<Repeat>(parsed.repeat);
  const [time, setTime] = useState(parsed.time);
  const [days, setDays] = useState<string[]>(parsed.days);
  const [dom, setDom] = useState(parsed.dom);
  const [cron, setCron] = useState(w?.cron ?? "0 2 * * *");
  const [timezone, setTimezone] = useState(w?.timezone && w.mode === "recurring" ? w.timezone : (Intl.DateTimeFormat().resolvedOptions().timeZone ?? "UTC"));
  const [duration, setDuration] = useState(String(w?.durationMinutes || 60));
  const [active, setActive] = useState(w?.mode === "manual" ? w.active : true);
  const [ids, setIds] = useState<string[]>(w?.monitorIds ?? []);
  const dirty = useUnsaved({ title, description, mode, project, start, end, until, repeat, time, days, dom, cron, timezone, duration, active, ids });
  const act = useAction();
  const { busy } = act;
  const [confirm, setConfirm] = useState(false);
  const f = act.fields;
  const projectSlug = w?.project ?? project;
  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    await act.run(async () => {
        const body =
          mode === "once"
            ? { startsAt: fromLocal(start), endsAt: fromLocal(end) }
            : mode === "recurring"
              ? { cron: toCron(repeat, time, days, dom, cron), timezone, durationMinutes: Number(duration || 0), startsAt: fromLocal(start), endsAt: fromLocal(until) }
              : { active };
        await api(w ? `${u.apiBase}/maintenance/${w.id}` : `${u.apiBase}/maintenance`, {
          method: w ? "PUT" : "POST",
          body: { ...(!w && { project }), title, description, mode, monitorIds: ids, ...body },
        });
        onSaved();
    });
  };
  return (
    <Drawer
      size="lg"
      open
      dirty={dirty}
      onOpenChange={(o) => !o && onClose()}
      title={w ? "Edit maintenance window" : "New maintenance window"}
      description="Checks keep running and incidents are recorded, but only recoveries of earlier alerts are sent. Status pages show the title."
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
        {!w && <ProjectField value={project} onChange={(p) => (setProject(p), p !== project && setIds([]))} permission="uptime.maintenance.manage" error={f.project} />}
        <Field label="Title" hint="Public on status pages." error={f.title}>
          <Input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} placeholder="Database upgrade" autoFocus />
        </Field>
        <Field label="Description" error={f.description}>
          <Textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={2} />
        </Field>
        <Field label="When" error={f.mode}>
          <SegmentedControl
            label="When"
            value={mode}
            onValueChange={(v) => setMode(v as MaintenanceWindow["mode"])}
            items={[
              { value: "once", label: "Once" },
              { value: "recurring", label: "Recurring" },
              { value: "manual", label: "Manual" },
            ]}
          />
        </Field>
        {mode === "once" && (
          <>
            <Field label="Starts" hint="Your browser's time zone." error={f.startsAt}>
              <Input type="datetime-local" value={start} onChange={(e) => setStart(e.target.value)} />
            </Field>
            <Field label="Ends" error={f.endsAt}>
              <Input type="datetime-local" value={end} onChange={(e) => setEnd(e.target.value)} />
            </Field>
          </>
        )}
        {mode === "recurring" && (
          <>
            <Field label="Repeat">
              <Select
                value={repeat}
                onValueChange={(v) => setRepeat(v as Repeat)}
                items={[
                  { value: "daily", label: "Every day" },
                  { value: "weekly", label: "Every week" },
                  { value: "monthly", label: "Every month" },
                  { value: "cron", label: "Cron expression" },
                ]}
              />
            </Field>
            {repeat === "weekly" && (
              <ChipGroup label="Days" value={days} onValueChange={setDays} items={DAYS.map((d, i) => ({ value: String(i), label: d }))} />
            )}
            {repeat === "monthly" && (
              <Field label="Day of the month">
                <NumberInput min={1} max={31} value={numOrNull(dom)} onValueChange={(v) => setDom(numText(v))} />
              </Field>
            )}
            {repeat === "cron" ? (
              <Field label="Cron expression" hint="minute hour day month weekday" error={f.cron}>
                <Input mono value={cron} onChange={(e) => setCron(e.target.value)} placeholder="0 2 * * 0" />
              </Field>
            ) : (
              <Field label="Starts at" error={f.cron}>
                <Input type="time" value={time} onChange={(e) => setTime(e.target.value)} />
              </Field>
            )}
            <TimezoneField value={timezone} onChange={setTimezone} hint="Daylight saving time is followed." error={f.timezone} />
            <DurationField
              label="Duration"
              hint="e.g. 30m or 2h"
              error={f.durationMinutes}
              value={duration ? Number(duration) * 60 : null}
              onValueChange={(v) => setDuration(v == null ? "" : String(Math.max(1, Math.round(v / 60))))}
            />
            <Field label="Active until" hint="Optional; empty = no end." error={f.endsAt}>
              <Input type="datetime-local" value={until} onChange={(e) => setUntil(e.target.value)} />
            </Field>
          </>
        )}
        {mode === "manual" && <Switch label="In maintenance now" checked={active} onCheckedChange={setActive} />}
        <Field label="Monitors" hint="Leave empty for every monitor of the project; a group covers its monitors." error={f.monitorIds}>
          <Combobox
            multiple
            value={ids}
            onValueChange={(v) => setIds(v as string[])}
            items={monitors.filter((m) => !projectSlug || m.project === projectSlug).map((m) => ({ value: m.id, label: m.name }))}
            placeholder="All monitors"
          />
        </Field>
        {act.message && <Alert tone="danger">{act.message}</Alert>}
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
