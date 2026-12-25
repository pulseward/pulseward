// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { BellRing, Plus } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Select } from "@a31labs/rax/select";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { useUnsaved } from "@/kernel/unsaved";
import { api } from "@/kernel/api";
import { ChannelPicker, NoChannels, SilenceHint, useChannels, type Channels } from "@/kernel/channels";
import { useAction } from "@/kernel/data";
import { capitalize, severityRank, useApi, useSecurity } from "./lib";
import type { AlertEvent, AlertRule, Severity } from "./types";

const SEVERITIES: Severity[] = ["critical", "high", "medium", "low", "info"];
const EVENTS: { value: AlertEvent; label: string; short: string }[] = [
  { value: "finding.opened", label: "A finding is opened", short: "Opened" },
  { value: "finding.escalated", label: "An open finding's severity is raised", short: "Escalated" },
  { value: "finding.resolved", label: "A finding is resolved", short: "Resolved" },
];
const eventsText = (events: AlertEvent[]) => EVENTS.filter((e) => events.includes(e.value)).map((e) => e.short).join(", ");

/** Alert rules of the project: which finding events notify which of the org's channels. */
export function AlertsPage() {
  const s = useSecurity();
  const project = s.project!; // nav `project`
  const toast = useToast();
  const rules = useApi<{ rules: AlertRule[] }>(s.projectApi(project.slug, "/alerts/rules"));
  const channels = useChannels();
  const [edit, setEdit] = useState<AlertRule | "new" | null>(null);
  const [del, setDel] = useState<AlertRule | null>(null);
  const name = channels.name;
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<BellRing />}
        title={`Alerts of ${project.name}`}
        actions={
          <Button variant="primary" onClick={() => setEdit("new")}>
            <Plus aria-hidden /> New alert rule
          </Button>
        }
      />
      <SilenceHint source="security" />
      <NoChannels channels={channels} />
      <DataTable
        label="Alert rules"
        rows={rules.data?.rules ?? []}
        state={rules.state}
        error={rules.error?.message}
        onRetry={rules.reload}
        getRowId={(r) => r.id}
        pageSize={1000}
        empty={{ title: "No alert rules", description: "Get notified when findings at or above a severity open, escalate or resolve." }}
        columns={[
          { id: "name", header: "Rule", cell: (r) => r.name, sortValue: (r) => r.name },
          { id: "severity", hideBelow: "sm", header: "From severity", cell: (r) => capitalize(r.minSeverity), sortValue: (r) => severityRank(r.minSeverity), firstSort: "desc", hideable: true },
          { id: "events", hideBelow: "md", header: "Events", cell: (r) => eventsText(r.events), sortValue: (r) => eventsText(r.events), hideable: true },
          { id: "channels", hideBelow: "lg", header: "Channels", cell: (r) => r.channels.map(name).join(", "), sortValue: (r) => r.channels.map(name).join(", "), hideable: true },
          { id: "state", header: "State", cell: (r) => (r.enabled ? <Badge tone="ok">Active</Badge> : <Badge tone="idle">Disabled</Badge>), sortValue: (r) => (r.enabled ? "Active" : "Disabled"), hideable: true },
          {
            id: "actions",
            header: "Actions",
            actions: true,
            cell: (r) => (
              <span className="flex gap-2">
                <Button size="sm" variant="ghost" onClick={() => setEdit(r)}>
                  Edit
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={async () => {
                    try {
                      await api(s.projectApi(project.slug, "/alerts/test"), { method: "POST", body: { channels: r.channels } });
                      toast.show({ title: "Test alert sent", tone: "ok" });
                    } catch (e) {
                      toast.show({ title: "Could not send", description: (e as Error).message, tone: "danger" });
                    }
                  }}
                >
                  Test
                </Button>
                <Button size="sm" variant="ghost" onClick={() => setDel(r)}>
                  Delete
                </Button>
              </span>
            ),
          },
        ]}
      />
      {edit && (
        <RuleDialog
          rule={edit === "new" ? null : edit}
          channels={channels}
          path={s.projectApi(project.slug, "/alerts/rules")}
          onClose={() => setEdit(null)}
          onSaved={() => {
            setEdit(null);
            rules.reload();
          }}
        />
      )}
      <ConfirmDialog
        open={del !== null}
        onOpenChange={(o) => !o && setDel(null)}
        title={`Delete "${del?.name}"?`}
        description="Findings no longer notify its channels."
        confirmLabel="Delete rule"
        onConfirm={async () => {
          await api(s.projectApi(project.slug, `/alerts/rules/${del!.id}`), { method: "DELETE" });
          setDel(null);
          rules.reload();
        }}
      />
    </div>
  );
}

function RuleDialog({ rule, channels, path, onClose, onSaved }: { rule: AlertRule | null; channels: Channels; path: string; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(rule?.name ?? "Security findings");
  const [minSeverity, setMin] = useState<Severity>(rule?.minSeverity ?? "high");
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  const [picked, setPicked] = useState<string[]>(rule?.channels ?? []);
  const [events, setEvents] = useState<AlertEvent[]>(rule?.events ?? ["finding.opened", "finding.escalated"]);
  const [skipAutoHandled, setSkip] = useState(rule?.skipAutoHandled ?? false);
  const dirty = useUnsaved({ name, minSeverity, enabled, picked, events, skipAutoHandled });
  const act = useAction();
  const { busy, error: err } = act;
  const save = () =>
    act.run(async () => {
    await api(rule ? `${path}/${rule.id}` : path, { method: rule ? "PUT" : "POST", body: { name, minSeverity, enabled, events, skipAutoHandled, channels: picked } });
    onSaved();
    });
  return (
    <Drawer
      open
      dirty={dirty}
      onOpenChange={(o) => !o && onClose()}
      title={rule ? "Edit alert rule" : "New alert rule"}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" type="submit" form="security-rule-form" loading={busy} className="ml-auto">
            {rule ? "Save rule" : "Create rule"}
          </Button>
        </>
      }
    >
      <form
        id="security-rule-form"
        className="flex flex-col gap-4"
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        {act.message && <p className="m-0 text-sm text-danger-ink">{act.message}</p>}
        <Field label="Name" error={err?.fields.name}>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <FieldGroup label="Notify when" error={err?.fields.events}>
          {EVENTS.map((e) => (
            <Checkbox
              key={e.value}
              label={e.label}
              checked={events.includes(e.value)}
              onCheckedChange={(c) => setEvents((cur) => (c ? [...cur, e.value] : cur.filter((v) => v !== e.value)))}
            />
          ))}
        </FieldGroup>
        <Field label="Findings from severity" error={err?.fields.minSeverity}>
          <Select value={minSeverity} onValueChange={setMin} items={SEVERITIES.map((v) => ({ value: v, label: capitalize(v) }))} />
        </Field>
        <div className="flex flex-col gap-1">
          <Switch label="Skip findings that were handled automatically" checked={skipAutoHandled} onCheckedChange={setSkip} />
          <p className="m-0 text-sm text-ink-2">No alert when Pulseward or the app already blocked the source. You are notified if it goes on after the block ended.</p>
        </div>
        <FieldGroup label="Channels" error={err?.fields.channels}>
          <ChannelPicker channels={channels} value={picked} onChange={setPicked} />
        </FieldGroup>
        <Switch label="Enabled" checked={enabled} onCheckedChange={setEnabled} />
      </form>
    </Drawer>
  );
}
