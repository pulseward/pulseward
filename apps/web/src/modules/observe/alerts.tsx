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
import { api, ApiError, projectPath } from "@/kernel/api";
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
const TYPES = [
  { value: "slack", label: "Slack" },
  { value: "discord", label: "Discord" },
  { value: "teams", label: "Microsoft Teams" },
  { value: "googlechat", label: "Google Chat" },
  { value: "generic", label: "Generic webhook (JSON)" },
];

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
  targets: { id?: string; type: string; url: string; host?: string }[];
};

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
    targets: [{ type: "slack", url: "" }],
  });
  const [draft, setDraft] = useState<Draft | null>(fromLink && canManage && o.project ? blank() : null);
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
      targets: r.targets.map((t) => ({ id: t.id, type: t.type, url: "", host: t.host })),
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
        targets: draft.targets.map((t) => ({ id: t.id, type: t.type, url: t.url })),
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
    { id: "value", header: "Last value", numeric: true, cell: (r) => (r.lastValue === null ? "–" : r.lastValue.toLocaleString(undefined, { maximumFractionDigits: 3 })) },
    { id: "fired", header: "Last fired", sortValue: (r) => r.lastFiredAt ?? "", cell: (r) => (r.lastFiredAt ? <RelativeTime date={r.lastFiredAt} /> : "never") },
    {
      id: "actions",
      header: "",
      cell: (r) =>
        canManage ? (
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
          canManage && o.project && !draft ? (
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
              <legend className="mb-2 text-sm font-semibold">Webhooks</legend>
              {errors.targets && <p className="m-0 text-sm text-danger">{errors.targets}</p>}
              {draft.targets.map((t, i) => (
                <div key={i} className="flex flex-col gap-2 sm:flex-row sm:items-start">
                  <Select
                    aria-label="Webhook type"
                    className="sm:w-56"
                    value={t.type}
                    onValueChange={(v) => set({ targets: draft.targets.map((x, j) => (j === i ? { ...x, type: v } : x)) })}
                    items={TYPES}
                  />
                  <Field label="" error={errors[`targets.${i}`]} className="min-w-0 flex-1">
                    <Input
                      aria-label="Webhook URL"
                      value={t.url}
                      placeholder={t.host ? `Stored URL on ${t.host} (enter a new one to replace it)` : "https://hooks.slack.com/services/..."}
                      onChange={(e) => set({ targets: draft.targets.map((x, j) => (j === i ? { ...x, url: e.target.value } : x)) })}
                    />
                  </Field>
                  <IconButton label="Remove webhook" icon={<Trash2 aria-hidden />} onClick={() => set({ targets: draft.targets.filter((_, j) => j !== i) })} />
                </div>
              ))}
              <div>
                <Button size="sm" variant="outline" onClick={() => set({ targets: [...draft.targets, { type: "slack", url: "" }] })} disabled={draft.targets.length >= 10}>
                  Add webhook
                </Button>
              </div>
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
