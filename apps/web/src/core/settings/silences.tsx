// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { BellOff } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { MultiSelect } from "@a31labs/rax/select";
import { useToast } from "@a31labs/rax/toast";
import { useUnsaved } from "@/kernel/unsaved";
import { api } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { textLink } from "@/kernel/entity-link";
import { fmtDateTime, fromLocalInput, personName, toLocalInput, type Person } from "@/kernel/format";
import { modules } from "@/modules";
import { visibleModules } from "@/core/shell/routing";
import { ErrorAlert, useAction } from "./lib";

// Mirrors apps/server/core/notify/silences.go.
export type Silence = {
  id: string;
  name: string;
  startsAt: string;
  endsAt: string;
  /** Product module IDs; empty = every product. */
  sources: string[];
  /** Empty = the whole organization. */
  projectIds: string[];
  state: "active" | "upcoming" | "ended";
  createdBy: Person | null;
  createdAt: string;
  endedAt: string | null;
  endedBy: Person | null;
};

export const SILENCES = "notify.silences.manage";

const silenceName = (s: Silence) => s.name || "Untitled silence";

/** Who a silence covers, in words: "Errors, Uptime in Web, API" or "Everything". */
export function useScopeText() {
  const { projects } = useTenant();
  return (s: Silence) => {
    const products = s.sources.map((id) => modules.find((m) => m.id === id)?.label ?? id).join(", ") || "All products";
    if (s.projectIds.length === 0) return `${products}, whole organization`;
    const names = s.projectIds.map((id) => projects.find((p) => p.id === id)?.name);
    const known = names.filter(Boolean);
    const other = names.length - known.length;
    return `${products} in ${[...known, ...(other ? [`${other} other ${other === 1 ? "project" : "projects"}`] : [])].join(", ")}`;
  };
}

/** The page notice while a silence holds notifications back. */
export function SilenceNotice({ silences }: { silences: Silence[] }) {
  const scope = useScopeText();
  const active = silences.filter((s) => s.state === "active");
  if (active.length === 0) return null;
  return (
    <Alert tone="warn" title={active.length === 1 ? "Notifications are silenced" : `${active.length} silences are active`}>
      {active.map((s) => (
        <span key={s.id} className="block">
          {silenceName(s)}: {scope(s)}, until {fmtDateTime(s.endsAt)}.
        </span>
      ))}
      <a href="#silences" className={textLink}>
        See the silences
      </a>
    </Alert>
  );
}

const STATE_BADGE = {
  active: <Badge tone="warn">Active</Badge>,
  upcoming: <Badge tone="info">Upcoming</Badge>,
  ended: <Badge tone="idle">Ended</Badge>,
};
const stateRank = { active: 0, upcoming: 1, ended: 2 };

/** Organization settings > Notifications > Silences: list, create, end now, delete upcoming. */
export function Silences({
  base,
  silences,
  state,
  error,
  reload,
}: {
  base: string;
  silences: Silence[];
  state: "loading" | "error" | "ready";
  error?: string;
  reload: () => void;
}) {
  const { can } = useTenant();
  const canManage = can(SILENCES);
  const scope = useScopeText();
  const [creating, setCreating] = useState(false);
  const [confirm, setConfirm] = useState<Silence | null>(null);
  const toast = useToast();
  const change = async (s: Silence, how: "end" | "delete") => {
    await api(`${base}/silences/${s.id}${how === "end" ? "/end" : ""}`, { method: how === "end" ? "POST" : "DELETE" });
    toast.show({ title: how === "end" ? `${silenceName(s)} ended` : `${silenceName(s)} deleted`, tone: "ok", duration: 4000 });
    reload();
  };

  const columns: Column<Silence>[] = [
    {
      id: "name",
      header: "Silence",
      sortValue: (s) => silenceName(s),
      cell: (s) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
          <span className="truncate" title={silenceName(s)}>
            {silenceName(s)}
          </span>
          <span className="truncate text-sm font-normal text-ink-2" title={scope(s)}>
            {scope(s)}
          </span>
        </span>
      ),
    },
    { id: "state", header: "Status", cell: (s) => STATE_BADGE[s.state], sortValue: (s) => stateRank[s.state], hideable: true },
    {
      id: "window",
      header: "Window",
      sortValue: (s) => s.startsAt,
      firstSort: "desc",
      hideable: true,
      hideBelow: "md",
      cell: (s) => (
        <span className="text-sm">
          {fmtDateTime(s.startsAt)} to {fmtDateTime(s.endedAt ?? s.endsAt)}
          {s.endedAt && <span className="block text-ink-2">ended early{s.endedBy && ` by ${personName(s.endedBy)}`}</span>}
        </span>
      ),
    },
    { id: "by", header: "Created by", cell: (s) => personName(s.createdBy), sortValue: (s) => personName(s.createdBy), hideable: true, hideBelow: "md" },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (s) =>
        canManage && s.state !== "ended" ? (
          <Button size="sm" onClick={() => setConfirm(s)}>
            {s.state === "active" ? "End now" : "Delete"}
          </Button>
        ) : null,
    },
  ];

  return (
    <div id="silences" className="flex flex-col gap-3">
      <DataTable
        title="Silences"
        description="For a deployment or an incident: notifications of the whole organization, some products or projects are held back until the silence ends. They still show in the delivery log as silenced. Tests are always sent."
        actions={
          <div className="flex flex-wrap gap-2">
            {can("notify.channels.manage") && (
              <ButtonLink size="sm" variant="ghost" href="?status=silenced#deliveries">
                Silenced deliveries
              </ButtonLink>
            )}
            {canManage && (
              <Button onClick={() => setCreating(true)}>
                <BellOff aria-hidden /> New silence
              </Button>
            )}
          </div>
        }
        label="Silences"
        rows={silences}
        columns={columns}
        getRowId={(s) => s.id}
        state={state}
        error={error}
        onRetry={reload}
        pageSize={50}
        empty={{ title: "No silences", description: "Active, upcoming and recently ended silences show up here." }}
      />
      {confirm && (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setConfirm(null)}
          title={confirm.state === "active" ? `End ${silenceName(confirm)} now?` : `Delete ${silenceName(confirm)}?`}
          description={
            confirm.state === "active"
              ? "Notifications it holds back are sent again from now on."
              : "The upcoming silence is removed and will not start."
          }
          confirmLabel={confirm.state === "active" ? "End silence" : "Delete silence"}
          onConfirm={() => change(confirm, confirm.state === "active" ? "end" : "delete")}
        />
      )}
      {creating && (
        <SilenceDrawer
          base={base}
          onClose={() => setCreating(false)}
          onSaved={() => {
            setCreating(false);
            reload();
          }}
        />
      )}
    </div>
  );
}

