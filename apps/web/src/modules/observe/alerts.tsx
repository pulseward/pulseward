import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { BellRing, Plus, Trash2 } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { TileGroup } from "@a31labs/rax/tile-group";
import { api, ApiError, orgPath, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { useApi, useObserve, withProject } from "./lib";
import type { AlertRule } from "./types";

export const MANAGE = "observe.alerts.manage";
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

/** Starting points for a new rule; each only sets the condition, "custom" keeps the blank rule. */
export const TEMPLATES: { value: string; label: string; description: string; draft: Partial<Draft> }[] = [
  { value: "error_logs", label: "Error logs", description: "More than 10 error logs in 5 minutes.", draft: { name: "Error logs", signal: "logs", agg: "count", filters: "severity=error", threshold: "10" } },
  { value: "error_rate", label: "Span error rate", description: "More than 5% of spans fail in 5 minutes.", draft: { name: "Span error rate", signal: "spans", agg: "error_rate", threshold: "0.05" } },
  { value: "slow", label: "Slow requests", description: "p95 span duration above 1 s over 5 minutes.", draft: { name: "Slow requests", signal: "spans", agg: "p95", threshold: "1000" } },
  { value: "no_logs", label: "Logs stop", description: "No logs arrive for 15 minutes.", draft: { name: "No logs", signal: "logs", agg: "count", op: "<", threshold: "1", windowMinutes: "15" } },
  { value: "metric", label: "Metric threshold", description: "A metric's average crosses a value.", draft: { signal: "metrics", agg: "avg" } },
  { value: "custom", label: "Custom", description: "Start from an empty rule.", draft: {} },
];

/** One-line condition, e.g. "count of logs (severity=error) >= 10 in 5 min". */
export function condition(r: Pick<AlertRule, "signal" | "agg" | "metric" | "filters" | "op" | "threshold" | "windowMinutes">) {
  const what = r.signal === "metrics" ? `${r.agg} of ${r.metric}` : `${r.agg.replace("_", " ")} of ${r.signal}`;
  return `${what}${r.filters ? ` (${r.filters})` : ""} ${r.op} ${r.threshold} in ${r.windowMinutes} min`;
}

/** Alert rules on log, span and metric queries across the organization; admins of a project create and edit its rules. */
export function AlertsPage() {
  const o = useObserve();
  const t = useTenant();
  const [params] = useSearchParams();
  const list = useApi<{ rules: AlertRule[] }>(o.api("/alerts", { from: null, to: null }));
  // Rules belong to a project: the picker offers those where the user may manage alerts.
  const manageable = t.projectsWith?.(MANAGE) ?? t.projects.filter((p) => t.canIn(p.slug, MANAGE));
  const canCreate = manageable.length > 0;
  // The channels live in core/notify; until it is deployed the endpoint may 404.
  const channels = useApi<{ channels: Channel[] }>(`${orgPath(o.org.slug)}/notify/channels`);
  const channelName = (id: string) => channels.data?.channels.find((c) => c.id === id)?.name ?? id;
  // "Create alert" links from the list pages bring signal, filters and the project along.
  const fromLink = params.get("signal") as AlertRule["signal"] | null;
  const preferred = [params.get("project"), o.project?.slug].find((p) => p && manageable.some((m) => m.slug === p));
  const blank = (): Draft => ({
    project: preferred ?? manageable[0]?.slug ?? "",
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
  // A new rule starts with a template, unless a list page's link already says what to watch.
  const [open, setOpen] = useState<{ draft: Draft; template: boolean } | null>(fromLink && canCreate ? { draft: blank(), template: false } : null);
  const [failure, setFailure] = useState<string>();
  const [deleting, setDeleting] = useState<AlertRule | null>(null);

  const edit = (r: AlertRule) =>
    setOpen({
      template: false,
      draft: {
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
      },
    });
  const base = (project: string) => `${projectPath(o.org.slug, project)}/observe/alerts`;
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
        o.canIn(r.project, MANAGE) ? (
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

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<BellRing />}
        title="Alerts"
        actions={
          canCreate ? (
            <Button size="sm" onClick={() => setOpen({ draft: blank(), template: true })}>
              <Plus aria-hidden className="size-4" /> New alert rule
            </Button>
          ) : undefined
        }
      />
      {failure && <Alert tone="danger">{failure}</Alert>}
      <DataTable
        label="Alert rules"
        rows={list.data?.rules ?? []}
        columns={columns}
        getRowId={(r) => r.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={100}
        empty={{
          title: "No alert rules",
          description: canCreate
            ? "Create one with New alert rule, or with “Create alert” on the logs, traces or metrics page."
            : "Admins of a project create alert rules for it.",
        }}
      />
      {open && (
        <RuleDrawer
          key={open.draft.id ?? "new"}
          initial={open.draft}
          template={open.template}
          projects={manageable}
          channels={channels}
          base={base}
          onClose={() => setOpen(null)}
          onSaved={() => {
            setOpen(null);
            list.reload();
          }}
        />
      )}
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

/** Creates or edits one rule: a new rule starts with a template, then the condition and channels; the cooldown is under Advanced. */
function RuleDrawer({
  initial,
  template,
  projects,
  channels,
  base,
  onClose,
  onSaved,
}: {
  initial: Draft;
  template: boolean;
  projects: { slug: string; name: string }[];
  channels: { data?: { channels: Channel[] }; error?: Error | null };
  base: (project: string) => string;
  onClose: () => void;
  onSaved: () => void;
}) {
  const o = useObserve();
  const [draft, setDraft] = useState(initial);
  const [picking, setPicking] = useState(template);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [failure, setFailure] = useState<string>();
  const [saving, setSaving] = useState(false);
  const [sections, setSections] = useState<string[]>([]);
  const set = (p: Partial<Draft>) => setDraft((d) => ({ ...d, ...p }));

  const save = async () => {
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
      onSaved();
    } catch (e) {
      if (e instanceof ApiError && Object.keys(e.fields).length) {
        setErrors(e.fields);
        if (e.fields.cooldownMinutes) setSections((s) => (s.includes("advanced") ? s : [...s, "advanced"]));
      } else setFailure((e as Error).message);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Drawer
      size="lg"
      open
      onOpenChange={(v) => !v && onClose()}
      title={draft.id ? `Edit ${initial.name}` : "New alert rule"}
      description={
        picking
          ? "Start from a template; every setting can be changed next."
          : "Evaluated every minute over the window; notifies when the condition starts to hold, again after the cooldown, and when it ends."
      }
      footer={
        picking ? (
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
        ) : (
          <div className="flex w-full flex-wrap items-center gap-2">
            {!draft.id && (
              <Button variant="ghost" onClick={() => setPicking(true)}>
                Templates
              </Button>
            )}
            <Button variant="primary" type="submit" form="observe-alert-form" loading={saving} className="ml-auto">
              {draft.id ? "Save rule" : "Create rule"}
            </Button>
          </div>
        )
      }
    >
      {picking ? (
        <TileGroup
          label="Template"
          value={null}
          columns={2}
          items={TEMPLATES.map(({ value, label, description }) => ({ value, label, description }))}
          onValueChange={(v) => {
            const tpl = TEMPLATES.find((x) => x.value === v)!;
            // A template replaces the condition but keeps the project and the picked channels.
            setDraft({ ...initial, project: draft.project, channels: draft.channels, ...tpl.draft });
            setPicking(false);
          }}
        />
      ) : (
        <form
          id="observe-alert-form"
          className="flex flex-col gap-5"
          noValidate
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <Field label="Name" error={errors.name}>
            <Input value={draft.name} onChange={(e) => set({ name: e.target.value })} maxLength={100} />
          </Field>
          <Field label="Project" hint={draft.id ? "A rule stays in its project." : undefined}>
            <Select value={draft.project} onValueChange={(v) => set({ project: v })} items={projects.map((p) => ({ value: p.slug, label: p.name }))} disabled={!!draft.id} />
          </Field>
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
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
          </div>
          <Field label="Filters (query string of the list page)" error={errors.filters} hint="e.g. severity=error&service=api&attr=http.route%3D/cart">
            <Input value={draft.filters} onChange={(e) => set({ filters: e.target.value })} mono />
          </Field>
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-[6rem_1fr_1fr]">
            <Field label="Operator" error={errors.op}>
              <Select value={draft.op} onValueChange={(v) => set({ op: v })} items={OPS} />
            </Field>
            <Field label="Threshold" error={errors.threshold}>
              <Input value={draft.threshold} onChange={(e) => set({ threshold: e.target.value })} inputMode="decimal" />
            </Field>
            <Field label="Window (minutes)" error={errors.windowMinutes}>
              <Input value={draft.windowMinutes} onChange={(e) => set({ windowMinutes: e.target.value })} inputMode="numeric" />
            </Field>
          </div>
          <fieldset className="m-0 flex flex-col gap-2 border-0 p-0">
            <legend className="mb-2 text-sm font-semibold">Notify</legend>
            {errors.channels && <p className="m-0 text-sm text-danger">{errors.channels}</p>}
            {channels.error ? (
              <Alert tone="info" title="No notification channels yet">
                Alerts go to the organization's notification channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn). They could not be loaded:{" "}
                {channels.error.message}
              </Alert>
            ) : channels.data && channels.data.channels.length === 0 ? (
              <Alert tone="info" title="No notification channels yet">
                An organization admin adds channels in{" "}
                <Link to={`/${o.org.slug}/settings/notifications?edit=new`} className="text-accent-text underline underline-offset-2">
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
          <Accordion
            multiple
            value={sections}
            onValueChange={setSections}
            items={[
              {
                value: "advanced",
                title: `Advanced: notify again after ${draft.cooldownMinutes || "?"} min`,
                content: (
                  <Field label="Cooldown (minutes)" hint="While the condition holds, notify again at most this often." error={errors.cooldownMinutes}>
                    <Input value={draft.cooldownMinutes} onChange={(e) => set({ cooldownMinutes: e.target.value })} inputMode="numeric" />
                  </Field>
                ),
              },
            ]}
          />
          {failure && <Alert tone="danger">{failure}</Alert>}
        </form>
      )}
    </Drawer>
  );
}
