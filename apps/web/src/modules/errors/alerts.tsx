import { useState, type FormEvent } from "react";
import { Link, useSearchParams } from "react-router";
import { BellRing, Plus, RefreshCw, Send, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { api, ApiError } from "@/kernel/api";
import { capitalize, LEVELS, shortId, useApi, useProjectErrors } from "./lib";
import type { Level } from "./types";

// Mirrors apps/server/modules/errors/alert_api.go.
export type TargetType = "slack" | "discord" | "teams" | "googlechat" | "generic";
export type AlertRule = {
  id: string;
  name: string;
  enabled: boolean;
  triggers: { newIssue: boolean; regression: boolean; frequency: { count: number; minutes: number } | null };
  filters: { environment: string; minLevel: Level | "" };
  cooldownMinutes: number;
  /** Webhook URLs are write-only: the API returns the host. */
  targets: { id: string; type: TargetType; host: string }[];
  createdAt: string;
  updatedAt: string;
};
export type AlertDelivery = {
  id: string;
  ruleId: string | null;
  ruleName: string | null;
  issueNumber: number | null;
  issueTitle: string | null;
  trigger: "new" | "regression" | "frequency" | "test";
  targetType: TargetType;
  targetHost: string;
  status: "pending" | "sent" | "failed";
  attempts: number;
  lastError: string;
  createdAt: string;
  sentAt: string | null;
  nextAttemptAt: string;
};
type TestResult = { targetId: string; type: TargetType; host: string; ok: boolean; error?: string };

export const MANAGE = "errors.settings.manage";
const TYPES: { value: TargetType; label: string }[] = [
  { value: "slack", label: "Slack" },
  { value: "discord", label: "Discord" },
  { value: "teams", label: "Microsoft Teams" },
  { value: "googlechat", label: "Google Chat" },
  { value: "generic", label: "Generic JSON" },
];
const typeLabel = (t: TargetType) => TYPES.find((x) => x.value === t)?.label ?? t;
const TRIGGER_LABEL: Record<AlertDelivery["trigger"], string> = { new: "New issue", regression: "Regression", frequency: "Frequency", test: "Test" };
const ANY = "*";
const MAX_TARGETS = 5;

/** One line describing a rule's triggers. */
export function triggerSummary(t: AlertRule["triggers"]) {
  const parts = [];
  if (t.newIssue) parts.push("New issue");
  if (t.regression) parts.push("Regression");
  if (t.frequency) parts.push(`More than ${t.frequency.count} events in ${t.frequency.minutes} min`);
  return parts.join(", ");
}

function DeliveryStatus({ d }: { d: AlertDelivery }) {
  if (d.status === "sent") return <Badge tone="ok">Sent</Badge>;
  if (d.status === "failed") return <Badge tone="danger">Failed</Badge>;
  return <Badge tone="warn">{d.attempts > 0 ? "Retrying" : "Pending"}</Badge>;
}

/** Alert rules and recent deliveries. The open rule lives in `?rule=<id|new>`, so an edit link can be shared. */
export function AlertsPage() {
  const e = useProjectErrors();
  const [params, setParams] = useSearchParams();
  const can = e.can(MANAGE);
  const rules = useApi<{ rules: AlertRule[] }>(can ? `${e.projectApi}/alerts/rules` : null);
  const deliveries = useApi<{ deliveries: AlertDelivery[] }>(can ? `${e.projectApi}/alerts/deliveries` : null);
  const open = params.get("rule");
  const editing = open === "new" ? null : rules.data?.rules.find((r) => r.id === open);
  const setOpen = (id: string | null) =>
    setParams((p) => {
      if (id) p.set("rule", id);
      else p.delete("rule");
      return p;
    });

  if (!can)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<BellRing />} title="Alerts" />
        <Panel>
          <EmptyState title="No access to alerts" description="Ask an admin of this project to set up alerts or to grant you access." />
        </Panel>
      </div>
    );

  const ruleColumns: Column<AlertRule>[] = [
    {
      id: "name",
      header: "Rule",
      cell: (r) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
          <span className="truncate" title={r.name}>
            {r.name}
          </span>
          <span className="truncate text-sm font-normal text-ink-2">{triggerSummary(r.triggers)}</span>
        </span>
      ),
    },
    { id: "status", header: "Status", cell: (r) => (r.enabled ? <Badge tone="ok">Enabled</Badge> : <Badge tone="idle">Disabled</Badge>) },
    {
      id: "filters",
      header: "Filters",
      cell: (r) =>
        [r.filters.environment && `Env ${r.filters.environment}`, r.filters.minLevel && `${capitalize(r.filters.minLevel)} or worse`]
          .filter(Boolean)
          .join(", ") || null,
    },
    {
      id: "targets",
      header: "Webhooks",
      cell: (r) => (
        <span className="flex flex-col">
          {r.targets.map((t) => (
            <span key={t.id} className="max-w-56 truncate text-sm" title={`${typeLabel(t.type)} · ${t.host}`}>
              {typeLabel(t.type)} · {t.host}
            </span>
          ))}
        </span>
      ),
    },
  ];

  const deliveryColumns: Column<AlertDelivery>[] = [
    {
      id: "status",
      header: "Status",
      cell: (d) => (
        <span className="flex flex-col items-start gap-1">
          <DeliveryStatus d={d} />
          {d.lastError && (
            <span className="max-w-56 truncate text-sm text-ink-2" title={d.lastError}>
              {d.lastError}
            </span>
          )}
        </span>
      ),
    },
    {
      id: "alert",
      header: "Alert",
      cell: (d) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
          <span className="truncate">
            {TRIGGER_LABEL[d.trigger]}
            {d.ruleName && ` · ${d.ruleName}`}
          </span>
          {d.issueNumber !== null && (
            <Link to={e.href(`/issues/${shortId(e.project.slug, d.issueNumber)}`)} className="truncate text-sm font-normal" title={d.issueTitle ?? undefined}>
              <span className="font-mono">{shortId(e.project.slug, d.issueNumber)}</span> {d.issueTitle}
            </Link>
          )}
        </span>
      ),
    },
    {
      id: "target",
      header: "Webhook",
      cell: (d) => (
        <span className="block max-w-56 truncate text-sm">
          {typeLabel(d.targetType)} · {d.targetHost}
        </span>
      ),
    },
    { id: "attempts", header: "Attempts", numeric: true, cell: (d) => d.attempts },
    { id: "time", header: "Created", cell: (d) => <RelativeTime date={d.createdAt} /> },
  ];

  const saved = () => {
    rules.reload();
    deliveries.reload();
  };

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<BellRing />}
        title="Alerts"
        actions={
          <Button variant="primary" onClick={() => setOpen("new")}>
            <Plus aria-hidden /> New rule
          </Button>
        }
      />
      <DataTable
        title="Rules"
        description="Send new issues, regressions and spikes to Slack, Discord, Microsoft Teams, Google Chat or any webhook."
        label="Alert rules"
        rows={rules.data?.rules ?? []}
        columns={ruleColumns}
        getRowId={(r) => r.id}
        state={rules.state}
        error={rules.error?.message}
        onRetry={rules.reload}
        pageSize={1000}
        rowHref={(r) => `?rule=${r.id}`}
        onRowNavigate={(h) => setOpen(new URLSearchParams(h.slice(1)).get("rule"))}
        empty={{
          title: "No alert rules",
          description: "Create a rule to get notified about new issues.",
          action: (
            <Button variant="primary" onClick={() => setOpen("new")}>
              New rule
            </Button>
          ),
        }}
      />
      <DataTable
        title="Recent deliveries"
        description="The last 50 alerts sent from this project. Failed deliveries are retried up to 5 times."
        actions={
          <Button size="sm" onClick={deliveries.reload}>
            <RefreshCw aria-hidden /> Refresh
          </Button>
        }
        label="Recent deliveries"
        rows={deliveries.data?.deliveries ?? []}
        columns={deliveryColumns}
        getRowId={(d) => d.id}
        state={deliveries.state}
        error={deliveries.error?.message}
        onRetry={deliveries.reload}
        pageSize={50}
        empty={{ title: "No deliveries yet", description: "Alerts and tests show up here with their status." }}
      />
      {(open === "new" || editing) && (
        <RuleDrawer
          key={open}
          rule={editing ?? null}
          onClose={() => setOpen(null)}
          onSaved={(id) => {
            saved();
            setOpen(id);
          }}
          onDeleted={() => {
            saved();
            setOpen(null);
          }}
          onTested={deliveries.reload}
        />
      )}
    </div>
  );
}

