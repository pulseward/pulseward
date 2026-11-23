import { useState } from "react";
import { Link } from "react-router";
import { BellRing } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Select } from "@a31labs/rax/select";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { api, ApiError, orgPath } from "@/kernel/api";
import { capitalize, severityRank, useApi, useSecurity } from "./lib";
import type { AlertRule, Severity } from "./types";

/** An org notification channel (core/notify). */
type Channel = { id: string; name: string; type: string; enabled?: boolean };

const SEVERITIES: Severity[] = ["critical", "high", "medium", "low", "info"];

/** Alert rules of the project: which new findings notify which of the org's channels. */
export function AlertsPage() {
  const s = useSecurity();
  const project = s.project!; // nav `project`
  const toast = useToast();
  const rules = useApi<{ rules: AlertRule[] }>(s.projectApi(project.slug, "/alerts/rules"));
  // The channels live in core/notify; until it is deployed the endpoint may 404.
  const channels = useApi<{ channels: Channel[] }>(`${orgPath(s.org.slug)}/notify/channels`);
  const [edit, setEdit] = useState<AlertRule | "new" | null>(null);
  const [del, setDel] = useState<AlertRule | null>(null);
  const name = (id: string) => channels.data?.channels.find((c) => c.id === id)?.name ?? id;
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<BellRing />}
        title={`Alerts of ${project.name}`}
        actions={
          <Button variant="primary" onClick={() => setEdit("new")} disabled={!channels.data?.channels.length}>
            New rule
          </Button>
        }
      />
      {channels.error && (
        <Alert tone="info" title="No notification channels yet">
          Alerts go to the organization's notification channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn). They could not be loaded: {channels.error.message}
        </Alert>
      )}
      {channels.data && channels.data.channels.length === 0 && (
        <Alert tone="info" title="No notification channels yet">
          An organization admin adds channels in{" "}
          <Link to={`/${s.org.slug}/settings/notifications`} className="text-accent-text underline underline-offset-2">
            Organization settings &gt; Notifications
          </Link>
          ; then pick them here.
        </Alert>
      )}
      <DataTable
        label="Alert rules"
        rows={rules.data?.rules ?? []}
        state={rules.state}
        error={rules.error?.message}
        onRetry={rules.reload}
        getRowId={(r) => r.id}
        pageSize={1000}
        empty={{ title: "No alert rules", description: "Get notified of new findings at or above a severity." }}
        columns={[
          { id: "name", header: "Rule", cell: (r) => r.name, sortValue: (r) => r.name },
          { id: "severity", header: "From severity", cell: (r) => capitalize(r.minSeverity), sortValue: (r) => severityRank(r.minSeverity), firstSort: "desc", hideable: true },
          { id: "channels", header: "Channels", cell: (r) => r.channels.map(name).join(", "), sortValue: (r) => r.channels.map(name).join(", "), hideable: true },
          { id: "state", header: "State", cell: (r) => (r.enabled ? <Badge tone="ok">On</Badge> : <Badge tone="idle">Off</Badge>), sortValue: (r) => (r.enabled ? "On" : "Off"), hideable: true },
          {
            id: "actions",
            header: "",
            cell: (r) => (
              <span className="flex gap-2">
                <Button size="sm" onClick={() => setEdit(r)}>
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
          channels={channels.data?.channels ?? []}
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
        description="New findings no longer notify its channels."
        confirmLabel="Delete"
        onConfirm={async () => {
          await api(s.projectApi(project.slug, `/alerts/rules/${del!.id}`), { method: "DELETE" });
          setDel(null);
          rules.reload();
        }}
      />
    </div>
  );
}

function RuleDialog({ rule, channels, path, onClose, onSaved }: { rule: AlertRule | null; channels: Channel[]; path: string; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(rule?.name ?? "Security findings");
  const [minSeverity, setMin] = useState<Severity>(rule?.minSeverity ?? "high");
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  const [picked, setPicked] = useState<string[]>(rule?.channels ?? []);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<ApiError | null>(null);
  const save = async () => {
    setBusy(true);
    setErr(null);
    try {
      await api(rule ? `${path}/${rule.id}` : path, { method: rule ? "PUT" : "POST", body: { name, minSeverity, enabled, channels: picked } });
      onSaved();
    } catch (e) {
      setErr(e instanceof ApiError ? e : new ApiError(0, "error", (e as Error).message));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={rule ? "Edit alert rule" : "New alert rule"}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} onClick={() => void save()}>
            Save
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {err && !Object.keys(err.fields).length && <p className="m-0 text-sm text-danger-text">{err.message}</p>}
        <Field label="Name" error={err?.fields.name}>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="New findings from severity" error={err?.fields.minSeverity}>
          <Select value={minSeverity} onValueChange={setMin} items={SEVERITIES.map((v) => ({ value: v, label: capitalize(v) }))} />
        </Field>
        <fieldset className="m-0 flex flex-col gap-2 border-0 p-0">
          <legend className="mb-2 text-sm font-semibold">Channels</legend>
          {channels.map((c) => (
            <Checkbox
              key={c.id}
              label={`${c.name} (${c.type})`}
              checked={picked.includes(c.id)}
              onCheckedChange={(v) => setPicked((p) => (v ? [...p, c.id] : p.filter((x) => x !== c.id)))}
            />
          ))}
          {err?.fields.channels && <p className="m-0 text-sm text-danger-text">{err.fields.channels}</p>}
        </fieldset>
        <Switch label="Enabled" checked={enabled} onCheckedChange={setEnabled} />
      </div>
    </Dialog>
  );
}
