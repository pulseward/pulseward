import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { BellRing, Plus, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { api, ApiError, orgPath, projectPath } from "@/kernel/api";
import { useApi, useObserve, withProject } from "./lib";
import type { AlertRule } from "./types";

const SIGNALS = [
  { value: "logs", label: "Logs" },
  { value: "spans", label: "Spans" },
  { value: "metrics", label: "Metric" },
] as const;
const SPAN_AGGS = [
  { value: "count", label: "Span count" },
  { value: "errors", label: "Error spans" },
  { value: "error_rate", label: "Error rate (0..1)" },
  { value: "p95", label: "p95 duration (ms)" },
];
const METRIC_AGGS = ["avg", "sum", "min", "max", "rate", "increase", "count", "p50", "p95", "p99"].map((v) => ({ value: v, label: v }));
const OPS = [">", ">=", "<", "<="].map((v) => ({ value: v, label: v }));

type Draft = {
  id?: string;
  project: string;
  name: string;
  enabled: boolean;
  signal: AlertRule["signal"];
  filters: string;
  metric: string;
  agg: string;
  op: string;
  threshold: string;
  windowMinutes: string;
  cooldownMinutes: string;
  channels: string[];
};

/** A notification channel of the organization (core/notify). */
type Channel = { id: string; name: string; type: string; enabled?: boolean };

const page = { logs: "logs", spans: "traces", metrics: "metrics" } as const;

/** One-line condition, e.g. "count of logs (severity=error) >= 10 in 5 min". */
export function condition(r: Pick<AlertRule, "signal" | "agg" | "metric" | "filters" | "op" | "threshold" | "windowMinutes">) {
  const what = r.signal === "metrics" ? `${r.agg} of ${r.metric}` : `${r.agg.replace("_", " ")} of ${r.signal}`;
  return `${what}${r.filters ? ` (${r.filters})` : ""} ${r.op} ${r.threshold} in ${r.windowMinutes} min`;
}

/** Alert rules on log, span and metric queries across the organization; admins of a project edit its rules. */
export function AlertsPage() {
  const o = useObserve();
  const [params] = useSearchParams();
  const list = useApi<{ rules: AlertRule[] }>(o.api("/alerts", { from: null, to: null }));
  const canManage = o.can("observe.alerts.manage");
  const canCreate = !!o.project && o.canIn(o.project.slug, "observe.alerts.manage");
  // The channels live in core/notify; until it is deployed the endpoint may 404.
  const channels = useApi<{ channels: Channel[] }>(`${orgPath(o.org.slug)}/notify/channels`);
  const channelName = (id: string) => channels.data?.channels.find((c) => c.id === id)?.name ?? id;
  // "Create alert" links from the list pages bring signal and filters along.
  const fromLink = params.get("signal") as AlertRule["signal"] | null;
  const blank = (): Draft => ({
    project: o.project?.slug ?? "",
    name: "",
    enabled: true,
    signal: fromLink && SIGNALS.some((s) => s.value === fromLink) ? fromLink : "logs",
    filters: params.get("filters") ?? "",
    metric: params.get("metric") ?? "",
    agg: params.get("agg") ?? (fromLink === "metrics" ? "avg" : "count"),
    op: ">",
    threshold: "0",
    windowMinutes: "5",
    cooldownMinutes: "30",
    channels: [],
  });
  const [draft, setDraft] = useState<Draft | null>(fromLink && canCreate ? blank() : null);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [failure, setFailure] = useState<string>();
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState<AlertRule | null>(null);

  const edit = (r: AlertRule) => {
    setErrors({});
    setFailure(undefined);
    setDraft({
      id: r.id,
      project: r.project,
      name: r.name,
      enabled: r.enabled,
      signal: r.signal,
      filters: r.filters,
      metric: r.metric,
      agg: r.agg,
      op: r.op,
      threshold: String(r.threshold),
      windowMinutes: String(r.windowMinutes),
      cooldownMinutes: String(r.cooldownMinutes),
      channels: r.channels,
    });
  };
  const base = (project: string) => `${projectPath(o.org.slug, project)}/observe/alerts`;
  const save = async () => {
    if (!draft) return;
    setSaving(true);
    setErrors({});
    setFailure(undefined);
    try {
      const body = {
        name: draft.name,
        enabled: draft.enabled,
        signal: draft.signal,
        filters: draft.filters,
        metric: draft.signal === "metrics" ? draft.metric : "",
        agg: draft.signal === "logs" ? "count" : draft.agg,
        op: draft.op,
        threshold: Number(draft.threshold),
        windowMinutes: Number(draft.windowMinutes),
        cooldownMinutes: Number(draft.cooldownMinutes),
        channels: draft.channels,
      };
      await api(draft.id ? `${base(draft.project)}/${draft.id}` : base(draft.project), { method: draft.id ? "PUT" : "POST", body });
      setDraft(null);
      list.reload();
    } catch (e) {
      if (e instanceof ApiError && Object.keys(e.fields).length) setErrors(e.fields);
      else setFailure((e as Error).message);
    } finally {
      setSaving(false);
    }
  };
  const test = async (r: AlertRule) => {
    await api(`${base(r.project)}/${r.id}/test`, { method: "POST" }).catch((e: Error) => setFailure(e.message));
    list.reload();
  };

  const columns: Column<AlertRule>[] = withProject(o, [
    { id: "name", header: "Rule", sortValue: (r) => r.name, cell: (r) => <span className="block max-w-56 truncate">{r.name}</span> },
    {
      id: "condition",
      header: "Condition",
      hideable: true,
      sortValue: (r) => condition(r),
      cell: (r) => (
        <Link
          to={o.href(`/${page[r.signal]}`, { ...Object.fromEntries(new URLSearchParams(r.filters)), ...(r.signal === "metrics" ? { name: r.metric, agg: r.agg } : {}) })}
          className="block max-w-80 truncate font-mono text-sm text-accent-text hover:underline"
          title={condition(r)}
        >
          {condition(r)}
        </Link>
      ),
    },
    {
      id: "state",
      header: "State",
      hideable: true,
      sortValue: (r) => r.state,
      cell: (r) =>
        !r.enabled ? (
          <Badge tone="idle">Off</Badge>
        ) : r.state === "firing" ? (
          <Badge tone="danger">Firing</Badge>
        ) : r.state === "error" ? (
          <Badge tone="warn" title={r.lastError}>
            Query error
          </Badge>
        ) : (
          <Badge tone="ok">OK</Badge>
        ),
    },
    { id: "channels", header: "Channels", hideable: true, sortValue: (r) => r.channels.map(channelName).join(", "), cell: (r) => <span className="block max-w-48 truncate">{r.channels.map(channelName).join(", ")}</span> },
    { id: "value", header: "Last value", numeric: true, hideable: true, sortValue: (r) => r.lastValue, firstSort: "desc", cell: (r) => (r.lastValue === null ? "–" : r.lastValue.toLocaleString(undefined, { maximumFractionDigits: 3 })) },
    { id: "fired", header: "Last fired", hideable: true, sortValue: (r) => r.lastFiredAt, firstSort: "desc", cell: (r) => (r.lastFiredAt ? <RelativeTime date={r.lastFiredAt} /> : "never") },
    {
      id: "actions",
      header: "",
      cell: (r) =>
        o.canIn(r.project, "observe.alerts.manage") ? (
          <span className="flex gap-1">
            <Button size="sm" variant="ghost" onClick={() => edit(r)}>
              Edit
            </Button>
            <Button size="sm" variant="ghost" onClick={() => void test(r)}>
              Test
            </Button>
            <IconButton label={`Delete ${r.name}`} icon={<Trash2 aria-hidden />} onClick={() => setDeleting(r)} />
          </span>
        ) : null,
    },
  ]);

  const set = (p: Partial<Draft>) => setDraft((d) => (d ? { ...d, ...p } : d));
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<BellRing />}
        title="Alerts"
        actions={
          canCreate && !draft ? (
            <Button size="sm" onClick={() => setDraft(blank())}>
              <Plus aria-hidden className="size-4" /> New alert rule
            </Button>
          ) : undefined
        }
      />
      {canManage && !o.project && !draft && <Alert tone="info">Alert rules belong to a project: select one to create a rule. Existing rules can be edited here.</Alert>}
      {failure && <Alert tone="danger">{failure}</Alert>}
      {draft && (
        <Panel title={draft.id ? `Edit ${draft.name}` : `New alert rule in ${draft.project}`} description="Evaluated every minute over the window; notifies when the condition starts to hold, again after the cooldown, and when it ends.">
          <form
            className="flex flex-col gap-4"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <Field label="Name" error={errors.name}>
                <Input value={draft.name} onChange={(e) => set({ name: e.target.value })} maxLength={100} />
              </Field>
              <Field label="Signal" error={errors.signal}>
                <Select value={draft.signal} onValueChange={(v) => set({ signal: v, agg: v === "metrics" ? "avg" : "count" })} items={[...SIGNALS]} />
              </Field>
              {draft.signal === "metrics" && (
                <Field label="Metric name" error={errors.metric}>
                  <Input value={draft.metric} onChange={(e) => set({ metric: e.target.value })} mono />
                </Field>
              )}
              {draft.signal !== "logs" && (
                <Field label="Aggregation" error={errors.agg}>
                  <Select value={draft.agg} onValueChange={(v) => set({ agg: v })} items={draft.signal === "spans" ? SPAN_AGGS : METRIC_AGGS} />
                </Field>
              )}
              <Field label="Filters (query string of the list page)" error={errors.filters} hint="e.g. severity=error&service=api&attr=http.route%3D/cart">
                <Input value={draft.filters} onChange={(e) => set({ filters: e.target.value })} mono />
              </Field>
              <div className="grid grid-cols-[6rem_1fr] gap-2">
                <Field label="Operator" error={errors.op}>
                  <Select value={draft.op} onValueChange={(v) => set({ op: v })} items={OPS} />
                </Field>
                <Field label="Threshold" error={errors.threshold}>
                  <Input value={draft.threshold} onChange={(e) => set({ threshold: e.target.value })} inputMode="decimal" />
                </Field>
              </div>
              <Field label="Window (minutes)" error={errors.windowMinutes}>
                <Input value={draft.windowMinutes} onChange={(e) => set({ windowMinutes: e.target.value })} inputMode="numeric" />
              </Field>
              <Field label="Cooldown (minutes)" error={errors.cooldownMinutes}>
                <Input value={draft.cooldownMinutes} onChange={(e) => set({ cooldownMinutes: e.target.value })} inputMode="numeric" />
              </Field>
            </div>
            <fieldset className="m-0 flex flex-col gap-2 border-0 p-0">
              <legend className="mb-2 text-sm font-semibold">Notify</legend>
              {errors.channels && <p className="m-0 text-sm text-danger">{errors.channels}</p>}
              {channels.error ? (
                <Alert tone="info" title="No notification channels yet">
                  Alerts go to the organization's notification channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn). They could not be loaded: {channels.error.message}
                </Alert>
              ) : channels.data && channels.data.channels.length === 0 ? (
                <Alert tone="info" title="No notification channels yet">
                  An organization admin adds channels in{" "}
          <Link to={`/${o.org.slug}/settings/notifications`} className="text-accent-text underline underline-offset-2">
            Organization settings &gt; Notifications
          </Link>
          ; then pick them here.
                </Alert>
              ) : (
                (channels.data?.channels ?? []).map((c) => (
                  <Checkbox
                    key={c.id}
                    label={`${c.name} (${c.type})${c.enabled === false ? ", disabled" : ""}`}
                    checked={draft.channels.includes(c.id)}
                    onCheckedChange={(v) => set({ channels: v === true ? [...draft.channels, c.id] : draft.channels.filter((x) => x !== c.id) })}
                  />
                ))
              )}
            </fieldset>
            <Checkbox label="Enabled" checked={draft.enabled} onCheckedChange={(v) => set({ enabled: v === true })} />
            <div className="flex gap-2">
              <Button type="submit" loading={saving}>
                {draft.id ? "Save rule" : "Create rule"}
              </Button>
              <Button variant="ghost" onClick={() => setDraft(null)}>
                Cancel
              </Button>
            </div>
          </form>
        </Panel>
      )}
      <DataTable
        label="Alert rules"
        rows={list.data?.rules ?? []}
        columns={columns}
        getRowId={(r) => r.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={100}
        empty={{ title: "No alert rules", description: "Create one here or with “Create alert” on the logs, traces or metrics page." }}
      />
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(v) => !v && setDeleting(null)}
        title={`Delete ${deleting?.name ?? "rule"}?`}
        description="The rule stops alerting at once; its delivery history is kept for a week."
        confirmLabel="Delete rule"
        onConfirm={async () => {
          if (!deleting) return;
          await api(`${base(deleting.project)}/${deleting.id}`, { method: "DELETE" });
          setDeleting(null);
          list.reload();
        }}
      />
    </div>
  );
}