const HOUR = 3600_000;

/** Tomorrow 09:00 in the viewer's time zone. */
function tomorrowNine() {
  const d = new Date();
  d.setDate(d.getDate() + 1);
  d.setHours(9, 0, 0, 0);
  return d;
}

export function SilenceDrawer({ base, onClose, onSaved }: { base: string; onClose: () => void; onSaved: () => void }) {
  const { can, moduleEnabled, projects } = useTenant();
  const [name, setName] = useState("");
  const [start, setStart] = useState(""); // empty = now
  const [end, setEnd] = useState(() => toLocalInput(new Date(Date.now() + HOUR).toISOString()));
  const [sources, setSources] = useState<string[]>([]);
  const [projectIds, setProjectIds] = useState<string[]>([]);
  const dirty = useUnsaved({ name, start, end, sources, projectIds });
  const save = useAction();
  const quick = (until: Date) => {
    setStart("");
    setEnd(toLocalInput(until.toISOString()));
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    void save.run(async () => {
      await api(`${base}/silences`, { method: "POST", body: { name, startsAt: fromLocalInput(start), endsAt: fromLocalInput(end), sources, projectIds } });
      onSaved();
    });
  };

  return (
    <Drawer
      open
      dirty={dirty}
      onOpenChange={(o) => !o && onClose()}
      title="New silence"
      description="Notifications matching it are recorded as silenced instead of being sent. At most 30 days."
      footer={
        <Button variant="primary" type="submit" form="silence-form" loading={save.busy}>
          Start silence
        </Button>
      }
    >
      <form id="silence-form" onSubmit={submit} className="flex flex-col gap-5" noValidate>
        <ErrorAlert message={save.message} />
        <Field label="Name or reason" hint="Optional." error={save.field("name")}>
          <Input value={name} onChange={(ev) => setName(ev.target.value)} maxLength={100} placeholder="Database migration" autoFocus />
        </Field>
        <div className="flex flex-wrap gap-2" role="group" aria-label="Quick durations">
          <Button size="sm" onClick={() => quick(new Date(Date.now() + HOUR))}>
            1 hour
          </Button>
          <Button size="sm" onClick={() => quick(new Date(Date.now() + 4 * HOUR))}>
            4 hours
          </Button>
          <Button size="sm" onClick={() => quick(tomorrowNine())}>
            Until tomorrow 09:00
          </Button>
        </div>
        <Field label="Starts" hint="Your browser's time zone. Empty = now." error={save.field("startsAt")}>
          <Input type="datetime-local" value={start} onChange={(e) => setStart(e.target.value)} />
        </Field>
        <Field label="Ends" error={save.field("endsAt")}>
          <Input type="datetime-local" value={end} onChange={(e) => setEnd(e.target.value)} />
        </Field>
        <Field label="Products" hint="None selected = every product." error={save.field("sources")}>
          <MultiSelect
            value={sources}
            onValueChange={setSources}
            placeholder="All products"
            items={visibleModules(modules, can, moduleEnabled).map((m) => ({ value: m.id, label: m.label }))}
          />
        </Field>
        <Field label="Projects" hint="None selected = the whole organization, including alerts without a project." error={save.field("projectIds")}>
          <MultiSelect value={projectIds} onValueChange={setProjectIds} placeholder="Whole organization" items={projects.map((p) => ({ value: p.id, label: p.name }))} />
        </Field>
      </form>
    </Drawer>
  );
}