type TargetDraft = { id?: string; type: TargetType; url: string; host?: string };

function RuleDrawer({
  rule,
  onClose,
  onSaved,
  onDeleted,
  onTested,
}: {
  rule: AlertRule | null;
  onClose: () => void;
  onSaved: (id: string | null) => void;
  onDeleted: () => void;
  onTested: () => void;
}) {
  const e = useProjectErrors();
  const [name, setName] = useState(rule?.name ?? "");
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  const [newIssue, setNewIssue] = useState(rule ? rule.triggers.newIssue : true);
  const [regression, setRegression] = useState(rule ? rule.triggers.regression : true);
  const [frequency, setFrequency] = useState(!!rule?.triggers.frequency);
  const [count, setCount] = useState(String(rule?.triggers.frequency?.count ?? 100));
  const [minutes, setMinutes] = useState(String(rule?.triggers.frequency?.minutes ?? 60));
  const [environment, setEnvironment] = useState(rule?.filters.environment ?? "");
  const [minLevel, setMinLevel] = useState<string>(rule?.filters.minLevel || ANY);
  const [cooldown, setCooldown] = useState(String(rule?.cooldownMinutes ?? 30));
  const [targets, setTargets] = useState<TargetDraft[]>(rule ? rule.targets.map((t) => ({ ...t, url: "" })) : [{ type: "slack", url: "" }]);
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const [results, setResults] = useState<TestResult[] | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);

  const fields = error instanceof ApiError ? error.fields : {};
  const targetBody = () => targets.map((t) => ({ ...(t.id && { id: t.id }), type: t.type, ...(t.url.trim() && { url: t.url.trim() }) }));
  const setTarget = (i: number, patch: Partial<TargetDraft>) => setTargets((ts) => ts.map((t, j) => (j === i ? { ...t, ...patch } : t)));

  const save = async (ev?: FormEvent) => {
    ev?.preventDefault();
    setBusy("save");
    setError(null);
    try {
      const body = {
        name,
        enabled,
        triggers: { newIssue, regression, frequency: frequency ? { count: Number(count), minutes: Number(minutes) } : null },
        filters: { environment, minLevel: minLevel === ANY ? "" : minLevel },
        cooldownMinutes: Number(cooldown),
        targets: targetBody(),
      };
      const res = await api<{ rule: AlertRule }>(`${e.projectApi}/alerts/rules${rule ? `/${rule.id}` : ""}`, { method: rule ? "PUT" : "POST", body });
      onSaved(res.rule.id);
    } catch (err) {
      setError(err as Error);
    } finally {
      setBusy(null);
    }
  };

  const test = async () => {
    setBusy("test");
    setError(null);
    setResults(null);
    try {
      const res = await api<{ results: TestResult[] }>(`${e.projectApi}/alerts/test`, {
        method: "POST",
        body: { ...(rule && { ruleId: rule.id }), name, targets: targetBody() },
      });
      setResults(res.results);
      onTested();
    } catch (err) {
      setError(err as Error);
    } finally {
      setBusy(null);
    }
  };

  const generalError = error && (!(error instanceof ApiError) || Object.keys(error.fields).length === 0) ? error.message : null;

  return (
    <Drawer
      open
      onOpenChange={(o) => !o && onClose()}
      title={rule ? "Edit alert rule" : "New alert rule"}
      description="Rules apply to this project."
      footer={
        <div className="flex w-full flex-wrap items-center gap-2">
          {rule && (
            <IconButton label="Delete rule" icon={<Trash2 />} variant="ghost" onClick={() => setConfirmDelete(true)} className="mr-auto" />
          )}
          <Button onClick={() => void test()} loading={busy === "test"} disabled={busy === "save"} className={rule ? "" : "mr-auto"}>
            <Send aria-hidden /> Send test
          </Button>
          <Button variant="primary" type="submit" form="alert-rule-form" loading={busy === "save"} disabled={busy === "test"}>
            Save rule
          </Button>
        </div>
      }
    >
      <form id="alert-rule-form" onSubmit={(ev) => void save(ev)} className="flex flex-col gap-5" noValidate>
        <Field label="Name" error={fields.name}>
          <Input value={name} onChange={(ev) => setName(ev.target.value)} maxLength={100} placeholder="Production errors" autoFocus />
        </Field>
        <Checkbox label="Enabled" checked={enabled} onCheckedChange={(c) => setEnabled(c)} />

        <fieldset className="m-0 flex flex-col gap-3 border-0 p-0">
          <legend className="mb-2 p-0 font-semibold">Send an alert when</legend>
          <Checkbox label="A new issue is created" checked={newIssue} onCheckedChange={(c) => setNewIssue(c)} />
          <Checkbox label="A resolved issue comes back (regression)" checked={regression} onCheckedChange={(c) => setRegression(c)} />
          <Checkbox label="An issue gets many events" checked={frequency} onCheckedChange={(c) => setFrequency(c)} />
          {frequency && (
            <div className="grid grid-cols-2 gap-3 pl-7">
              <Field label="More than" hint="events" error={fields["triggers.frequency.count"]}>
                <Input type="number" inputMode="numeric" min={1} max={10000} value={count} onChange={(ev) => setCount(ev.target.value)} />
              </Field>
              <Field label="Within" hint="minutes" error={fields["triggers.frequency.minutes"]}>
                <Input type="number" inputMode="numeric" min={1} max={1440} value={minutes} onChange={(ev) => setMinutes(ev.target.value)} />
              </Field>
              <Field label="Then wait" hint="minutes before alerting on the issue again" error={fields.cooldownMinutes} className="col-span-2">
                <Input type="number" inputMode="numeric" min={1} max={1440} value={cooldown} onChange={(ev) => setCooldown(ev.target.value)} />
              </Field>
            </div>
          )}
          {fields.triggers && <Alert tone="danger">Choose at least one trigger.</Alert>}
        </fieldset>

        <fieldset className="m-0 flex flex-col gap-3 border-0 p-0">
          <legend className="mb-2 p-0 font-semibold">Only for</legend>
          <Field label="Environment" hint="Leave empty for all environments." error={fields["filters.environment"]}>
            <Input value={environment} onChange={(ev) => setEnvironment(ev.target.value)} maxLength={100} placeholder="production" />
          </Field>
          <Field label="Minimum level" error={fields["filters.minLevel"]}>
            <Select
              value={minLevel}
              onValueChange={(v) => setMinLevel(v ?? ANY)}
              items={[{ value: ANY, label: "Any level" }, ...LEVELS.map((l) => ({ value: l, label: `${capitalize(l)} or worse` }))]}
            />
          </Field>
        </fieldset>

        <fieldset className="m-0 flex flex-col gap-4 border-0 p-0">
          <legend className="mb-2 p-0 font-semibold">Webhooks</legend>
          {targets.map((t, i) => (
            <div key={t.id ?? `new-${i}`} className="flex flex-col gap-3 rounded-[10px] border border-line p-3">
              <div className="flex items-end gap-2">
                <Field label={`Webhook ${i + 1} type`} error={fields[`targets.${i}.type`]} className="min-w-0 flex-1">
                  <Select value={t.type} onValueChange={(v) => setTarget(i, { type: v as TargetType })} items={TYPES} />
                </Field>
                {targets.length > 1 && (
                  <IconButton label={`Remove webhook ${i + 1}`} icon={<Trash2 />} variant="ghost" onClick={() => setTargets((ts) => ts.filter((_, j) => j !== i))} />
                )}
              </div>
              <Field
                label="URL"
                hint={t.host ? `Saved for ${t.host}. Leave empty to keep it.` : "Stored encrypted and never shown again."}
                error={fields[`targets.${i}.url`] ?? fields[`targets.${i}.id`]}
              >
                <Input
                  type="url"
                  mono
                  value={t.url}
                  onChange={(ev) => setTarget(i, { url: ev.target.value })}
                  placeholder={t.host ? "Saved URL" : "https://hooks.slack.com/services/…"}
                  autoComplete="off"
                />
              </Field>
            </div>
          ))}
          {fields.targets && <Alert tone="danger">{capitalize(fields.targets)}.</Alert>}
          {targets.length < MAX_TARGETS && (
            <div>
              <Button size="sm" onClick={() => setTargets((ts) => [...ts, { type: "generic", url: "" }])}>
                <Plus aria-hidden /> Add webhook
              </Button>
            </div>
          )}
        </fieldset>

        {results && (
          <div className="flex flex-col gap-2" aria-live="polite">
            {results.map((r) => (
              <Alert key={r.targetId} tone={r.ok ? "ok" : "danger"} title={`${typeLabel(r.type)} · ${r.host}`}>
                {r.ok ? "Test alert delivered." : `Not delivered: ${r.error}`}
              </Alert>
            ))}
          </div>
        )}
        {generalError && <Alert tone="danger">{generalError}</Alert>}
      </form>
      {rule && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title={`Delete "${rule.name}"?`}
          description="The rule stops sending alerts and its delivery history is deleted."
          confirmLabel="Delete rule"
          onConfirm={async () => {
            await api(`${e.projectApi}/alerts/rules/${rule.id}`, { method: "DELETE" });
            onDeleted();
          }}
        />
      )}
    </Drawer>
  );
}
